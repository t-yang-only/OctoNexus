package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	wsWriteTimeout    = 10 * time.Second // 单帧 WS 写超时。
	wsSSEMaxLineBytes = 16 << 20         // 单条 SSE 行上限, 与 WS 消息读取上限一致。
	wsErrorBodyLimit  = 1 << 20          // 非 SSE 响应正文最多缓存这么多字节, 用于转成错误事件。
)

// wsFrameWriter 抽象向客户端发送 WS 文本帧的能力, 生产实现为 wsSender, 测试可注入假实现。
type wsFrameWriter interface {
	writeFrame(ctx context.Context, payload []byte) error
	writeEvent(ctx context.Context, event any) error
}

// wsSender 串行化同一连接上的全部写操作, 并给每帧写设置独立超时。
// coder/websocket 只允许单个并发写者, 回合事件与连接级错误事件必须经过同一把锁。
type wsSender struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (s *wsSender) writeFrame(ctx context.Context, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// 不跟随调用方 ctx 取消: 连接时限或回合取消时最后的事件仍要尝试写出, 只受写超时约束。
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wsWriteTimeout)
	defer cancel()
	return s.conn.Write(writeCtx, websocket.MessageText, payload)
}

func (s *wsSender) writeEvent(ctx context.Context, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal ws event: %w", err)
	}
	return s.writeFrame(ctx, payload)
}

// wsErrorEvent 构造 OpenAI Responses WebSocket 风格错误事件, 形状与参考实现一致。
func wsErrorEvent(status int, code, message string) map[string]any {
	return wsErrorEventWithType(status, "", code, message)
}

// wsErrorEventWithType 在错误事件中保留上游错误自带的 type; errorType 为空时按状态码归类。
func wsErrorEventWithType(status int, errorType, code, message string) map[string]any {
	if errorType == "" {
		errorType = wsErrorTypeForStatus(status)
	}
	return map[string]any{
		"type":   "error",
		"status": status,
		"error": map[string]any{
			"type":    errorType,
			"code":    code,
			"message": message,
		},
	}
}

func wsErrorTypeForStatus(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status >= http.StatusInternalServerError:
		return "server_error"
	default:
		return "invalid_request_error"
	}
}

// wsErrorEventFromHTTP 把非 SSE 的 HTTP 错误正文转换成 WS 错误事件; 非 OpenAI 错误形状时退回正文或状态文本。
func wsErrorEventFromHTTP(status int, body []byte) map[string]any {
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if len(body) > 0 && json.Unmarshal(body, &envelope) == nil {
		if envelope.Error.Message != "" || envelope.Error.Type != "" || envelope.Error.Code != "" {
			message := envelope.Error.Message
			if message == "" {
				message = "upstream error"
			}
			return wsErrorEventWithType(status, envelope.Error.Type, envelope.Error.Code, message)
		}
		if envelope.Message != "" {
			return wsErrorEvent(status, envelope.Code, envelope.Message)
		}
	}
	message := strings.TrimSpace(string(body))
	if message == "" {
		message = http.StatusText(status)
	}
	if message == "" {
		message = "request failed"
	}
	return wsErrorEvent(status, "", message)
}

// writeWSPrewarmAck 在本地应答 generate:false 预热请求, 给出空的 response.created/completed 两条事件。
// 客户端等的是 response.completed; 同时发 created 以保持与正常回合一致的事件序列。
func writeWSPrewarmAck(ctx context.Context, sender wsFrameWriter, model string) error {
	now := time.Now()
	id := fmt.Sprintf("resp_prewarm_%d", now.UnixNano())
	response := map[string]any{
		"id":         id,
		"object":     "response",
		"created_at": now.Unix(),
		"status":     "in_progress",
		"model":      model,
		"output":     []any{},
	}
	if err := sender.writeEvent(ctx, map[string]any{"type": "response.created", "sequence_number": 0, "response": response}); err != nil {
		return err
	}
	response["status"] = "completed"
	response["usage"] = map[string]any{
		"input_tokens":          0,
		"input_tokens_details":  map[string]any{"cached_tokens": 0},
		"output_tokens":         0,
		"output_tokens_details": map[string]any{"reasoning_tokens": 0},
		"total_tokens":          0,
	}
	return sender.writeEvent(ctx, map[string]any{"type": "response.completed", "sequence_number": 1, "response": response})
}

// wsResponseWriter 把 Forward 写出的 HTTP 响应转换成 WS 文本消息。
// Content-Type 为 text/event-stream 时按 SSE 逐事件把 data JSON 原样发出; 否则缓存非 SSE 正文,
// 回合结束后由 finalize 把错误响应转换成 OpenAI 风格 error 事件。
type wsResponseWriter struct {
	ctx    context.Context
	sender wsFrameWriter

	header      http.Header
	status      int
	wroteHeader bool

	modeSet    bool
	sse        bool
	eventsSent int
	writeErr   error

	pending   []byte   // SSE 尚未收到换行的半行。
	dataLines [][]byte // 当前 SSE 事件已累积的 data 行。
	body      []byte   // 非 SSE 响应正文。
}

func newWSResponseWriter(ctx context.Context, sender wsFrameWriter) *wsResponseWriter {
	return &wsResponseWriter{
		ctx:    ctx,
		sender: sender,
		header: make(http.Header),
	}
}

