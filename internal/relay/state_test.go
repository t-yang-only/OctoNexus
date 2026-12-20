package relay

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
)

func TestRequestStateReasoningEffortLifecycle(t *testing.T) {
	ctx := context.Background()
	state := newRequestState(ctx, "group-model", " High ", 7, model.ProtocolOpenAIChatCompletion, `{"model":"group-model"}`, 0)
	t.Cleanup(func() {
		mu.Lock()
		delete(requests, state.ID)
		mu.Unlock()
	})

	if state.ClientReasoningEffort != "high" || state.ReasoningEffort != "high" {
		t.Fatalf("initial efforts = client:%q effective:%q", state.ClientReasoningEffort, state.ReasoningEffort)
	}

	round := state.startRound(func() {}, 12, "channel-a", "key-1", "upstream-model", model.ProtocolAnthropicMessage)
	if round != 1 {
		t.Fatalf("round = %d, want 1", round)
	}
	if state.ChannelID != 12 || state.ChannelName != "channel-a" || state.KeyName != "key-1" {
		t.Fatalf("channel metadata = %d %q %q", state.ChannelID, state.ChannelName, state.KeyName)
	}
	if state.TargetChannelKey != "channel-a · key-1" || state.TargetModel != "upstream-model" || state.TargetProtocol != model.ProtocolAnthropicMessage {
		t.Fatalf("target metadata = %q %q %v", state.TargetChannelKey, state.TargetModel, state.TargetProtocol)
	}
	if state.ReasoningEffort != "high" {
		t.Fatalf("round start effort = %q, want high", state.ReasoningEffort)
	}

	_, stream := OpenRequestStream()
	t.Cleanup(func() { CloseRequestStream(stream) })
	state.setReasoningEffort(" Low ")
	if state.ReasoningEffort != "low" || state.ClientReasoningEffort != "high" {
		t.Fatalf("efforts after set = client:%q effective:%q", state.ClientReasoningEffort, state.ReasoningEffort)
	}
	select {
	case snapshot := <-stream:
		if snapshot.ID != state.ID || snapshot.ReasoningEffort != "low" || snapshot.ClientReasoningEffort != "high" {
			t.Fatalf("unexpected published snapshot: %+v", snapshot)
		}
	case <-time.After(time.Second):
		t.Fatalf("setReasoningEffort did not publish snapshot")
	}

	// 相同值不重复发布。
	state.setReasoningEffort("low")
	select {
	case snapshot := <-stream:
		t.Fatalf("unexpected snapshot for unchanged effort: %+v", snapshot)
	default:
	}

	// 新一轮开始必须重置为客户端原始值并更新渠道元数据。
	state.startRound(func() {}, 13, "channel-b", "key-2", "model-b", model.ProtocolOpenAIResponse)
	if state.ReasoningEffort != "high" || state.ChannelID != 13 || state.ChannelName != "channel-b" || state.KeyName != "key-2" {
		t.Fatalf("round 2 reset failed: %+v", state)
	}
	if state.TargetChannelKey != "channel-b · key-2" || state.TargetModel != "model-b" || state.TargetProtocol != model.ProtocolOpenAIResponse {
		t.Fatalf("round 2 target metadata = %q %q %v", state.TargetChannelKey, state.TargetModel, state.TargetProtocol)
	}
}

func TestRequestStateFinalizePersistsRequestLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relaylog.db")
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		Clear()
		_ = db.Close()
	})
	ctx := context.Background()
	if err := op.InitCache(); err != nil {
		t.Fatalf("init cache: %v", err)
	}
	if err := op.LLMCreate(model.LLMInfo{
		Name:     "target-model",
		LLMPrice: model.LLMPrice{Input: 1, Output: 2, CacheRead: 0.5, CacheWrite: 0.25},
	}, ctx); err != nil {
		t.Fatalf("create llm price: %v", err)
	}

	// 成功请求: 带思考等级覆盖、缓存用量与费用。
	success := newRequestState(ctx, "group-model", "high", 3, model.ProtocolOpenAIChatCompletion, `{"model":"group-model"}`, 0)
	success.startRound(func() {}, 42, "channel-x", "key-y", "target-model", model.ProtocolAnthropicMessage)
	success.setReasoningEffort("low")
	success.markSucceeded(`{"ok":true}`, &llm.Usage{
		PromptTokens:        1000,
		CompletionTokens:    500,
		PromptTokensDetails: &llm.PromptTokensDetails{CachedTokens: 100, WriteCachedTokens: 50},
	})

	// 失败请求: 保留错误与响应体。
	failed := newRequestState(ctx, "group-model", "", 4, model.ProtocolOpenAIChatCompletion, `{"model":"group-model"}`, 0)
	failed.startRound(func() {}, 43, "channel-z", "key-z", "missing-model", model.ProtocolOpenAIChatCompletion)
	failed.markFailed(errors.New("upstream failed"), "error-body", nil)

	// 取消请求: 状态为 canceled。
	canceled := newRequestState(ctx, "group-model", "medium", 5, model.ProtocolAnthropicMessage, `{"model":"group-model"}`, 0)
	canceled.startRound(func() {}, 44, "channel-c", "key-c", "missing-model", model.ProtocolAnthropicMessage)
	canceled.markCanceled(context.Canceled, "", nil)

	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := op.RequestLogFlush(flushCtx); err != nil {
		t.Fatalf("flush request logs: %v", err)
	}

	var successRow model.RequestLog
	if err := db.GetDB().Where("request_id = ?", success.ID).First(&successRow).Error; err != nil {
		t.Fatalf("read success log: %v", err)
	}
	if successRow.Status != "success" || successRow.Model != "group-model" ||
		successRow.ClientReasoningEffort != "high" || successRow.ReasoningEffort != "low" ||
		successRow.ChannelID != 42 || successRow.ChannelName != "channel-x" || successRow.KeyName != "key-y" ||
		successRow.TargetChannelKey != "channel-x · key-y" || successRow.TargetModel != "target-model" ||
		successRow.TargetProtocol != uint8(model.ProtocolAnthropicMessage) ||
		successRow.PromptTokens != 1000 || successRow.CompletionTokens != 500 ||
		successRow.CachedTokens != 100 || successRow.WriteCachedTokens != 50 ||
		successRow.Round != 1 || successRow.GroupID != 3 ||
		string(successRow.RequestBody) != `{"model":"group-model"}` || string(successRow.ResponseBody) != `{"ok":true}` {
		t.Fatalf("unexpected success log: %+v", successRow)
	}
	wantCost := (850*1.0 + 100*0.5 + 50*0.25 + 500*2.0) / 1_000_000
	if math.Abs(successRow.Cost-wantCost) > 1e-9 {
		t.Fatalf("cost = %v, want %v", successRow.Cost, wantCost)
	}

	var failedRow model.RequestLog
	if err := db.GetDB().Where("request_id = ?", failed.ID).First(&failedRow).Error; err != nil {
		t.Fatalf("read failed log: %v", err)
	}
	if failedRow.Status != "failed" || failedRow.Error != "upstream failed" ||
		failedRow.ChannelID != 43 || failedRow.ChannelName != "channel-z" ||
		string(failedRow.ResponseBody) != "error-body" || failedRow.Cost != 0 {
		t.Fatalf("unexpected failed log: %+v", failedRow)
	}

	var canceledRow model.RequestLog
	if err := db.GetDB().Where("request_id = ?", canceled.ID).First(&canceledRow).Error; err != nil {
		t.Fatalf("read canceled log: %v", err)
	}
	if canceledRow.Status != "canceled" || canceledRow.Error != context.Canceled.Error() ||
		canceledRow.ChannelID != 44 || canceledRow.ClientReasoningEffort != "medium" ||
		canceledRow.ReasoningEffort != "medium" {
		t.Fatalf("unexpected canceled log: %+v", canceledRow)
	}

	// 进程内记录清空后, 按请求 ID 取正文应回落到持久化日志。
	Clear()
	if got := RequestBody(success.ID); got != `{"model":"group-model"}` {
		t.Fatalf("RequestBody fallback = %q", got)
	}
	if got := ResponseBody(success.ID); got != `{"ok":true}` {
		t.Fatalf("ResponseBody fallback = %q", got)
	}
}
