package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/looplj/axonhub/llm"
)

const (
	responsesReplayStoreMaxEntries    = 10000             // 进程内最多保留的会话状态条目数。
	responsesReplayStoreMaxSize       = 100 * 1024 * 1024 // 进程内会话状态总字节上限。
	responsesReplayStoreSweepInterval = 5 * time.Minute   // 定期清理过期状态的间隔。
	responsesReplayMaxStateBytes      = 2 * 1024 * 1024   // 单条会话状态上限, 避免超大请求长期占用内存。
)

// responsesReplayStateTTL 是会话状态默认保留时长, 设为变量以便测试缩短。
var responsesReplayStateTTL = time.Hour

// responsesReplayState 保存一个已完成 Responses 回合的完整会话状态。
// HistoryItems 是截至该响应的完整输入历史(含历次输出条目), 续传请求直接在其后追加新输入即可重建自包含请求。
type responsesReplayState struct {
	RequestModel       string            // 客户端请求的模型名称, 即分组名称。
	LastResponseID     string            // 该状态对应的响应 ID。
	PreviousResponseID string            // 该响应续接的上一响应 ID; 首轮为空。
	HistoryItems       []json.RawMessage // 完整对话条目(输入 + 输出), 原样保留未知字段。
	OutputItems        []json.RawMessage // 该响应自身的输出条目。
	Instructions       json.RawMessage   // 最近一次请求的顶层 instructions。
	Tools              json.RawMessage   // 最近一次请求的 tools。
	ToolChoice         json.RawMessage   // 最近一次请求的 tool_choice。
	ParallelToolCalls  json.RawMessage   // 最近一次请求的 parallel_tool_calls。
}

type responsesReplayStateEntry struct {
	state     *responsesReplayState
	expiresAt time.Time
	size      int
}

var responsesReplayStore sync.Map

var responsesReplayStoreStats struct {
	entries   atomic.Int64
	totalSize atomic.Int64
}

func init() {
	go responsesReplayStoreSweeper()
}

func responsesReplayStoreSweeper() {
	ticker := time.NewTicker(responsesReplayStoreSweepInterval)
	defer ticker.Stop()
	for range ticker.C {
		sweepExpiredResponsesReplayStates()
	}
}

// sweepExpiredResponsesReplayStates 清理已过期的会话状态条目并同步统计。
func sweepExpiredResponsesReplayStates() {
	now := time.Now()
	responsesReplayStore.Range(func(key, value any) bool {
		entry, ok := value.(*responsesReplayStateEntry)
		if !ok || entry == nil {
			if responsesReplayStore.CompareAndDelete(key, value) {
				responsesReplayStoreStats.entries.Add(-1)
			}
			return true
		}
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			// 使用 CompareAndDelete 防止并发写入的新条目被误删。
			if responsesReplayStore.CompareAndDelete(key, entry) {
				responsesReplayStoreStats.entries.Add(-1)
				responsesReplayStoreStats.totalSize.Add(-int64(entry.size))
			}
		}
		return true
	})
}

// responsesReplayStateKey 生成按 API Key, 分组与响应 ID 隔离的会话状态键;
// 响应 ID 只保留哈希前缀, 避免异常长的 ID 撑大键。
func responsesReplayStateKey(apiKeyID, groupID int, requestModel, responseID string) string {
	requestModel = strings.TrimSpace(requestModel)
	responseID = strings.TrimSpace(responseID)
	if requestModel == "" || responseID == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(responseID))
	return fmt.Sprintf("%d:%d:%s:%s", apiKeyID, groupID, requestModel, hex.EncodeToString(hash[:])[:32])
}

func loadResponsesReplayState(apiKeyID, groupID int, requestModel, responseID string) *responsesReplayState {
	key := responsesReplayStateKey(apiKeyID, groupID, requestModel, responseID)
	if key == "" {
		return nil
	}
	value, ok := responsesReplayStore.Load(key)
	if !ok {
		return nil
	}
	entry, ok := value.(*responsesReplayStateEntry)
	if !ok || entry == nil || entry.state == nil {
		if responsesReplayStore.CompareAndDelete(key, value) {
			responsesReplayStoreStats.entries.Add(-1)
		}
		return nil
	}
	if !entry.expiresAt.IsZero() && time.Now().After(entry.expiresAt) {
		if responsesReplayStore.CompareAndDelete(key, entry) {
			responsesReplayStoreStats.entries.Add(-1)
			responsesReplayStoreStats.totalSize.Add(-int64(entry.size))
		}
		return nil
	}
	return cloneResponsesReplayState(entry.state)
}

