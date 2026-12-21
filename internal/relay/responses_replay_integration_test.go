package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

// latestModelRequestStateID 返回指定模型当前已登记请求状态的最大 ID。
func latestModelRequestStateID(t *testing.T, modelName string) uint64 {
	t.Helper()
	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	var maxID uint64
	for i := range snapshot {
		if snapshot[i].Model == modelName && snapshot[i].ID > maxID {
			maxID = snapshot[i].ID
		}
	}
	return maxID
}

// waitFinishedStateAfter 等待指定模型出现 ID 大于 afterID 的终态请求状态。
func waitFinishedStateAfter(t *testing.T, modelName string, afterID uint64) RequestState {
	t.Helper()
	finished := func(state RequestState) bool {
		return state.Model == modelName && state.ID > afterID &&
			(state.Status == StatusSuccess || state.Status == StatusFailed || state.Status == StatusCanceled)
	}
	snapshot, stream := OpenRequestStream()
	defer CloseRequestStream(stream)
	for i := range snapshot {
		if finished(snapshot[i]) {
			return snapshot[i]
		}
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case state, ok := <-stream:
			if !ok {
				t.Fatalf("request state stream closed while waiting for model %q", modelName)
			}
			if finished(state) {
				return state
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for finished request state model=%q after ID %d", modelName, afterID)
		}
	}
}

// openWSTestClientForGroup 为指定分组和 API Key 启动接入 HandleWSResponse 的 WS 客户端。
func openWSTestClientForGroup(t *testing.T, groupName string, apiKey *model.APIKey) *wsTestEnv {
	t.Helper()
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
		"User-Agent":    {"ws-replay-client/1.0"},
	}})
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("ws replay dial: %v", err)
	}
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	client.SetReadLimit(wsClientReadLimit)
	env := &wsTestEnv{
		t:           t,
		groupName:   groupName,
		apiKey:      apiKey,
		server:      server,
		wsURL:       wsURL,
		client:      client,
		handlerDone: handlerDone,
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

func decodeJSONMap(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("decode json %q: %v", data, err)
	}
	return parsed
}

func decodeRawArray(t *testing.T, raw json.RawMessage) []json.RawMessage {
	t.Helper()
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode input array %s: %v", raw, err)
	}
	return items
}

