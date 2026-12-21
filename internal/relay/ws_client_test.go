package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

type capturedWSUpstreamRequest struct {
	method  string
	path    string
	headers http.Header
	body    []byte
}

type wsTestEnv struct {
	t            *testing.T
	groupName    string
	channelModel string
	apiKey       *model.APIKey
	server       *httptest.Server
	wsURL        string
	client       *websocket.Conn
	handlerDone  chan struct{}
}

var (
	wsTestDBMu  sync.Mutex
	wsTestDBDir string
)

// ensureWSTestDB 保证 WS 测试可用的数据库连接。同包内其他测试可能已经关闭 TestMain 的共享库,
// 此时在独立的临时目录中重建一份测试库并刷新缓存; 共享库仍健康时直接复用。
func ensureWSTestDB(t *testing.T) {
	t.Helper()
	wsTestDBMu.Lock()
	defer wsTestDBMu.Unlock()
	if conn := db.GetDB(); conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		var one int
		err := conn.WithContext(ctx).Raw("SELECT 1").Scan(&one).Error
		cancel()
		if err == nil {
			return
		}
		if sqlDB, dbErr := conn.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	}
	if wsTestDBDir == "" {
		dir, err := os.MkdirTemp("", "octopus-relay-ws-test-*")
		if err != nil {
			t.Fatalf("create ws test temp dir: %v", err)
		}
		wsTestDBDir = dir
	}
	if err := db.InitDB("sqlite", filepath.Join(wsTestDBDir, "test.db"), false); err != nil {
		t.Fatalf("init ws test db: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("init ws test cache: %v", err)
	}
}

// writeWSSSEEvents 以 text/event-stream 写出若干 Responses SSE 事件, 每写一条都刷新。
func writeWSSSEEvents(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, event := range events {
		_, _ = io.WriteString(w, "data: "+event+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// isWSUpgradeRequest 判断请求是否是一次 WebSocket 握手升级请求。
func isWSUpgradeRequest(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") ||
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

// httpOnlyUpstreamHandler 模拟只支持 HTTP SSE 的假上游: 收到 WS 升级探测直接返回 405,
// 测试处理器仍只会看到真实 POST 请求, 同时验证 WS 不可用时自动回退 HTTP。
func httpOnlyUpstreamHandler(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			http.Error(w, "websocket not supported", http.StatusMethodNotAllowed)
			return
		}
		handler(w, r)
	}
}

// newWSTestEnv 启动假上游, 并通过真实 APIKeyAuth 中间件把 WS 客户端接到 HandleWSResponse。
func newWSTestEnv(t *testing.T, upstreamHandler http.HandlerFunc, configureKey func(*model.APIKey)) *wsTestEnv {
	t.Helper()
	ensureWSTestDB(t)
	upstream := httptest.NewServer(httpOnlyUpstreamHandler(upstreamHandler))
	t.Cleanup(upstream.Close)

	suffix := uniqueTestName("ws")
	groupName := "ws-group-" + suffix
	channelModel := "ws-model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModel, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)

	apiKey := &model.APIKey{
		Name:    "ws-key-" + suffix,
		APIKey:  "sk-ws-" + suffix,
		Enabled: true,
	}
	if configureKey != nil {
		configureKey(apiKey)
	}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create ws api key: %v", err)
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
		"Authorization": {"Bearer " + apiKey.APIKey},
		"User-Agent":    {"ws-test-client/1.0"},
		"Originator":    {"ws-test"},
	}
	client, resp, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("ws dial: %v", err)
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

func (e *wsTestEnv) writeText(t *testing.T, payload string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.client.Write(ctx, websocket.MessageText, []byte(payload)); err != nil {
		t.Fatalf("ws write: %v", err)
	}
}

func (e *wsTestEnv) readRaw(timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, data, err := e.client.Read(ctx)
	return data, err
}

func (e *wsTestEnv) readEvent(timeout time.Duration) (map[string]any, []byte, error) {
	data, err := e.readRaw(timeout)
	if err != nil {
		return nil, nil, err
	}
	var event map[string]any
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, data, fmt.Errorf("non-JSON ws frame %q: %w", data, err)
	}
	return event, data, nil
}

func (e *wsTestEnv) readUntilTerminal(t *testing.T, timeout time.Duration) ([]map[string]any, [][]byte) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var events []map[string]any
	var raws [][]byte
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out waiting for terminal ws event, got %d events", len(events))
		}
		event, raw, err := e.readEvent(remaining)
		if err != nil {
			t.Fatalf("read ws event: %v (got %d events)", err, len(events))
		}
		events = append(events, event)
		raws = append(raws, raw)
		switch event["type"] {
		case "response.completed", "response.failed", "response.incomplete", "response.cancelled", "error":
			return events, raws
		}
	}
}

