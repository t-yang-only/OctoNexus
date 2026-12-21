package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

func protocolForPath(path string) model.Protocol {
	switch path {
	case "/v1/chat/completions":
		return model.ProtocolOpenAIChatCompletion
	case "/v1/responses":
		return model.ProtocolOpenAIResponse
	case "/v1/messages":
		return model.ProtocolAnthropicMessage
	default:
		return 0
	}
}

// protocolTestUpstream 模拟只接受指定协议路径的上游; 其他主流协议路径按配置返回 404 或指定状态码。
type protocolTestUpstream struct {
	accepted     model.Protocol
	streaming    bool
	rejectStatus int
	rejectBody   string

	mu     sync.Mutex
	hits   map[string]int
	order  []string
	bodies map[string][]byte
}

func (u *protocolTestUpstream) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		u.mu.Lock()
		if u.hits == nil {
			u.hits = make(map[string]int)
			u.bodies = make(map[string][]byte)
		}
		u.hits[r.URL.Path]++
		u.order = append(u.order, r.URL.Path)
		u.bodies[r.URL.Path] = body
		u.mu.Unlock()

		if protocolForPath(r.URL.Path) != u.accepted {
			status := u.rejectStatus
			if status == 0 {
				status = http.StatusNotFound
			}
			rebody := u.rejectBody
			if rebody == "" {
				rebody = `{"error":{"message":"unsupported endpoint","type":"invalid_request_error"}}`
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(rebody))
			return
		}
		contentType, reply := videoUpstreamReply(u.accepted, u.streaming)
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(reply))
	}))
}

func (u *protocolTestUpstream) count(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

func (u *protocolTestUpstream) total() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	total := 0
	for _, count := range u.hits {
		total += count
	}
	return total
}

func (u *protocolTestUpstream) body(path string) []byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]byte(nil), u.bodies[path]...)
}

func (u *protocolTestUpstream) paths() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.order...)
}

func TestAutoProtocolChatGrantResponsesUpstreamWithVideo(t *testing.T) {
	Clear()
	defer Clear()

	upstreamMock := &protocolTestUpstream{accepted: model.ProtocolOpenAIResponse}
	upstream := upstreamMock.server(t)
	defer upstream.Close()

	suffix := uniqueTestName("auto-chat-grant")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"temperature":0.42}`
		detail.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Auto-Test", HeaderValue: "auto-yes"}}
	})
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	requestBody := buildVideoClientBody(model.ProtocolOpenAIChatCompletion, groupName, "url", false)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", requestBody, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "ok") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
	}
	if upstreamMock.count("/v1/chat/completions") != 1 ||
		upstreamMock.count("/v1/responses") != 1 ||
		upstreamMock.count("/v1/messages") != 0 {
		t.Fatalf("unexpected protocol attempts: paths=%v", upstreamMock.paths())
	}
	captured := upstreamMock.body("/v1/responses")
	assertVideoUpstreamBody(t, model.ProtocolOpenAIResponse, captured, "url", channelModelName)

	state := waitFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIResponse {
		t.Fatalf("state=%+v", state)
	}
	row := loadPersistedRequestLog(t, state.ID)
	if string(row.EffectiveRequestBody) != string(captured) {
		t.Fatalf("effective body mismatch: got=%s want=%s", row.EffectiveRequestBody, captured)
	}
	if uint8(state.TargetProtocol) != row.TargetProtocol || !strings.Contains(string(row.EffectiveRequestHeaders), "X-Auto-Test: auto-yes") {
		t.Fatalf("persisted target/headers mismatch: protocol=%d headers=%s", row.TargetProtocol, row.EffectiveRequestHeaders)
	}
}

func TestAutoProtocolResponsesGrantChatUpstreamAnthropicClient(t *testing.T) {
	Clear()
	defer Clear()

	upstreamMock := &protocolTestUpstream{accepted: model.ProtocolOpenAIChatCompletion}
	upstream := upstreamMock.server(t)
	defer upstream.Close()

	suffix := uniqueTestName("auto-responses-grant")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIResponse, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"temperature":0.42}`
	})
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	requestBody := buildVideoClientBody(model.ProtocolAnthropicMessage, groupName, "base64", false)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/messages", requestBody, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "ok") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
	}
	if upstreamMock.count("/v1/responses") != 1 ||
		upstreamMock.count("/v1/chat/completions") != 1 ||
		upstreamMock.count("/v1/messages") != 0 {
		t.Fatalf("unexpected protocol attempts: paths=%v", upstreamMock.paths())
	}
	captured := upstreamMock.body("/v1/chat/completions")
	assertVideoUpstreamBody(t, model.ProtocolOpenAIChatCompletion, captured, "base64", channelModelName)

	state := waitFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIChatCompletion {
		t.Fatalf("state=%+v", state)
	}
	row := loadPersistedRequestLog(t, state.ID)
	if string(row.EffectiveRequestBody) != string(captured) {
		t.Fatalf("effective body mismatch: got=%s want=%s", row.EffectiveRequestBody, captured)
	}
}

