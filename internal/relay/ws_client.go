package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

const (
	wsClientReadLimit = 16 * 1024 * 1024 // 单条客户端消息最大 16MB。
	wsClientQueueSize = 4                // 回合进行中最多排队的 response.create 条数。

	// wsFailFastContextKey 标记当前 gin 上下文来自 WS 入站: 上游在提交前失败时不按 HTTP 间隔重试等待,
	// 而是快速尝试故障转移后以 WS error 事件结束回合, 不影响 HTTP 入站行为。
	wsFailFastContextKey = "relay_ws_fail_fast"
)

// wsClientMaxAge 是单条 WS 连接的最长存活时间, 设为变量以便测试缩短。
var wsClientMaxAge = 60 * time.Minute

// wsHandshakeOnlyHeaders 是 WS 握手专用头, 构造合成 HTTP 请求时去掉, 避免带给上游。
var wsHandshakeOnlyHeaders = []string{
	"Upgrade",
	"Connection",
	"Sec-WebSocket-Key",
	"Sec-WebSocket-Version",
	"Sec-WebSocket-Extensions",
	"Sec-WebSocket-Protocol",
	"Sec-WebSocket-Accept",
	"Content-Length",
}

// wsSession 保存单条 WS 连接上的公共上下文; 每条 response.create 仍由 HTTP Forward 独立登记请求状态与统计。
type wsSession struct {
	sender          *wsSender
	apiKeyID        int
	supportedModels []string
	headers         http.Header
	rawQuery        string // 握手 URL 的查询参数, 沿用 HTTP 透传规则合并到上游请求。
	remoteAddr      string
	forward         gin.HandlerFunc
}

type wsTurn struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type wsCreateMessage struct {
	fields map[string]json.RawMessage
}

// HandleWSResponse 处理 GET /v1/responses 的 WebSocket 升级, 在同一连接上顺序处理多条 response.create 消息。
// 真实请求复用 HTTP /v1/responses 的 Forward 管线, 其写出的 SSE 事件被逐条转换成 WS 文本消息;
// generate:false 预热请求在本地应答, 不访问上游也不计入请求统计。
func HandleWSResponse(c *gin.Context) {
	conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // 允许跨源客户端连接; 鉴权已由握手前的 APIKeyAuth 完成。
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(wsClientReadLimit)

	supported, _ := c.Get("supported_models")
	models, _ := supported.([]string)
	session := &wsSession{
		sender:          &wsSender{conn: conn},
		apiKeyID:        c.GetInt("api_key_id"),
		supportedModels: models,
		headers:         c.Request.Header.Clone(),
		rawQuery:        c.Request.URL.RawQuery,
		remoteAddr:      c.Request.RemoteAddr,
		forward:         Forward(llm.APIFormatOpenAIResponse),
	}

	connCtx, cancelConn := context.WithTimeout(c.Request.Context(), wsClientMaxAge)
	defer cancelConn()

	stop := make(chan struct{})
	readerDone := make(chan struct{})
	// 读协程持续读取消息, 保证客户端 ping 有应答, 客户端断开时进行中的回合能立即取消。
	// Read 使用不可取消的 context.Background(): coder/websocket 在读取 ctx 取消时会直接断开连接, 无法再发送收尾帧。
	messages := make(chan []byte, wsClientQueueSize+4)
	go func() {
		defer close(readerDone)
		defer close(messages)
		for {
			msgType, data, readErr := conn.Read(context.Background())
			if readErr != nil {
				return
			}
			if msgType != websocket.MessageText {
				continue // 仅处理文本 JSON 消息, 二进制帧按协议忽略。
			}
			select {
			case messages <- data:
			case <-stop:
				return
			}
		}
	}()
	defer func() {
		close(stop)
		_ = conn.CloseNow()
		select {
		case <-readerDone:
		case <-time.After(2 * time.Second):
		}
	}()

	session.serve(connCtx, messages, conn)
}

