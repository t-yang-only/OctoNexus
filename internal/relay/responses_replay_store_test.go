package relay

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/looplj/axonhub/llm"
)

func TestResponsesReplayStoreKeyAndIsolation(t *testing.T) {
	resetResponsesReplayStore()
	defer resetResponsesReplayStore()

	if key := responsesReplayStateKey(1, 10, "", "resp_1"); key != "" {
		t.Fatalf("empty model key = %q, want empty", key)
	}
	if key := responsesReplayStateKey(1, 10, "gpt-4", ""); key != "" {
		t.Fatalf("empty response id key = %q, want empty", key)
	}
	sameA := responsesReplayStateKey(1, 10, "gpt-4", "resp_1")
	sameB := responsesReplayStateKey(1, 10, "gpt-4", "resp_1")
	if sameA == "" || sameA != sameB {
		t.Fatalf("stable key expected, got %q and %q", sameA, sameB)
	}
	if responsesReplayStateKey(2, 10, "gpt-4", "resp_1") == sameA ||
		responsesReplayStateKey(1, 11, "gpt-4", "resp_1") == sameA ||
		responsesReplayStateKey(1, 10, "gpt-4-mini", "resp_1") == sameA ||
		responsesReplayStateKey(1, 10, "gpt-4", "resp_2") == sameA {
		t.Fatalf("state key must isolate api key, group, model and response id")
	}

	state := &responsesReplayState{
		RequestModel:   "gpt-4",
		LastResponseID: "resp_1",
		HistoryItems:   []json.RawMessage{json.RawMessage(`{"role":"user","content":"hello"}`)},
		Instructions:   json.RawMessage(`"be nice"`),
	}
	storeResponsesReplayState(1, 10, "gpt-4", state, time.Minute)
	loaded := loadResponsesReplayState(1, 10, "gpt-4", "resp_1")
	if loaded == nil || loaded.LastResponseID != "resp_1" || len(loaded.HistoryItems) != 1 ||
		string(loaded.Instructions) != `"be nice"` {
		t.Fatalf("loaded state = %+v", loaded)
	}
	// 修改读出的副本不影响存档。
	loaded.HistoryItems[0] = json.RawMessage(`{"role":"user","content":"mutated"}`)
	loaded.Instructions = json.RawMessage(`"changed"`)
	again := loadResponsesReplayState(1, 10, "gpt-4", "resp_1")
	if again == nil || !strings.Contains(string(again.HistoryItems[0]), "hello") || string(again.Instructions) != `"be nice"` {
		t.Fatalf("stored state was mutated through loaded copy: %+v", again)
	}
	if loadResponsesReplayState(2, 10, "gpt-4", "resp_1") != nil ||
		loadResponsesReplayState(1, 11, "gpt-4", "resp_1") != nil ||
		loadResponsesReplayState(1, 10, "gpt-4-mini", "resp_1") != nil {
		t.Fatalf("state leaked across isolation dimensions")
	}
}

func TestResponsesReplayStoreTTLAndSweep(t *testing.T) {
	resetResponsesReplayStore()
	defer resetResponsesReplayStore()

	expired := &responsesReplayState{
		RequestModel:   "gpt-4",
		LastResponseID: "resp_short",
		HistoryItems:   []json.RawMessage{json.RawMessage(`{"role":"user","content":"short"}`)},
	}
	storeResponsesReplayState(1, 10, "gpt-4", expired, 10*time.Millisecond)
	if responsesReplayStoreStats.entries.Load() != 1 {
		t.Fatalf("entries = %d, want 1", responsesReplayStoreStats.entries.Load())
	}
	if loaded := loadResponsesReplayState(1, 10, "gpt-4", "resp_short"); loaded == nil {
		t.Fatalf("expected state before expiration")
	}
	time.Sleep(25 * time.Millisecond)
	if loaded := loadResponsesReplayState(1, 10, "gpt-4", "resp_short"); loaded != nil {
		t.Fatalf("expected nil after TTL expiration, got %+v", loaded)
	}
	if responsesReplayStoreStats.entries.Load() != 0 || responsesReplayStoreStats.totalSize.Load() != 0 {
		t.Fatalf("expired lazy load did not update stats: entries=%d size=%d",
			responsesReplayStoreStats.entries.Load(), responsesReplayStoreStats.totalSize.Load())
	}

	// 未被读取的过期条目由定期清理移除。
	storeResponsesReplayState(1, 10, "gpt-4", expired, 10*time.Millisecond)
	time.Sleep(25 * time.Millisecond)
	sweepExpiredResponsesReplayStates()
	if responsesReplayStoreStats.entries.Load() != 0 || responsesReplayStoreStats.totalSize.Load() != 0 {
		t.Fatalf("sweep did not remove expired state: entries=%d size=%d",
			responsesReplayStoreStats.entries.Load(), responsesReplayStoreStats.totalSize.Load())
	}
}