func TestWSReplayMultiTurnReconstructsHistoryAndConfig(t *testing.T) {
	ensureWSTestDB(t)
	var wsTurn atomic.Int32
	messages := make(chan []byte, 4)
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
		_, data, err := conn.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		messages <- data
		turn := wsTurn.Add(1)
		id := fmt.Sprintf("resp_chain_%d", turn)
		outputText := fmt.Sprintf("answer%d", turn)
		created := fmt.Sprintf(`{"type":"response.created","sequence_number":0,"response":{"id":%q,"object":"response","status":"in_progress","model":"upstream-model","output":[]}}`, id)
		completed := fmt.Sprintf(`{"type":"response.completed","sequence_number":1,"response":{"id":%q,"object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_%d","role":"assistant","content":[{"type":"output_text","text":%q}],"x_out_marker":"keep-%d"}],"usage":{"input_tokens":%d,"output_tokens":%d,"total_tokens":%d}}}`, id, turn, outputText, turn, turn, turn, 2*turn)
		for _, event := range []string{created, completed} {
			if err := writeTestWSMessage(conn, event); err != nil {
				return
			}
		}
		_ = waitTestWSClose(conn, 5*time.Second)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)
	group, err := op.GroupGetByNameForRelay(env.groupName)
	if err != nil {
		t.Fatalf("load replay group: %v", err)
	}

	// Turn 1: 带 instructions/tools/tool_choice 与未知字段。
	turn1 := fmt.Sprintf(`{"type":"response.create","model":%q,"instructions":"system prompt","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"tool_choice":"auto","input":[{"role":"user","content":[{"type":"input_text","text":"turn1"}],"x_input_extra":1}],"x_turn":1}`, env.groupName)
	env.writeText(t, turn1)
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_chain_1" {
		t.Fatalf("turn1 events = %+v", events)
	}
	var msg1 []byte
	select {
	case msg1 = <-messages:
	case <-time.After(2 * time.Second):
		t.Fatalf("turn1 upstream WS message missing")
	}
	payload1 := decodeJSONMap(t, msg1)
	if string(payload1["type"]) != `"response.create"` || string(payload1["stream"]) != "true" {
		t.Fatalf("turn1 upstream envelope = %s", msg1)
	}
	var model1 string
	_ = json.Unmarshal(payload1["model"], &model1)
	if model1 != env.channelModel {
		t.Fatalf("turn1 upstream model = %q, want %q", model1, env.channelModel)
	}
	if _, ok := payload1["previous_response_id"]; ok {
		t.Fatalf("turn1 unexpectedly has previous_response_id: %s", msg1)
	}
	if got := loadResponsesReplayState(env.apiKey.ID, group.ID, env.groupName, "resp_chain_1"); got == nil ||
		len(got.HistoryItems) != 2 || len(got.OutputItems) != 1 {
		t.Fatalf("turn1 replay state not stored: %+v", got)
	}

	// Turn 2: 通过 previous_response_id 续接, 省略 instructions/tools/tool_choice 应自动补齐。
	stateIDBeforeTurn2 := latestModelRequestStateID(t, env.groupName)
	turn2 := fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_chain_1","input":"turn2","x_turn":2}`, env.groupName)
	env.writeText(t, turn2)
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_chain_2" {
		t.Fatalf("turn2 events = %+v", events)
	}
	var msg2 []byte
	select {
	case msg2 = <-messages:
	case <-time.After(2 * time.Second):
		t.Fatalf("turn2 upstream WS message missing")
	}
	payload2 := decodeJSONMap(t, msg2)
	if _, ok := payload2["previous_response_id"]; ok {
		t.Fatalf("turn2 previous_response_id not removed: %s", msg2)
	}
	if string(payload2["instructions"]) != `"system prompt"` ||
		!strings.Contains(string(payload2["tools"]), `"lookup"`) ||
		string(payload2["tool_choice"]) != `"auto"` {
		t.Fatalf("turn2 config not carried: %s", msg2)
	}
	if string(payload2["x_turn"]) != "2" {
		t.Fatalf("turn2 unknown client field lost: %s", msg2)
	}
	input2 := decodeRawArray(t, payload2["input"])
	if len(input2) != 3 {
		t.Fatalf("turn2 input len = %d, want 3: %s", len(input2), payload2["input"])
	}
	if !strings.Contains(string(input2[0]), "turn1") || !strings.Contains(string(input2[0]), `"x_input_extra":1`) {
		t.Fatalf("turn2 input[0] = %s", input2[0])
	}
	if !strings.Contains(string(input2[1]), "answer1") || !strings.Contains(string(input2[1]), `"x_out_marker":"keep-1"`) {
		t.Fatalf("turn2 input[1] = %s", input2[1])
	}
	if !strings.Contains(string(input2[2]), "turn2") || !strings.Contains(string(input2[2]), `"role":"user"`) {
		t.Fatalf("turn2 input[2] = %s", input2[2])
	}

	// 请求日志保留客户端原始续传请求体, 实际出站正文才是重建后的完整请求。
	state2 := waitFinishedStateAfter(t, env.groupName, stateIDBeforeTurn2)
	if state2.Status != StatusSuccess {
		t.Fatalf("turn2 state status = %s, error=%s", state2.Status, state2.Error)
	}
	if !strings.Contains(state2.requestBody, `"previous_response_id":"resp_chain_1"`) {
		t.Fatalf("original client request body was mutated: %s", state2.requestBody)
	}
	if strings.Contains(state2.effectiveRequestBody, "previous_response_id") ||
		!strings.Contains(state2.effectiveRequestBody, "turn1") ||
		!strings.Contains(state2.effectiveRequestBody, "answer1") ||
		!strings.Contains(state2.effectiveRequestBody, "turn2") {
		t.Fatalf("effective request body = %s", state2.effectiveRequestBody)
	}
	if !strings.HasPrefix(state2.effectiveRequestURL, "ws://") {
		t.Fatalf("turn2 effective request URL = %q, want ws://", state2.effectiveRequestURL)
	}

	// Turn 3: 继续链式续传, 历史应累积前两轮的输入与输出。
	turn3 := fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_chain_2","input":"turn3"}`, env.groupName)
	env.writeText(t, turn3)
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_chain_3" {
		t.Fatalf("turn3 events = %+v", events)
	}
	var msg3 []byte
	select {
	case msg3 = <-messages:
	case <-time.After(2 * time.Second):
		t.Fatalf("turn3 upstream WS message missing")
	}
	payload3 := decodeJSONMap(t, msg3)
	if _, ok := payload3["previous_response_id"]; ok {
		t.Fatalf("turn3 previous_response_id not removed: %s", msg3)
	}
	input3 := decodeRawArray(t, payload3["input"])
	if len(input3) != 5 {
		t.Fatalf("turn3 input len = %d, want 5: %s", len(input3), payload3["input"])
	}
	joined3 := string(payload3["input"])
	for _, want := range []string{"turn1", "answer1", "turn2", "answer2", "turn3"} {
		if !strings.Contains(joined3, want) {
			t.Fatalf("turn3 input missing %q: %s", want, joined3)
		}
	}
	waitWSRequestState(t, env.groupName, func(s RequestState) bool {
		return s.Status == StatusSuccess && strings.Contains(s.effectiveRequestBody, "answer2")
	})
}