// serve 是单连接的消息循环: 同一时刻只保留一个进行中的回合, 期间收到的 response.create 排队,
// response.interrupt/response.cancel 取消当前回合, 未知消息类型安全返回 error 事件。
func (s *wsSession) serve(connCtx context.Context, messages <-chan []byte, conn *websocket.Conn) {
	var (
		active *wsTurn
		queue  []wsCreateMessage
	)
	startTurn := func(msg wsCreateMessage) *wsTurn {
		turnCtx, cancel := context.WithCancel(connCtx)
		turn := &wsTurn{cancel: cancel, done: make(chan struct{})}
		go func() {
			defer close(turn.done)
			defer cancel()
			s.runTurn(turnCtx, msg)
		}()
		return turn
	}
	finishActive := func() {
		if active == nil {
			return
		}
		active.cancel()
		<-active.done
		active = nil
	}

	for {
		var activeDone <-chan struct{}
		if active != nil {
			activeDone = active.done
		}
		select {
		case data, ok := <-messages:
			if !ok {
				// 客户端断开或连接已被关闭, 取消进行中的回合并等待其收尾。
				finishActive()
				return
			}
			msgType, fields, parseErr := parseWSClientMessage(data)
			if parseErr != nil {
				_ = s.sender.writeEvent(connCtx, wsErrorEvent(http.StatusBadRequest, "invalid_request", parseErr.Error()))
				continue
			}
			switch msgType {
			case "response.create":
				msg := wsCreateMessage{fields: fields}
				if active == nil {
					active = startTurn(msg)
				} else if len(queue) < wsClientQueueSize {
					queue = append(queue, msg)
				} else {
					_ = s.sender.writeEvent(connCtx, wsErrorEvent(http.StatusTooManyRequests, "too_many_requests", "Too many queued response.create messages"))
				}
			case "response.interrupt", "response.cancel":
				// 仅取消进行中的回合; 没有进行中回合时安全忽略, 不回错误事件以免被客户端当成下一回合的结果。
				if active != nil {
					active.cancel()
				}
			default:
				message := fmt.Sprintf("Unknown message type: %s", msgType)
				if msgType == "" {
					message = "Missing message type"
				}
				_ = s.sender.writeEvent(connCtx, wsErrorEvent(http.StatusBadRequest, "invalid_request", message))
			}
		case <-activeDone:
			active = nil
			if len(queue) > 0 {
				msg := queue[0]
				queue = queue[1:]
				active = startTurn(msg)
			}
		case <-connCtx.Done():
			finishActive()
			if errors.Is(connCtx.Err(), context.DeadlineExceeded) {
				_ = s.sender.writeEvent(connCtx, wsErrorEvent(http.StatusBadRequest, "websocket_connection_limit_reached",
					"Responses websocket connection limit reached (60 minutes). Create a new websocket connection to continue."))
				_ = conn.Close(websocket.StatusNormalClosure, "connection limit reached")
			}
			return
		}
	}
}

// parseWSClientMessage 解析客户端消息的外层 JSON 对象并取出 type 字段。
func parseWSClientMessage(data []byte) (string, map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return "", nil, errors.New("Failed to parse message")
	}
	var msgType string
	if raw, ok := fields["type"]; ok {
		if err := json.Unmarshal(raw, &msgType); err != nil {
			return "", nil, errors.New("Failed to parse message")
		}
	}
	return msgType, fields, nil
}

