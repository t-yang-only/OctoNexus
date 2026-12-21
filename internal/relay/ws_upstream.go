package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/coder/websocket"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

const (
	wsUpstreamReadLimit   = 32 * 1024 * 1024                  // 单条上游 WS 消息上限, 与 SSE 事件上限一致。
	wsUpstreamDialTimeout = 15 * time.Second                  // 上游 WS 握手超时。
	wsUnsupportedRecheck  = 30 * time.Minute                  // 上游明确不支持 WS 时的暂停时长。
	wsHealthBackoffBase   = 1 * time.Minute                   // 连续失败首次退避。
	wsHealthBackoffMax    = 5 * time.Minute                   // 连续失败退避上限。
	wsUpstreamBetaValue   = "responses_websockets=2026-02-06" // 上游 Responses WebSocket 协议标识头。
)

// wsUpstreamIdleTimeout 上游两次事件之间的最长等待时间, 设为变量以便测试缩短。
var wsUpstreamIdleTimeout = 300 * time.Second

// wsUpstreamTurnContextKey 标记当前请求来自 WS 入站回合, 仅此类回合自动尝试上游 Responses WS。
type wsUpstreamTurnContextKey struct{}

func withWSUpstreamTurn(ctx context.Context) context.Context {
	return context.WithValue(ctx, wsUpstreamTurnContextKey{}, true)
}

func wsUpstreamTurnEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(wsUpstreamTurnContextKey{}).(bool)
	return enabled
}

func channelWSModeAllowsUpstream(channel model.Channel) bool {
	return !strings.EqualFold(strings.TrimSpace(channel.WSMode), model.ChannelWSModeOff)
}

type wsUpstreamChannelHealth struct {
	failures  int       // 连续失败次数。
	skipUntil time.Time // 在此时间前不再尝试上游 WS。
}

// wsUpstreamHealth 记录每个渠道的上游 WS 健康状态, 避免每个回合都去撞不可用的握手。
var wsUpstreamHealth = struct {
	sync.Mutex
	channels map[int]wsUpstreamChannelHealth
}{channels: map[int]wsUpstreamChannelHealth{}}

func wsUpstreamAvailable(channelID int) bool {
	wsUpstreamHealth.Lock()
	defer wsUpstreamHealth.Unlock()
	return !time.Now().Before(wsUpstreamHealth.channels[channelID].skipUntil)
}

// recordWSUpstreamFailure 让该渠道的上游 WS 暂停一段时间, 期间直接走 HTTP。
// unsupported 表示上游明确不支持 WS, 使用更长暂停; 其他失败按连续次数指数退避。
func recordWSUpstreamFailure(channelID int, unsupported bool) {
	wsUpstreamHealth.Lock()
	defer wsUpstreamHealth.Unlock()
	health := wsUpstreamHealth.channels[channelID]
	backoff := wsUnsupportedRecheck
	if !unsupported {
		health.failures++
		backoff = wsFailureBackoff(health.failures)
	}
	// 同时有多次失败时保留最晚的截止时间: 普通失败不能把"不支持"的长暂停改短。
	if until := time.Now().Add(backoff); until.After(health.skipUntil) {
		health.skipUntil = until
	}
	wsUpstreamHealth.channels[channelID] = health
}

func recordWSUpstreamSuccess(channelID int) {
	wsUpstreamHealth.Lock()
	defer wsUpstreamHealth.Unlock()
	// 仍在暂停期说明是别的连接握手失败留下的, 这条连接的成就不代表新握手可用。
	if !time.Now().Before(wsUpstreamHealth.channels[channelID].skipUntil) {
		delete(wsUpstreamHealth.channels, channelID)
	}
}

func resetWSUpstreamHealth() {
	wsUpstreamHealth.Lock()
	defer wsUpstreamHealth.Unlock()
	clear(wsUpstreamHealth.channels)
}

func wsFailureBackoff(failures int) time.Duration {
	switch {
	case failures <= 1:
		return wsHealthBackoffBase
	case failures == 2:
		return 2 * wsHealthBackoffBase
	default:
		return wsHealthBackoffMax
	}
}