func TestWSReplayUsesOutputItemDoneWhenTerminalOutputEmpty(t *testing.T) {
	ensureWSTestDB(t)
	var turn atomic.Int32
	messages := make(chan []byte, 2)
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
		_, data, err := conn.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		messages <- data
		n := turn.Add(1)
		id := fmt.Sprintf("resp_done_%d", n)
		events := []string{
			fmt.Sprintf(`{"type":"response.created","sequence_number":0,"response":{"id":%q,"object":"response","status":"in_progress","model":"upstream-model","output":[]}}`, id),
			fmt.Sprintf(`{"type":"response.output_item.done","sequence_number":1,"output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done-only-%d"}]}}`, n),
			fmt.Sprintf(`{"type":"response.completed","sequence_number":2,"response":{"id":%q,"object":"response","status":"completed","model":"upstream-model","output":[]}}`, id),
		}
		for _, event := range events {
			if err := writeTestWSMessage(conn, event); err != nil {
				return
			}
		}
		_ = waitTestWSClose(conn, 5*time.Second)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"input":"first"}`, env.groupName))
	env.readUntilTerminal(t, 5*time.Second)
	<-messages
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_done_1","input":"second"}`, env.groupName))
	env.readUntilTerminal(t, 5*time.Second)
	msg2 := decodeJSONMap(t, <-messages)
	input2 := decodeRawArray(t, msg2["input"])
	if len(input2) != 3 || !strings.Contains(string(input2[1]), "done-only-1") {
		t.Fatalf("turn2 input does not contain output_item.done item: %s", msg2["input"])
	}
}

