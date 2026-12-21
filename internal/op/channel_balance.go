package op

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/rhttp"
	"github.com/tidwall/gjson"
)

const (
	providerBalanceTimeout      = 10 * time.Second // 单个凭据余额查询的超时上限。
	providerBalanceBodyLimit    = 1 << 20          // 余额响应正文的读取上限, 防止异常上游返回超大正文。
	providerBalanceMessageLimit = 200              // 错误提示的最大字符数。
)

func init() {
	// 注入应用代理地址读取入口, 使 op 可复用 rhttp 的直连, 系统代理与自定义代理客户端而不形成导入环。
	rhttp.SetProxyURLGetter(func() (string, error) {
		return SettingGetString(model.SettingKeyProxyURL)
	})
}

// DetectProvider 按渠道地址的主机名识别支持余额查询的服务商; 不支持时返回空串。
// 只按主机名匹配, 路径与查询参数不参与判断, 避免把自建反代误认成官方服务。
func DetectProvider(baseURL string) string {
	host := strings.TrimSuffix(strings.ToLower(balanceHostname(baseURL)), ".")
	switch {
	case host == "moonshot.cn" || strings.HasSuffix(host, ".moonshot.cn"):
		return "moonshot"
	case host == "deepseek.com" || strings.HasSuffix(host, ".deepseek.com"):
		return "deepseek"
	case host == "siliconflow.cn" || strings.HasSuffix(host, ".siliconflow.cn"):
		return "siliconflow"
	case host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai"):
		return "openrouter"
	default:
		return ""
	}
}

// balanceHostname 从渠道地址中取出小写主机名; 缺少协议前缀时按 https 补全再解析。
func balanceHostname(baseURL string) string {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return ""
	}
	raw = strings.TrimSuffix(raw, "##")
	raw = strings.TrimSuffix(raw, "#")
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// providerDefaultBaseURL 返回服务商的官方地址, 仅在直接调用 FetchProviderBalance 且未给地址时兜底。
func providerDefaultBaseURL(provider string) string {
	switch provider {
	case "moonshot":
		return "https://api.moonshot.cn"
	case "deepseek":
		return "https://api.deepseek.com"
	case "siliconflow":
		return "https://api.siliconflow.cn"
	case "openrouter":
		return "https://openrouter.ai/api"
	default:
		return ""
	}
}

// joinVersionedBase 在基础地址后拼接以 /v1/ 开头的端点; 基础地址已带 /v1 时不再重复拼接。
func joinVersionedBase(base, endpoint string) string {
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(endpoint, "/v1/") {
		return base + strings.TrimPrefix(endpoint, "/v1")
	}
	return base + endpoint
}

// openRouterCreditsURL 按基础地址推导 OpenRouter 额度接口, 避免基础地址已含 /api 时拼出重复路径。
func openRouterCreditsURL(base string) string {
	switch {
	case strings.HasSuffix(base, "/api/v1"):
		return base + "/credits"
	case strings.HasSuffix(base, "/api"):
		return base + "/v1/credits"
	case strings.HasSuffix(base, "/v1"):
		return base + "/credits"
	default:
		return base + "/api/v1/credits"
	}
}

// providerBalanceURL 按服务商与渠道地址构造余额查询地址。
func providerBalanceURL(provider, baseURL string) (string, error) {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = providerDefaultBaseURL(provider)
	}
	if base == "" {
		return "", fmt.Errorf("unsupported provider: %s", provider)
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	base = strings.TrimSuffix(base, "##")
	base = strings.TrimSuffix(base, "#")
	base = strings.TrimRight(base, "/")
	switch provider {
	case "moonshot":
		return joinVersionedBase(base, "/v1/users/me/balance"), nil
	case "deepseek":
		return base + "/user/balance", nil
	case "siliconflow":
		return joinVersionedBase(base, "/v1/user/info"), nil
	case "openrouter":
		return openRouterCreditsURL(base), nil
	default:
		return "", fmt.Errorf("unsupported provider: %s", provider)
	}
}

// sanitizeBalanceMessage 压缩并截断错误提示, 同时抹掉可能被上游回显的凭据明文。
func sanitizeBalanceMessage(message, key string) string {
	message = strings.TrimSpace(message)
	if key != "" {
		message = strings.ReplaceAll(message, key, "***")
	}
	message = strings.Join(strings.Fields(message), " ")
	runes := []rune(message)
	if len(runes) > providerBalanceMessageLimit {
		message = string(runes[:providerBalanceMessageLimit]) + "..."
	}
	return message
}

