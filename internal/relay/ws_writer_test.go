package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// fakeWSFrameWriter 在内存中记录 writer 发出的帧与事件, 供纯单元测试使用。
type fakeWSFrameWriter struct {
	frames   [][]byte
	events   []map[string]any
	writeErr error
}

func (f *fakeWSFrameWriter) writeFrame(_ context.Context, payload []byte) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.frames = append(f.frames, bytes.Clone(payload))
	return nil
}

func (f *fakeWSFrameWriter) writeEvent(_ context.Context, event any) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	f.events = append(f.events, parsed)
	return nil
}

func TestWSSEWriterStreamsPartialLinesAndMultibyte(t *testing.T) {
	sender := &fakeWSFrameWriter{}
	w := newWSResponseWriter(context.Background(), sender)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")

	// 注释、事件名/id 行与跨字节切分的多字节字符都不应产生帧。
	if _, err := w.Write([]byte(": keep-alive\n\nevent: response.output_text.delta\nid: 7\n")); err != nil {
		t.Fatalf("write prefix: %v", err)
	}
	if _, err := w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"你")); err != nil {
		t.Fatalf("write partial data: %v", err)
	}
	if len(sender.frames) != 0 {
		t.Fatalf("emitted frames before event boundary: %d", len(sender.frames))
	}
	if _, err := w.Write([]byte("好\"}\n")); err != nil {
		t.Fatalf("write partial rune completion: %v", err)
	}
	// 换行已到但还缺空行, 事件尚未结束。
	if len(sender.frames) != 0 {
		t.Fatalf("emitted frame before blank line: %d", len(sender.frames))
	}
	if _, err := w.Write([]byte("\n")); err != nil {
		t.Fatalf("write blank line: %v", err)
	}
	if len(sender.frames) != 1 {
		t.Fatalf("frames after first event = %d, want 1", len(sender.frames))
	}
	var first map[string]any
	if err := json.Unmarshal(sender.frames[0], &first); err != nil {
		t.Fatalf("decode first frame: %v", err)
	}
	if first["type"] != "response.output_text.delta" || first["delta"] != "你好" {
		t.Fatalf("first frame = %s", sender.frames[0])
	}

	// 一次写入里包含多个事件、CRLF 换行与 [DONE] 结束标记。
	multi := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"A\"}\r\n\r\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"x_extra\":true}}\n\n" +
		"data: [DONE]\n\n"
	if _, err := w.Write([]byte(multi)); err != nil {
		t.Fatalf("write multiple events: %v", err)
	}
	if len(sender.frames) != 3 {
		t.Fatalf("frames after multiple events = %d, want 3", len(sender.frames))
	}
	if string(sender.frames[2]) != `{"type":"response.completed","response":{"id":"resp_1","x_extra":true}}` {
		t.Fatalf("completed frame = %s", sender.frames[2])
	}
	if w.eventsSent != 3 {
		t.Fatalf("eventsSent = %d, want 3", w.eventsSent)
	}
	w.finalize(false)
	if len(sender.events) != 0 || len(sender.frames) != 3 {
		t.Fatalf("finalize after SSE emitted extra frames/events: frames=%d events=%d", len(sender.frames), len(sender.events))
	}
}

func TestWSSEWriterHandlesInvalidJSONAndOversizedLine(t *testing.T) {
	sender := &fakeWSFrameWriter{}
	w := newWSResponseWriter(context.Background(), sender)
	w.Header().Set("Content-Type", "text/event-stream")
	if _, err := w.Write([]byte("data: {not-json}\n\n")); err == nil {
		t.Fatalf("expected error for invalid JSON SSE payload")
	}
	if w.writeErr == nil {
		t.Fatalf("writeErr not recorded")
	}

	sender2 := &fakeWSFrameWriter{}
	w2 := newWSResponseWriter(context.Background(), sender2)
	w2.Header().Set("Content-Type", "text/event-stream")
	long := strings.Repeat("a", wsSSEMaxLineBytes+1)
	if _, err := w2.Write([]byte(long)); err == nil {
		t.Fatalf("expected error for oversized SSE line")
	}
}