func (w *wsResponseWriter) Header() http.Header {
	return w.header
}

func (w *wsResponseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	w.status = statusCode
}

func (w *wsResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if !w.modeSet {
		w.modeSet = true
		w.sse = strings.Contains(strings.ToLower(w.header.Get("Content-Type")), "text/event-stream")
	}
	if w.sse {
		if err := w.consumeSSE(p); err != nil {
			if w.writeErr == nil {
				w.writeErr = err
			}
			return 0, err
		}
		return len(p), nil
	}
	// 非 SSE 正文留到回合结束后统一转换, 限制缓存大小以免异常响应占满内存。
	if len(w.body) < wsErrorBodyLimit {
		remaining := wsErrorBodyLimit - len(w.body)
		w.body = append(w.body, p[:min(len(p), remaining)]...)
	}
	return len(p), nil
}

func (w *wsResponseWriter) Flush() {
	// 完整事件在 Write 中已逐条发出, 这里无需额外操作。
}

// consumeSSE 按行解析 SSE, 跨 Write 保留未完成的半行与 data 行, 支持任意字节边界切分和多字节字符。
func (w *wsResponseWriter) consumeSSE(p []byte) error {
	w.pending = append(w.pending, p...)
	for {
		idx := bytes.IndexByte(w.pending, '\n')
		if idx < 0 {
			if len(w.pending) > wsSSEMaxLineBytes {
				return fmt.Errorf("sse line exceeds %d bytes", wsSSEMaxLineBytes)
			}
			break
		}
		line := w.pending[:idx]
		w.pending = w.pending[idx+1:]
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			if err := w.dispatchSSE(); err != nil {
				return err
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		field, value := splitSSEField(line)
		if field == "data" {
			w.dataLines = append(w.dataLines, bytes.Clone(value))
		}
		// event/id/retry 等字段不参与 WS 负载, Responses 事件类型已在 data JSON 内。
	}
	// 把残余半行复制到新数组, 避免长期流持有已消费的大块缓冲区。
	if len(w.pending) > 0 {
		w.pending = append([]byte(nil), w.pending...)
	} else if cap(w.pending) > 0 {
		w.pending = nil
	}
	return nil
}

func splitSSEField(line []byte) (string, []byte) {
	idx := bytes.IndexByte(line, ':')
	if idx < 0 {
		return string(line), nil
	}
	value := line[idx+1:]
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	return string(line[:idx]), value
}

func (w *wsResponseWriter) dispatchSSE() error {
	if len(w.dataLines) == 0 {
		return nil
	}
	payload := bytes.TrimSpace(bytes.Join(w.dataLines, []byte("\n")))
	w.dataLines = w.dataLines[:0]
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return nil
	}
	if !json.Valid(payload) {
		return fmt.Errorf("invalid sse event payload")
	}
	if err := w.sender.writeFrame(w.ctx, payload); err != nil {
		return err
	}
	w.eventsSent++
	return nil
}

// finalize 在 Forward 返回后补齐客户端需要的结束信号: SSE 事件已发出时无需额外处理;
// 非 SSE 错误正文或异常空响应转换成 WS error 事件, 保证客户端不会一直等待。
func (w *wsResponseWriter) finalize(panicked bool) {
	if panicked {
		_ = w.sender.writeEvent(w.ctx, wsErrorEvent(http.StatusInternalServerError, "server_error", "Internal server error"))
		return
	}
	if w.eventsSent > 0 {
		return
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	if len(w.body) > 0 {
		if status >= http.StatusBadRequest || wsBodyHasErrorEnvelope(w.body) {
			eventStatus := status
			if eventStatus < http.StatusBadRequest {
				eventStatus = http.StatusBadGateway
			}
			_ = w.sender.writeEvent(w.ctx, wsErrorEventFromHTTP(eventStatus, w.body))
			return
		}
		if wsBodyIsEvent(w.body) {
			_ = w.sender.writeFrame(w.ctx, bytes.TrimSpace(w.body))
			return
		}
		_ = w.sender.writeEvent(w.ctx, wsErrorEvent(http.StatusBadGateway, "upstream_invalid_response", "Upstream returned a non-streaming response"))
		return
	}
	if w.writeErr != nil {
		_ = w.sender.writeEvent(w.ctx, wsErrorEvent(http.StatusBadGateway, "upstream_stream_error", "Upstream stream error"))
		return
	}
	if status >= http.StatusBadRequest {
		_ = w.sender.writeEvent(w.ctx, wsErrorEvent(status, "", http.StatusText(status)))
		return
	}
	if w.ctx.Err() != nil {
		// 客户端断开、连接到期或回合被打断: 没有事件要发, 也不额外回错误事件。
		return
	}
	_ = w.sender.writeEvent(w.ctx, wsErrorEvent(http.StatusBadGateway, "empty_response", "Upstream returned no response"))
}

func wsBodyHasErrorEnvelope(body []byte) bool {
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	return len(envelope.Error) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.Error), []byte("null"))
}

func wsBodyIsEvent(body []byte) bool {
	var envelope struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(body, &envelope) == nil && envelope.Type != ""
}