func TestResponsesReplayStoreLimits(t *testing.T) {
	resetResponsesReplayStore()
	defer resetResponsesReplayStore()

	// 空响应 ID 与超大状态不落存档。
	storeResponsesReplayState(1, 10, "gpt-4", &responsesReplayState{RequestModel: "gpt-4"}, time.Minute)
	if responsesReplayStoreStats.entries.Load() != 0 {
		t.Fatalf("state without response id should not be stored")
	}
	oversized := &responsesReplayState{
		RequestModel:   "gpt-4",
		LastResponseID: "resp_oversized",
		HistoryItems: []json.RawMessage{
			json.RawMessage(`{"role":"user","content":"` + strings.Repeat("x", responsesReplayMaxStateBytes) + `"}`),
		},
	}
	storeResponsesReplayState(1, 10, "gpt-4", oversized, time.Minute)
	if loadResponsesReplayState(1, 10, "gpt-4", "resp_oversized") != nil {
		t.Fatalf("oversized state should be skipped")
	}

	// 条目数超限后拒绝新条目。
	for i := 0; i < responsesReplayStoreMaxEntries+1; i++ {
		id := "resp_cap_" + strconv.Itoa(i)
		storeResponsesReplayState(1, 10, "gpt-4", &responsesReplayState{
			RequestModel:   "gpt-4",
			LastResponseID: id,
			HistoryItems:   []json.RawMessage{json.RawMessage(`{"role":"user","content":"tiny"}`)},
		}, time.Minute)
	}
	if got := responsesReplayStoreStats.entries.Load(); got != responsesReplayStoreMaxEntries {
		t.Fatalf("entries = %d, want cap %d", got, responsesReplayStoreMaxEntries)
	}
}