func TestWSWriterFinalizesNonSSEErrorsAsErrorEvents(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus float64
		wantType   string
		wantCode   string
		wantMsg    string
	}{
		{
			name:       "openai error envelope",
			status:     http.StatusBadRequest,
			body:       `{"error":{"type":"invalid_request_error","code":"model_not_found","message":"model not found"}}`,
			wantStatus: 400,
			wantType:   "invalid_request_error",
			wantCode:   "model_not_found",
			wantMsg:    "model not found",
		},
		{
			name:       "plain text upstream failure",
			status:     http.StatusBadGateway,
			body:       "upstream exploded",
			wantStatus: 502,
			wantType:   "server_error",
			wantCode:   "",
			wantMsg:    "upstream exploded",
		},
		{
			name:       "empty internal error",
			status:     http.StatusInternalServerError,
			body:       "",
			wantStatus: 500,
			wantType:   "server_error",
			wantCode:   "",
			wantMsg:    http.StatusText(http.StatusInternalServerError),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sender := &fakeWSFrameWriter{}
			w := newWSResponseWriter(context.Background(), sender)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			if tc.body != "" {
				if _, err := w.Write([]byte(tc.body)); err != nil {
					t.Fatalf("write body: %v", err)
				}
			}
			w.finalize(false)
			if len(sender.frames) != 0 {
				t.Fatalf("unexpected frames: %d", len(sender.frames))
			}
			if len(sender.events) != 1 {
				t.Fatalf("events = %d, want 1 (frames=%d)", len(sender.events), len(sender.frames))
			}
			event := sender.events[0]
			if event["type"] != "error" || event["status"] != tc.wantStatus {
				t.Fatalf("event = %+v", event)
			}
			detail, ok := event["error"].(map[string]any)
			if !ok {
				t.Fatalf("missing error detail: %+v", event)
			}
			if detail["type"] != tc.wantType || detail["code"] != tc.wantCode || detail["message"] != tc.wantMsg {
				t.Fatalf("detail = %+v, want type=%q code=%q message=%q", detail, tc.wantType, tc.wantCode, tc.wantMsg)
			}
		})
	}
}

func TestWSWriterFinalizeEdgeCases(t *testing.T) {
	// 非 SSE 的 200 事件正文直接作为单帧转发。
	sender := &fakeWSFrameWriter{}
	w := newWSResponseWriter(context.Background(), sender)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("  {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_json\"}}  "))
	w.finalize(false)
	if len(sender.events) != 0 || len(sender.frames) != 1 {
		t.Fatalf("frames=%d events=%d", len(sender.frames), len(sender.events))
	}
	if !bytes.Contains(sender.frames[0], []byte(`"resp_json"`)) {
		t.Fatalf("frame = %s", sender.frames[0])
	}

	// 非 SSE 的 200 非事件正文转成上游响应异常错误。
	sender = &fakeWSFrameWriter{}
	w = newWSResponseWriter(context.Background(), sender)
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("not json"))
	w.finalize(false)
	if len(sender.events) != 1 || sender.events[0]["type"] != "error" {
		t.Fatalf("events=%+v", sender.events)
	}
	detail := sender.events[0]["error"].(map[string]any)
	if detail["code"] != "upstream_invalid_response" {
		t.Fatalf("detail = %+v", detail)
	}

	// 回合被取消且没有可发送内容时不补错误事件。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sender = &fakeWSFrameWriter{}
	w = newWSResponseWriter(ctx, sender)
	w.finalize(false)
	if len(sender.events) != 0 || len(sender.frames) != 0 {
		t.Fatalf("canceled empty turn emitted frames=%d events=%d", len(sender.frames), len(sender.events))
	}

	// panic 时即使已有事件也补一个 server_error 终止回合。
	sender = &fakeWSFrameWriter{}
	w = newWSResponseWriter(context.Background(), sender)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: {\"type\":\"response.created\"}\n\n"))
	w.finalize(true)
	if len(sender.frames) != 1 || len(sender.events) != 1 {
		t.Fatalf("panicked finalize frames=%d events=%d", len(sender.frames), len(sender.events))
	}
	if sender.events[0]["status"] != float64(500) {
		t.Fatalf("panic event = %+v", sender.events[0])
	}
}

func TestWSSEWriterPropagatesWriteFailure(t *testing.T) {
	sender := &fakeWSFrameWriter{writeErr: errors.New("boom")}
	w := newWSResponseWriter(context.Background(), sender)
	w.Header().Set("Content-Type", "text/event-stream")
	if _, err := w.Write([]byte("data: {\"type\":\"response.created\"}\n\n")); err == nil {
		t.Fatalf("expected write error")
	}
}
