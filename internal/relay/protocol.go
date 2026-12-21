package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

// upstreamStatusError 保留流式透传路径的上游错误状态码与正文, 使自动协议回退能按状态判断端点不兼容。
type upstreamStatusError struct {
	StatusCode int
	Status     string
	Body       []byte
}

func (e *upstreamStatusError) Error() string {
	if e == nil {
		return "upstream request failed"
	}
	status := e.Status
	if status == "" {
		status = fmt.Sprintf("%d", e.StatusCode)
	}
	if len(e.Body) > 0 {
		return fmt.Sprintf("upstream responded %s: %s", status, e.Body)
	}
	return "upstream responded " + status
}

// upstreamErrorStatus 从错误链中取出上游 HTTP 状态码与用于判定的文本。
func upstreamErrorStatus(err error) (int, string) {
	if err == nil {
		return 0, ""
	}
	var httpErr *httpclient.Error
	if errors.As(err, &httpErr) && httpErr != nil {
		text := string(httpErr.Body)
		if httpErr.Status != "" {
			text = httpErr.Status + " " + text
		}
		return httpErr.StatusCode, text
	}
	var statusErr *upstreamStatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		text := string(statusErr.Body)
		if statusErr.Status != "" {
			text = statusErr.Status + " " + text
		}
		return statusErr.StatusCode, text
	}
	var responseErr *llm.ResponseError
	if errors.As(err, &responseErr) && responseErr != nil {
		text := strings.Join([]string{
			responseErr.Detail.Message,
			responseErr.Detail.Code,
			responseErr.Detail.Type,
		}, " ")
		return responseErr.StatusCode, text
	}
	return 0, ""
}

// isProtocolIncompatibilityStatus 判断 HTTP 状态是否表示协议/端点不兼容。
// 404/405/415/501 明确指向端点、方法、媒体类型或功能未实现; 400/422 需结合错误正文中的端点/路径/协议/格式线索判定。
func isProtocolIncompatibilityStatus(status int, body string) bool {
	switch status {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType, http.StatusNotImplemented:
		return true
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return messageIndicatesProtocolIncompatibility(body)
	default:
		return false
	}
}

// messageIndicatesProtocolIncompatibility 判断错误文本是否明确描述端点/路径/协议/格式/内容类型不兼容。
func messageIndicatesProtocolIncompatibility(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return false
	}
	strongClues := []string{
		"unsupported endpoint", "unknown endpoint", "invalid endpoint", "endpoint not found",
		"no such endpoint", "endpoint not supported", "endpoint does not support",
		"unexpected endpoint", "wrong endpoint", "endpoint mismatch",
		"unsupported path", "unknown path", "invalid path", "path not found", "no such path",
		"unexpected path", "wrong path",
		"unsupported route", "unknown route", "invalid route", "no route",
		"unsupported protocol", "protocol not supported", "invalid protocol", "unknown protocol",
		"wrong protocol", "protocol mismatch",
		"unsupported api", "unsupported_api", "unknown api", "invalid api format", "unsupported api format",
		"unsupported format", "invalid format", "format not supported",
		"unsupported content type", "invalid content type", "content-type", "content type",
		"unsupported media type", "invalid media type",
		"unrecognized request url", "invalid url", "unknown url",
		"api format", "not implemented",
		"responses api is not supported", "does not support responses",
		"messages api is not supported", "does not support messages",
		"use /v1/chat/completions", "use /v1/responses", "use /v1/messages",
		"only supported at", "only supported on", "not available at this endpoint",
		"cannot post", "method not allowed",
		"不支持该接口", "不支持此接口", "不支持的协议", "协议不支持", "接口不存在", "路由不存在", "未实现",
	}
	for _, clue := range strongClues {
		if strings.Contains(lower, clue) {
			return true
		}
	}
	subjects := []string{"endpoint", "path", "route", "protocol", "format", "content-type", "content type", "media type"}
	cues := []string{"unsupported", "not supported", "does not support", "unknown", "invalid", "unrecognized", "not found", "not available", "only available", "mismatch", "wrong", "expected", "only supports", "only accepts"}
	hasSubject := false
	for _, subject := range subjects {
		if strings.Contains(lower, subject) {
			hasSubject = true
			break
		}
	}
	if !hasSubject {
		return false
	}
	for _, cue := range cues {
		if strings.Contains(lower, cue) {
			return true
		}
	}
	return false
}

