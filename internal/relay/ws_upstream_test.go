package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm/httpclient"
)

// newWSRawUpstreamEnv 启动不拦截 WS 升级探测的假上游, 并把 WS 客户端接到 HandleWSResponse。
func newWSRawUpstreamEnv(t *testing.T, upstreamHandler http.HandlerFunc, configureChannel func(*model.ChannelDetail)) *wsTestEnv {
	t.Helper()
	ensureWSTestDB(t)
	upstream := httptest.NewServer(upstreamHandler)
	t.Cleanup(upstream.Close)

	suffix := uniqueTestName("wsraw")
	groupName := "wsraw-group-" + suffix
	channelModel := "wsraw-model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModel, model.ProtocolOpenAIResponse, configureChannel)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)

	apiKey := &model.APIKey{
		Name:    "wsraw-key-" + suffix,
		APIKey:  "sk-wsraw-" + suffix,
		Enabled: true,
	}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create ws raw api key: %v", err)
	}

	engine := gin.New()
	handlerDone := make(chan struct{})
	engine.GET("/v1/responses", middleware.APIKeyAuth(), func(c *gin.Context) {
		defer close(handlerDone)
		HandleWSResponse(c)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/responses"
	headers := http.Header{
		"Authorization":  {"Bearer " + apiKey.APIKey},
		"User-Agent":     {"ws-raw-client/1.0"},
		"X-Client-Trace": {"trace-123"},
		"Originator":     {"ws-raw-test"},
	}
	client, resp, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("ws raw dial: %v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	client.SetReadLimit(wsClientReadLimit)

	env := &wsTestEnv{
		t:            t,
		groupName:    groupName,
		channelModel: channelModel,
		apiKey:       apiKey,
		server:       server,
		wsURL:        wsURL,
		client:       client,
		handlerDone:  handlerDone,
	}
	t.Cleanup(func() {
		_ = client.CloseNow()
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Errorf("HandleWSResponse did not return after client closed")
		}
	})
	return env
}

// writeTestWSMessage 以带超时的上下文向上游测试 WS 连接写入一条文本消息。
func writeTestWSMessage(conn *websocket.Conn, payload string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, []byte(payload))
}

func TestBuildUpstreamWSURLPreservesSchemePathAndQuery(t *testing.T) {
	request := &httpclient.Request{
		URL:   "http://upstream.example/base/v1/responses",
		Query: url.Values{"api-version": []string{"2"}, "tenant": []string{"t1"}},
	}
	got, err := buildUpstreamWSURL(request)
	if err != nil {
		t.Fatalf("buildUpstreamWSURL: %v", err)
	}
	if got != "ws://upstream.example/base/v1/responses?api-version=2&tenant=t1" {
		t.Fatalf("WS URL = %q", got)
	}
	httpsURL, err := buildUpstreamWSURL(&httpclient.Request{URL: "https://upstream.example/custom/responses?api-version=1"})
	if err != nil || httpsURL != "wss://upstream.example/custom/responses?api-version=1" {
		t.Fatalf("HTTPS WS URL = %q err=%v", httpsURL, err)
	}
	alreadyWS, err := buildUpstreamWSURL(&httpclient.Request{URL: "ws://upstream.example/responses"})
	if err != nil || alreadyWS != "ws://upstream.example/responses" {
		t.Fatalf("already WS URL = %q err=%v", alreadyWS, err)
	}
	if _, err := buildUpstreamWSURL(&httpclient.Request{URL: "ftp://upstream.example/responses"}); err == nil {
		t.Fatalf("unsupported scheme should fail")
	}
}

func TestBuildUpstreamWSPayloadForcesProtocolFields(t *testing.T) {
	payload, err := buildUpstreamWSPayload([]byte(`{"model":"up-model","stream":false,"generate":true,"background":true,"type":"wrong","temperature":0.3,"x_extra":{"a":1}}`))
	if err != nil {
		t.Fatalf("buildUpstreamWSPayload: %v", err)
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(payload, &parsed); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if string(parsed["type"]) != `"response.create"` || string(parsed["stream"]) != "true" {
		t.Fatalf("WS envelope = %s", payload)
	}
	for _, removed := range []string{"generate", "background"} {
		if _, ok := parsed[removed]; ok {
			t.Fatalf("%s should be removed: %s", removed, payload)
		}
	}
	if string(parsed["temperature"]) != "0.3" || string(parsed["model"]) != `"up-model"` ||
		!strings.Contains(string(parsed["x_extra"]), `"a":1`) {
		t.Fatalf("payload fields lost: %s", payload)
	}
}

func TestShouldMarkWSUnsupported(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		if !shouldMarkWSUnsupported(&http.Response{StatusCode: status}, nil) {
			t.Fatalf("status %d should be unsupported", status)
		}
	}
	if !shouldMarkWSUnsupported(nil, fmt.Errorf("expected handshake response status code 101 but got 404")) {
		t.Fatalf("404 dial error should be unsupported")
	}
	if shouldMarkWSUnsupported(&http.Response{StatusCode: http.StatusInternalServerError}, fmt.Errorf("boom")) {
		t.Fatalf("500 should not be treated as unsupported")
	}
}