func responseCreatePayload(groupName, input string) string {
	return fmt.Sprintf(`{"type":"response.create","model":%q,"input":%q}`, groupName, input)
}

// waitWSRequestState 通过状态流等待指定模型的最新请求状态满足条件。
func waitWSRequestState(t *testing.T, modelName string, match func(RequestState) bool) RequestState {
	t.Helper()
	snapshot, stream := OpenRequestStream()
	defer CloseRequestStream(stream)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for _, state := range snapshot {
		if state.Model == modelName && match(state) {
			return state
		}
	}
	for {
		select {
		case state, ok := <-stream:
			if !ok {
				t.Fatalf("request state stream closed while waiting for model %q", modelName)
			}
			if state.Model == modelName && match(state) {
				return state
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for request state model=%q", modelName)
		}
	}
}

func mustErrorDetail(t *testing.T, event map[string]any) map[string]any {
	t.Helper()
	if event["type"] != "error" {
		t.Fatalf("expected error event, got %+v", event)
	}
	detail, ok := event["error"].(map[string]any)
	if !ok {
		t.Fatalf("error event missing error object: %+v", event)
	}
	return detail
}

func TestWSResponseCreateStreamsSSEInOrder(t *testing.T) {
	capturedCh := make(chan capturedWSUpstreamRequest, 1)
	upstreamEvents := []string{
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_ws_1","object":"response","status":"in_progress","model":"upstream-model","output":[],"x_response_extra":{"nested":[1,2,3]}},"x_event_extra":"created-extra"}`,
		`{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"Hello ","x_delta_extra":true}`,
		`{"type":"response.output_text.delta","sequence_number":2,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"世界","x_delta_extra":"unicode"}`,
		`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_ws_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Hello 世界"}]}],"usage":{"input_tokens":5,"output_tokens":4,"total_tokens":9},"x_response_extra":"completed-extra"}}`,
	}
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capturedCh <- capturedWSUpstreamRequest{
			method:  r.Method,
			path:    r.URL.Path,
			headers: r.Header.Clone(),
			body:    body,
		}
		writeWSSSEEvents(w, upstreamEvents...)
	}), nil)

	payload := fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}],"previous_response_id":"resp_prev","x_client_extra":{"a":[1,2]},"generate":true,"stream":false}`, env.groupName)
	env.writeText(t, payload)

	events, raws := env.readUntilTerminal(t, 5*time.Second)
	wantTypes := []string{"response.created", "response.output_text.delta", "response.output_text.delta", "response.completed"}
	if len(events) != len(wantTypes) {
		t.Fatalf("events = %d, want %d: %+v", len(events), len(wantTypes), events)
	}
	for i, want := range wantTypes {
		if events[i]["type"] != want {
			t.Fatalf("event %d type = %v, want %s", i, events[i]["type"], want)
		}
		if string(raws[i]) != upstreamEvents[i] {
			t.Fatalf("frame %d = %s, want exact upstream payload %s", i, string(raws[i]), upstreamEvents[i])
		}
	}
	if events[1]["delta"] != "Hello " || events[1]["x_delta_extra"] != true {
		t.Fatalf("delta 1 = %+v", events[1])
	}
	if events[2]["delta"] != "世界" || events[2]["x_delta_extra"] != "unicode" {
		t.Fatalf("delta 2 = %+v", events[2])
	}
	createdResp := events[0]["response"].(map[string]any)
	if events[0]["x_event_extra"] != "created-extra" || createdResp["x_response_extra"] == nil {
		t.Fatalf("created event lost unknown fields: %+v", events[0])
	}
	completedResp := events[3]["response"].(map[string]any)
	if completedResp["x_response_extra"] != "completed-extra" {
		t.Fatalf("completed event lost unknown fields: %+v", events[3])
	}

	var captured capturedWSUpstreamRequest
	select {
	case captured = <-capturedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("upstream did not receive request")
	}
	if captured.method != http.MethodPost || captured.path != "/v1/responses" {
		t.Fatalf("upstream request = %s %s", captured.method, captured.path)
	}
	if got := captured.headers.Get("Authorization"); got != "Bearer upstream-secret" {
		t.Fatalf("upstream Authorization = %q", got)
	}
	if got := captured.headers.Get("User-Agent"); got != "ws-test-client/1.0" {
		t.Fatalf("upstream User-Agent = %q", got)
	}
	if got := captured.headers.Get("Originator"); got != "ws-test" {
		t.Fatalf("upstream Originator = %q", got)
	}
	if captured.headers.Get("Upgrade") != "" || captured.headers.Get("Sec-Websocket-Key") != "" {
		t.Fatalf("ws handshake headers leaked upstream: %+v", captured.headers)
	}

	var upstreamBody map[string]json.RawMessage
	if err := json.Unmarshal(captured.body, &upstreamBody); err != nil {
		t.Fatalf("decode upstream body %q: %v", captured.body, err)
	}
	if _, ok := upstreamBody["type"]; ok {
		t.Fatalf("ws-only field type forwarded: %s", captured.body)
	}
	if _, ok := upstreamBody["generate"]; ok {
		t.Fatalf("ws-only field generate forwarded: %s", captured.body)
	}
	var stream bool
	if err := json.Unmarshal(upstreamBody["stream"], &stream); err != nil || !stream {
		t.Fatalf("upstream stream = %s err=%v, want true", upstreamBody["stream"], err)
	}
	var upstreamModel string
	if err := json.Unmarshal(upstreamBody["model"], &upstreamModel); err != nil || upstreamModel != env.channelModel {
		t.Fatalf("upstream model = %q err=%v, want %q", upstreamModel, err, env.channelModel)
	}
	if string(upstreamBody["previous_response_id"]) != `"resp_prev"` {
		t.Fatalf("previous_response_id = %s", upstreamBody["previous_response_id"])
	}
	var extra struct {
		A []int `json:"a"`
	}
	if err := json.Unmarshal(upstreamBody["x_client_extra"], &extra); err != nil || len(extra.A) != 2 || extra.A[1] != 2 {
		t.Fatalf("x_client_extra = %s err=%v", upstreamBody["x_client_extra"], err)
	}
	if len(upstreamBody["input"]) == 0 {
		t.Fatalf("input field lost: %s", captured.body)
	}

	state := waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
	if state.Protocol != model.ProtocolOpenAIResponse || state.TargetModel != env.channelModel || state.APIKeyName != env.apiKey.Name {
		t.Fatalf("request state = %+v", state)
	}
}

func TestWSResponseCreateStreamsDeltasPromptly(t *testing.T) {
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_prompt","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	delta := `{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"prompt"}`
	completed := `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_prompt","object":"response","status":"completed","model":"upstream-model","output":[]}}`

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseFn()

	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: "+created+"\n\n")
		_, _ = io.WriteString(w, "data: "+delta+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: "+completed+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}), nil)

	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	first, _, err := env.readEvent(2 * time.Second)
	if err != nil {
		t.Fatalf("read created: %v", err)
	}
	if first["type"] != "response.created" {
		t.Fatalf("first event = %+v", first)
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
	if err != nil {
		t.Fatalf("read completed: %v", err)
	}
	if third["type"] != "response.completed" {
		t.Fatalf("completed event = %+v", third)
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
}

func TestWSSequentialTurnsOnOneConnection(t *testing.T) {
	var hits atomic.Int32
	bodies := make(chan []byte, 2)
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		id := fmt.Sprintf("resp_seq_%d", hits.Add(1))
		created := fmt.Sprintf(`{"type":"response.created","sequence_number":0,"response":{"id":%q,"object":"response","status":"in_progress","model":"upstream-model","output":[]}}`, id)
		completed := fmt.Sprintf(`{"type":"response.completed","sequence_number":1,"response":{"id":%q,"object":"response","status":"completed","model":"upstream-model","output":[]}}`, id)
		writeWSSSEEvents(w, created, completed)
	}), nil)

	env.writeText(t, responseCreatePayload(env.groupName, "one"))
	first, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(first) != 2 || first[1]["type"] != "response.completed" {
		t.Fatalf("first turn events = %+v", first)
	}
	if resp := first[1]["response"].(map[string]any); resp["id"] != "resp_seq_1" {
		t.Fatalf("first turn response = %+v", resp)
	}

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"input":"two","previous_response_id":"resp_seq_1"}`, env.groupName))
	second, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(second) != 2 || second[1]["type"] != "response.completed" {
		t.Fatalf("second turn events = %+v", second)
	}
	if resp := second[1]["response"].(map[string]any); resp["id"] != "resp_seq_2" {
		t.Fatalf("second turn response = %+v", resp)
	}

	var firstBody, secondBody []byte
	select {
	case firstBody = <-bodies:
	case <-time.After(2 * time.Second):
		t.Fatalf("first upstream body missing")
	}
	select {
	case secondBody = <-bodies:
	case <-time.After(2 * time.Second):
		t.Fatalf("second upstream body missing")
	}
	if strings.Contains(string(firstBody), "previous_response_id") {
		t.Fatalf("first upstream body unexpectedly has previous_response_id: %s", firstBody)
	}
	var secondReq map[string]json.RawMessage
	if err := json.Unmarshal(secondBody, &secondReq); err != nil {
		t.Fatalf("decode second upstream body: %v", err)
	}
	if _, ok := secondReq["previous_response_id"]; ok || string(secondReq["stream"]) != "true" {
		t.Fatalf("second upstream body = %s", secondBody)
	}
	var secondInput []json.RawMessage
	if err := json.Unmarshal(secondReq["input"], &secondInput); err != nil {
		t.Fatalf("decode second input: %v (body=%s)", err, secondBody)
	}
	if len(secondInput) != 2 || !strings.Contains(string(secondBody), "one") || !strings.Contains(string(secondBody), "two") {
		t.Fatalf("second upstream input = %s, want merged history with one and two", secondReq["input"])
	}
}

func TestWSWarmupGenerateFalseRespondsLocally(t *testing.T) {
	var upstreamHits atomic.Int32
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}), nil)

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"input":[],"generate":false}`, env.groupName))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 {
		t.Fatalf("warmup events = %d, want 2: %+v", len(events), events)
	}
	if events[0]["type"] != "response.created" || events[0]["sequence_number"] != float64(0) {
		t.Fatalf("warmup created = %+v", events[0])
	}
	createdResp := events[0]["response"].(map[string]any)
	id, _ := createdResp["id"].(string)
	if !strings.HasPrefix(id, "resp_prewarm_") {
		t.Fatalf("warmup response id = %q", id)
	}
	if createdResp["status"] != "in_progress" || createdResp["model"] != env.groupName || createdResp["object"] != "response" {
		t.Fatalf("warmup created response = %+v", createdResp)
	}
	if events[1]["type"] != "response.completed" || events[1]["sequence_number"] != float64(1) {
		t.Fatalf("warmup completed = %+v", events[1])
	}
	completedResp := events[1]["response"].(map[string]any)
	if completedResp["id"] != id || completedResp["status"] != "completed" || completedResp["model"] != env.groupName {
		t.Fatalf("warmup completed response = %+v", completedResp)
	}
	usage, ok := completedResp["usage"].(map[string]any)
	if !ok || usage["total_tokens"] != float64(0) || usage["input_tokens"] != float64(0) || usage["output_tokens"] != float64(0) {
		t.Fatalf("warmup usage = %+v", completedResp["usage"])
	}

	if upstreamHits.Load() != 0 {
		t.Fatalf("warmup hit upstream %d times", upstreamHits.Load())
	}
	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	for _, state := range snapshot {
		if state.Model == env.groupName {
			t.Fatalf("warmup created request state: %+v", state)
		}
	}
}