func TestWSReplaySurvivesWSFallbackAndMultiTurn(t *testing.T) {
	ensureWSTestDB(t)
	created1 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_fb_1","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed1 := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_fb_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_fb1","role":"assistant","content":[{"type":"output_text","text":"fb-answer1"}]}]}}`
	created2 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_fb_2","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed2 := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_fb_2","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_fb2","role":"assistant","content":[{"type":"output_text","text":"fb-answer2"}]}]}}`
	created3 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_fb_3","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed3 := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_fb_3","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_fb3","role":"assistant","content":[{"type":"output_text","text":"fb-answer3"}]}]}}`
	var wsAttempts atomic.Int32
	var httpPosts atomic.Int32
	wsMessages := make(chan []byte, 2)
	httpBodies := make(chan []byte, 2)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			attempt := wsAttempts.Add(1)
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
			wsMessages <- data
			if attempt > 1 {
				// 第二个回合的 WS 尝试在首个事件前关闭, 应回退到 HTTP SSE。
				return
			}
			for _, event := range []string{created1, completed1} {
				if err := writeTestWSMessage(conn, event); err != nil {
					return
				}
			}
			_ = waitTestWSClose(conn, 5*time.Second)
			return
		}
		body, _ := io.ReadAll(r.Body)
		httpBodies <- body
		post := httpPosts.Add(1)
		if post == 1 {
			writeWSSSEEvents(w, created2, completed2)
			return
		}
		writeWSSSEEvents(w, created3, completed3)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"instructions":"sys-fb","tools":[{"type":"function","name":"lookup","parameters":{}}],"tool_choice":"auto","input":"fb1"}`, env.groupName))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_fb_1" {
		t.Fatalf("turn1 events = %+v", events)
	}
	<-wsMessages

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_fb_1","input":"fb2"}`, env.groupName))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_fb_2" {
		t.Fatalf("turn2 fallback events = %+v", events)
	}
	wsMsg2 := decodeJSONMap(t, <-wsMessages)
	inputWS2 := decodeRawArray(t, wsMsg2["input"])
	if len(inputWS2) != 3 || !strings.Contains(string(wsMsg2["input"]), "fb1") ||
		!strings.Contains(string(wsMsg2["input"]), "fb-answer1") ||
		!strings.Contains(string(wsMsg2["input"]), "fb2") ||
		!strings.Contains(string(wsMsg2["instructions"]), "sys-fb") {
		t.Fatalf("turn2 WS payload = %s", wsMsg2)
	}
	if _, ok := wsMsg2["previous_response_id"]; ok {
		t.Fatalf("turn2 WS payload kept previous_response_id: %s", wsMsg2)
	}
	httpBody2 := decodeJSONMap(t, <-httpBodies)
	if _, ok := httpBody2["previous_response_id"]; ok {
		t.Fatalf("turn2 fallback HTTP body kept previous_response_id: %s", httpBody2)
	}
	inputHTTP2 := decodeRawArray(t, httpBody2["input"])
	if len(inputHTTP2) != 3 || !strings.Contains(string(httpBody2["input"]), "fb-answer1") ||
		!strings.Contains(string(httpBody2["instructions"]), "sys-fb") ||
		!strings.Contains(string(httpBody2["tools"]), `"lookup"`) ||
		string(httpBody2["tool_choice"]) != `"auto"` {
		t.Fatalf("turn2 fallback HTTP body = %s", httpBody2)
	}

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_fb_2","input":"fb3"}`, env.groupName))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_fb_3" {
		t.Fatalf("turn3 fallback events = %+v", events)
	}
	httpBody3 := decodeJSONMap(t, <-httpBodies)
	if _, ok := httpBody3["previous_response_id"]; ok {
		t.Fatalf("turn3 HTTP body kept previous_response_id: %s", httpBody3)
	}
	inputHTTP3 := decodeRawArray(t, httpBody3["input"])
	if len(inputHTTP3) != 5 {
		t.Fatalf("turn3 input len = %d, want 5: %s", len(inputHTTP3), httpBody3["input"])
	}
	joined3 := string(httpBody3["input"])
	for _, want := range []string{"fb1", "fb-answer1", "fb2", "fb-answer2", "fb3"} {
		if !strings.Contains(joined3, want) {
			t.Fatalf("turn3 input missing %q: %s", want, joined3)
		}
	}
	if wsAttempts.Load() != 2 || httpPosts.Load() != 2 {
		t.Fatalf("transport counts ws=%d http=%d, want 2/2", wsAttempts.Load(), httpPosts.Load())
	}
}