// waitTestWSClose 阻塞读取上游测试 WS 连接直到对端关闭或超时。
func waitTestWSClose(conn *websocket.Conn, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return err
		}
	}
}

func TestWSClientRoutesTurnToUpstreamWebSocket(t *testing.T) {
	ensureWSTestDB(t)
	var wsConnections atomic.Int32
	var httpPosts atomic.Int32
	wsMessageCh := make(chan []byte, 1)
	wsHeadersCh := make(chan http.Header, 1)
	wsURICh := make(chan string, 1)
	upstreamEvents := []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_up_1","object":"response","status":"in_progress","model":"upstream-model","output":[],"x_response_extra":{"nested":[1,2,3]}},"x_event_extra":"created-extra"}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hello ","x_delta_extra":true}`,
		`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"世界","x_delta_extra":"unicode"}`,
		`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_up_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Hello 世界","x_part":1}],"x_item":true}],"usage":{"input_tokens":5,"output_tokens":4,"total_tokens":9},"x_response_extra":"completed-extra"}}`,
	}
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			wsConnections.Add(1)
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer conn.CloseNow()
			readCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			_, data, err := conn.Read(readCtx)
			cancel()
			if err != nil {
				return
			}
			wsMessageCh <- data
			wsHeadersCh <- r.Header.Clone()
			wsURICh <- r.URL.RequestURI()
			for _, event := range upstreamEvents {
				if err := writeTestWSMessage(conn, event); err != nil {
					return
				}
			}
			_ = waitTestWSClose(conn, 5*time.Second)
			return
		}
		httpPosts.Add(1)
		http.Error(w, "unexpected HTTP request", http.StatusInternalServerError)
	})
	env := newWSRawUpstreamEnv(t, upstream, func(detail *model.ChannelDetail) {
		detail.OpenAIResponsePath = "/custom/responses?api-version=1"
		detail.ParamOverride = `{"temperature":0.25,"type":"wrong","background":true,"generate":false,"model":"evil"}`
		detail.CustomHeader = []model.CustomHeader{
			{HeaderKey: "X-Channel-Header", HeaderValue: "channel-value"},
			{HeaderKey: "X-Trace-Copy", HeaderValue: "{client_header:x-client-trace}"},
		}
	})

	payload := fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}],"x_client_extra":{"a":[1,2]},"generate":true,"stream":false}`, env.groupName)
	env.writeText(t, payload)
	events, raws := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != len(upstreamEvents) {
		t.Fatalf("events = %d, want %d: %+v", len(events), len(upstreamEvents), events)
	}
	for i, want := range upstreamEvents {
		if string(raws[i]) != want {
			t.Fatalf("frame %d = %s, want exact upstream payload %s", i, string(raws[i]), want)
		}
	}
	if events[2]["delta"] != "Hello " || events[2]["x_delta_extra"] != true {
		t.Fatalf("delta event = %+v", events[2])
	}
	if createdResp := events[0]["response"].(map[string]any); events[0]["x_event_extra"] != "created-extra" || createdResp["x_response_extra"] == nil {
		t.Fatalf("created event lost unknown fields: %+v", events[0])
	}
	if completedResp := events[4]["response"].(map[string]any); completedResp["x_response_extra"] != "completed-extra" {
		t.Fatalf("completed event lost unknown fields: %+v", events[4])
	}

	var wsMessage []byte
	select {
	case wsMessage = <-wsMessageCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("upstream did not receive WS message")
	}
	var upstreamBody map[string]json.RawMessage
	if err := json.Unmarshal(wsMessage, &upstreamBody); err != nil {
		t.Fatalf("decode upstream WS message %q: %v", wsMessage, err)
	}
	if string(upstreamBody["type"]) != `"response.create"` || string(upstreamBody["stream"]) != "true" {
		t.Fatalf("upstream WS envelope = type:%s stream:%s", upstreamBody["type"], upstreamBody["stream"])
	}
	if _, ok := upstreamBody["generate"]; ok {
		t.Fatalf("client WS-only field generate forwarded: %s", wsMessage)
	}
	if _, ok := upstreamBody["background"]; ok {
		t.Fatalf("background field should be removed for upstream WS: %s", wsMessage)
	}
	var upstreamModel string
	if err := json.Unmarshal(upstreamBody["model"], &upstreamModel); err != nil || upstreamModel != env.channelModel {
		t.Fatalf("upstream WS model = %q err=%v, want %q", upstreamModel, err, env.channelModel)
	}
	if string(upstreamBody["temperature"]) != "0.25" {
		t.Fatalf("ParamOverride temperature missing: %s", wsMessage)
	}
	if !strings.Contains(string(upstreamBody["x_client_extra"]), `[1,2]`) {
		t.Fatalf("client unknown field lost on WS payload: %s", wsMessage)
	}

	select {
	case headers := <-wsHeadersCh:
		if got := headers.Get("Authorization"); got != "Bearer upstream-secret" {
			t.Fatalf("upstream WS Authorization = %q", got)
		}
		if got := headers.Get("X-Channel-Header"); got != "channel-value" {
			t.Fatalf("upstream WS custom header = %q", got)
		}
		if got := headers.Get("X-Trace-Copy"); got != "trace-123" {
			t.Fatalf("upstream WS client-header placeholder = %q", got)
		}
		if got := headers.Get("User-Agent"); got != "ws-raw-client/1.0" {
			t.Fatalf("upstream WS User-Agent = %q", got)
		}
		if got := headers.Get("Originator"); got != "ws-raw-test" {
			t.Fatalf("upstream WS Originator = %q", got)
		}
		if got := headers.Get("OpenAI-Beta"); got != wsUpstreamBetaValue {
			t.Fatalf("upstream WS OpenAI-Beta = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("upstream WS headers missing")
	}
	select {
	case uri := <-wsURICh:
		if uri != "/custom/responses?api-version=1" {
			t.Fatalf("upstream WS URI = %q, want query preserved", uri)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("upstream WS URI missing")
	}
	if wsConnections.Load() != 1 || httpPosts.Load() != 0 {
		t.Fatalf("transport counts ws=%d http=%d, want 1/0", wsConnections.Load(), httpPosts.Load())
	}

	state := waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
	if state.Protocol != model.ProtocolOpenAIResponse || state.TargetProtocol != model.ProtocolOpenAIResponse ||
		state.TargetModel != env.channelModel || state.APIKeyName != env.apiKey.Name {
		t.Fatalf("request state target metadata = %+v", state)
	}
	if state.Usage.PromptTokens != 5 || state.Usage.CompletionTokens != 4 {
		t.Fatalf("request state usage = %+v, want 5/4", state.Usage)
	}
	if !strings.Contains(state.effectiveRequestBody, `"type":"response.create"`) ||
		!strings.HasPrefix(state.effectiveRequestURL, "ws://") {
		t.Fatalf("effective request snapshot not WS: url=%q body=%s", state.effectiveRequestURL, state.effectiveRequestBody)
	}
	if !strings.Contains(state.upstreamResponseBody, `"x_response_extra"`) {
		t.Fatalf("upstream raw response capture missing unknown fields: %s", state.upstreamResponseBody)
	}
}

func TestWSUpstreamStreamsDeltasPromptly(t *testing.T) {
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_prompt_up","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	delta := `{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"prompt"}`
	completed := `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_prompt_up","object":"response","status":"completed","model":"upstream-model","output":[]}}`
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()

	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWSUpgradeRequest(r) {
			http.Error(w, "unexpected HTTP request", http.StatusInternalServerError)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		readCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		_, _, err = conn.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		if err := writeTestWSMessage(conn, created); err != nil {
			return
		}
		if err := writeTestWSMessage(conn, delta); err != nil {
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			return
		}
		if err := writeTestWSMessage(conn, completed); err != nil {
			return
		}
		_ = waitTestWSClose(conn, 5*time.Second)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)
	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	first, _, err := env.readEvent(2 * time.Second)
	if err != nil || first["type"] != "response.created" {
		t.Fatalf("first event=%+v err=%v", first, err)
	}
	second, _, err := env.readEvent(2 * time.Second)
	if err != nil {
		t.Fatalf("read delta before upstream completed: %v", err)
	}
	if second["type"] != "response.output_text.delta" || second["delta"] != "prompt" {
		t.Fatalf("delta event = %+v", second)
	}
	releaseFn()
	third, _, err := env.readEvent(3 * time.Second)
	if err != nil || third["type"] != "response.completed" {
		t.Fatalf("completed event=%+v err=%v", third, err)
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
}