func TestAutoProtocolAnthropicUpstreamOpenAIClient(t *testing.T) {
	Clear()
	defer Clear()

	upstreamMock := &protocolTestUpstream{accepted: model.ProtocolAnthropicMessage}
	upstream := upstreamMock.server(t)
	defer upstream.Close()

	suffix := uniqueTestName("auto-anthropic-upstream")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"temperature":0.42}`
	})
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	requestBody := buildVideoClientBody(model.ProtocolOpenAIChatCompletion, groupName, "url", false)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", requestBody, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "ok") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
	}
	if upstreamMock.count("/v1/chat/completions") != 1 ||
		upstreamMock.count("/v1/responses") != 1 ||
		upstreamMock.count("/v1/messages") != 1 {
		t.Fatalf("unexpected protocol attempts: paths=%v", upstreamMock.paths())
	}
	captured := upstreamMock.body("/v1/messages")
	assertVideoUpstreamBody(t, model.ProtocolAnthropicMessage, captured, "url", channelModelName)

	state := waitFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolAnthropicMessage {
		t.Fatalf("state=%+v", state)
	}
}

func TestAutoProtocolFallbackStatuses(t *testing.T) {
	Clear()
	defer Clear()

	cases := []struct {
		name         string
		rejectStatus int
		rejectBody   string
	}{
		{name: "404", rejectStatus: http.StatusNotFound},
		{name: "405", rejectStatus: http.StatusMethodNotAllowed, rejectBody: `{"error":{"message":"method not allowed"}}`},
		{name: "415", rejectStatus: http.StatusUnsupportedMediaType, rejectBody: `{"error":{"message":"unsupported media type"}}`},
		{name: "400 unsupported endpoint", rejectStatus: http.StatusBadRequest, rejectBody: `{"error":{"message":"unsupported endpoint: /v1/chat/completions"}}`},
		{name: "422 unsupported format", rejectStatus: http.StatusUnprocessableEntity, rejectBody: `{"error":{"message":"unsupported format for this endpoint"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstreamMock := &protocolTestUpstream{
				accepted:     model.ProtocolOpenAIResponse,
				rejectStatus: tc.rejectStatus,
				rejectBody:   tc.rejectBody,
			}
			upstream := upstreamMock.server(t)
			defer upstream.Close()

			suffix := uniqueTestName("auto-status")
			groupName := "group-" + suffix
			channelModelName := "model-" + suffix
			_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
			createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
			server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
			defer server.Close()

			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
				fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
			}
			if upstreamMock.count("/v1/chat/completions") != 1 || upstreamMock.count("/v1/responses") != 1 {
				t.Fatalf("expected fallback after incompatibility, paths=%v", upstreamMock.paths())
			}
			state := waitFinishedRequestState(t, groupName)
			if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIResponse {
				t.Fatalf("state=%+v", state)
			}
		})
	}
}