func TestWSReplayWorksAcrossChannelFailover(t *testing.T) {
	ensureWSTestDB(t)
	createdA := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_fa_1","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completedA := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_fa_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_fa1","role":"assistant","content":[{"type":"output_text","text":"from-a1"}]}]}}`
	var hitsA atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			http.Error(w, "websocket not supported", http.StatusMethodNotAllowed)
			return
		}
		_, _ = io.ReadAll(r.Body)
		if hitsA.Add(1) == 1 {
			writeWSSSEEvents(w, createdA, completedA)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"channel a failed","type":"server_error"}}`)
	}))
	defer upstreamA.Close()

	var turnB atomic.Int32
	wsMessagesB := make(chan []byte, 4)
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWSUpgradeRequest(r) {
			http.Error(w, "unexpected HTTP request to channel B", http.StatusInternalServerError)
			return
		}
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
		wsMessagesB <- data
		n := turnB.Add(1) + 1 // 回合 1 由渠道 A 承接, 渠道 B 从第 2 回合开始。
		id := fmt.Sprintf("resp_fb_%d", n)
		out := fmt.Sprintf("from-b%d", n)
		created := fmt.Sprintf(`{"type":"response.created","sequence_number":0,"response":{"id":%q,"object":"response","status":"in_progress","model":"upstream-model","output":[]}}`, id)
		completed := fmt.Sprintf(`{"type":"response.completed","sequence_number":1,"response":{"id":%q,"object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_b%d","role":"assistant","content":[{"type":"output_text","text":%q}]}]}}`, id, n, out)
		for _, event := range []string{created, completed} {
			if err := writeTestWSMessage(conn, event); err != nil {
				return
			}
		}
		_ = waitTestWSClose(conn, 5*time.Second)
	}))
	defer upstreamB.Close()

	suffix := uniqueTestName("ws-replay-failover")
	groupName := "ws-replay-failover-group-" + suffix
	modelA := "ws-replay-failover-model-a-" + suffix
	modelB := "ws-replay-failover-model-b-" + suffix
	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIResponse, func(detail *model.ChannelDetail) {
		detail.WSMode = model.ChannelWSModeOff
	})
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberRetryIntervalSeconds = 30
		cfg.MemberCooldownSeconds = 60
	})
	apiKey := &model.APIKey{Name: "ws-replay-failover-key-" + suffix, APIKey: "sk-ws-replay-failover-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create failover replay api key: %v", err)
	}
	env := openWSTestClientForGroup(t, groupName, apiKey)

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"instructions":"sys-failover","input":"fa1"}`, groupName))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_fa_1" {
		t.Fatalf("failover turn1 events = %+v", events)
	}
	if hitsA.Load() != 1 || turnB.Load() != 0 {
		t.Fatalf("turn1 hits A=%d B=%d, want 1/0", hitsA.Load(), turnB.Load())
	}

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_fa_1","input":"fa2"}`, groupName))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_fb_2" {
		t.Fatalf("failover turn2 events = %+v", events)
	}
	msg2 := decodeJSONMap(t, <-wsMessagesB)
	if _, ok := msg2["previous_response_id"]; ok {
		t.Fatalf("failover turn2 WS payload kept previous_response_id: %s", msg2)
	}
	input2 := decodeRawArray(t, msg2["input"])
	if len(input2) != 3 || !strings.Contains(string(msg2["input"]), "fa1") ||
		!strings.Contains(string(msg2["input"]), "from-a1") ||
		!strings.Contains(string(msg2["input"]), "fa2") ||
		!strings.Contains(string(msg2["instructions"]), "sys-failover") {
		t.Fatalf("failover turn2 WS payload = %s", msg2)
	}
	if hitsA.Load() != 2 || turnB.Load() != 1 {
		t.Fatalf("turn2 failover hits A=%d B=%d, want 2/1", hitsA.Load(), turnB.Load())
	}

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_fb_2","input":"fa3"}`, groupName))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_fb_3" {
		t.Fatalf("failover turn3 events = %+v", events)
	}
	msg3 := decodeJSONMap(t, <-wsMessagesB)
	if _, ok := msg3["previous_response_id"]; ok {
		t.Fatalf("failover turn3 WS payload kept previous_response_id: %s", msg3)
	}
	input3 := decodeRawArray(t, msg3["input"])
	if len(input3) != 5 {
		t.Fatalf("failover turn3 input len = %d, want 5: %s", len(input3), msg3["input"])
	}
	joined3 := string(msg3["input"])
	for _, want := range []string{"fa1", "from-a1", "fa2", "from-b2", "fa3"} {
		if !strings.Contains(joined3, want) {
			t.Fatalf("failover turn3 input missing %q: %s", want, joined3)
		}
	}
}

func TestWSReplayWorksAcrossCrossProtocolFailover(t *testing.T) {
	ensureWSTestDB(t)
	createdA := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_cross_1","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completedA := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_cross_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_cross1","role":"assistant","content":[{"type":"output_text","text":"answer-cross"}]}]}}`
	var turnsA atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			if turnsA.Add(1) > 1 {
				http.Error(w, "websocket not supported", http.StatusMethodNotAllowed)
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
			for _, event := range []string{createdA, completedA} {
				if err := writeTestWSMessage(conn, event); err != nil {
					return
				}
			}
			_ = waitTestWSClose(conn, 5*time.Second)
			return
		}
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"channel a failed","type":"server_error"}}`)
	}))
	defer upstreamA.Close()

	var chatRequests atomic.Int32
	chatBodies := make(chan []byte, 2)
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chatRequests.Add(1)
		body, _ := io.ReadAll(r.Body)
		chatBodies <- body
		writeWSSSEEvents(w,
			`{"id":"chatcmpl-cross","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
			`{"id":"chatcmpl-cross","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"chat-reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
			`[DONE]`,
		)
	}))
	defer upstreamB.Close()

	suffix := uniqueTestName("ws-replay-cross")
	groupName := "ws-replay-cross-group-" + suffix
	modelA := "ws-replay-cross-model-a-" + suffix
	modelB := "ws-replay-cross-model-b-" + suffix
	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIResponse, nil)
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIChatCompletion, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberRetryIntervalSeconds = 30
		cfg.MemberCooldownSeconds = 60
	})
	apiKey := &model.APIKey{Name: "ws-replay-cross-key-" + suffix, APIKey: "sk-ws-replay-cross-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create cross-protocol replay api key: %v", err)
	}
	env := openWSTestClientForGroup(t, groupName, apiKey)

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"input":"first-cross"}`, groupName))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_cross_1" {
		t.Fatalf("cross failover turn1 events = %+v", events)
	}
	// 渠道 A 的第二次 WS 连接被拒(405), 回退 HTTP 后返回 500, 触发故障转移到只支持 Chat 的渠道 B。
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_cross_1","input":"second-cross"}`, groupName))
	events, _ = env.readUntilTerminal(t, 5*time.Second)
	if len(events) == 0 || events[len(events)-1]["type"] != "response.completed" {
		t.Fatalf("cross failover turn2 events = %+v", events)
	}
	if chatRequests.Load() != 1 {
		t.Fatalf("chat fallback requests = %d, want 1", chatRequests.Load())
	}
	chatBody := decodeJSONMap(t, <-chatBodies)
	joined := string(chatBody["messages"])
	for _, want := range []string{"first-cross", "answer-cross", "second-cross"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("cross-protocol chat request missing %q: %s", want, joined)
		}
	}
	if strings.Contains(string(chatBody["messages"]), "previous_response_id") {
		t.Fatalf("previous_response_id leaked into chat request: %s", chatBody["messages"])
	}
	state := waitWSRequestState(t, groupName, func(s RequestState) bool {
		return s.Status == StatusSuccess && s.TargetModel == modelB
	})
	if state.TargetProtocol != model.ProtocolOpenAIChatCompletion {
		t.Fatalf("cross-protocol target protocol = %d, want chat completion", state.TargetProtocol)
	}
}