func TestWSUpstreamDialFailureFallsBackToHTTP(t *testing.T) {
	ensureWSTestDB(t)
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_fb_dial","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_fb_dial","object":"response","status":"completed","model":"upstream-model","output":[]}}`
	var wsAttempts atomic.Int32
	var httpRequests atomic.Int32
	httpBodies := make(chan []byte, 4)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			wsAttempts.Add(1)
			http.Error(w, "websocket not supported", http.StatusMethodNotAllowed)
			return
		}
		httpRequests.Add(1)
		body, _ := io.ReadAll(r.Body)
		httpBodies <- body
		writeWSSSEEvents(w, created, completed)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, responseCreatePayload(env.groupName, "first"))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["type"] != "response.completed" {
		t.Fatalf("fallback turn events = %+v", events)
	}
	if wsAttempts.Load() != 1 || httpRequests.Load() != 1 {
		t.Fatalf("first turn counts ws=%d http=%d, want 1/1", wsAttempts.Load(), httpRequests.Load())
	}
	select {
	case body := <-httpBodies:
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("decode fallback body: %v", err)
		}
		var modelName string
		_ = json.Unmarshal(parsed["model"], &modelName)
		if modelName != env.channelModel || string(parsed["stream"]) != "true" {
			t.Fatalf("fallback HTTP body = %s", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("fallback HTTP body missing")
	}

	// 明确不支持 WS 的渠道进入长暂停, 后续回合直接走 HTTP, 不再发起握手探测。
	env.writeText(t, responseCreatePayload(env.groupName, "second"))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["type"] != "response.completed" {
		t.Fatalf("second fallback turn events = %+v", events)
	}
	if wsAttempts.Load() != 1 || httpRequests.Load() != 2 {
		t.Fatalf("second turn counts ws=%d http=%d, want 1/2", wsAttempts.Load(), httpRequests.Load())
	}
}