func TestAutoProtocolNonProtocolFailuresDoNotLoop(t *testing.T) {
	Clear()
	defer Clear()

	cases := []struct {
		name       string
		status     int
		rejectBody string
	}{
		{name: "401", status: http.StatusUnauthorized, rejectBody: `{"error":{"message":"invalid api key"}}`},
		{name: "403", status: http.StatusForbidden, rejectBody: `{"error":{"message":"forbidden"}}`},
		{name: "429", status: http.StatusTooManyRequests, rejectBody: `{"error":{"message":"rate limited"}}`},
		{name: "500", status: http.StatusInternalServerError, rejectBody: `{"error":{"message":"upstream boom"}}`},
		{name: "503", status: http.StatusServiceUnavailable, rejectBody: `{"error":{"message":"overloaded"}}`},
		{name: "400 non-protocol", status: http.StatusBadRequest, rejectBody: `{"error":{"message":"invalid model parameter"}}`},
		{name: "422 non-protocol", status: http.StatusUnprocessableEntity, rejectBody: `{"error":{"message":"invalid request payload"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// accepted=0 表示所有协议路径都按 rejectStatus 拒绝, 用于验证非协议失败不会触发三协议轮询。
			upstreamMock := &protocolTestUpstream{accepted: 0, rejectStatus: tc.status, rejectBody: tc.rejectBody}
			upstream := upstreamMock.server(t)
			defer upstream.Close()

			suffix := uniqueTestName("auto-no-loop")
			groupName := "group-" + suffix
			channelModelName := "model-" + suffix
			_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
			createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
				cfg.MaxTotalAttempts = 1
			})
			server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
			defer server.Close()

			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
				fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, respBody)
			}
			if upstreamMock.total() != 1 || upstreamMock.count("/v1/chat/completions") != 1 {
				t.Fatalf("non-protocol failure triggered protocol loop: paths=%v", upstreamMock.paths())
			}
			state := waitFinishedRequestState(t, groupName)
			if state.Status != StatusFailed {
				t.Fatalf("state=%+v", state)
			}
		})
	}
}

func TestAutoProtocolStreamingFallbackBeforeCommit(t *testing.T) {
	Clear()
	defer Clear()

	t.Run("404 then streaming conversion", func(t *testing.T) {
		upstreamMock := &protocolTestUpstream{accepted: model.ProtocolOpenAIResponse, streaming: true}
		upstream := upstreamMock.server(t)
		defer upstream.Close()

		suffix := uniqueTestName("auto-stream-404")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		body := buildVideoClientBody(model.ProtocolOpenAIChatCompletion, groupName, "url", true)
		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "video ok") {
			t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
		}
		if upstreamMock.count("/v1/chat/completions") != 1 || upstreamMock.count("/v1/responses") != 1 {
			t.Fatalf("paths=%v", upstreamMock.paths())
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIResponse {
			t.Fatalf("state=%+v", state)
		}
	})

	t.Run("empty first stream falls back to next protocol", func(t *testing.T) {
		var chatHits, responsesHits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/chat/completions":
				chatHits.Add(1)
				// 错误协议端点以 200 空 SSE 流返回, 首事件前失败仍应可尝试下一协议候选。
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
			case "/v1/responses":
				responsesHits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(testResponsesStreamBody))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer upstream.Close()

		suffix := uniqueTestName("auto-stream-empty")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		body := buildVideoClientBody(model.ProtocolOpenAIChatCompletion, groupName, "url", true)
		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "video ok") {
			t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
		}
		if chatHits.Load() != 1 || responsesHits.Load() != 1 {
			t.Fatalf("hits chat=%d responses=%d", chatHits.Load(), responsesHits.Load())
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIResponse {
			t.Fatalf("state=%+v", state)
		}
	})

	t.Run("stream error event mentioning unsupported endpoint falls back", func(t *testing.T) {
		var chatHits, responsesHits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/chat/completions":
				chatHits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("event: error\ndata: {\"error\":{\"message\":\"unsupported endpoint\",\"type\":\"invalid_request_error\"}}\n\n"))
			case "/v1/responses":
				responsesHits.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(testResponsesStreamBody))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer upstream.Close()

		suffix := uniqueTestName("auto-stream-error-event")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "video ok") {
			t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
		}
		if chatHits.Load() != 1 || responsesHits.Load() != 1 {
			t.Fatalf("hits chat=%d responses=%d", chatHits.Load(), responsesHits.Load())
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIResponse {
			t.Fatalf("state=%+v", state)
		}
	})
}

func TestAutoProtocolConvertedPlainTextBadRequestFallsBack(t *testing.T) {
	Clear()
	defer Clear()

	var mu sync.Mutex
	hits := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/responses":
			// 转换路径上上游返回纯文本 400: 错误信封可能丢失正文, 但仍必须能识别协议不兼容并回退。
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("unsupported endpoint: use /v1/chat/completions"))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported endpoint"}}`))
		}
	}))
	defer upstream.Close()

	suffix := uniqueTestName("auto-plain-400")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/messages",
		fmt.Sprintf(`{"model":%q,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "ok") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
	}
	mu.Lock()
	responsesHits := hits["/v1/responses"]
	chatHits := hits["/v1/chat/completions"]
	mu.Unlock()
	if responsesHits != 1 || chatHits != 1 {
		t.Fatalf("unexpected upstream hits: %v", hits)
	}
	state := waitFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess || state.TargetProtocol != model.ProtocolOpenAIChatCompletion {
		t.Fatalf("state=%+v", state)
	}
}

func TestIsProtocolIncompatibilityError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "http 404",
			err:  &httpclient.Error{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: []byte(`{"error":{"message":"not found"}}`)},
			want: true,
		},
		{name: "http 405", err: &httpclient.Error{StatusCode: http.StatusMethodNotAllowed, Status: "405 Method Not Allowed"}, want: true},
		{name: "http 415", err: &httpclient.Error{StatusCode: http.StatusUnsupportedMediaType, Status: "415 Unsupported Media Type"}, want: true},
		{
			name: "http 400 unsupported endpoint",
			err:  &httpclient.Error{StatusCode: http.StatusBadRequest, Status: "400 Bad Request", Body: []byte(`{"error":{"message":"unsupported endpoint"}}`)},
			want: true,
		},
		{
			name: "http 422 invalid format",
			err:  &httpclient.Error{StatusCode: http.StatusUnprocessableEntity, Status: "422 Unprocessable Entity", Body: []byte(`{"error":{"message":"invalid format for this route"}}`)},
			want: true,
		},
		{name: "http 400 invalid model", err: &httpclient.Error{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"invalid model"}}`)}, want: false},
		{name: "http 400 invalid api key", err: &httpclient.Error{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"invalid api key"}}`)}, want: false},
		{name: "http 400 invalid video_url", err: &httpclient.Error{StatusCode: http.StatusBadRequest, Body: []byte(`{"error":{"message":"invalid video_url content"}}`)}, want: false},
		{name: "http 401", err: &httpclient.Error{StatusCode: http.StatusUnauthorized, Body: []byte(`{"error":{"message":"invalid api key"}}`)}, want: false},
		{name: "http 403", err: &httpclient.Error{StatusCode: http.StatusForbidden}, want: false},
		{name: "http 429", err: &httpclient.Error{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"message":"unsupported endpoint"}}`)}, want: false},
		{name: "http 500", err: &httpclient.Error{StatusCode: http.StatusInternalServerError, Body: []byte(`{"error":{"message":"unsupported endpoint"}}`)}, want: false},
		{name: "http 503", err: &httpclient.Error{StatusCode: http.StatusServiceUnavailable}, want: false},
		{name: "connection eof", err: fmt.Errorf("HTTP request failed: %w", io.ErrUnexpectedEOF), want: true},
		{name: "connection refused", err: errors.New("dial tcp: connection refused"), want: true},
		{name: "timeout", err: errors.New("upstream stream first event timeout"), want: false},
		{name: "context deadline", err: context.DeadlineExceeded, want: false},
		{name: "context canceled", err: context.Canceled, want: false},
		{name: "stream ended before first event", err: errors.New("upstream stream ended before first event"), want: true},
		{name: "unsupported conversion", err: fmt.Errorf("failed: %w", transformer.ErrUnsupportedConversion), want: true},
		{name: "video input error", err: &videoInputError{err: errors.New("invalid video content")}, want: false},
		{name: "video restore error", err: &videoRestoreError{err: errors.New("unable to encode video")}, want: false},
		{name: "response error unsupported protocol", err: &llm.ResponseError{Detail: llm.ErrorDetail{Message: "unsupported protocol"}}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isProtocolIncompatibilityError(tc.err); got != tc.want {
				t.Fatalf("isProtocolIncompatibilityError(%v)=%v want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestBuildOutboundCandidatesOrder(t *testing.T) {
	channel := model.Channel{ChannelConfig: model.ChannelConfig{
		BaseURL:                  "http://127.0.0.1:1",
		OpenAIChatCompletionPath: "/v1/chat/completions",
		OpenAIResponsePath:       "/v1/responses",
		AnthropicMessagePath:     "/v1/messages",
	}}
	key := model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{Name: "default", Key: "secret"}}

	protocolsOf := func(candidates []outboundCandidate) []model.Protocol {
		result := make([]model.Protocol, 0, len(candidates))
		for _, candidate := range candidates {
			result = append(result, candidate.protocol)
		}
		return result
	}
	assertOrder := func(t *testing.T, grantProtocols, want model.Protocol, wantOrder []model.Protocol, wantPass []bool) {
		t.Helper()
		candidates, err := buildOutboundCandidates(channel, model.ChannelGrant{Protocols: grantProtocols}, key, want)
		if err != nil {
			t.Fatalf("buildOutboundCandidates: %v", err)
		}
		gotOrder := protocolsOf(candidates)
		if len(gotOrder) != len(wantOrder) {
			t.Fatalf("order=%v want %v", gotOrder, wantOrder)
		}
		for i := range wantOrder {
			if gotOrder[i] != wantOrder[i] || candidates[i].passthrough != wantPass[i] {
				t.Fatalf("candidate %d = (%v pass=%v), want (%v pass=%v); order=%v",
					i, gotOrder[i], candidates[i].passthrough, wantOrder[i], wantPass[i], gotOrder)
			}
		}
	}

	t.Run("chat only grant chat want", func(t *testing.T) {
		assertOrder(t, model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIChatCompletion,
			[]model.Protocol{model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIResponse, model.ProtocolAnthropicMessage},
			[]bool{true, false, false})
	})
	t.Run("responses grant chat want", func(t *testing.T) {
		assertOrder(t, model.ProtocolOpenAIResponse, model.ProtocolOpenAIChatCompletion,
			[]model.Protocol{model.ProtocolOpenAIResponse, model.ProtocolOpenAIChatCompletion, model.ProtocolAnthropicMessage},
			[]bool{false, true, false})
	})
	t.Run("chats and anthropic grant responses want", func(t *testing.T) {
		assertOrder(t, model.ProtocolOpenAIChatCompletion|model.ProtocolAnthropicMessage, model.ProtocolOpenAIResponse,
			[]model.Protocol{model.ProtocolAnthropicMessage, model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIResponse},
			[]bool{false, false, true})
	})
	t.Run("image only grant rejected", func(t *testing.T) {
		if _, err := buildOutboundCandidates(channel, model.ChannelGrant{Protocols: model.ProtocolOpenAIImage}, key, model.ProtocolOpenAIChatCompletion); err == nil {
			t.Fatalf("image-only grant should not produce chat candidates")
		}
	})
}

func TestAutoProtocolAnthropicClient401FallsBackToOpenAIAndCaches(t *testing.T) {
	Clear()
	defer Clear()

	var mu sync.Mutex
	hits := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/messages":
			// 模拟 OpenAI 专用中转站对 /v1/messages (x-api-key) 返回 401 invalid access token。
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":40100,"message":"invalid access token","error":{"message":"invalid access token","type":"gateway_error"}}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = w.Write([]byte(`{"error":{"message":"responses api is not supported"}}`))
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer upstream-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	suffix := uniqueTestName("auto-anth-401-cache")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix
	allThree := model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage
	channelID, grantID := createTestChannelForServer(t, upstream, channelModelName, allThree, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	reqBody := fmt.Sprintf(`{"model":%q,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, groupName)

	// 第一次请求: /v1/messages (401) -> /v1/responses (501) -> /v1/chat/completions (200)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/messages", reqBody, nil)
	if err != nil {
		t.Fatalf("first request: %v", err)
	}
	body1, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body1), "ok") {
		t.Fatalf("first request status=%d body=%s", resp.StatusCode, body1)
	}
	mu.Lock()
	if hits["/v1/messages"] != 1 || hits["/v1/responses"] != 1 || hits["/v1/chat/completions"] != 1 {
		t.Fatalf("first request hits=%v", hits)
	}
	mu.Unlock()

	// 第二次请求: 命中协议学习缓存, 跳过已知不兼容的 /v1/messages 与 /v1/responses, 直接转换到 /v1/chat/completions。
	resp2, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/messages", reqBody, nil)
	if err != nil {
		t.Fatalf("second request: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !strings.Contains(string(body2), "ok") {
		t.Fatalf("second request status=%d body=%s", resp2.StatusCode, body2)
	}
	mu.Lock()
	if hits["/v1/messages"] != 1 || hits["/v1/responses"] != 1 || hits["/v1/chat/completions"] != 2 {
		t.Fatalf("second request should use learned cache without retrying failed endpoints, hits=%v", hits)
	}
	mu.Unlock()

	// 重置该渠道缓存后重新探测
	ResetChannelProtocolCompat(channelID)
	resp3, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/messages", reqBody, nil)
	if err != nil {
		t.Fatalf("third request: %v", err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("third request status=%d", resp3.StatusCode)
	}
	mu.Lock()
	if hits["/v1/messages"] != 2 || hits["/v1/chat/completions"] != 3 {
		t.Fatalf("after reset expected fresh probe, hits=%v", hits)
	}
	mu.Unlock()
}

func TestAutoProtocolAllNineClientUpstreamPairs(t *testing.T) {
	Clear()
	defer Clear()

	protocols := []struct {
		name  string
		proto model.Protocol
		path  string
		body  func(modelName string, stream bool) string
	}{
		{
			name:  "chat",
			proto: model.ProtocolOpenAIChatCompletion,
			path:  "/v1/chat/completions",
			body: func(m string, stream bool) string {
				return fmt.Sprintf(`{"model":%q,"stream":%v,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, m, stream)
			},
		},
		{
			name:  "responses",
			proto: model.ProtocolOpenAIResponse,
			path:  "/v1/responses",
			body: func(m string, stream bool) string {
				return fmt.Sprintf(`{"model":%q,"stream":%v,"max_output_tokens":16,"input":"hi"}`, m, stream)
			},
		},
		{
			name:  "anthropic",
			proto: model.ProtocolAnthropicMessage,
			path:  "/v1/messages",
			body: func(m string, stream bool) string {
				return fmt.Sprintf(`{"model":%q,"stream":%v,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, m, stream)
			},
		},
	}

	for _, clientP := range protocols {
		for _, upstreamP := range protocols {
			for _, stream := range []bool{false, true} {
				caseName := fmt.Sprintf("%s_to_%s_stream_%v", clientP.name, upstreamP.name, stream)
				t.Run(caseName, func(t *testing.T) {
					Clear()
					upstreamMock := &protocolTestUpstream{accepted: upstreamP.proto, streaming: stream}
					upstream := upstreamMock.server(t)
					defer upstream.Close()

					suffix := uniqueTestName("matrix-" + caseName)
					groupName := "group-" + suffix
					channelModelName := "model-" + suffix
					_, grantID := createTestChannelForServer(t, upstream, channelModelName, upstreamP.proto, nil)
					createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
					server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
					defer server.Close()

					resp, err := doJSONRequestForTest(http.MethodPost, server.URL+clientP.path, clientP.body(groupName, stream), nil)
					if err != nil {
						t.Fatalf("request failed: %v", err)
					}
					respBody, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "ok") {
						t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
					}
					if upstreamMock.count(upstreamP.path) != 1 {
						t.Fatalf("expected upstream hit on %s, got paths=%v", upstreamP.path, upstreamMock.paths())
					}
				})
			}
		}
	}
}