func TestHTTPResponsesReplayStreamingAndNonStreaming(t *testing.T) {
	ensureWSTestDB(t)
	created1 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_http_1","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed1 := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_http_1","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_http1","role":"assistant","content":[{"type":"output_text","text":"reply1"}]}]}}`
	created3 := `{"type":"response.created","sequence_number":0,"response":{"id":"resp_http_3","object":"response","status":"in_progress","model":"upstream-model","output":[]}}`
	completed3 := `{"type":"response.completed","sequence_number":1,"response":{"id":"resp_http_3","object":"response","status":"completed","model":"upstream-model","output":[{"type":"message","id":"msg_http3","role":"assistant","content":[{"type":"output_text","text":"reply3"}]}]}}`
	nonStream2 := `{"id":"resp_http_2","object":"response","created_at":1700000000,"model":"upstream-model","status":"completed","output":[{"id":"msg_http2","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"reply2","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`
	var requests atomic.Int32
	bodies := make(chan []byte, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		switch requests.Add(1) {
		case 1:
			writeWSSSEEvents(w, created1, completed1)
		case 2:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, nonStream2)
		default:
			writeWSSSEEvents(w, created3, completed3)
		}
	}))
	defer upstream.Close()

	suffix := uniqueTestName("http-replay")
	groupName := "http-replay-group-" + suffix
	channelModel := "http-replay-model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModel, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MaxTotalAttempts = 1
	})
	apiKey := &model.APIKey{Name: "http-replay-key-" + suffix, APIKey: "sk-http-replay-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create http replay api key: %v", err)
	}
	engine := gin.New()
	engine.POST("/v1/responses", middleware.APIKeyAuth(), Forward(llm.APIFormatOpenAIResponse))
	server := httptest.NewServer(engine)
	defer server.Close()

	post := func(body string) *http.Response {
		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/responses", body, map[string]string{
			"Authorization": "Bearer " + apiKey.APIKey,
		})
		if err != nil {
			t.Fatalf("post replay request: %v", err)
		}
		return resp
	}

	// Turn 1: HTTP 流式, 存档应捕获 response.completed 中的原样输出条目。
	resp1 := post(fmt.Sprintf(`{"model":%q,"instructions":"sys-http","tools":[{"type":"function","name":"lookup","parameters":{}}],"tool_choice":"auto","input":"hello","stream":true}`, groupName))
	body1, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || !strings.Contains(string(body1), `"id":"resp_http_1"`) ||
		!strings.Contains(string(body1), "reply1") {
		t.Fatalf("turn1 status=%d body=%s", resp1.StatusCode, body1)
	}
	upstream1 := decodeJSONMap(t, <-bodies)
	if _, ok := upstream1["previous_response_id"]; ok || !strings.Contains(string(upstream1["input"]), "hello") {
		t.Fatalf("turn1 upstream body = %s", upstream1)
	}

	// Turn 2: 非流式 HTTP 响应, 请求重建并补齐 instructions/tools/tool_choice。
	resp2 := post(fmt.Sprintf(`{"model":%q,"previous_response_id":"resp_http_1","input":"second","stream":false}`, groupName))
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("turn2 status=%d body=%s", resp2.StatusCode, body2)
	}
	var parsed2 struct {
		ID string `json:"id"` // 响应 ID。
	}
	if err := json.Unmarshal(body2, &parsed2); err != nil || parsed2.ID != "resp_http_2" {
		t.Fatalf("turn2 response body = %s err=%v", body2, err)
	}
	upstream2 := decodeJSONMap(t, <-bodies)
	if _, ok := upstream2["previous_response_id"]; ok {
		t.Fatalf("turn2 upstream body kept previous_response_id: %s", upstream2)
	}
	input2 := decodeRawArray(t, upstream2["input"])
	if len(input2) != 3 || !strings.Contains(string(upstream2["input"]), "hello") ||
		!strings.Contains(string(upstream2["input"]), "reply1") ||
		!strings.Contains(string(upstream2["input"]), "second") ||
		!strings.Contains(string(upstream2["instructions"]), "sys-http") ||
		!strings.Contains(string(upstream2["tools"]), `"lookup"`) ||
		string(upstream2["tool_choice"]) != `"auto"` {
		t.Fatalf("turn2 upstream body = %s", upstream2)
	}

	// Turn 3: 从非流式 JSON 响应捕获的输出再次续接。
	resp3 := post(fmt.Sprintf(`{"model":%q,"previous_response_id":"resp_http_2","input":"third","stream":true}`, groupName))
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK || !strings.Contains(string(body3), `"id":"resp_http_3"`) {
		t.Fatalf("turn3 status=%d body=%s", resp3.StatusCode, body3)
	}
	upstream3 := decodeJSONMap(t, <-bodies)
	if _, ok := upstream3["previous_response_id"]; ok {
		t.Fatalf("turn3 upstream body kept previous_response_id: %s", upstream3)
	}
	input3 := decodeRawArray(t, upstream3["input"])
	if len(input3) != 5 {
		t.Fatalf("turn3 input len = %d, want 5: %s", len(input3), upstream3["input"])
	}
	joined3 := string(upstream3["input"])
	for _, want := range []string{"hello", "reply1", "second", "reply2", "third"} {
		if !strings.Contains(joined3, want) {
			t.Fatalf("turn3 input missing %q: %s", want, joined3)
		}
	}
	if requests.Load() != 3 {
		t.Fatalf("upstream requests = %d, want 3", requests.Load())
	}
}