func shouldMarkWSUnsupported(response *http.Response, err error) bool {
	statusCode := 0
	if response != nil {
		statusCode = response.StatusCode
	}
	switch statusCode {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return true
	}
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "got 404") ||
		strings.Contains(message, "got 405") ||
		strings.Contains(message, "got 501") ||
		strings.Contains(message, "status code 404") ||
		strings.Contains(message, "status code 405") ||
		strings.Contains(message, "status code 501")
}

// buildUpstreamWSURL 由同协议上游请求地址派生 WebSocket 地址:
// 沿用 BaseURL + OpenAIResponsePath 的路径与全部查询参数, 仅把 http(s) 换成 ws(s)。
func buildUpstreamWSURL(request *httpclient.Request) (string, error) {
	if request == nil {
		return "", errors.New("upstream request is nil")
	}
	raw := request.URL
	if len(request.Query) > 0 {
		query := request.Query.Encode()
		if strings.Contains(raw, "?") {
			raw += "&" + query
		} else {
			raw += "?" + query
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported upstream websocket scheme: %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return "", errors.New("upstream websocket url has no host")
	}
	return parsed.String(), nil
}

var wsUpstreamHandshakeSkipHeaders = map[string]struct{}{
	"upgrade":                  {},
	"connection":               {},
	"sec-websocket-key":        {},
	"sec-websocket-version":    {},
	"sec-websocket-extensions": {},
	"sec-websocket-protocol":   {},
	"sec-websocket-accept":     {},
	"content-length":           {},
	"host":                     {},
	"keep-alive":               {},
	"proxy-connection":         {},
	"transfer-encoding":        {},
	"te":                       {},
	"trailer":                  {},
}

// buildUpstreamWSHeaders 把同协议 HTTP 请求头搬到 WS 握手请求上:
// 保留认证头与渠道自定义 Header, 去掉逐跳头与 WS 握手专用头, 并补充 Responses WS 协议标识。
func buildUpstreamWSHeaders(headers http.Header) http.Header {
	result := make(http.Header)
	for name, values := range headers {
		lower := strings.ToLower(strings.TrimSpace(name))
		if lower == "" {
			continue
		}
		if _, skip := wsUpstreamHandshakeSkipHeaders[lower]; skip {
			continue
		}
		if strings.HasPrefix(lower, "sec-websocket-") {
			continue
		}
		for _, value := range values {
			result.Add(name, value)
		}
	}
	result.Set("OpenAI-Beta", wsUpstreamBetaValue)
	return result
}

// cloneHTTPClientForWSDial 复用渠道代理配置的 HTTP 客户端完成 WS 握手, 并关闭压缩以便升级连接。
// 返回的清理函数用于归还克隆 Transport 的空闲连接。
func cloneHTTPClientForWSDial(httpClient *http.Client) (*http.Client, func()) {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	clonedClient := *httpClient
	cleanup := func() {}
	switch transport := httpClient.Transport.(type) {
	case *http.Transport:
		if transport == nil {
			break
		}
		clonedTransport := transport.Clone()
		clonedTransport.DisableCompression = true
		clonedClient.Transport = clonedTransport
		cleanup = clonedTransport.CloseIdleConnections
	case nil:
		if defaultTransport, ok := http.DefaultTransport.(*http.Transport); ok {
			clonedTransport := defaultTransport.Clone()
			clonedTransport.DisableCompression = true
			clonedClient.Transport = clonedTransport
			cleanup = clonedTransport.CloseIdleConnections
		}
	}
	return &clonedClient, cleanup
}

// buildUpstreamWSPayload 把本轮上游请求体改成 WS 的 response.create 消息:
// 模型与渠道参数覆盖已在请求体上落地, 这里只强制 WS 协议字段并移除仅 HTTP 可用的字段。
func buildUpstreamWSPayload(body []byte) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, errors.New("upstream ws payload must be a JSON object")
	}
	payload["type"] = json.RawMessage(`"response.create"`)
	payload["stream"] = json.RawMessage(`true`)
	delete(payload, "generate")
	delete(payload, "background")
	return json.Marshal(payload)
}