func TestWSInvalidAndUnknownMessagesReturnErrorEvents(t *testing.T) {
	var upstreamHits atomic.Int32
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}), nil)

	cases := []struct {
		payload      string
		wantMessage  string
		wantContains bool
	}{
		{payload: `{not-json`, wantMessage: "Failed to parse message"},
		{payload: `{"type":"unknown.event","x":1}`, wantMessage: "Unknown message type: unknown.event"},
		{payload: `{"input":"hi"}`, wantMessage: "Missing message type"},
		{payload: `[]`, wantMessage: "Failed to parse message"},
		{payload: `{"type":"response.create","generate":false}`, wantMessage: "model is required"},
	}
	for _, tc := range cases {
		env.writeText(t, tc.payload)
		event, _, err := env.readEvent(3 * time.Second)
		if err != nil {
			t.Fatalf("read error event for %s: %v", tc.payload, err)
		}
		if event["type"] != "error" || event["status"] != float64(400) {
			t.Fatalf("event for %s = %+v", tc.payload, event)
		}
		detail := mustErrorDetail(t, event)
		if detail["type"] != "invalid_request_error" || detail["code"] != "invalid_request" {
			t.Fatalf("detail for %s = %+v", tc.payload, detail)
		}
		message, _ := detail["message"].(string)
		if tc.wantContains {
			if !strings.Contains(message, tc.wantMessage) {
				t.Fatalf("message for %s = %q, want contains %q", tc.payload, message, tc.wantMessage)
			}
		} else if message != tc.wantMessage {
			t.Fatalf("message for %s = %q, want %q", tc.payload, message, tc.wantMessage)
		}
	}

	// 没有进行中回合时 interrupt/cancel 必须静默忽略: 后续预热事件应作为下一帧首先到达。
	env.writeText(t, `{"type":"response.interrupt"}`)
	env.writeText(t, `{"type":"response.cancel"}`)
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"generate":false,"input":[]}`, env.groupName))
	first, _, err := env.readEvent(3 * time.Second)
	if err != nil {
		t.Fatalf("read warmup created after interrupt: %v", err)
	}
	if first["type"] != "response.created" {
		t.Fatalf("interrupt/cancel produced unexpected event: %+v", first)
	}
	second, _, err := env.readEvent(3 * time.Second)
	if err != nil || second["type"] != "response.completed" {
		t.Fatalf("read warmup completed: event=%+v err=%v", second, err)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("invalid messages hit upstream %d times", upstreamHits.Load())
	}
}

func TestWSNonSSERejectBecomesErrorEvent(t *testing.T) {
	var upstreamHits atomic.Int32
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}), nil)

	missingModel := "missing-" + uniqueTestName("model")
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"input":"hi"}`, missingModel))
	event, _, err := env.readEvent(3 * time.Second)
	if err != nil {
		t.Fatalf("read reject error event: %v", err)
	}
	if event["type"] != "error" || event["status"] != float64(400) {
		t.Fatalf("reject event = %+v", event)
	}
	detail := mustErrorDetail(t, event)
	if detail["type"] != "invalid_request_error" || detail["message"] != "model not found" {
		t.Fatalf("reject detail = %+v", detail)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("rejected request hit upstream %d times", upstreamHits.Load())
	}

	// 非 SSE 错误事件转换后连接仍可继续处理下一条消息。
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"generate":false,"input":[]}`, env.groupName))
	first, _, err := env.readEvent(3 * time.Second)
	if err != nil || first["type"] != "response.created" {
		t.Fatalf("connection unusable after reject: event=%+v err=%v", first, err)
	}
	second, _, err := env.readEvent(3 * time.Second)
	if err != nil || second["type"] != "response.completed" {
		t.Fatalf("warmup after reject failed: event=%+v err=%v", second, err)
	}
}

func TestWSAPIKeySupportedModelsEnforced(t *testing.T) {
	var upstreamHits atomic.Int32
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}), func(key *model.APIKey) {
		key.SupportedModels = []string{"only-other-group"}
	})

	// 真实请求由 Forward 校验 supported_models。
	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	event, _, err := env.readEvent(3 * time.Second)
	if err != nil {
		t.Fatalf("read supported-models error: %v", err)
	}
	detail := mustErrorDetail(t, event)
	if event["status"] != float64(400) || detail["message"] != "model not supported by this api key" {
		t.Fatalf("supported-models error = %+v", event)
	}

	// 预热请求不经过 Forward, 在本地按同一限制校验。
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"generate":false,"input":[]}`, env.groupName))
	event, _, err = env.readEvent(3 * time.Second)
	if err != nil {
		t.Fatalf("read warmup supported-models error: %v", err)
	}
	detail = mustErrorDetail(t, event)
	if event["status"] != float64(400) || detail["message"] != "model not supported by this api key" {
		t.Fatalf("warmup supported-models error = %+v", event)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("supported-models rejection hit upstream %d times", upstreamHits.Load())
	}
}