// balanceFloat 读取数值或数字字符串字段; 非有限数值按非法处理。
func balanceFloat(result gjson.Result) (float64, bool) {
	var value float64
	switch result.Type {
	case gjson.Number:
		value = result.Float()
	case gjson.String:
		text := strings.TrimSpace(result.Str)
		if text == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, false
		}
		value = parsed
	default:
		return 0, false
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

// parseProviderBalance 按服务商解析余额响应正文, 统一返回可用余额, 已用金额, 总额度与币种。
func parseProviderBalance(provider string, body []byte) (balance, used, total float64, currency string, err error) {
	if !gjson.ValidBytes(body) {
		return 0, 0, 0, "", fmt.Errorf("invalid balance response json")
	}
	root := gjson.ParseBytes(body)
	switch provider {
	case "moonshot":
		// 月之暗面: data.available_balance 为可用余额, voucher_balance 与 cash_balance 为可选的代金券与现金分项。
		available := root.Get("data.available_balance")
		value, ok := balanceFloat(available)
		if !ok {
			return 0, 0, 0, "", fmt.Errorf("balance response missing data.available_balance")
		}
		return value, 0, value, "CNY", nil
	case "deepseek":
		// DeepSeek: balance_infos 数组取首项, 金额字段为字符串。
		infos := root.Get("balance_infos")
		if !infos.Exists() || !infos.IsArray() || len(infos.Array()) == 0 {
			return 0, 0, 0, "", fmt.Errorf("balance response missing balance_infos")
		}
		first := infos.Array()[0]
		value, ok := balanceFloat(first.Get("total_balance"))
		if !ok {
			return 0, 0, 0, "", fmt.Errorf("balance response missing balance_infos[0].total_balance")
		}
		currency = strings.TrimSpace(first.Get("currency").String())
		return value, 0, value, currency, nil
	case "siliconflow":
		// 硅基流动: 优先 totalBalance, 缺失时依次回退 balance 与 chargeBalance。
		data := root.Get("data")
		if !data.Exists() || !data.IsObject() {
			return 0, 0, 0, "", fmt.Errorf("balance response missing data")
		}
		for _, field := range []string{"totalBalance", "balance", "chargeBalance"} {
			if value, ok := balanceFloat(data.Get(field)); ok {
				return value, 0, value, "CNY", nil
			}
		}
		return 0, 0, 0, "", fmt.Errorf("balance response missing data.totalBalance")
	case "openrouter":
		// OpenRouter: 额度为数字, 余额 = 总授信 - 已用。
		totalCredits := root.Get("data.total_credits")
		totalUsage := root.Get("data.total_usage")
		totalValue, totalOK := balanceFloat(totalCredits)
		usedValue, usedOK := balanceFloat(totalUsage)
		if !totalOK || !usedOK {
			return 0, 0, 0, "", fmt.Errorf("balance response missing data.total_credits or data.total_usage")
		}
		return totalValue - usedValue, usedValue, totalValue, "USD", nil
	default:
		return 0, 0, 0, "", fmt.Errorf("unsupported provider: %s", provider)
	}
}

// FetchProviderBalance 请求指定服务商的余额接口并解析结果。
// baseURL 为渠道基础地址; 直接单元测试时可传入 httptest 地址。单个请求强制 10 秒超时,
// 错误提示经过截断与凭据脱敏, 绝不包含 Authorization 或凭据值。
func FetchProviderBalance(ctx context.Context, provider, baseURL, key string, client *http.Client) (balance, used, total float64, currency string, err error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	endpoint, err := providerBalanceURL(provider, baseURL)
	if err != nil {
		return 0, 0, 0, "", err
	}
	if client == nil {
		client = http.DefaultClient
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, providerBalanceTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, 0, 0, "", fmt.Errorf("build balance request: %s", sanitizeBalanceMessage(err.Error(), key))
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")

	response, err := client.Do(req)
	if err != nil {
		return 0, 0, 0, "", fmt.Errorf("%s", sanitizeBalanceMessage(err.Error(), key))
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, providerBalanceBodyLimit+1))
	if err != nil {
		return 0, 0, 0, "", fmt.Errorf("read balance response: %s", sanitizeBalanceMessage(err.Error(), key))
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		snippet := sanitizeBalanceMessage(string(body), key)
		if snippet == "" {
			return 0, 0, 0, "", fmt.Errorf("upstream %s", response.Status)
		}
		return 0, 0, 0, "", fmt.Errorf("upstream %s: %s", response.Status, snippet)
	}
	if len(body) > providerBalanceBodyLimit {
		return 0, 0, 0, "", fmt.Errorf("balance response too large")
	}
	balance, used, total, currency, err = parseProviderBalance(provider, body)
	if err != nil {
		return 0, 0, 0, "", err
	}
	return balance, used, total, currency, nil
}

// resolveBalanceHTTPClient 按「Key 级 > 渠道级 > 全局系统代理 > 直连」解析余额查询客户端，
// 同渠道不同 Key 各自走独立出口，绝不按 channel.ID 共享。
func resolveBalanceHTTPClient(channel model.Channel, key *model.ChannelKey) (*http.Client, func(), error) {
	return ResolveChannelHTTPClient(channel, key)
}

// ChannelBalances 查询指定渠道下全部凭据的余额, 按凭据名称定序返回。
// 渠道不存在时返回错误; 不支持的服务商不发起网络请求, 直接返回 supported=false 的条目;
// 禁用的凭据不发起网络请求, 保留服务商支持标记并给出未查询原因; 启用的凭据并发查询且单个失败不影响其他凭据。
func ChannelBalances(ctx context.Context, channelID int) ([]model.ChannelBalance, error) {
	channel, err := ChannelGet(channelID)
	if err != nil {
		return nil, err
	}
	keys := make([]model.ChannelKey, 0)
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID == channelID {
			keys = append(keys, channelKey)
		}
	}
	// 与渠道详情一致按名称定序: 缓存遍历顺序随机, 并发的查询结果回填到固定下标后再按序返回。
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Name != keys[j].Name {
			return keys[i].Name < keys[j].Name
		}
		return keys[i].ID < keys[j].ID
	})

	provider := DetectProvider(channel.BaseURL)
	now := time.Now().Unix()
	results := make([]model.ChannelBalance, len(keys))
	if provider == "" {
		for i, channelKey := range keys {
			results[i] = model.ChannelBalance{
				KeyID:     channelKey.ID,
				KeyName:   channelKey.Name,
				Enabled:   channelKey.Enabled,
				Supported: false,
				Message:   "provider is not supported",
				CheckedAt: now,
			}
		}
		return results, nil
	}

	hasEnabledKey := false
	hasKeyProxyOverride := false
	for _, channelKey := range keys {
		if channelKey.Enabled {
			hasEnabledKey = true
			if channelKey.ProxyMode != "" && channelKey.ProxyMode != model.ProxyModeInherit {
				hasKeyProxyOverride = true
			}
		}
	}
	var sharedClient *http.Client
	if hasEnabledKey && !hasKeyProxyOverride {
		var closeIdle func()
		sharedClient, closeIdle, err = resolveBalanceHTTPClient(channel, nil)
		if err != nil {
			// 代理配置错误可能带出代理地址中的凭据, 不透传底层错误文本。
			return nil, fmt.Errorf("failed to resolve channel proxy client")
		}
		if closeIdle != nil {
			defer closeIdle()
		}
	}

	var wg sync.WaitGroup
	for i, channelKey := range keys {
		entry := model.ChannelBalance{
			KeyID:     channelKey.ID,
			KeyName:   channelKey.Name,
			Enabled:   channelKey.Enabled,
			Supported: true,
			Provider:  provider,
			CheckedAt: now,
		}
		if !channelKey.Enabled {
			entry.Message = "key is disabled"
			results[i] = entry
			continue
		}
		wg.Add(1)
		go func(index int, key model.ChannelKey, item model.ChannelBalance) {
			defer wg.Done()
			keyClient := sharedClient
			if keyClient == nil {
				var closeIdle func()
				var clientErr error
				keyClient, closeIdle, clientErr = resolveBalanceHTTPClient(channel, &key)
				if clientErr != nil {
					item.CheckedAt = time.Now().Unix()
					item.Message = SanitizeProxyText(clientErr.Error(), key.Key)
					results[index] = item
					return
				}
				if closeIdle != nil {
					defer closeIdle()
				}
			}
			balance, used, total, currency, fetchErr := FetchProviderBalance(ctx, provider, channel.BaseURL, key.Key, keyClient)
			item.CheckedAt = time.Now().Unix()
			if fetchErr != nil {
				item.Message = sanitizeBalanceMessage(SanitizeProxyText(fetchErr.Error()), key.Key)
				results[index] = item
				return
			}
			item.Balance = balance
			item.Used = used
			item.Total = total
			item.Currency = currency
			results[index] = item
		}(i, channelKey, entry)
	}
	wg.Wait()
	return results, nil
}