func cloneUpstreamRequestForWS(request *httpclient.Request, wsURL string, body []byte) *httpclient.Request {
	cloned := *request
	cloned.URL = wsURL
	cloned.Query = nil // 查询参数已拼入 wsURL, 避免日志地址重复追加。
	cloned.Body = slices.Clone(body)
	if len(request.JSONBody) > 0 {
		cloned.JSONBody = slices.Clone(body)
	}
	cloned.Headers = request.Headers.Clone()
	return &cloned
}

// responsesPassthroughEventStartup 判断 Responses 事件是否仍属于不含输出的启动占位,
// 仅这类事件在未确认输出前继续暂存, 以便连接失败时无缝回退 HTTP。
func responsesPassthroughEventStartup(event *httpclient.StreamEvent) bool {
	if event == nil || len(event.Data) == 0 {
		return false
	}
	var parsed responses.StreamEvent
	if err := json.Unmarshal(event.Data, &parsed); err != nil {
		return false
	}
	switch parsed.Type {
	case responses.StreamEventTypeResponseCreated, responses.StreamEventTypeResponseInProgress, responses.StreamEventTypeResponseQueued:
		return parsed.Response == nil || len(parsed.Response.Output) == 0
	case responses.StreamEventTypeOutputItemAdded:
		if parsed.Item != nil && (parsed.Item.Type == "message" || parsed.Item.Type == "reasoning") {
			return (parsed.Item.Content == nil ||
				((parsed.Item.Content.Text == nil || *parsed.Item.Content.Text == "") && len(parsed.Item.Content.Items) == 0)) &&
				len(parsed.Item.Summary) == 0 && parsed.Item.ReasoningContent == nil &&
				(parsed.Item.EncryptedContent == nil || *parsed.Item.EncryptedContent == "")
		}
	case responses.StreamEventTypeContentPartAdded:
		return parsed.Part != nil &&
			(parsed.Part.Type == "output_text" || parsed.Part.Type == "reasoning_text" || parsed.Part.Type == "refusal") &&
			parsed.Part.Text == "" && (parsed.Part.Refusal == nil || *parsed.Part.Refusal == "")
	case responses.StreamEventTypeReasoningSummaryPartAdded:
		return parsed.Part != nil && parsed.Part.Text == ""
	case responses.StreamEventTypeOutputTextDelta, responses.StreamEventTypeReasoningSummaryTextDelta, responses.StreamEventTypeReasoningTextDelta, "response.refusal.delta":
		return parsed.Delta == ""
	}
	return false
}