func TestWSUpstreamStreamErrorForwardedAsErrorEvent(t *testing.T) {
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_err","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	delta := `{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"partial","x_delta":"keep"}`
	errEvent := `{"type":"error","code":"upstream_error","message":"boom","param":null,"x_err_extra":{"retry":true}}`
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		writeWSSSEEvents(w, created, delta, errEvent)
	}), nil)

	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	events, raws := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 3 || events[0]["type"] != "response.created" || events[1]["type"] != "response.output_text.delta" || events[2]["type"] != "error" {
		t.Fatalf("upstream error stream events = %+v", events)
	}
	if string(raws[2]) != errEvent {
		t.Fatalf("error frame = %s, want %s", string(raws[2]), errEvent)
	}
	if events[1]["x_delta"] != "keep" || events[2]["message"] != "boom" || events[2]["code"] != "upstream_error" || events[2]["x_err_extra"] == nil {
		t.Fatalf("stream error fidelity lost: %+v", events)
	}
	state := waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusFailed })
	if state.Error == "" {
		t.Fatalf("failed request state missing error: %+v", state)
	}
}

func TestWSUpstreamErrorBeforeCommitBecomesErrorEvent(t *testing.T) {
	cases := []struct {
		name       string
		upstream   http.HandlerFunc
		wantStatus float64
		wantType   string
		wantCode   string
		wantMsg    string
	}{
		{
			name: "sse error event before output",
			upstream: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				writeWSSSEEvents(w,
					`{"type":"response.created","sequence_number":0,"response":{"id":"resp_fail","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`,
					`{"type":"error","code":"upstream_error","message":"boom","param":null}`,
				)
			},
			wantStatus: float64(502),
			wantType:   "stream_error",
			wantCode:   "upstream_error",
			wantMsg:    "boom",
		},
		{
			name: "upstream http 500",
			upstream: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"message":"upstream exploded","type":"server_error"}}`)
			},
			wantStatus: float64(500),
			wantType:   "server_error",
			wantMsg:    "upstream exploded",
		},
		{
			name: "upstream http 400",
			upstream: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"bad upstream request","type":"invalid_request_error"}}`)
			},
			wantStatus: float64(400),
			wantType:   "invalid_request_error",
			wantMsg:    "bad upstream request",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newWSTestEnv(t, tc.upstream, nil)
			env.writeText(t, responseCreatePayload(env.groupName, "hi"))
			event, _, err := env.readEvent(3 * time.Second)
			if err != nil {
				t.Fatalf("read upstream error event: %v", err)
			}
			if event["type"] != "error" || event["status"] != tc.wantStatus {
				t.Fatalf("upstream error event = %+v", event)
			}
			detail := mustErrorDetail(t, event)
			if detail["type"] != tc.wantType {
				t.Fatalf("error type = %v, want %q (event=%+v)", detail["type"], tc.wantType, event)
			}
			if tc.wantCode != "" && detail["code"] != tc.wantCode {
				t.Fatalf("error code = %v, want %q", detail["code"], tc.wantCode)
			}
			message, _ := detail["message"].(string)
			if !strings.Contains(message, tc.wantMsg) {
				t.Fatalf("error message = %q, want contains %q", message, tc.wantMsg)
			}
			waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusFailed })
		})
	}
}