// isTimeoutOrCanceledError 判断错误是否由超时或取消引起; 这类错误不触发协议候选回退。
func isTimeoutOrCanceledError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timed out")
}

// isConnectionLevelFailure 判断是否为非超时的连接级失败 (EOF/连接重置/拒绝等)。
func isConnectionLevelFailure(err error) bool {
	if err == nil || isTimeoutOrCanceledError(err) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return !netErr.Timeout()
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"connection refused", "connection reset", "broken pipe", "unexpected eof",
		"server closed", "connection closed", "connection lost",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return strings.HasSuffix(lower, " eof") || strings.HasSuffix(lower, ": eof") || strings.TrimSpace(lower) == "eof"
}

// isStreamProtocolFailure 判断流式转换在首个可提交事件前失败是否更像协议/格式不匹配。
func isStreamProtocolFailure(err error) bool {
	if errors.Is(err, llm.ErrStreamIncomplete) || errors.Is(err, llm.ErrEmptyResponse) {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"upstream stream ended before first event",
		"decode responses stream event",
		"decode anthropic stream event",
		"decode openai stream event",
		"failed to unmarshal chat completion response",
		"failed to unmarshal responses api response",
		"failed to unmarshal anthropic response",
		"failed to transform response",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isProtocolIncompatibilityError 判断一次提交前失败是否明确由协议/端点不兼容导致, 可尝试下一个协议候选。
// 401/403/429/5xx 与超时等非协议失败返回 false, 交由原有成员故障转移与冷却逻辑处理。
func isProtocolIncompatibilityError(err error) bool {
	if err == nil || isTimeoutOrCanceledError(err) {
		return false
	}
	var inputVideoErr *videoInputError
	if errors.As(err, &inputVideoErr) {
		return false
	}
	var restoreVideoErr *videoRestoreError
	if errors.As(err, &restoreVideoErr) {
		return false
	}
	if errors.Is(err, transformer.ErrUnsupportedConversion) {
		return true
	}

	status, text := upstreamErrorStatus(err)
	if status != 0 {
		// 转换后的上游错误正文可能只保留在包装文本里, 合并后一并判断 400/422 的协议线索。
		if errText := err.Error(); !strings.Contains(text, errText) {
			text += " " + errText
		}
		return isProtocolIncompatibilityStatus(status, text)
	}
	var responseErr *llm.ResponseError
	if errors.As(err, &responseErr) && responseErr != nil &&
		messageIndicatesProtocolIncompatibility(responseErr.Detail.Message) {
		return true
	}
	if isConnectionLevelFailure(err) || isStreamProtocolFailure(err) {
		return true
	}
	// 客户端入站校验失败不是协议候选问题; 其余转换层明确的不兼容文本可触发候选回退。
	if !errors.Is(err, transformer.ErrInvalidRequest) && !errors.Is(err, transformer.ErrInvalidModel) &&
		messageIndicatesProtocolIncompatibility(err.Error()) {
		return true
	}
	return false
}

// shouldFallbackProtocolCandidate 判断当前协议候选失败后是否应在同一成员上切换至下一协议候选。
// 除明确的协议/端点不兼容错误外, 还处理跨鉴权体系的 401/403 场景:
// Anthropic(/v1/messages) 使用 x-api-key, 而 OpenAI(/v1/chat/completions, /v1/responses) 使用 Authorization: Bearer;
// 许多仅支持 OpenAI 的中转站在 /v1/messages 上返回 401 invalid access token, 切换到 OpenAI 协议即可直接成功。
func shouldFallbackProtocolCandidate(current, next, declared model.Protocol, err error) bool {
	if isProtocolIncompatibilityError(err) {
		return true
	}
	if err == nil || isTimeoutOrCanceledError(err) {
		return false
	}
	var inputVideoErr *videoInputError
	if errors.As(err, &inputVideoErr) {
		return false
	}
	var restoreVideoErr *videoRestoreError
	if errors.As(err, &restoreVideoErr) {
		return false
	}
	status, _ := upstreamErrorStatus(err)
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false
	}
	isCurrentAnthropic := current == model.ProtocolAnthropicMessage
	isNextAnthropic := next == model.ProtocolAnthropicMessage
	// 仅在跨越 Anthropic(x-api-key) <-> OpenAI(Bearer) 鉴权体系时尝试回退;
	// 从 OpenAI 切向 Anthropic 仅当授权显式声明了 Anthropic 时触发, 避免无效 OpenAI Key 在所有协议上无意义循环。
	if isCurrentAnthropic && !isNextAnthropic {
		return true
	}
	if !isCurrentAnthropic && isNextAnthropic && declared&model.ProtocolAnthropicMessage != 0 {
		return true
	}
	return false
}

// buildPassthroughRequest 构造同协议透传的上游请求: 目标地址, 认证和请求体由渠道决定, 客户端的其余请求头和查询参数
// 经 MergeInboundRequest 透传给上游, 其中认证类, 库自管类和逐跳类请求头会被丢弃以免覆盖渠道凭据。
// 地址与认证取自出站转换器对一个占位请求的转换结果, 使透传与跨协议转换共用同一套地址拼接, 避免两处规则分歧;
// openai 与 anthropic 出站转换器会校验模型名非空, 故占位请求必须带本轮真实的上游模型名。
func buildPassthroughRequest(format llm.APIFormat, raw *httpclient.Request, channel model.Channel, outbound transformer.Outbound, modelName string, onOutboundRequest func(*httpclient.Request)) (*httpclient.Request, error) {
	probeText := "probe"
	probe, err := outbound.TransformRequest(context.Background(), &llm.Request{
		Model:    modelName,
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: &probeText}}},
	})
	if err != nil {
		return nil, fmt.Errorf("resolve upstream endpoint: %w", err)
	}

	// Content-Type 属于库自管头, 不会随客户端请求透传, 需按客户端原值显式重建。
	contentType := raw.Headers.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}

	request := httpclient.MergeInboundRequest(&httpclient.Request{
		Method:    raw.Method,
		URL:       probe.URL,
		Headers:   http.Header{"Content-Type": []string{contentType}},
		Body:      raw.Body,
		Auth:      probe.Auth,
		APIFormat: format.String(),
	}, raw)
	if userAgent := raw.Headers.Get("User-Agent"); userAgent != "" {
		request.Headers.Set("User-Agent", userAgent)
	}
	request, err = httpclient.FinalizeAuthHeaders(request)
	if err != nil {
		return nil, err
	}
	if err := applyChannelConfig(channel, request); err != nil {
		return nil, err
	}
	// 渠道参数覆盖与自定义 Header 落地后, 把最终出站请求交回请求状态记录实际生效的正文, 请求头与地址。
	if onOutboundRequest != nil {
		onOutboundRequest(request)
	}
	return request, nil
}

