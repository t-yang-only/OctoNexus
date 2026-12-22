package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bestruirui/octopus/internal/accounttest"
	"github.com/bestruirui/octopus/internal/model"
)

func mockCapabilityReply(entry accounttest.CapabilityCatalogCase, variant string) string {
	if len(entry.Rules) == 0 {
		return "manual reply for " + entry.ID
	}
	rule := entry.Rules[0]
	switch rule.Kind {
	case "json":
		return `{"ok": true}`
	case "noComma":
		return "A response without commas"
	case "bullets":
		parts := make([]string, rule.Count)
		for i := range parts {
			parts[i] = "* point"
		}
		return strings.Join(parts, "\n")
	case "placeholders":
		parts := make([]string, rule.Count)
		for i := range parts {
			parts[i] = "[field]"
		}
		return strings.Join(parts, " ")
	case "choice":
		if variant == "wrong" {
			return "Answer: Z"
		}
		return "Answer: " + rule.Answer
	case "boldInteger":
		return "The answer is **" + rule.Answer + "**."
	case "solution":
		answers := make([]string, len(rule.Answers))
		for i, answer := range rule.Answers {
			if variant == "partial" && i > 0 {
				answers[i] = "wrong"
			} else {
				answers[i] = answer
			}
		}
		return "Reasoning.\n<solution>" + strings.Join(answers, ", ") + "</solution>"
	case "jsonFields":
		values := map[string]any{}
		for i, field := range rule.Fields {
			if variant == "partial" && i == 0 {
				values[field.Name] = "__wrong__"
			} else {
				values[field.Name] = field.Value
			}
		}
		encoded, _ := json.Marshal(values)
		return string(encoded)
	default:
		return ""
	}
}