// runTurn 执行一条 response.create: 预热在本地应答, 其余请求去掉 WS 专有字段后交给 HTTP Forward 管线。
func (s *wsSession) runTurn(ctx context.Context, msg wsCreateMessage) {
	if wsGenerateDisabled(msg.fields["generate"]) {
		modelName, _ := wsStringField(msg.fields, "model")
		modelName = strings.TrimSpace(modelName)
		if modelName == "" {
			_ = s.sender.writeEvent(ctx, wsErrorEvent(http.StatusBadRequest, "invalid_request", "model is required"))
			return
		}
		if len(s.supportedModels) > 0 && !slices.Contains(s.supportedModels, modelName) {
			_ = s.sender.writeEvent(ctx, wsErrorEvent(http.StatusBadRequest, "invalid_request", "model not supported by this api key"))
			return
		}
		_ = writeWSPrewarmAck(ctx, s.sender, modelName)
		return
	}

	// 去掉 WS 专有字段, 强制流式; previous_response_id、model 及其他字段连同未知扩展原样交给上游管线。
	delete(msg.fields, "type")
	delete(msg.fields, "generate")
	msg.fields["stream"] = json.RawMessage("true")
	// 标记本回合来自 WS 入站, 同协议 Responses 上游可自动尝试 WS 传输。
	ctx = withWSUpstreamTurn(ctx)
	body, err := json.Marshal(msg.fields)
	if err != nil {
		_ = s.sender.writeEvent(ctx, wsErrorEvent(http.StatusInternalServerError, "server_error", "Failed to build request"))
		return
	}
	req, err := s.buildForwardRequest(ctx, body)
	if err != nil {
		_ = s.sender.writeEvent(ctx, wsErrorEvent(http.StatusInternalServerError, "server_error", "Failed to build request"))
		return
	}

	writer := newWSResponseWriter(ctx, s.sender)
	gc, _ := gin.CreateTestContext(writer)
	gc.Request = req
	gc.Set("api_key_id", s.apiKeyID)
	if s.supportedModels != nil {
		gc.Set("supported_models", s.supportedModels)
	}
	gc.Set(wsFailFastContextKey, true)

	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		s.forward(gc)
	}()
	writer.finalize(panicked)
}

// buildForwardRequest 用当前消息构造交给 Forward 的合成 HTTP 请求。
// 保留客户端握手头供同协议透传, 但去掉 WS 握手专用头并把正文标记为 JSON。
func (s *wsSession) buildForwardRequest(ctx context.Context, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	headers := s.headers.Clone()
	for _, name := range wsHandshakeOnlyHeaders {
		headers.Del(name)
	}
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "text/event-stream")
	req.Header = headers
	req.RemoteAddr = s.remoteAddr
	if s.rawQuery != "" {
		req.URL.RawQuery = s.rawQuery
	}
	return req, nil
}

func wsGenerateDisabled(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var generate *bool
	if err := json.Unmarshal(raw, &generate); err != nil || generate == nil {
		return false
	}
	return !*generate
}

func wsStringField(fields map[string]json.RawMessage, name string) (string, bool) {
	raw, ok := fields[name]
	if !ok {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// rejectWSUpstreamError 把 WS 回合提交前的上游失败以客户端协议错误响应写出, 随后由 wsResponseWriter.finalize
// 转成 WS error 事件; 若错误携带统一错误详情则保留其 code/message/type。
func rejectWSUpstreamError(c *gin.Context, inbound transformer.Inbound, err error) {
	err = normalizePreviousResponseError(err)
	status := http.StatusBadGateway
	detail := llm.ErrorDetail{Message: err.Error()}
	var responseErr *llm.ResponseError
	if errors.As(err, &responseErr) {
		detail = responseErr.Detail
		if detail.Message == "" {
			detail.Message = err.Error()
		}
		if responseErr.StatusCode >= http.StatusBadRequest {
			status = responseErr.StatusCode
		}
	}
	// 同协议流式请求把上游 HTTP 状态写进错误文本, 这里还原状态码以便错误事件按 4xx/5xx 归类。
	if status == http.StatusBadGateway {
		var httpErr *httpclient.Error
		if errors.As(err, &httpErr) && httpErr.StatusCode >= http.StatusBadRequest {
			status = httpErr.StatusCode
		} else if _, scanErr := fmt.Sscanf(err.Error(), "upstream responded %d", &status); scanErr != nil || status < http.StatusBadRequest {
			status = http.StatusBadGateway
		}
	}
	response := inbound.TransformError(c.Request.Context(), &llm.ResponseError{
		StatusCode: status,
		Detail:     detail,
	})
	c.Data(response.StatusCode, "application/json", response.Body)
	c.Abort()
}
