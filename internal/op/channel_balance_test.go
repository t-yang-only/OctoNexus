package op

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestDetectProvider(t *testing.T) {
	cases := []struct {
		baseURL string
		want    string
	}{
		{"https://api.moonshot.cn", "moonshot"},
		{"https://api.moonshot.cn/v1", "moonshot"},
		{"https://moonshot.cn", "moonshot"},
		{"https://API.MOONSHOT.CN.", "moonshot"},
		{"https://api.deepseek.com", "deepseek"},
		{"https://api.deepseek.com/v1", "deepseek"},
		{"api.deepseek.com", "deepseek"},
		{"https://api.siliconflow.cn", "siliconflow"},
		{"https://api.siliconflow.cn/v1", "siliconflow"},
		{"https://openrouter.ai/api", "openrouter"},
		{"https://openrouter.ai/api/v1", "openrouter"},
		{"https://example.com", ""},
		{"https://notmoonshot.cn", ""},
		{"https://api.deepseek.com.evil.example", ""},
		{"https://api.deepseek.com#", "deepseek"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := DetectProvider(tc.baseURL); got != tc.want {
			t.Errorf("DetectProvider(%q)=%q want %q", tc.baseURL, got, tc.want)
		}
	}
}

func closeEnough(a, b float64) bool {
	return math.Abs(a-b) < 1e-6
}

func TestFetchProviderBalanceParsers(t *testing.T) {
	const key = "sk-balance-secret"
	requests := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("method=%s want GET", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+key {
			t.Errorf("authorization=%q want bearer key", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/users/me/balance":
			_, _ = w.Write([]byte(`{"code":0,"data":{"available_balance":123.45,"voucher_balance":23.45,"cash_balance":100},"status":true}`))
		case "/user/balance":
			_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"110.00","granted_balance":"10.00","topped_up_balance":"100.00"},{"currency":"USD","total_balance":"1.00"}]}`))
		case "/v1/user/info":
			_, _ = w.Write([]byte(`{"code":20000,"message":"Ok","status":true,"data":{"totalBalance":"16.62","balance":"0.00","chargeBalance":"16.62"}}`))
		case "/fallback/v1/user/info":
			_, _ = w.Write([]byte(`{"code":20000,"data":{"balance":"5.5","chargeBalance":"2.0"}}`))
		case "/api/v1/credits":
			_, _ = w.Write([]byte(`{"data":{"total_credits":10.5,"total_usage":3.2}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	client := server.Client()

	balance, used, total, currency, err := FetchProviderBalance(ctx, "moonshot", server.URL, key, client)
	if err != nil || !closeEnough(balance, 123.45) || !closeEnough(used, 0) || !closeEnough(total, 123.45) || currency != "CNY" {
		t.Fatalf("moonshot = %v %v %v %q err=%v", balance, used, total, currency, err)
	}
	// 基础地址已带 /v1 时不再拼出 /v1/v1。
	if _, _, _, _, err := FetchProviderBalance(ctx, "moonshot", server.URL+"/v1", key, client); err != nil {
		t.Fatalf("moonshot base with /v1: %v", err)
	}

	balance, used, total, currency, err = FetchProviderBalance(ctx, "deepseek", server.URL, key, client)
	if err != nil || !closeEnough(balance, 110) || !closeEnough(used, 0) || !closeEnough(total, 110) || currency != "CNY" {
		t.Fatalf("deepseek = %v %v %v %q err=%v", balance, used, total, currency, err)
	}

	balance, used, total, currency, err = FetchProviderBalance(ctx, "siliconflow", server.URL, key, client)
	if err != nil || !closeEnough(balance, 16.62) || !closeEnough(used, 0) || !closeEnough(total, 16.62) || currency != "CNY" {
		t.Fatalf("siliconflow = %v %v %v %q err=%v", balance, used, total, currency, err)
	}
	balance, _, _, currency, err = FetchProviderBalance(ctx, "siliconflow", server.URL+"/fallback", key, client)
	if err != nil || !closeEnough(balance, 5.5) || currency != "CNY" {
		t.Fatalf("siliconflow fallback = %v %q err=%v", balance, currency, err)
	}

	// OpenRouter: base 带 /api, 带 /api/v1 与不带路径三种写法都要落到 /api/v1/credits。
	for _, base := range []string{server.URL + "/api", server.URL + "/api/v1", server.URL} {
		balance, used, total, currency, err = FetchProviderBalance(ctx, "openrouter", base, key, client)
		if err != nil || !closeEnough(balance, 7.3) || !closeEnough(used, 3.2) || !closeEnough(total, 10.5) || currency != "USD" {
			t.Fatalf("openrouter base=%q = %v %v %v %q err=%v", base, balance, used, total, currency, err)
		}
	}
	if requests.Load() < 8 {
		t.Fatalf("expected requests to hit test server, got %d", requests.Load())
	}
}

func TestFetchProviderBalanceErrors(t *testing.T) {
	const key = "sk-super-secret-key-value"
	ctx := context.Background()

	t.Run("status error sanitizes key", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid token ` + key + `","padding":"` + strings.Repeat("x", 400) + `"}`))
		}))
		defer server.Close()
		_, _, _, _, err := FetchProviderBalance(ctx, "moonshot", server.URL, key, server.Client())
		if err == nil {
			t.Fatalf("expected error for 401")
		}
		message := err.Error()
		if !strings.Contains(message, "401") {
			t.Fatalf("error should mention status: %s", message)
		}
		if strings.Contains(message, key) {
			t.Fatalf("error leaked key: %s", message)
		}
		if !strings.Contains(message, "***") {
			t.Fatalf("error should mask key with ***: %s", message)
		}
		if len([]rune(message)) > 300 {
			t.Fatalf("error message should be truncated, len=%d", len([]rune(message)))
		}
	})

	t.Run("malformed json", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`not-json`))
		}))
		defer server.Close()
		if _, _, _, _, err := FetchProviderBalance(ctx, "deepseek", server.URL, key, server.Client()); err == nil {
			t.Fatalf("expected error for malformed json")
		}
	})

	t.Run("missing fields per provider", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":{},"balance_infos":[]}`))
		}))
		defer server.Close()
		for _, provider := range []string{"moonshot", "deepseek", "siliconflow", "openrouter"} {
			if _, _, _, _, err := FetchProviderBalance(ctx, provider, server.URL, key, server.Client()); err == nil {
				t.Errorf("%s: expected missing field error", provider)
			}
		}
	})

	t.Run("non finite number rejected", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"available_balance":"NaN"}}`))
		}))
		defer server.Close()
		if _, _, _, _, err := FetchProviderBalance(ctx, "moonshot", server.URL, key, server.Client()); err == nil {
			t.Fatalf("expected NaN to be rejected")
		}
	})

	t.Run("unsupported provider", func(t *testing.T) {
		if _, _, _, _, err := FetchProviderBalance(ctx, "unknown", "https://example.com", key, http.DefaultClient); err == nil {
			t.Fatalf("expected unsupported provider error")
		}
	})

	t.Run("network error sanitizes key", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		base := server.URL
		server.Close()
		_, _, _, _, err := FetchProviderBalance(ctx, "deepseek", base, key, http.DefaultClient)
		if err == nil {
			t.Fatalf("expected network error")
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("network error leaked key: %s", err.Error())
		}
	})
}

func TestChannelBalancesUnsupportedAndMissing(t *testing.T) {
	ctx := setupBackupTestDB(t)

	if _, err := ChannelBalances(context.Background(), 999999); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing channel should return not found error, got %v", err)
	}

	detail := scheduleTestDetail("balance-unsupported", model.ChannelConfig{})
	detail.BaseURL = "https://example.com"
	detail.Keys = []model.ChannelKeyConfig{
		{Name: "key-enabled", Key: "sk-enabled-secret", Enabled: true},
		{Name: "key-disabled", Key: "sk-disabled-secret", Enabled: false},
	}
	detail.Models = nil
	detail.Grants = nil
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("create unsupported channel: %v", err)
	}
	disableChannelKeys(t, created.ID, "key-disabled")

	balances, err := ChannelBalances(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("ChannelBalances unsupported: %v", err)
	}
	if len(balances) != 2 {
		t.Fatalf("balances len=%d want 2", len(balances))
	}
	if balances[0].KeyName != "key-disabled" || balances[1].KeyName != "key-enabled" {
		t.Fatalf("balances should be sorted by key name: %+v", balances)
	}
	for _, entry := range balances {
		if entry.Supported || entry.Provider != "" || entry.Message != "provider is not supported" || entry.CheckedAt <= 0 {
			t.Fatalf("unsupported entry mismatch: %+v", entry)
		}
	}
	if balances[0].Enabled || !balances[1].Enabled {
		t.Fatalf("enabled flags mismatch: %+v", balances)
	}
	raw, err := json.Marshal(balances)
	if err != nil {
		t.Fatalf("marshal balances: %v", err)
	}
	if strings.Contains(string(raw), "sk-enabled-secret") || strings.Contains(string(raw), "sk-disabled-secret") {
		t.Fatalf("balances leaked key values: %s", raw)
	}

	// 无凭据渠道返回空数组而非 nil。
	emptyDetail := scheduleTestDetail("balance-no-keys", model.ChannelConfig{})
	emptyDetail.Keys = nil
	emptyDetail.Models = nil
	emptyDetail.Grants = nil
	empty, err := ChannelCreate(emptyDetail, ctx)
	if err != nil {
		t.Fatalf("create channel without keys: %v", err)
	}
	emptyBalances, err := ChannelBalances(context.Background(), empty.ID)
	if err != nil || emptyBalances == nil || len(emptyBalances) != 0 {
		t.Fatalf("empty channel balances=%v err=%v", emptyBalances, err)
	}
}

func TestChannelBalancesViaChannelProxy(t *testing.T) {
	ctx := setupBackupTestDB(t)

	// 本地 httptest 充当 HTTP 代理: 渠道地址保持官方域名以命中服务商识别, 实际请求经代理送到测试处理器。
	var arrived atomic.Int32
	var timedOut atomic.Bool
	release := make(chan struct{})
	var releaseOnce sync.Once
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "api.deepseek.com" || r.URL.Path != "/user/balance" {
			t.Errorf("proxy received unexpected target host=%q path=%q", r.URL.Host, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if arrived.Add(1) <= 2 {
			// 两个启用的凭据都到达后才放行; 若并发查询退化为串行, 第一个请求会等到超时。
			if arrived.Load() >= 2 {
				releaseOnce.Do(func() { close(release) })
			}
			select {
			case <-release:
			case <-time.After(2 * time.Second):
				timedOut.Store(true)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Header.Get("Authorization") {
		case "Bearer sk-good-key":
			_, _ = w.Write([]byte(`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"12.50","granted_balance":"2.50","topped_up_balance":"10.00"}]}`))
		case "Bearer sk-fail-key":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid key sk-fail-key"}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer proxy.Close()

	detail := scheduleTestDetail("balance-proxy-channel", model.ChannelConfig{Proxy: true})
	detail.BaseURL = "http://api.deepseek.com"
	detail.ChannelProxy = proxy.URL
	detail.Keys = []model.ChannelKeyConfig{
		{Name: "a-good", Key: "sk-good-key", Enabled: true},
		{Name: "b-disabled", Key: "sk-disabled-key", Enabled: false},
		{Name: "c-fail", Key: "sk-fail-key", Enabled: true},
	}
	detail.Grants = []model.ChannelGrantConfig{
		{ModelName: "schedule-model", KeyName: "a-good", Protocols: model.ProtocolOpenAIChatCompletion},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("create balance proxy channel: %v", err)
	}
	disableChannelKeys(t, created.ID, "b-disabled")

	balances, err := ChannelBalances(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("ChannelBalances via proxy: %v", err)
	}
	if timedOut.Load() {
		t.Fatalf("enabled keys were not queried concurrently")
	}
	if len(balances) != 3 {
		t.Fatalf("balances len=%d want 3", len(balances))
	}

	good := balances[0]
	if good.KeyName != "a-good" || !good.Enabled || !good.Supported || good.Provider != "deepseek" ||
		good.Currency != "CNY" || !closeEnough(good.Balance, 12.5) || !closeEnough(good.Total, 12.5) ||
		!closeEnough(good.Used, 0) || good.Message != "" || good.CheckedAt <= 0 {
		t.Fatalf("good key balance mismatch: %+v", good)
	}

	disabled := balances[1]
	if disabled.KeyName != "b-disabled" || disabled.Enabled || !disabled.Supported || disabled.Provider != "deepseek" ||
		disabled.Message != "key is disabled" || disabled.Balance != 0 || disabled.CheckedAt <= 0 {
		t.Fatalf("disabled key balance mismatch: %+v", disabled)
	}

	failed := balances[2]
	if failed.KeyName != "c-fail" || !failed.Enabled || !failed.Supported || failed.Provider != "deepseek" {
		t.Fatalf("failed key balance mismatch: %+v", failed)
	}
	if !strings.Contains(failed.Message, "401") || !strings.Contains(failed.Message, "***") || strings.Contains(failed.Message, "sk-fail-key") {
		t.Fatalf("failed key message should be sanitized: %q", failed.Message)
	}
	// 只有两个启用的凭据发起请求, 禁用凭据不触网。
	if arrived.Load() != 2 {
		t.Fatalf("proxy hit count=%d want 2 (disabled key must not query)", arrived.Load())
	}

	raw := mustJSON(t, balances)
	if strings.Contains(raw, "sk-") {
		t.Fatalf("balance payload leaked key material: %s", raw)
	}
}

func TestChannelBalancesSystemProxyUnavailable(t *testing.T) {
	ctx := setupBackupTestDB(t)

	// Proxy=true 且未填渠道专用代理时走应用系统代理; 全新测试库未配置 proxy_url, 应返回通用错误且不泄露底层代理配置。
	detail := scheduleTestDetail("balance-system-proxy", model.ChannelConfig{Proxy: true})
	detail.BaseURL = "http://api.deepseek.com"
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("create system proxy channel: %v", err)
	}
	if _, err := ChannelBalances(context.Background(), created.ID); err == nil || err.Error() != "failed to resolve channel proxy client" {
		t.Fatalf("unexpected error for unconfigured system proxy: %v", err)
	}
}

// disableChannelKeys 将指定凭据标记为禁用并刷新缓存; 凭据 Enabled 带 default:true,
// 新建路径的零值会被数据库默认值覆盖, 故测试中通过显式更新列模拟真实的禁用状态。
func disableChannelKeys(t *testing.T, channelID int, names ...string) {
	t.Helper()
	if err := db.GetDB().Model(&model.ChannelKey{}).
		Where("channel_id = ? AND name IN ?", channelID, names).
		UpdateColumn("enabled", false).Error; err != nil {
		t.Fatalf("disable channel keys: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after disabling keys: %v", err)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal value: %v", err)
	}
	return string(raw)
}