func TestRunCapabilityBenchmarkWithMockUpstream(t *testing.T) {
	ensureWSTestDB(t)
	t.Setenv("OCTONEXUS_CAPABILITY_HISTORY", t.TempDir()+"/capability.json")

	caseIDs := []string{"ifeval1075", "simple1", "livezebra5", "animation"}
	replies := map[string]string{}
	for _, id := range caseIDs {
		entry, ok := accounttest.CapabilityCaseByID(id)
		if !ok {
			t.Fatalf("missing catalog case %s", id)
		}
		variant := ""
		if id == "livezebra5" {
			variant = "partial"
		}
		replies[entry.Prompt] = mockCapabilityReply(entry, variant)
	}
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer upstream-secret" {
			t.Errorf("unexpected auth header %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Cap-Test") != "present" {
			t.Errorf("custom header missing")
		}
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			ReasoningEffort string `json:"reasoning_effort"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Errorf("invalid request body: %v", err)
			return
		}
		if request.Model == "" || request.Stream {
			t.Errorf("unexpected model/stream: %+v", request)
		}
		if request.ReasoningEffort != "high" {
			t.Errorf("effort=%q", request.ReasoningEffort)
		}
		if len(request.Messages) < 2 || request.Messages[0].Role != "system" || !strings.Contains(request.Messages[0].Content, "Do not use external tools") {
			t.Errorf("delivery instructions missing: %+v", request.Messages)
		}
		prompt := ""
		if len(request.Messages) > 1 {
			prompt = request.Messages[len(request.Messages)-1].Content
		}
		reply, ok := replies[prompt]
		if !ok {
			reply = "unexpected prompt"
		}
		w.Header().Set("Content-Type", "application/json")
		payload := map[string]any{
			"id":    "chatcmpl-cap",
			"model": "mock-cap-model",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": reply},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 7, "total_tokens": 19},
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer upstream.Close()

	modelName := "capability-test-" + uniqueTestName("model")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
		detail.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Cap-Test", HeaderValue: "present"}}
	})

	result, err := RunCapabilityBenchmark(context.Background(), accounttest.CapabilityRunRequest{
		BatchID:   "cap-batch-1",
		ChannelID: channelID,
		KeyName:   "default",
		Model:     modelName,
		Effort:    "high",
		CaseIDs:   caseIDs,
	})
	if err != nil {
		t.Fatalf("RunCapabilityBenchmark failed: %v", err)
	}
	if result.Status != "completed" {
		t.Fatalf("status=%q error=%q", result.Status, result.Error)
	}
	if requests.Load() != 4 {
		t.Fatalf("expected 4 upstream requests, got %d", requests.Load())
	}
	if result.Protocol != uint8(model.ProtocolOpenAIChatCompletion) {
		t.Fatalf("protocol=%d", result.Protocol)
	}
	if len(result.Cases) != 4 {
		t.Fatalf("cases=%d", len(result.Cases))
	}
	byID := map[string]accounttest.CapabilityCaseResult{}
	for _, item := range result.Cases {
		byID[item.CaseID] = item
	}
	if score := byID["ifeval1075"].Score; score == nil || score.Status != "passed" || score.Total != 1 || score.Passed != 1 {
		t.Fatalf("ifeval1075 score=%+v", score)
	}
	if score := byID["simple1"].Score; score == nil || score.Status != "passed" || score.Answer == nil || *score.Answer != "passed" {
		t.Fatalf("simple1 score=%+v", score)
	}
	if score := byID["livezebra5"].Score; score == nil || score.Status != "partial" || score.Passed != 1 || score.Total != 4 || score.Answer == nil || *score.Answer != "partial" {
		t.Fatalf("livezebra5 score=%+v", score)
	}
	if item := byID["animation"]; item.Graded || item.Score != nil || item.Status != "completed" || item.Reply == "" {
		t.Fatalf("animation result=%+v", item)
	}
	for _, item := range result.Cases {
		if item.ResponseModel != "mock-cap-model" || item.Usage == nil || item.Usage.TotalTokens != 19 {
			t.Fatalf("telemetry missing: %+v", item)
		}
	}
	agg := result.Aggregate
	if agg.TotalCases != 4 || agg.CompletedCases != 4 || agg.FailedCases != 0 || agg.GradedCases != 3 || agg.ManualCases != 1 {
		t.Fatalf("aggregate counts=%+v", agg)
	}
	if agg.PassedChecks != 3 || agg.TotalChecks != 6 || agg.Score == nil || *agg.Score != 0.5 {
		t.Fatalf("aggregate checks=%+v", agg)
	}
	if agg.Verdict != "average" || agg.PassedCases != 2 || agg.PartialCases != 1 {
		t.Fatalf("aggregate verdict=%+v", agg)
	}
	if len(agg.Categories) != 4 {
		t.Fatalf("categories=%+v", agg.Categories)
	}
	if agg.Categories[0].Suite != "IFEval" || agg.Categories[0].Verdict != "excellent" {
		t.Fatalf("ifeval category=%+v", agg.Categories[0])
	}
	if agg.Categories[2].Suite != "LiveBench" || agg.Categories[2].Verdict != "weak" {
		t.Fatalf("livebench category=%+v", agg.Categories[2])
	}
	if agg.Categories[3].Suite != "Manual" || agg.Categories[3].Verdict != "manual_only" {
		t.Fatalf("manual category=%+v", agg.Categories[3])
	}

	if err := accounttest.AppendCapabilityHistory(result); err != nil {
		t.Fatalf("append history: %v", err)
	}
	history := accounttest.ListCapabilityHistory()
	if len(history.Batches) != 1 || history.Batches[0].ID != "cap-batch-1" || len(history.Batches[0].Items) != 1 {
		t.Fatalf("history=%+v", history)
	}
}

func TestCapabilityValidationAndCustomCase(t *testing.T) {
	ensureWSTestDB(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		_ = json.NewDecoder(r.Body).Decode(&request)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-custom", "model": "custom-model",
			"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "Custom reply"}}},
		})
	}))
	defer upstream.Close()
	modelName := "capability-custom-" + uniqueTestName("model")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

	if _, err := RunCapabilityBenchmark(context.Background(), accounttest.CapabilityRunRequest{
		ChannelID: channelID, Model: modelName, CaseIDs: []string{"unknown-case"},
	}); err == nil {
		t.Fatalf("unknown case must fail")
	}
	if _, err := RunCapabilityBenchmark(context.Background(), accounttest.CapabilityRunRequest{
		ChannelID: channelID, Model: modelName, CaseIDs: []string{"custom"},
	}); err == nil {
		t.Fatalf("custom case without prompt must fail")
	}
	result, err := RunCapabilityBenchmark(context.Background(), accounttest.CapabilityRunRequest{
		ChannelID: channelID, Model: modelName, CaseIDs: []string{"custom"}, CustomPrompt: "Say hello",
	})
	if err != nil {
		t.Fatalf("custom run failed: %v", err)
	}
	if result.Status != "completed" || len(result.Cases) != 1 || result.Cases[0].Prompt != "Say hello" || result.Cases[0].Graded {
		t.Fatalf("custom result=%+v", result)
	}
	if result.Aggregate.Verdict != "manual_only" {
		t.Fatalf("custom aggregate=%+v", result.Aggregate)
	}
}