func storeResponsesReplayState(apiKeyID, groupID int, requestModel string, state *responsesReplayState, ttl time.Duration) {
	requestModel = strings.TrimSpace(requestModel)
	if requestModel == "" || state == nil {
		return
	}
	responseID := strings.TrimSpace(state.LastResponseID)
	if responseID == "" {
		return
	}
	if ttl <= 0 {
		ttl = responsesReplayStateTTL
	}
	key := responsesReplayStateKey(apiKeyID, groupID, requestModel, responseID)
	if key == "" {
		return
	}
	cloned := cloneResponsesReplayState(state)
	if cloned == nil {
		return
	}
	cloned.RequestModel = requestModel

	estimatedSize := estimateResponsesReplayStateSize(cloned)
	if estimatedSize > responsesReplayMaxStateBytes {
		return
	}
	newEntry := &responsesReplayStateEntry{
		state:     cloned,
		expiresAt: time.Now().Add(ttl),
		size:      estimatedSize,
	}

	old, loaded := responsesReplayStore.Swap(key, newEntry)
	if loaded {
		if oldEntry, ok := old.(*responsesReplayStateEntry); ok && oldEntry != nil {
			responsesReplayStoreStats.totalSize.Add(int64(estimatedSize) - int64(oldEntry.size))
			if estimatedSize > oldEntry.size && responsesReplayStoreStats.totalSize.Load() > responsesReplayStoreMaxSize {
				if responsesReplayStore.CompareAndSwap(key, newEntry, oldEntry) {
					responsesReplayStoreStats.totalSize.Add(int64(oldEntry.size) - int64(estimatedSize))
				}
			}
		} else {
			responsesReplayStoreStats.totalSize.Add(int64(estimatedSize))
		}
		return
	}
	currentEntries := responsesReplayStoreStats.entries.Add(1)
	responsesReplayStoreStats.totalSize.Add(int64(estimatedSize))
	if currentEntries > responsesReplayStoreMaxEntries || responsesReplayStoreStats.totalSize.Load() > responsesReplayStoreMaxSize {
		if responsesReplayStore.CompareAndDelete(key, newEntry) {
			responsesReplayStoreStats.entries.Add(-1)
			responsesReplayStoreStats.totalSize.Add(-int64(estimatedSize))
		}
	}
}

func estimateResponsesReplayStateSize(state *responsesReplayState) int {
	if state == nil {
		return 0
	}
	size := 256 + len(state.RequestModel) + len(state.LastResponseID) + len(state.PreviousResponseID)
	size += len(state.Instructions) + len(state.Tools) + len(state.ToolChoice) + len(state.ParallelToolCalls)
	for _, item := range state.HistoryItems {
		size += len(item) + 32
	}
	for _, item := range state.OutputItems {
		size += len(item) + 32
	}
	return size
}

func cloneResponsesReplayState(state *responsesReplayState) *responsesReplayState {
	if state == nil {
		return nil
	}
	return &responsesReplayState{
		RequestModel:       strings.TrimSpace(state.RequestModel),
		LastResponseID:     strings.TrimSpace(state.LastResponseID),
		PreviousResponseID: strings.TrimSpace(state.PreviousResponseID),
		HistoryItems:       cloneRawJSONItems(state.HistoryItems),
		OutputItems:        cloneRawJSONItems(state.OutputItems),
		Instructions:       cloneRawJSONField(state.Instructions),
		Tools:              cloneRawJSONField(state.Tools),
		ToolChoice:         cloneRawJSONField(state.ToolChoice),
		ParallelToolCalls:  cloneRawJSONField(state.ParallelToolCalls),
	}
}

func cloneRawJSONItems(items []json.RawMessage) []json.RawMessage {
	if len(items) == 0 {
		return nil
	}
	cloned := make([]json.RawMessage, len(items))
	for i, item := range items {
		cloned[i] = append(json.RawMessage(nil), item...)
	}
	return cloned
}

func cloneRawJSONField(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return append(json.RawMessage(nil), trimmed...)
}

// resetResponsesReplayStore 清空进程内会话状态, 供测试隔离使用。
func resetResponsesReplayStore() {
	responsesReplayStore.Clear()
	responsesReplayStoreStats.entries.Store(0)
	responsesReplayStoreStats.totalSize.Store(0)
}

// responsesReplayPlan 描述一次 Responses 请求的本地会话重建与存档计划。
type responsesReplayPlan struct {
	RequestedPreviousResponseID string // 客户端请求携带的 previous_response_id。
	Replayed                    bool   // 是否已从本地存档重建完整请求体。
	CanStore                    bool   // 本轮成功后是否可写入完整会话状态。
	Body                        []byte // Replayed 为真时是移除 previous_response_id 后的完整请求体。
}