// sendPassthroughUpstreamWS 在 WS 客户端回合中尝试上游 Responses WebSocket。
// 返回 (result, false, nil) 表示 WS 已取得可提交事件; fallback 为真表示当前渠道可用 WS 失败,
// 调用方应在同一回合改走 HTTP SSE; err 非空表示请求上下文被取消或超时, 不应再回退。
func sendPassthroughUpstreamWS(ctx context.Context, request *httpclient.Request, httpClient *http.Client, channel model.Channel, onOutboundRequest func(*httpclient.Request)) (*upstreamResponse, bool, error) {
	payload, err := buildUpstreamWSPayload(request.Body)
	if err != nil {
		return nil, true, nil
	}
	wsURL, err := buildUpstreamWSURL(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		recordWSUpstreamFailure(channel.ID, false)
		return nil, true, nil
	}
	dialClient, cleanupDialClient := cloneHTTPClientForWSDial(httpClient)
	dialCtx, cancelDial := context.WithTimeout(ctx, wsUpstreamDialTimeout)
	conn, response, dialErr := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: dialClient,
		HTTPHeader: buildUpstreamWSHeaders(request.Headers),
	})
	cancelDial()
	cleanupDialClient()
	if dialErr != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		recordWSUpstreamFailure(channel.ID, shouldMarkWSUnsupported(response, dialErr))
		return nil, true, nil
	}
	conn.SetReadLimit(wsUpstreamReadLimit)

	wsRequest := cloneUpstreamRequestForWS(request, wsURL, payload)
	if onOutboundRequest != nil {
		onOutboundRequest(wsRequest)
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, wsWriteTimeout)
	writeErr := conn.Write(writeCtx, websocket.MessageText, payload)
	cancelWrite()
	if writeErr != nil {
		_ = conn.CloseNow()
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		recordWSUpstreamFailure(channel.ID, false)
		return nil, true, nil
	}

	stream := &wsUpstreamStream{ctx: ctx, conn: conn, channelID: channel.ID}
	header := http.Header{"Content-Type": []string{"text/event-stream"}}
	var buffered []*httpclient.StreamEvent
	for stream.Next() {
		event := stream.Current()
		if event == nil || len(event.Data) == 0 {
			continue
		}
		last, inspectErr := inspectStreamEvent(llm.APIFormatOpenAIResponse, event)
		if inspectErr != nil {
			// 上游 WS 协议层错误(错误事件或失败终态)说明 WS 本身可用, 原样交回 Forward 做故障转移;
			// 只有非法事件等传输异常才按瞬态失败回退 HTTP。
			_ = stream.Close()
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			var responseErr *llm.ResponseError
			if errors.As(inspectErr, &responseErr) {
				return nil, false, inspectErr
			}
			stream.recordFailure()
			return nil, true, nil
		}
		if responsesPassthroughEventStartup(event) {
			buffered = append(buffered, event)
			continue
		}
		if len(buffered) > 0 {
			buffered = append(buffered, event)
			return &upstreamResponse{
				header: header,
				events: streams.PrependStream(stream, buffered[1:]...),
				first:  buffered[0],
			}, false, nil
		}
		return &upstreamResponse{
			header: header,
			events: stream,
			first:  event,
			last:   last,
		}, false, nil
	}
	_ = stream.Close()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	// 读错误已在 stream.Next 中记录失败; 若流在没有任何事件时干净结束, 同样按瞬态失败处理。
	if stream.Err() == nil {
		stream.recordFailure()
	}
	return nil, true, nil
}

// wsUpstreamStream 把上游 Responses WS 文本消息封装成现有转发管线可消费的事件流,
// 每条消息作为独立的 StreamEvent 原样保留 JSON 字段。
type wsUpstreamStream struct {
	ctx             context.Context
	conn            *websocket.Conn
	channelID       int
	current         *httpclient.StreamEvent
	err             error
	closed          bool
	failureRecorded bool
}

func (s *wsUpstreamStream) Next() bool {
	if s.closed || s.err != nil {
		return false
	}
	for {
		readCtx, cancel := context.WithTimeout(s.ctx, wsUpstreamIdleTimeout)
		msgType, data, readErr := s.conn.Read(readCtx)
		ctxErr := s.ctx.Err()
		timedOut := readCtx.Err() != nil && ctxErr == nil
		cancel()
		if readErr != nil {
			if ctxErr != nil {
				s.err = ctxErr
				return false
			}
			if timedOut {
				s.err = fmt.Errorf("upstream ws sent nothing for %s", wsUpstreamIdleTimeout)
			} else {
				s.err = fmt.Errorf("upstream ws closed before the terminal event: %v", readErr)
			}
			s.recordFailure()
			return false
		}
		if msgType != websocket.MessageText || len(data) == 0 {
			continue
		}
		payload := append([]byte(nil), data...)
		s.observeHealth(payload)
		s.current = &httpclient.StreamEvent{Data: payload}
		return true
	}
}

func (s *wsUpstreamStream) observeHealth(event []byte) {
	var header struct {
		Type string `json:"type"` // 事件类型。
	}
	if json.Unmarshal(event, &header) != nil {
		return
	}
	switch header.Type {
	case "response.completed", "response.incomplete":
		recordWSUpstreamSuccess(s.channelID)
	}
}

func (s *wsUpstreamStream) Current() *httpclient.StreamEvent {
	return s.current
}

func (s *wsUpstreamStream) Err() error {
	return s.err
}

func (s *wsUpstreamStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.conn != nil {
		return s.conn.CloseNow()
	}
	return nil
}

func (s *wsUpstreamStream) recordFailure() {
	if s.failureRecorded {
		return
	}
	s.failureRecorded = true
	recordWSUpstreamFailure(s.channelID, false)
}