func TestWSUpstreamClosesBeforeFirstEventFallsBackToHTTP(t *testing.T) {
	ensureWSTestDB(t)
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_fb_close","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_fb_close","object":"response","status":"completed","model":"upstream-model","output":[]}}`
	var wsAttempts atomic.Int32
	var httpRequests atomic.Int32
	wsMessages := make(chan []byte, 1)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			wsAttempts.Add(1)
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			_, data, err := conn.Read(readCtx)
			cancel()
			if err == nil {
				wsMessages <- data
			}
			_ = conn.CloseNow()
			return
		}
		httpRequests.Add(1)
		_, _ = io.ReadAll(r.Body)
		writeWSSSEEvents(w, created, completed)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, responseCreatePayload(env.groupName, "first"))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["type"] != "response.completed" {
		t.Fatalf("close-before-event fallback events = %+v", events)
	}
	if wsAttempts.Load() != 1 || httpRequests.Load() != 1 {
		t.Fatalf("close-before-event counts ws=%d http=%d, want 1/1", wsAttempts.Load(), httpRequests.Load())
	}
	select {
	case message := <-wsMessages:
		if !strings.Contains(string(message), `"type":"response.create"`) ||
			!strings.Contains(string(message), env.channelModel) {
			t.Fatalf("WS message = %s", message)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("upstream WS did not receive request before closing")
	}

	// 瞬态失败进入短退避, 下一回合不再尝试 WS。
	env.writeText(t, responseCreatePayload(env.groupName, "second"))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["type"] != "response.completed" {
		t.Fatalf("second fallback turn events = %+v", events)
	}
	if wsAttempts.Load() != 1 || httpRequests.Load() != 2 {
		t.Fatalf("second turn counts ws=%d http=%d, want 1/2", wsAttempts.Load(), httpRequests.Load())
	}
}