func TestWSFailoverTriesNextMemberOnUpstreamError(t *testing.T) {
	ensureWSTestDB(t)
	var hitsA, hitsB atomic.Int32
	upstreamA := httptest.NewServer(httpOnlyUpstreamHandler(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		_, _ = io.ReadAll(r.Body)
		http.Error(w, `{"error":{"message":"channel a down"}}`, http.StatusInternalServerError)
	}))
	defer upstreamA.Close()
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_b","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_b","object":"response","status":"completed","model":"upstream-model","output":[]}}`
	upstreamB := httptest.NewServer(httpOnlyUpstreamHandler(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		_, _ = io.ReadAll(r.Body)
		writeWSSSEEvents(w, created, completed)
	}))
	defer upstreamB.Close()

	suffix := uniqueTestName("ws-failover")
	groupName := "ws-failover-group-" + suffix
	modelA := "ws-failover-model-a-" + suffix
	modelB := "ws-failover-model-b-" + suffix
	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIResponse, nil)
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberRetryIntervalSeconds = 30
	})
	apiKey := &model.APIKey{Name: "ws-failover-key-" + suffix, APIKey: "sk-ws-failover-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create failover api key: %v", err)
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
	client, resp, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization": {"Bearer " + apiKey.APIKey},
	}})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	t.Cleanup(func() {
		_ = client.CloseNow()
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Errorf("HandleWSResponse did not return after client closed")
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := client.Write(ctx, websocket.MessageText, []byte(responseCreatePayload(groupName, "hi"))); err != nil {
		cancel()
		t.Fatalf("ws write: %v", err)
	}
	cancel()

	events := make([]map[string]any, 0, 2)
	deadline := time.Now().Add(3 * time.Second)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timed out waiting for failover response, got %d events", len(events))
		}
		readCtx, readCancel := context.WithTimeout(context.Background(), remaining)
		_, data, readErr := client.Read(readCtx)
		readCancel()
		if readErr != nil {
			t.Fatalf("read failover event: %v (got %d events)", readErr, len(events))
		}
		var event map[string]any
		if err := json.Unmarshal(data, &event); err != nil {
			t.Fatalf("decode failover event %q: %v", data, err)
		}
		events = append(events, event)
		if event["type"] == "response.completed" || event["type"] == "error" {
			break
		}
	}
	if len(events) != 2 || events[0]["type"] != "response.created" || events[1]["type"] != "response.completed" {
		t.Fatalf("failover events = %+v", events)
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("failover hits A=%d B=%d, want 1/1", hitsA.Load(), hitsB.Load())
	}
	waitWSRequestState(t, groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
}