func TestPrepareResponsesReplayPlanMergesHistoryAndConfig(t *testing.T) {
	resetResponsesReplayStore()
	defer resetResponsesReplayStore()

	history := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"first","x_input_extra":1}`),
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}","x_tool_extra":true}`),
	}
	storeResponsesReplayState(7, 70, "gpt-group", &responsesReplayState{
		RequestModel:       "gpt-group",
		LastResponseID:     "resp_prev",
		PreviousResponseID: "resp_before",
		HistoryItems:       history,
		OutputItems:        []json.RawMessage{history[1]},
		Instructions:       json.RawMessage(`"be nice"`),
		Tools:              json.RawMessage(`[{"type":"function","name":"lookup","parameters":{}}]`),
		ToolChoice:         json.RawMessage(`"auto"`),
		ParallelToolCalls:  json.RawMessage(`false`),
	}, time.Minute)

	original := []byte(`{
		"model":"gpt-group",
		"previous_response_id":"resp_prev",
		"conversation":{"id":"conv_1"},
		"input":"second",
		"x_request_extra":{"nested":[1,2,3]},
		"stream":true
	}`)
	originalCopy := append([]byte(nil), original...)
	plan := prepareResponsesReplayPlan(7, 70, "gpt-group", original)
	if !plan.Replayed || !plan.CanStore || plan.RequestedPreviousResponseID != "resp_prev" {
		t.Fatalf("plan = %+v, want replayed with store enabled", plan)
	}
	if string(original) != string(originalCopy) {
		t.Fatalf("prepareResponsesReplayPlan mutated original body")
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(plan.Body, &payload); err != nil {
		t.Fatalf("decode replayed body: %v", err)
	}
	if _, ok := payload["previous_response_id"]; ok {
		t.Fatalf("previous_response_id not removed: %s", plan.Body)
	}
	if _, ok := payload["conversation"]; ok {
		t.Fatalf("conversation not removed: %s", plan.Body)
	}
	var input []json.RawMessage
	if err := json.Unmarshal(payload["input"], &input); err != nil {
		t.Fatalf("decode input: %v (body=%s)", err, plan.Body)
	}
	if len(input) != 3 {
		t.Fatalf("merged input len = %d, want 3: %s", len(input), payload["input"])
	}
	if !strings.Contains(string(input[0]), `"x_input_extra":1`) {
		t.Fatalf("history input item lost unknown fields: %s", input[0])
	}
	if !strings.Contains(string(input[1]), `"x_tool_extra":true`) {
		t.Fatalf("history output item lost unknown fields: %s", input[1])
	}
	if !strings.Contains(string(input[2]), "second") || !strings.Contains(string(input[2]), `"role":"user"`) {
		t.Fatalf("new string input not converted to user item: %s", input[2])
	}
	if string(payload["instructions"]) != `"be nice"` {
		t.Fatalf("instructions not carried: %s", payload["instructions"])
	}
	if string(payload["tools"]) != `[{"type":"function","name":"lookup","parameters":{}}]` {
		t.Fatalf("tools not carried: %s", payload["tools"])
	}
	if string(payload["tool_choice"]) != `"auto"` || string(payload["parallel_tool_calls"]) != `false` {
		t.Fatalf("tool_choice/parallel_tool_calls not carried: %s / %s", payload["tool_choice"], payload["parallel_tool_calls"])
	}
	if !strings.Contains(string(payload["x_request_extra"]), `[1,2,3]`) {
		t.Fatalf("unknown request field lost: %s", payload["x_request_extra"])
	}

	// 客户端显式提供的会话配置优先于存档, 不被旧值覆盖。
	override := []byte(`{
		"previous_response_id":"resp_prev",
		"input":[{"role":"user","content":"third"}],
		"instructions":"new",
		"tools":[],
		"tool_choice":"none"
	}`)
	overridePlan := prepareResponsesReplayPlan(7, 70, "gpt-group", override)
	if !overridePlan.Replayed {
		t.Fatalf("override request should replay")
	}
	var overridePayload map[string]json.RawMessage
	if err := json.Unmarshal(overridePlan.Body, &overridePayload); err != nil {
		t.Fatalf("decode override body: %v", err)
	}
	if string(overridePayload["instructions"]) != `"new"` || string(overridePayload["tools"]) != `[]` ||
		string(overridePayload["tool_choice"]) != `"none"` {
		t.Fatalf("explicit config was overridden: %s", overridePlan.Body)
	}
}

func TestPrepareResponsesReplayPlanKeepsUnknownPassThrough(t *testing.T) {
	resetResponsesReplayStore()
	defer resetResponsesReplayStore()

	unknown := []byte(`{"model":"gpt-group","previous_response_id":"resp_unknown","input":"hi","stream":true}`)
	plan := prepareResponsesReplayPlan(1, 2, "gpt-group", unknown)
	if plan.Replayed || plan.CanStore || plan.Body != nil || plan.RequestedPreviousResponseID != "resp_unknown" {
		t.Fatalf("unknown previous id plan = %+v, want pass-through without store", plan)
	}
	noPrev := prepareResponsesReplayPlan(1, 2, "gpt-group", []byte(`{"model":"gpt-group","input":"hi"}`))
	if noPrev.Replayed || !noPrev.CanStore || noPrev.RequestedPreviousResponseID != "" {
		t.Fatalf("no previous id plan = %+v, want store enabled", noPrev)
	}
	conversation := prepareResponsesReplayPlan(1, 2, "gpt-group", []byte(`{"model":"gpt-group","input":"hi","conversation":"conv_1"}`))
	if conversation.Replayed || conversation.CanStore {
		t.Fatalf("conversation request plan = %+v, want no store", conversation)
	}
}