// prepareResponsesReplayPlan 检查 Responses 请求的 previous_response_id:
// 本地有完整存档时合并历史条目并移除续传字段, 否则保持原样透传给上游, 且因缺少完整历史不再存档本轮结果。
func prepareResponsesReplayPlan(apiKeyID, groupID int, requestModel string, body []byte) responsesReplayPlan {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return responsesReplayPlan{}
	}
	prevID := rawJSONString(payload["previous_response_id"])
	plan := responsesReplayPlan{
		RequestedPreviousResponseID: prevID,
		CanStore:                    prevID == "" && !rawJSONPresent(payload["conversation"]),
	}
	if prevID == "" {
		return plan
	}
	state := loadResponsesReplayState(apiKeyID, groupID, requestModel, prevID)
	if state == nil {
		return plan
	}
	currentItems, ok := decodeResponsesInputItems(payload["input"])
	if !ok {
		return plan
	}
	merged := make([]json.RawMessage, 0, len(state.HistoryItems)+len(currentItems))
	merged = append(merged, cloneRawJSONItems(state.HistoryItems)...)
	merged = append(merged, cloneRawJSONItems(currentItems)...)
	if len(merged) == 0 {
		return plan
	}
	mergedRaw, err := json.Marshal(merged)
	if err != nil {
		return plan
	}
	payload["input"] = mergedRaw
	delete(payload, "previous_response_id")
	delete(payload, "conversation")
	// 客户端本轮省略的会话级配置沿用上一轮的值, 使无状态上游仍能按完整上下文继续。
	carryResponsesReplayField(payload, "instructions", state.Instructions)
	carryResponsesReplayField(payload, "tools", state.Tools)
	carryResponsesReplayField(payload, "tool_choice", state.ToolChoice)
	carryResponsesReplayField(payload, "parallel_tool_calls", state.ParallelToolCalls)
	replayedBody, err := json.Marshal(payload)
	if err != nil {
		return plan
	}
	plan.Replayed = true
	plan.CanStore = true
	plan.Body = replayedBody
	return plan
}

func carryResponsesReplayField(payload map[string]json.RawMessage, name string, stored json.RawMessage) {
	if rawJSONPresent(payload[name]) {
		return
	}
	if storedValue := cloneRawJSONField(stored); len(storedValue) > 0 {
		payload[name] = storedValue
	}
}

func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func rawJSONPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// decodeResponsesInputItems 把 Responses 的 input 字段统一成原始条目数组:
// 字符串简写转成单条用户消息, 对象转成单元素数组, 数组原样保留条目字节。
func decodeResponsesInputItems(raw json.RawMessage) ([]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, true
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, false
		}
		item, err := json.Marshal(struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{Role: "user", Content: text})
		if err != nil {
			return nil, false
		}
		return []json.RawMessage{item}, true
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, false
		}
		return cloneRawJSONItems(items), true
	case '{':
		return []json.RawMessage{append(json.RawMessage(nil), trimmed...)}, true
	default:
		return nil, false
	}
}

type responsesReplayRequestSnapshot struct {
	InputItems        []json.RawMessage
	Instructions      json.RawMessage
	Tools             json.RawMessage
	ToolChoice        json.RawMessage
	ParallelToolCalls json.RawMessage
}

func parseResponsesReplayRequestSnapshot(body []byte) (responsesReplayRequestSnapshot, bool) {
	var snapshot responsesReplayRequestSnapshot
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return snapshot, false
	}
	items, ok := decodeResponsesInputItems(payload["input"])
	if !ok {
		return snapshot, false
	}
	snapshot.InputItems = items
	snapshot.Instructions = cloneRawJSONField(payload["instructions"])
	snapshot.Tools = cloneRawJSONField(payload["tools"])
	snapshot.ToolChoice = cloneRawJSONField(payload["tool_choice"])
	snapshot.ParallelToolCalls = cloneRawJSONField(payload["parallel_tool_calls"])
	return snapshot, true
}

// storeResponsesReplayTurn 在回合成功后把本轮完整输入历史与响应输出写入会话存档。
func storeResponsesReplayTurn(plan responsesReplayPlan, apiKeyID, groupID int, requestModel string, requestBody []byte, responseID string, outputItems []json.RawMessage) {
	responseID = strings.TrimSpace(responseID)
	if !plan.CanStore || responseID == "" {
		return
	}
	snapshot, ok := parseResponsesReplayRequestSnapshot(requestBody)
	if !ok {
		return
	}
	history := make([]json.RawMessage, 0, len(snapshot.InputItems)+len(outputItems))
	history = append(history, cloneRawJSONItems(snapshot.InputItems)...)
	history = append(history, cloneRawJSONItems(outputItems)...)
	if len(history) == 0 {
		return
	}
	state := &responsesReplayState{
		RequestModel:       strings.TrimSpace(requestModel),
		LastResponseID:     responseID,
		PreviousResponseID: strings.TrimSpace(plan.RequestedPreviousResponseID),
		HistoryItems:       history,
		OutputItems:        cloneRawJSONItems(outputItems),
		Instructions:       snapshot.Instructions,
		Tools:              snapshot.Tools,
		ToolChoice:         snapshot.ToolChoice,
		ParallelToolCalls:  snapshot.ParallelToolCalls,
	}
	storeResponsesReplayState(apiKeyID, groupID, requestModel, state, responsesReplayStateTTL)
}