func TestWSInterruptCancelsActiveTurnAndProcessesNext(t *testing.T) {
	var upstreamRequests atomic.Int32
	firstStarted := make(chan struct{})
	firstCanceled := make(chan struct{})
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_second","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_second","object":"response","status":"completed","model":"upstream-model","output":[]}}`

	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if upstreamRequests.Add(1) == 1 {
			close(firstStarted)
			select {
			case <-r.Context().Done():
				close(firstCanceled)
			case <-time.After(5 * time.Second):
			}
			return
		}
		writeWSSSEEvents(w, created, completed)
	}), nil)

	env.writeText(t, responseCreatePayload(env.groupName, "first"))
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("first upstream request did not start")
	}
	env.writeText(t, `{"type":"response.interrupt"}`)
	select {
	case <-firstCanceled:
	case <-time.After(3 * time.Second):
		t.Fatalf("interrupt did not cancel in-flight upstream request")
	}
	env.writeText(t, responseCreatePayload(env.groupName, "second"))

	events, raws := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[0]["type"] != "response.created" || events[1]["type"] != "response.completed" {
		t.Fatalf("second turn events = %+v raws=%s", events, raws)
	}
	secondResp := events[1]["response"].(map[string]any)
	if secondResp["id"] != "resp_second" {
		t.Fatalf("second turn response = %+v", secondResp)
	}
	if upstreamRequests.Load() != 2 {
		t.Fatalf("upstream requests = %d, want 2", upstreamRequests.Load())
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusCanceled })
	waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
}