func TestStoreResponsesReplayTurnBuildsHistory(t *testing.T) {
	resetResponsesReplayStore()
	defer resetResponsesReplayStore()

	plan := responsesReplayPlan{RequestedPreviousResponseID: "resp_prev", CanStore: true}
	requestBody := []byte(`{
		"model":"gpt-group",
		"instructions":"sys",
		"input":[{"role":"user","content":"hello"}],
		"tools":[{"type":"function","name":"lookup","parameters":{}}],
		"tool_choice":"auto",
		"parallel_tool_calls":true
	}`)
	outputItems := []json.RawMessage{
		json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"world"}],"x_out":1}`),
	}
	storeResponsesReplayTurn(plan, 3, 30, "gpt-group", requestBody, "resp_new", outputItems)
	state := loadResponsesReplayState(3, 30, "gpt-group", "resp_new")
	if state == nil {
		t.Fatalf("replay state not stored")
	}
	if state.LastResponseID != "resp_new" || state.PreviousResponseID != "resp_prev" || len(state.HistoryItems) != 2 ||
		len(state.OutputItems) != 1 || string(state.Instructions) != `"sys"` ||
		string(state.ToolChoice) != `"auto"` || string(state.ParallelToolCalls) != `true` {
		t.Fatalf("stored state = %+v", state)
	}
	if !strings.Contains(string(state.HistoryItems[1]), `"x_out":1`) ||
		!strings.Contains(string(state.HistoryItems[1]), `"world"`) {
		t.Fatalf("output item not preserved: %s", state.HistoryItems[1])
	}
	// 不允许存档的计划不写入。
	storeResponsesReplayTurn(responsesReplayPlan{CanStore: false}, 3, 30, "gpt-group", requestBody, "resp_skipped", outputItems)
	if loadResponsesReplayState(3, 30, "gpt-group", "resp_skipped") != nil {
		t.Fatalf("plan with CanStore=false should not store")
	}
}

func TestResponsesOutputCollector(t *testing.T) {
	collector := &responsesOutputCollector{}
	collector.observe([]byte(`{"type":"response.created","response":{"id":"resp_x","output":[]}}`))
	collector.observe([]byte(`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","x":2}}`))
	collector.observe([]byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","x":1}}`))
	collector.observe([]byte(`{"type":"response.completed","response":{"id":"resp_x","output":[]}}`))
	if got := collector.responseIDValue(); got != "resp_x" {
		t.Fatalf("response ID = %q, want resp_x", got)
	}
	items := collector.outputItems()
	if len(items) != 2 || !strings.Contains(string(items[0]), `"type":"reasoning"`) ||
		!strings.Contains(string(items[1]), `"type":"message"`) {
		t.Fatalf("collected done items not ordered by output_index: %s", items)
	}

	terminal := &responsesOutputCollector{}
	terminal.observe([]byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","text":"stale"}}`))
	terminal.observe([]byte(`{"type":"response.completed","response":{"id":"resp_terminal","output":[{"type":"message","text":"final","x":9}]}}`))
	terminalItems := terminal.outputItems()
	if terminal.responseIDValue() != "resp_terminal" || len(terminalItems) != 1 ||
		!strings.Contains(string(terminalItems[0]), `"x":9`) || strings.Contains(string(terminalItems[0]), "stale") {
		t.Fatalf("terminal output not preferred: id=%q items=%s", terminal.responseIDValue(), terminalItems)
	}
}

func TestParseResponsesReplayResponseBody(t *testing.T) {
	id, items := parseResponsesReplayResponseBody([]byte(`{"id":"resp_json","output":[{"type":"message","x":1}]}`))
	if id != "resp_json" || len(items) != 1 || !strings.Contains(string(items[0]), `"x":1`) {
		t.Fatalf("parsed id=%q items=%s", id, items)
	}
	if id, items := parseResponsesReplayResponseBody([]byte(`not json`)); id != "" || items != nil {
		t.Fatalf("invalid body should parse empty, got %q %s", id, items)
	}
}

func TestNormalizePreviousResponseError(t *testing.T) {
	generic := errors.New("upstream exploded")
	if normalizePreviousResponseError(generic) != generic {
		t.Fatalf("generic error should be unchanged")
	}
	for _, err := range []error{
		&llm.ResponseError{Detail: llm.ErrorDetail{Code: "previous_response_not_found", Message: "Unknown response ID"}},
		errors.New(`upstream responded 400 Bad Request: {"error":{"code":"previous_response_not_found","message":"Unknown response ID"}}`),
		errors.New("Previous response with id resp_missing not found"),
	} {
		normalized := normalizePreviousResponseError(err)
		var responseErr *llm.ResponseError
		if !errors.As(normalized, &responseErr) || responseErr.StatusCode != http.StatusConflict ||
			responseErr.Detail.Code != "previous_response_not_found" ||
			responseErr.Detail.Type != "invalid_request_error" ||
			!strings.Contains(strings.ToLower(responseErr.Detail.Message), "previous response") {
			t.Fatalf("normalized error = %#v, want clear previous_response_not_found", normalized)
		}
	}
}