func TestHTTPUnknownPreviousResponseIDRejectedReturnsClearError(t *testing.T) {
	ensureWSTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"Previous response with id resp_missing not found","type":"invalid_request_error","code":"previous_response_not_found"}}`)
	}))
	defer upstream.Close()

	suffix := uniqueTestName("http-replay-error")
	groupName := "http-replay-error-group-" + suffix
	channelModel := "http-replay-error-model-" + suffix
	_, grantID := createTestChannelForServer(t, upstream, channelModel, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MaxTotalAttempts = 1
	})
	apiKey := &model.APIKey{Name: "http-replay-error-key-" + suffix, APIKey: "sk-http-replay-error-" + suffix, Enabled: true}
	if err := op.APIKeyCreate(apiKey, context.Background()); err != nil {
		t.Fatalf("create http replay error api key: %v", err)
	}
	engine := gin.New()
	engine.POST("/v1/responses", middleware.APIKeyAuth(), Forward(llm.APIFormatOpenAIResponse))
	server := httptest.NewServer(engine)
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/responses",
		fmt.Sprintf(`{"model":%q,"previous_response_id":"resp_missing","input":"hi","stream":true}`, groupName),
		map[string]string{"Authorization": "Bearer " + apiKey.APIKey})
	if err != nil {
		t.Fatalf("post rejected replay request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", resp.StatusCode, body)
	}
	var parsed struct {
		Error struct {
			Code    string `json:"code"`    // 错误码。
			Type    string `json:"type"`    // 错误类型。
			Message string `json:"message"` // 错误说明。
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("decode error body %s: %v", body, err)
	}
	if parsed.Error.Code != "previous_response_not_found" || parsed.Error.Type != "invalid_request_error" ||
		!strings.Contains(strings.ToLower(parsed.Error.Message), "previous response") {
		t.Fatalf("error body = %s, want clear previous_response_not_found", body)
	}
}

func TestWSUnknownPreviousResponseIDPassThrough(t *testing.T) {
	ensureWSTestDB(t)
	messages := make(chan []byte, 2)
	var turn atomic.Int32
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
		_, data, err := conn.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		messages <- data
		id := fmt.Sprintf("resp_unknown_result_%d", turn.Add(1))
		created := fmt.Sprintf(`{"type":"response.created","sequence_number":0,"response":{"id":%q,"object":"response","status":"in_progress","model":"upstream-model","output":[]}}`, id)
		completed := fmt.Sprintf(`{"type":"response.completed","sequence_number":1,"response":{"id":%q,"object":"response","status":"completed","model":"upstream-model","output":[]}}`, id)
		for _, event := range []string{created, completed} {
			if err := writeTestWSMessage(conn, event); err != nil {
				return
			}
		}
		_ = waitTestWSClose(conn, 5*time.Second)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)
	group, err := op.GroupGetByNameForRelay(env.groupName)
	if err != nil {
		t.Fatalf("load group: %v", err)
	}

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_unknown","input":"hi","x_extra":true}`, env.groupName))
	events, _ := env.readUntilTerminal(t, 5*time.Second)
	if len(events) != 2 || events[1]["response"].(map[string]any)["id"] != "resp_unknown_result_1" {
		t.Fatalf("unknown prev id turn events = %+v", events)
	}
	msg1 := decodeJSONMap(t, <-messages)
	if string(msg1["previous_response_id"]) != `"resp_unknown"` {
		t.Fatalf("unknown previous_response_id should pass through: %s", msg1["previous_response_id"])
	}
	if !strings.Contains(string(msg1["input"]), "hi") || string(msg1["x_extra"]) != "true" {
		t.Fatalf("unknown prev id request body = %s", msg1)
	}
	// 因本地缺少完整历史, 本轮结果不应生成可供续传的存档。
	if got := loadResponsesReplayState(env.apiKey.ID, group.ID, env.groupName, "resp_unknown_result_1"); got != nil {
		t.Fatalf("unknown-history pass-through should not store replay state: %+v", got)
	}
	// 下一轮仍按未知 ID 原样透传。
	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_unknown_result_1","input":"next"}`, env.groupName))
	env.readUntilTerminal(t, 5*time.Second)
	msg2 := decodeJSONMap(t, <-messages)
	if string(msg2["previous_response_id"]) != `"resp_unknown_result_1"` {
		t.Fatalf("second unknown previous_response_id should pass through: %s", msg2["previous_response_id"])
	}
}