func TestWSClientDisconnectCancelsInFlightTurn(t *testing.T) {
	started := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		close(started)
		<-r.Context().Done()
		close(upstreamCanceled)
	}), nil)

	env.writeText(t, responseCreatePayload(env.groupName, "hi"))
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("upstream request did not start")
	}
	_ = env.client.CloseNow()
	select {
	case <-upstreamCanceled:
	case <-time.After(3 * time.Second):
		t.Fatalf("client disconnect did not cancel upstream request")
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

func TestWSAuthRejectedBeforeUpgrade(t *testing.T) {
	ensureWSTestDB(t)
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(httpOnlyUpstreamHandler(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}))
	defer upstream.Close()

	suffix := uniqueTestName("ws-auth")
	groupName := "ws-auth-group-" + suffix
	channelModel := "ws-auth-model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModel, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	apiKey := &model.APIKey{Name: "ws-auth-key-" + suffix, APIKey: "sk-ws-auth-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create ws auth api key: %v", err)
	}

	engine := gin.New()
	handlerCalls := atomic.Int32{}
	handlerDone := make(chan struct{})
	engine.GET("/v1/responses", middleware.APIKeyAuth(), func(c *gin.Context) {
		handlerCalls.Add(1)
		defer close(handlerDone)
		HandleWSResponse(c)
	})
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/responses"
	dial := func(headers http.Header) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{HTTPHeader: headers})
	}

	// 缺少鉴权头与非法 key 都应在握手前被 APIKeyAuth 以 401 拒绝, 不进入 WS 处理器。
	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{name: "missing key", headers: nil},
		{name: "bad bearer key", headers: http.Header{"Authorization": {"Bearer sk-not-exist"}}},
		{name: "bad x-api-key", headers: http.Header{"X-Api-Key": {"sk-not-exist"}}},
	} {
		conn, resp, err := dial(tc.headers)
		if conn != nil {
			_ = conn.CloseNow()
		}
		if err == nil {
			t.Fatalf("%s: expected dial failure", tc.name)
		}
		if resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: response = %+v, want 401", tc.name, resp)
		}
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	if handlerCalls.Load() != 0 {
		t.Fatalf("rejected handshakes entered handler %d times", handlerCalls.Load())
	}

	// 使用 x-api-key 头的合法客户端可以升级成功。
	client, resp, err := dial(http.Header{"X-Api-Key": {apiKey.APIKey}})
	if err != nil {
		t.Fatalf("dial with x-api-key: %v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	t.Cleanup(func() {
		_ = client.CloseNow()
		select {
		case <-handlerDone:
		case <-time.After(5 * time.Second):
			t.Errorf("HandleWSResponse did not return after client closed")
		}
	})
	if handlerCalls.Load() != 1 {
		t.Fatalf("handler calls = %d, want 1", handlerCalls.Load())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("auth test hit upstream %d times", upstreamHits.Load())
	}
}