// responsesOutputCollector 从 Responses 流式事件中收集响应 ID 与原始输出条目, 未知字段原样保留。
type responsesOutputCollector struct {
	responseID string
	terminalID string
	done       []json.RawMessage
	indexes    []int
	terminal   json.RawMessage
}

func (c *responsesOutputCollector) observe(event []byte) {
	var parsed struct {
		Type        string          `json:"type"`
		Item        json.RawMessage `json:"item"`
		OutputIndex *int            `json:"output_index"`
		Response    struct {
			ID     string          `json:"id"`
			Output json.RawMessage `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal(event, &parsed) != nil {
		return
	}
	if parsed.Response.ID != "" {
		c.responseID = parsed.Response.ID
	}
	switch parsed.Type {
	case "response.output_item.done":
		if len(parsed.Item) > 0 {
			index := len(c.done)
			if parsed.OutputIndex != nil {
				index = *parsed.OutputIndex
			}
			at := len(c.done)
			for at > 0 && c.indexes[at-1] > index {
				at--
			}
			c.done = slices.Insert(c.done, at, append(json.RawMessage(nil), parsed.Item...))
			c.indexes = slices.Insert(c.indexes, at, index)
		}
	case "response.completed", "response.incomplete":
		if items, err := decodeRawJSONArray(parsed.Response.Output); err == nil && len(items) > 0 {
			c.terminal = append(json.RawMessage(nil), parsed.Response.Output...)
			c.terminalID = parsed.Response.ID
		}
	}
}

func (c *responsesOutputCollector) responseIDValue() string {
	if c.terminalID != "" {
		return c.terminalID
	}
	return c.responseID
}

func (c *responsesOutputCollector) outputItems() []json.RawMessage {
	if len(c.terminal) > 0 {
		if items, err := decodeRawJSONArray(c.terminal); err == nil {
			return cloneRawJSONItems(items)
		}
	}
	return cloneRawJSONItems(c.done)
}

func decodeRawJSONArray(data json.RawMessage) ([]json.RawMessage, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	return cloneRawJSONItems(items), nil
}

// parseResponsesReplayResponseBody 从非流式 Responses 响应正文提取响应 ID 与原始输出条目。
func parseResponsesReplayResponseBody(body []byte) (string, []json.RawMessage) {
	var parsed struct {
		ID     string          `json:"id"`     // 响应唯一标识。
		Output json.RawMessage `json:"output"` // 输出条目数组。
	}
	if json.Unmarshal(body, &parsed) != nil {
		return "", nil
	}
	items, _ := decodeRawJSONArray(parsed.Output)
	return strings.TrimSpace(parsed.ID), items
}

// normalizePreviousResponseError 把上游拒绝未知 previous_response_id 的错误归一成客户端可识别的清晰错误。
// WS 客户端(如 Codex)识别 previous_response_not_found 后可不带续传 ID 重发完整请求。
func normalizePreviousResponseError(err error) error {
	if !isPreviousResponseNotFoundError(err) {
		return err
	}
	var existing *llm.ResponseError
	if errors.As(err, &existing) && existing != nil && existing.StatusCode == http.StatusConflict &&
		existing.Detail.Code == "previous_response_not_found" && existing.Detail.Type == "invalid_request_error" {
		return err
	}
	message := "previous response not found; restart the conversation without previous_response_id"
	if errors.As(err, &existing) && existing != nil && strings.TrimSpace(existing.Detail.Message) != "" {
		message += ": " + strings.TrimSpace(existing.Detail.Message)
	}
	return &llm.ResponseError{
		StatusCode: http.StatusConflict,
		Detail: llm.ErrorDetail{
			Code:    "previous_response_not_found",
			Type:    "invalid_request_error",
			Message: message,
		},
	}
}

func isPreviousResponseNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var responseErr *llm.ResponseError
	if errors.As(err, &responseErr) && responseErr != nil {
		code := strings.ToLower(strings.TrimSpace(responseErr.Detail.Code))
		if code == "previous_response_not_found" {
			return true
		}
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "previous_response_not_found") {
		return true
	}
	return strings.Contains(message, "previous response") && strings.Contains(message, "not found")
}
