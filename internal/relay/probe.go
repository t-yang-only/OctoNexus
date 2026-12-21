package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	probeTimeout          = 30 * time.Second // 单次模型探测的 upstream 请求超时。
	probeMaxMessageLength = 512              // 探测结果中失败原因的最大字符数, 避免把整页上游错误正文带给界面。
)

// ProbeError 表示探测在发出上游请求前即可判定的校验或配置错误。
// StatusCode 供处理器映射 HTTP 状态码: 渠道/模型/凭据不存在为 404, 参数或配置不合法为 400。
type ProbeError struct {
	StatusCode int    // 建议的 HTTP 状态码。
	Message    string // 面向调用方的错误信息。
}

func (e *ProbeError) Error() string { return e.Message }

func newProbeError(statusCode int, format string, args ...any) error {
	return &ProbeError{StatusCode: statusCode, Message: fmt.Sprintf(format, args...)}
}

// ProbeChannelModel 使用渠道已保存的配置, 凭据与授权向真实上游发起一次最小模型探测。
// protocol 为 0 时按 Chat -> Responses -> Anthropic -> Image 的优先级从授权协议位中自动选择;
// 首个候选协议因端点/协议/格式不兼容失败时, 自动尝试其余两种主流协议并返回首个成功者及其协议;
// 图片协议暂不探测, 无论显式指定还是自动选中都会返回明确的不支持错误。
// 上游返回 2xx 视为成功; 非 2xx, 传输失败与超时以 OK=false 的结果返回且 error 为 nil, 供界面展示结论。
// 探测只读缓存, 不写请求日志也不累加任何统计。
func ProbeChannelModel(ctx context.Context, channelID int, modelName, keyName string, protocol model.Protocol) (model.ChannelProbeResult, error) {
	result := model.ChannelProbeResult{
		ChannelID: channelID,
		Model:     strings.TrimSpace(modelName),
		KeyName:   strings.TrimSpace(keyName),
		CheckedAt: time.Now().UTC(),
	}
	if channelID <= 0 {
		return result, newProbeError(http.StatusBadRequest, "channel id is required")
	}
	if result.Model == "" {
		return result, newProbeError(http.StatusBadRequest, "model is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	channel, err := op.ChannelGet(channelID)
	if err != nil {
		return result, newProbeError(http.StatusNotFound, "channel not found")
	}
	detail, err := op.ChannelDetailGet(channelID)
	if err != nil {
		return result, newProbeError(http.StatusNotFound, "channel not found")
	}
	if !containsString(detail.Models, result.Model) {
		return result, newProbeError(http.StatusNotFound, "channel model %q not found", result.Model)
	}

	keysByName := make(map[string]model.ChannelKeyConfig, len(detail.Keys))
	for _, key := range detail.Keys {
		keysByName[key.Name] = key
	}
	if result.KeyName != "" {
		key, ok := keysByName[result.KeyName]
		if !ok {
			return result, newProbeError(http.StatusNotFound, "channel key %q not found", result.KeyName)
		}
		if !key.Enabled {
			return result, newProbeError(http.StatusBadRequest, "channel key %q is disabled", result.KeyName)
		}
	}

	// 授权按渠道内模型与凭据组合唯一, 读取侧已按模型, 凭据名称定序, 首个匹配的启用凭据即自动选择结果。
	var selectedGrant model.ChannelGrantConfig
	var selectedKey model.ChannelKeyConfig
	foundGrant := false
	modelHasGrant := false
	for _, grant := range detail.Grants {
		if grant.ModelName != result.Model {
			continue
		}
		modelHasGrant = true
		if result.KeyName != "" && grant.KeyName != result.KeyName {
			continue
		}
		key, ok := keysByName[grant.KeyName]
		if !ok || !key.Enabled {
			continue
		}
		selectedGrant = grant
		selectedKey = key
		foundGrant = true
		break
	}
	if !foundGrant {
		switch {
		case !modelHasGrant:
			return result, newProbeError(http.StatusBadRequest, "channel model %q has no grant", result.Model)
		case result.KeyName != "":
			return result, newProbeError(http.StatusBadRequest, "channel model %q has no grant for key %q", result.Model, result.KeyName)
		default:
			return result, newProbeError(http.StatusBadRequest, "channel model %q has no enabled grant", result.Model)
		}
	}
	result.KeyName = selectedKey.Name

	var firstProtocol model.Protocol
	if protocol != 0 {
		if protocol&(protocol-1) != 0 || !isProbeProtocol(protocol) {
			return result, newProbeError(http.StatusBadRequest, "invalid protocol %d", protocol)
		}
		if selectedGrant.Protocols&protocol == 0 {
			return result, newProbeError(http.StatusBadRequest, "channel grant does not support protocol %d", protocol)
		}
		if protocol == model.ProtocolOpenAIImage {
			return result, newProbeError(http.StatusBadRequest, "image protocol probe is not supported")
		}
		firstProtocol = protocol
	} else {
		firstProtocol = selectProbeProtocol(selectedGrant.Protocols)
		if firstProtocol == 0 {
			return result, newProbeError(http.StatusBadRequest, "channel grant supports no protocol")
		}
		if firstProtocol == model.ProtocolOpenAIImage {
			result.Protocol = firstProtocol
			return result, newProbeError(http.StatusBadRequest, "image protocol probe is not supported")
		}
	}
	result.Protocol = firstProtocol

	channelKey := model.ChannelKey{ChannelID: channelID, ChannelKeyConfig: selectedKey}
	httpClient, closeIdle, err := resolveUpstreamClient(channel, &channelKey)
	if err != nil {
		return result, newProbeError(http.StatusBadRequest, "failed to resolve upstream client: %s", sanitizeProbeMessage(err.Error(), selectedKey.Key))
	}
	if closeIdle != nil {
		defer closeIdle()
	}

	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	// 首个协议或显式配置协议失败于协议/端点不兼容(含 Anthropic/OpenAI 跨鉴权 401/403)时, 自动尝试其余主流协议。
	protocolCandidates := buildProbeProtocolCandidates(firstProtocol, selectedGrant.Protocols)
	lastResult := result
	for idx, candidateProtocol := range protocolCandidates {
		attempt, incompatible, attemptErr := runProbeAttempt(probeCtx, channel, channelKey, candidateProtocol, result, httpClient)
		if attemptErr != nil {
			return result, attemptErr
		}
		lastResult = attempt
		if attempt.OK {
			recordProtocolWorking(channel.ID, result.Model, candidateProtocol)
			return attempt, nil
		}
		nextProtocol := model.Protocol(0)
		if idx+1 < len(protocolCandidates) {
			nextProtocol = protocolCandidates[idx+1]
		}
		crossAuthFallback := nextProtocol != 0 &&
			(attempt.StatusCode == http.StatusUnauthorized || attempt.StatusCode == http.StatusForbidden) &&
			((candidateProtocol == model.ProtocolAnthropicMessage && nextProtocol != model.ProtocolAnthropicMessage) ||
				(candidateProtocol != model.ProtocolAnthropicMessage && nextProtocol == model.ProtocolAnthropicMessage && selectedGrant.Protocols&model.ProtocolAnthropicMessage != 0))
		if !incompatible && !crossAuthFallback {
			return attempt, nil
		}
		if nextProtocol != 0 {
			recordProtocolIncompatible(channel.ID, result.Model, candidateProtocol)
		}
	}
	return lastResult, nil
}

// buildProbeProtocolCandidates 构造探测协议顺序:
// 首选协议优先, 其后是授权声明的其余主流协议, 最后补齐未声明的其余主流协议。
func buildProbeProtocolCandidates(first model.Protocol, declared model.Protocol) []model.Protocol {
	if first == 0 {
		return nil
	}
	protocols := []model.Protocol{first}
	seen := map[model.Protocol]bool{first: true}
	add := func(protocol model.Protocol) {
		if protocol == 0 || seen[protocol] {
			return
		}
		seen[protocol] = true
		protocols = append(protocols, protocol)
	}
	for _, protocol := range mainstreamChatProtocols {
		if declared&protocol != 0 {
			add(protocol)
		}
	}
	for _, protocol := range mainstreamChatProtocols {
		add(protocol)
	}
	return protocols
}

// runProbeAttempt 按指定协议构造最小探测请求并请求上游, 同时返回失败是否属于协议/端点不兼容。
func runProbeAttempt(ctx context.Context, channel model.Channel, channelKey model.ChannelKey, protocol model.Protocol, base model.ChannelProbeResult, httpClient *http.Client) (model.ChannelProbeResult, bool, error) {
	attempt := base
	attempt.Protocol = protocol
	attempt.StatusCode = 0
	attempt.OK = false
	attempt.Message = ""
	attempt.LatencyMS = 0

	outbound, err := buildOutboundTransformer(channel, channelKey, protocol)
	if err != nil {
		return attempt, false, newProbeError(http.StatusBadRequest, "failed to build probe transformer: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	request, err := outbound.TransformRequest(ctx, newProbeLLMRequest(base.Model, protocol))
	if err != nil {
		return attempt, false, newProbeError(http.StatusBadRequest, "failed to build probe request: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	// 先写入认证头再应用渠道配置: 自定义 Header 不能覆盖认证等敏感头, 与转发链路保持一致。
	request, err = httpclient.FinalizeAuthHeaders(request)
	if err != nil {
		return attempt, false, newProbeError(http.StatusBadRequest, "failed to apply probe authentication: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}
	if request.Headers == nil {
		request.Headers = make(http.Header)
	}
	if err := applyChannelConfig(channel, request); err != nil {
		return attempt, false, newProbeError(http.StatusBadRequest, "failed to apply channel config: %s", sanitizeProbeMessage(err.Error(), channelKey.Key))
	}

	startedAt := time.Now()
	response, err := httpclient.NewHttpClientWithClient(httpClient).Do(ctx, request)
	attempt.LatencyMS = time.Since(startedAt).Milliseconds()
	attempt.CheckedAt = time.Now().UTC()
	if err != nil {
		var failure *httpclient.Error
		if errors.As(err, &failure) {
			attempt.StatusCode = failure.StatusCode
			message := fmt.Sprintf("upstream responded %s", failure.Status)
			if snippet := sanitizeProbeMessage(string(failure.Body), channelKey.Key); snippet != "" {
				message += ": " + snippet
			}
			attempt.Message = sanitizeProbeMessage(message, channelKey.Key)
			return attempt, isProtocolIncompatibilityError(err), nil
		}
		switch {
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
			attempt.Message = "probe request timed out"
		case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
			attempt.Message = "probe request canceled"
		default:
			attempt.Message = sanitizeProbeMessage("probe request failed: "+err.Error(), channelKey.Key)
		}
		return attempt, isProtocolIncompatibilityError(err), nil
	}
	attempt.StatusCode = response.StatusCode
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		attempt.OK = true
		attempt.Message = ""
		return attempt, false, nil
	}
	status := fmt.Sprintf("%d", response.StatusCode)
	if text := http.StatusText(response.StatusCode); text != "" {
		status += " " + text
	}
	message := "upstream responded " + status
	if snippet := sanitizeProbeMessage(string(response.Body), channelKey.Key); snippet != "" {
		message += ": " + snippet
	}
	attempt.Message = sanitizeProbeMessage(message, channelKey.Key)
	return attempt, isProtocolIncompatibilityStatus(response.StatusCode, string(response.Body)), nil
}

// isProbeProtocol 判断协议参数是否为单个受支持的协议位。
func isProbeProtocol(protocol model.Protocol) bool {
	switch protocol {
	case model.ProtocolOpenAIChatCompletion,
		model.ProtocolOpenAIResponse,
		model.ProtocolAnthropicMessage,
		model.ProtocolOpenAIImage:
		return true
	default:
		return false
	}
}

// selectProbeProtocol 按 Chat -> Responses -> Anthropic -> Image 的优先级选择自动探测协议。
func selectProbeProtocol(protocols model.Protocol) model.Protocol {
	switch {
	case protocols&model.ProtocolOpenAIChatCompletion != 0:
		return model.ProtocolOpenAIChatCompletion
	case protocols&model.ProtocolOpenAIResponse != 0:
		return model.ProtocolOpenAIResponse
	case protocols&model.ProtocolAnthropicMessage != 0:
		return model.ProtocolAnthropicMessage
	case protocols&model.ProtocolOpenAIImage != 0:
		return model.ProtocolOpenAIImage
	default:
		return 0
	}
}

// newProbeLLMRequest 构造最小探测请求: 用户消息 "ping", 最大输出 1 token。
// Responses 出站转换器把 MaxCompletionTokens 映射为 max_output_tokens, 其余协议使用 max_tokens。
func newProbeLLMRequest(modelName string, protocol model.Protocol) *llm.Request {
	prompt := "ping"
	maxTokens := int64(1)
	request := &llm.Request{
		Model: modelName,
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: &prompt},
		}},
	}
	if protocol == model.ProtocolOpenAIResponse {
		request.MaxCompletionTokens = &maxTokens
	} else {
		request.MaxTokens = &maxTokens
	}
	return request
}

// sanitizeProbeMessage 把错误信息压成单行并截断, 同时抹掉可能被上游回显的凭据明文。
func sanitizeProbeMessage(message string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		message = strings.ReplaceAll(message, secret, "[redacted]")
	}
	message = strings.Join(strings.Fields(message), " ")
	runes := []rune(message)
	if len(runes) > probeMaxMessageLength {
		message = string(runes[:probeMaxMessageLength]) + "..."
	}
	return message
}
