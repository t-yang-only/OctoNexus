package relay

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
)

func TestRequestStateFinishRecordsTokenMonitor(t *testing.T) {
	// 复用 TestMain 初始化的共享测试库, 用唯一模型名/分组 ID/日期隔离本用例数据。
	const targetModel = "monitor-target-model-9301"
	ctx := context.Background()
	if _, err := op.LLMGet(targetModel); err != nil {
		if err := op.LLMCreate(model.LLMInfo{
			Name:     targetModel,
			LLMPrice: model.LLMPrice{Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 0.25},
		}, ctx); err != nil {
			t.Fatalf("create llm price: %v", err)
		}
	}
	var createdIDs []uint64
	var createdStates []*RequestState
	t.Cleanup(func() {
		mu.Lock()
		for _, id := range createdIDs {
			delete(requests, id)
		}
		mu.Unlock()
		for _, state := range createdStates {
			if state.requestCancel != nil {
				state.requestCancel()
			}
		}
	})
	track := func(state *RequestState) *RequestState {
		createdIDs = append(createdIDs, state.ID)
		createdStates = append(createdStates, state)
		return state
	}

	// 故意使用非今天的本地日期, 验证日聚合按请求开始时间归日。
	started := time.Date(2025, 6, 7, 23, 59, 0, 0, time.Local)

	success := track(newRequestState(ctx, "group-monitor-a", "high", 9301, model.ProtocolOpenAIChatCompletion, `{}`, 0))
	success.StartedAt = started
	success.startRound(func() {}, 942, "channel-x", "key-y", targetModel, model.ProtocolAnthropicMessage, 7701)
	if success.KeyID != 7701 {
		t.Fatalf("KeyID after startRound = %d, want 7701", success.KeyID)
	}
	success.markSucceeded(`{"ok":true}`, &llm.Usage{
		PromptTokens:        1000,
		CompletionTokens:    500,
		PromptTokensDetails: &llm.PromptTokensDetails{CachedTokens: 100, WriteCachedTokens: 50},
	})

	failed := track(newRequestState(ctx, "group-monitor-b", "", 9302, model.ProtocolOpenAIChatCompletion, `{}`, 0))
	failed.StartedAt = started
	failed.startRound(func() {}, 943, "channel-z", "key-z", "missing-model", model.ProtocolOpenAIChatCompletion, 7702)
	failed.markFailed(errors.New("upstream failed"), "", nil)

	canceled := track(newRequestState(ctx, "group-monitor-b", "", 9302, model.ProtocolOpenAIChatCompletion, `{}`, 0))
	canceled.StartedAt = started
	canceled.startRound(func() {}, 944, "channel-c", "key-c", "missing-model", model.ProtocolAnthropicMessage, 7703)
	canceled.markCanceled(context.Canceled, "", nil)

	// 未传可选 keyID 的旧调用点按轮次清零, 不残留上一轮凭据主键。
	reset := track(newRequestState(ctx, "group-monitor-reset", "", 9303, model.ProtocolOpenAIChatCompletion, `{}`, 0))
	reset.startRound(func() {}, 945, "channel-r", "key-r", "model-r", model.ProtocolOpenAIChatCompletion, 7799)
	if reset.KeyID != 7799 {
		t.Fatalf("KeyID with explicit arg = %d, want 7799", reset.KeyID)
	}
	reset.startRound(func() {}, 946, "channel-r", "key-r", "model-r", model.ProtocolOpenAIChatCompletion)
	if reset.KeyID != 0 {
		t.Fatalf("KeyID after variadic reset = %d, want 0", reset.KeyID)
	}

	groups, err := op.StatsMonitorGroupDailyList(ctx, "20250607", "20250607")
	if err != nil {
		t.Fatalf("StatsMonitorGroupDailyList failed: %v", err)
	}
	groupByKey := make(map[string]model.StatsGroupDaily, len(groups))
	for _, row := range groups {
		groupByKey[row.GroupKey] = row
	}
	wantCost := (850*1.0 + 100*0.5 + 50*0.25 + 500*2.0) / 1_000_000
	groupSuccess, ok := groupByKey["group:9301"]
	if !ok {
		t.Fatalf("missing group:9301 row: %+v", groups)
	}
	if groupSuccess.GroupID != 9301 || groupSuccess.GroupName != "group-monitor-a" ||
		groupSuccess.InputToken != 1000 || groupSuccess.OutputToken != 500 ||
		groupSuccess.CachedToken != 100 || groupSuccess.WriteCachedToken != 50 ||
		groupSuccess.RequestSuccess != 1 || groupSuccess.RequestFailed != 0 ||
		math.Abs(groupSuccess.InputCost+groupSuccess.OutputCost-wantCost) > 1e-9 {
		t.Fatalf("unexpected group:9301 monitor row: %+v", groupSuccess)
	}
	groupFailed, ok := groupByKey["group:9302"]
	if !ok {
		t.Fatalf("missing group:9302 row: %+v", groups)
	}
	if groupFailed.RequestSuccess != 0 || groupFailed.RequestFailed != 2 || groupFailed.InputToken != 0 {
		t.Fatalf("unexpected group:9302 monitor row (failed+canceled): %+v", groupFailed)
	}

	keys, err := op.StatsMonitorKeyDailyList(ctx, "20250607", "20250607")
	if err != nil {
		t.Fatalf("StatsMonitorKeyDailyList failed: %v", err)
	}
	keyByKey := make(map[string]model.StatsKeyDaily, len(keys))
	for _, row := range keys {
		keyByKey[row.KeyKey] = row
	}
	keySuccess, ok := keyByKey["key:7701"]
	if !ok {
		t.Fatalf("missing key:7701 row: %+v", keys)
	}
	if keySuccess.ChannelID != 942 || keySuccess.ChannelName != "channel-x" ||
		keySuccess.KeyID != 7701 || keySuccess.KeyName != "key-y" ||
		keySuccess.InputToken != 1000 || keySuccess.OutputToken != 500 ||
		keySuccess.CachedToken != 100 || keySuccess.WriteCachedToken != 50 ||
		keySuccess.RequestSuccess != 1 || keySuccess.RequestFailed != 0 ||
		math.Abs(keySuccess.InputCost+keySuccess.OutputCost-wantCost) > 1e-9 {
		t.Fatalf("unexpected key:7701 monitor row: %+v", keySuccess)
	}
	for _, key := range []string{"key:7702", "key:7703"} {
		row, ok := keyByKey[key]
		if !ok || row.RequestSuccess != 0 || row.RequestFailed != 1 {
			t.Fatalf("unexpected failed/canceled key row %s: %+v (present=%v)", key, row, ok)
		}
	}
}