// inspectStreamEvent 判断一个客户端协议流事件是否结束了整个响应流, 并识别以事件形式下发的上游错误。
// 返回 true 表示流已结束; 返回的 error 非空表示该事件本身即失败, 本轮不可提交。
func inspectStreamEvent(format llm.APIFormat, event *httpclient.StreamEvent) (bool, error) {
	if event == nil || len(event.Data) == 0 {
		return false, nil
	}

	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		if bytes.Equal(event.Data, llm.DoneStreamEvent.Data) {
			return true, nil
		}
		var failure openai.OpenAIError
		if err := json.Unmarshal(event.Data, &failure); err != nil {
			return true, fmt.Errorf("decode openai stream event: %w", err)
		}
		if event.Type == "error" || failure.Detail.Message != "" || failure.Detail.Type != "" || failure.Detail.Code != "" {
			if failure.Detail.Message == "" {
				failure.Detail.Message = "openai stream error"
			}
			return true, &llm.ResponseError{Detail: failure.Detail}
		}
		return false, nil

	case llm.APIFormatOpenAIResponse:
		var parsed responses.StreamEvent
		if err := json.Unmarshal(event.Data, &parsed); err != nil {
			return true, fmt.Errorf("decode responses stream event: %w", err)
		}
		switch parsed.Type {
		case responses.StreamEventTypeResponseCompleted:
			// 已完成事件仍可能携带非 completed 的终态, 需按 status 与 error 区分成败。
			if parsed.Response == nil || parsed.Response.Status == nil || *parsed.Response.Status == "" || *parsed.Response.Status == "completed" {
				return true, nil
			}
			if parsed.Response.Error != nil {
				return true, &llm.ResponseError{Detail: llm.ErrorDetail{Code: parsed.Response.Error.Code, Message: parsed.Response.Error.Message, Type: parsed.Response.Error.Type}}
			}
			return true, &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response " + *parsed.Response.Status, Type: "response_" + *parsed.Response.Status}}
		case responses.StreamEventTypeResponseFailed:
			if parsed.Response != nil && parsed.Response.Error != nil {
				return true, &llm.ResponseError{Detail: llm.ErrorDetail{Code: parsed.Response.Error.Code, Message: parsed.Response.Error.Message, Type: parsed.Response.Error.Type}}
			}
			return true, &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response failed", Type: "response_failed"}}
		case responses.StreamEventTypeResponseIncomplete:
			message := "response incomplete"
			if parsed.Response != nil && parsed.Response.IncompleteDetails != nil && parsed.Response.IncompleteDetails.Reason != "" {
				message += ": " + parsed.Response.IncompleteDetails.Reason
			}
			return true, &llm.ResponseError{Detail: llm.ErrorDetail{Message: message, Type: "response_incomplete"}}
		case responses.StreamEventTypeResponseCancelled:
			return true, &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response cancelled", Type: "response_cancelled"}}
		case responses.StreamEventTypeError:
			detail := llm.ErrorDetail{Code: parsed.Code, Message: parsed.Message, Type: "stream_error"}
			if parsed.Error != nil {
				if detail.Code == "" {
					detail.Code = parsed.Error.Code
				}
				if detail.Message == "" {
					detail.Message = parsed.Error.Message
				}
				if parsed.Error.Type != "" {
					detail.Type = parsed.Error.Type
				}
			}
			if detail.Message == "" {
				detail.Message = "responses stream error"
			}
			return true, &llm.ResponseError{Detail: detail}
		default:
			return false, nil
		}

	case llm.APIFormatAnthropicMessage:
		var parsed anthropic.StreamEvent
		if err := json.Unmarshal(event.Data, &parsed); err != nil {
			return true, fmt.Errorf("decode anthropic stream event: %w", err)
		}
		if parsed.Type == "" {
			return true, errors.New("anthropic stream event type is empty")
		}
		// SSE 事件名与正文类型不一致说明流已错乱, 不能继续按协议解析。
		if event.Type != "" && event.Type != parsed.Type {
			return true, fmt.Errorf("anthropic stream event type mismatch: %s != %s", event.Type, parsed.Type)
		}
		if parsed.Type == "message_stop" {
			return true, nil
		}
		if parsed.Type == "error" {
			var failure anthropic.AnthropicError
			if err := json.Unmarshal(event.Data, &failure); err != nil {
				return true, fmt.Errorf("decode anthropic stream error: %w", err)
			}
			if failure.Error.Message == "" {
				failure.Error.Message = "anthropic stream error"
			}
			return true, &llm.ResponseError{Detail: llm.ErrorDetail{Message: failure.Error.Message, Type: failure.Error.Type, RequestID: failure.RequestID}}
		}
		return false, nil

	default:
		return false, nil
	}
}

// validateResponse 检查统一响应中需要在提交前判定为失败的终止原因; 仅 Responses 协议会以正常响应下发这类终态。
func validateResponse(format llm.APIFormat, response *llm.Response) error {
	if response == nil {
		return errors.New("upstream response is empty")
	}
	if format != llm.APIFormatOpenAIResponse || len(response.Choices) == 0 || response.Choices[0].FinishReason == nil {
		return nil
	}
	switch *response.Choices[0].FinishReason {
	case "error":
		return &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response failed", Type: "response_failed"}}
	case "length":
		return &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response incomplete", Type: "response_incomplete"}}
	case "cancelled":
		return &llm.ResponseError{Detail: llm.ErrorDetail{Message: "response cancelled", Type: "response_cancelled"}}
	default:
		return nil
	}
}