func TestWSUnknownPreviousResponseIDRejectedReturnsClearError(t *testing.T) {
	ensureWSTestDB(t)
	var httpRequests atomic.Int32
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWSUpgradeRequest(r) {
			http.Error(w, "websocket not supported", http.StatusMethodNotAllowed)
			return
		}
		httpRequests.Add(1)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"Previous response with id resp_missing not found","type":"invalid_request_error","code":"previous_response_not_found"}}`)
	})
	env := newWSRawUpstreamEnv(t, upstream, nil)

	env.writeText(t, fmt.Sprintf(`{"type":"response.create","model":%q,"previous_response_id":"resp_missing","input":"hi"}`, env.groupName))
	event, _, err := env.readEvent(5 * time.Second)
	if err != nil {
		t.Fatalf("read rejection event: %v", err)
	}
	if event["type"] != "error" || event["status"] != float64(http.StatusConflict) {
		t.Fatalf("rejection event = %+v", event)
	}
	detail := mustErrorDetail(t, event)
	if detail["code"] != "previous_response_not_found" || detail["type"] != "invalid_request_error" {
		t.Fatalf("rejection detail = %+v", detail)
	}
	message, _ := detail["message"].(string)
	if !strings.Contains(strings.ToLower(message), "previous response") {
		t.Fatalf("rejection message = %q, want clear previous response error", message)
	}
	if httpRequests.Load() != 1 {
		t.Fatalf("upstream HTTP requests = %d, want 1", httpRequests.Load())
	}
	state := waitWSRequestState(t, env.groupName, func(s RequestState) bool { return s.Status == StatusFailed })
	if !strings.Contains(state.Error, "previous_response_not_found") {
		t.Fatalf("failed state error = %q", state.Error)
	}
}