func TestWSConnectionMaxAgeClosesWithErrorEvent(t *testing.T) {
	oldMaxAge := wsClientMaxAge
	wsClientMaxAge = 150 * time.Millisecond
	defer func() { wsClientMaxAge = oldMaxAge }()

	var upstreamHits atomic.Int32
	env := newWSTestEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}), nil)

	event, _, err := env.readEvent(3 * time.Second)
	if err != nil {
		t.Fatalf("read connection limit event: %v", err)
	}
	if event["type"] != "error" || event["status"] != float64(400) {
		t.Fatalf("connection limit event = %+v", event)
	}
	detail := mustErrorDetail(t, event)
	if detail["code"] != "websocket_connection_limit_reached" || !strings.Contains(detail["message"].(string), "connection limit reached") {
		t.Fatalf("connection limit detail = %+v", detail)
	}
	_, err = env.readRaw(3 * time.Second)
	if err == nil {
		t.Fatalf("expected close frame after connection limit error")
	}
	if status := websocket.CloseStatus(err); status != websocket.StatusNormalClosure {
		t.Fatalf("close status = %v, err=%v", status, err)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("connection limit test hit upstream %d times", upstreamHits.Load())
	}
}

func TestResponsesPOSTRouteRemainsSSEHTTP(t *testing.T) {
	ensureWSTestDB(t)
	created := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_http","object":"response","status":"in_progress","model":"upstream-model","output":[],"x_response_extra":"http-created"}}`
	delta := `{"type":"response.output_text.delta","sequence_number":1,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello"}`
	completed := `{"type":"response.completed","sequence_number":2,"response":{"id":"resp_http","object":"response","status":"completed","model":"upstream-model","output":[],"x_response_extra":"http-completed"}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		writeWSSSEEvents(w, created, delta, completed)
	}))
	defer upstream.Close()

	suffix := uniqueTestName("ws-http")
	groupName := "ws-http-group-" + suffix
	channelModel := "ws-http-model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModel, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	apiKey := &model.APIKey{Name: "ws-http-key-" + suffix, APIKey: "sk-ws-http-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create http api key: %v", err)
	}

	engine := gin.New()
	engine.GET("/v1/responses", middleware.APIKeyAuth(), HandleWSResponse)
	engine.POST("/v1/responses", middleware.APIKeyAuth(), Forward(llm.APIFormatOpenAIResponse))
	server := httptest.NewServer(engine)
	defer server.Close()

	body := fmt.Sprintf(`{"model":%q,"input":"hi","stream":true,"previous_response_id":"resp_prev"}`, groupName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/responses", body, map[string]string{
		"Authorization": "Bearer " + apiKey.APIKey,
	})
	if err != nil {
		t.Fatalf("post responses: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body=%s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q, want text/event-stream", ct)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read sse body: %v", err)
	}
	lastIdx := -1
	for _, event := range []string{created, delta, completed} {
		framed := "data: " + event + "\n\n"
		idx := strings.Index(string(raw), framed)
		if idx < 0 {
			t.Fatalf("SSE body missing frame %q: %s", framed, string(raw))
		}
		if idx <= lastIdx {
			t.Fatalf("SSE frame out of order: %s", string(raw))
		}
		lastIdx = idx
	}
	state := waitWSRequestState(t, groupName, func(s RequestState) bool { return s.Status == StatusSuccess })
	if state.Protocol != model.ProtocolOpenAIResponse || state.TargetModel != channelModel {
		t.Fatalf("http request state = %+v", state)
	}
}