func TestWSUpstreamHealthBackoff(t *testing.T) {
	resetWSUpstreamHealth()
	t.Cleanup(resetWSUpstreamHealth)
	remaining := func(channelID int) time.Duration {
		wsUpstreamHealth.Lock()
		defer wsUpstreamHealth.Unlock()
		return time.Until(wsUpstreamHealth.channels[channelID].skipUntil)
	}
	if !wsUpstreamAvailable(1) {
		t.Fatalf("fresh channel should be WS available")
	}
	recordWSUpstreamFailure(1, false)
	if wsUpstreamAvailable(1) {
		t.Fatalf("transient failure should pause WS")
	}
	if got := remaining(1); got < wsHealthBackoffBase-5*time.Second || got > wsHealthBackoffBase+5*time.Second {
		t.Fatalf("first failure backoff = %s, want ~%s", got, wsHealthBackoffBase)
	}
	recordWSUpstreamFailure(1, false)
	if got := remaining(1); got < 2*wsHealthBackoffBase-5*time.Second || got > 2*wsHealthBackoffBase+5*time.Second {
		t.Fatalf("second failure backoff = %s, want ~%s", got, 2*wsHealthBackoffBase)
	}
	recordWSUpstreamFailure(1, false)
	if got := remaining(1); got < wsHealthBackoffMax-5*time.Second || got > wsHealthBackoffMax+5*time.Second {
		t.Fatalf("third failure backoff = %s, want ~%s", got, wsHealthBackoffMax)
	}
	if wsFailureBackoff(1) != wsHealthBackoffBase || wsFailureBackoff(2) != 2*wsHealthBackoffBase ||
		wsFailureBackoff(99) != wsHealthBackoffMax {
		t.Fatalf("unexpected backoff schedule")
	}

	// 明确不支持的 30 分钟暂停不能被同时发生的普通失败缩短, 也不能被其他连接的成功清掉。
	recordWSUpstreamFailure(2, true)
	if got := remaining(2); got < wsUnsupportedRecheck-time.Minute {
		t.Fatalf("unsupported pause = %s, want ~%s", got, wsUnsupportedRecheck)
	}
	recordWSUpstreamFailure(2, false)
	if got := remaining(2); got < wsUnsupportedRecheck-time.Minute {
		t.Fatalf("ordinary failure shortened unsupported pause to %s", got)
	}
	recordWSUpstreamSuccess(2)
	if got := remaining(2); got < wsUnsupportedRecheck-time.Minute {
		t.Fatalf("success while paused shortened unsupported pause to %s", got)
	}
	// 不在暂停期的成功会清空健康记录。
	recordWSUpstreamSuccess(3)
	if !wsUpstreamAvailable(3) {
		t.Fatalf("channel without pause must stay WS available")
	}
	wsUpstreamHealth.Lock()
	wsUpstreamHealth.channels[3] = wsUpstreamChannelHealth{failures: 2, skipUntil: time.Now().Add(-time.Second)}
	wsUpstreamHealth.Unlock()
	recordWSUpstreamSuccess(3)
	wsUpstreamHealth.Lock()
	_, exists := wsUpstreamHealth.channels[3]
	wsUpstreamHealth.Unlock()
	if exists {
		t.Fatalf("successful turn should clear expired health record")
	}
}

func TestWSUpstreamErrorEventBeforeOutputPropagatesError(t *testing.T) {
	ensureWSTestDB(t)
	var wsAttempts atomic.Int32
	var httpRequests atomic.Int32
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			wsAttempts.Add(1)
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer conn.CloseNow()
			readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			_, _, err = conn.Read(readCtx)
			cancel()
			if err == nil {
				_ = writeTestWSMessage(conn, `{"type":"error","status":400,"error":{"code":"previous_response_not_found","type":"invalid_request_error","message":"ws upstream rejected"}}`)
			}
			_ = waitTestWSClose(conn, 3*time.Second)
			return
		}
		httpRequests.Add(1)
		http.Error(w, "unexpected HTTP request", http.StatusInternalServerError)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_ws_missing","input":"hi"}`, env.groupName))
	event, _, err := env.readEvent(5 * time.Second)
	if err != nil {
		t.Fatalf("read WS protocol error event: %v", err)
	}
	if event["type"] != "error" || event["status"] != float64(http.StatusConflict) {
		t.Fatalf("WS protocol error event = %+v", event)
	}
	detail := mustErrorDetail(t, event)
	if detail["code"] != "previous_response_not_found" {
		t.Fatalf("WS protocol error detail = %+v", detail)
	}
	if wsAttempts.Load() != 1 || httpRequests.Load() != 0 {
		t.Fatalf("WS protocol error counts ws=%d http=%d, want 1/0", wsAttempts.Load(), httpRequests.Load())
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusFailed })
}

func TestWSChannelModeOffUsesHTTP(t *testing.T) {
	ensureWSTestDB(t)
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_off","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_off","object":"response","status":"completed","model":"upstream-model","output":[]}}`
	var wsAttempts atomic.Int32
	var httpRequests atomic.Int32
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			wsAttempts.Add(1)
			http.Error(w, "websocket not supported", http.StatusMethodNotAllowed)
			return
		}
		httpRequests.Add(1)
		_, _ = io.ReadAll(r.Body)
		writeWSSSEEvents(w, created, completed)
	})
	env := newWSRawUpstreamEnv(t, upstream, func(detail *model.ChannelDetail) {
		detail.WSMode = model.ChannelWSModeOff
	})

	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["type"] != "response.completed" {
		t.Fatalf("ws_mode off events = %+v", events)
	}
	if wsAttempts.Load() != 0 || httpRequests.Load() != 1 {
		t.Fatalf("ws_mode off counts ws=%d http=%d, want 0/1", wsAttempts.Load(), httpRequests.Load())
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
}

func TestWSUpstreamInterruptCancelsAndNextTurnSucceeds(t *testing.T) {
	ensureWSTestDB(t)
	created1 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_int_1","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	delta1 := `{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"partial"}`
	created2 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_int_2","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed2 := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_int_2","object":"response","status":"completed","model":"upstream-model","output":[]}}`
	var connections atomic.Int32
	firstCanceled := make(chan struct{})
	var firstCancelOnce sync.Once
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWSUpgradeRequest(r) {
			http.Error(w, "unexpected HTTP request", http.StatusInternalServerError)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, _, err = conn.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		if connections.Add(1) == 1 {
			if err := writeTestWSMessage(conn, created1); err != nil {
				return
			}
			if err := writeTestWSMessage(conn, delta1); err != nil {
				return
			}
			_ = waitTestWSClose(conn, 5*time.Second)
			firstCancelOnce.Do(func() { close(firstCanceled) })
			return
		}
		for _, event := range []string{created2, completed2} {
			if err := writeTestWSMessage(conn, event); err != nil {
				return
			}
		}
		_ = waitTestWSClose(conn, 5*time.Second)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, responseCreatePayload(env.groupName, "first"))
	first, _, err := env.readEvent(2 * time.Second)
	if err != nil || first["type"] != "response.created" {
		t.Fatalf("first created event=%+v err=%v", first, err)
	}
	delta, _, err := env.readEvent(2 * time.Second)
	if err != nil || delta["type"] != "response.output_text.delta" {
		t.Fatalf("first delta event=%+v err=%v", delta, err)
	}
	env.writeText(t, `{"type":"response.interrupt"}`)
	select {
	case <-firstCanceled:
	case <-time.After(3 * time.Second):
		t.Fatalf("interrupt did not close upstream WS connection")
	}
	env.writeText(t, responseCreatePayload(env.groupName, "second"))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[0]["type"] != "response.created" || events[1]["type"] != "response.completed" {
		t.Fatalf("second turn events = %+v", events)
	}
	if resp := events[1]["response"].(map[string]any); resp["id"] != "resp_int_2" {
		t.Fatalf("second turn response = %+v", resp)
	}
	if connections.Load() != 2 {
		t.Fatalf("upstream WS connections = %d, want 2", connections.Load())
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusCanceled })
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
}

func TestWSUpstreamClientDisconnectClosesConnection(t *testing.T) {
	ensureWSTestDB(t)
	started := make(chan struct{})
	closed := make(chan struct{})
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_disc","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	delta := `{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"partial"}`
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWSUpgradeRequest(r) {
			http.Error(w, "unexpected HTTP request", http.StatusInternalServerError)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_, _, err = conn.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		if err := writeTestWSMessage(conn, created); err != nil {
			return
		}
		if err := writeTestWSMessage(conn, delta); err != nil {
			return
		}
		close(started)
		_ = waitTestWSClose(conn, 5*time.Second)
		close(closed)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	if first, _, err := env.readEvent(2 * time.Second); err != nil || first["type"] != "response.created" {
		t.Fatalf("created event=%+v err=%v", first, err)
	}
	if deltaEvent, _, err := env.readEvent(2 * time.Second); err != nil || deltaEvent["type"] != "response.output_text.delta" {
		t.Fatalf("delta event=%+v err=%v", deltaEvent, err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("upstream WS turn did not start")
	}
	_ = env.client.CloseNow()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatalf("client disconnect did not close upstream WS connection")
	}
	select {
	case <-env.handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("HandleWSResponse did not exit after client disconnect")
	}
	state := waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusCanceled })
	if state.Error == "" {
		t.Fatalf("canceled request state missing error: %+v", state)
	}
}
