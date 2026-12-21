package model

import (
	"encoding/json"
	"testing"
	"time"
)

func marshalJSONMap(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T failed: %v", value, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal %T failed: %v", value, err)
	}
	return decoded
}

func TestChannelModelMetaJSONShapes(t *testing.T) {
	metaMap := marshalJSONMap(t, ChannelModelMeta{
		MaxContextTokens: 128000,
		MaxOutputTokens:  4096,
		Capabilities:     []string{"vision", "tools"},
	})
	for _, key := range []string{"max_context_tokens", "max_output_tokens", "capabilities"} {
		if _, ok := metaMap[key]; !ok {
			t.Fatalf("ChannelModelMeta JSON missing %q: %+v", key, metaMap)
		}
	}
	if len(metaMap) != 3 {
		t.Fatalf("ChannelModelMeta JSON keys = %d, want 3: %+v", len(metaMap), metaMap)
	}

	modelMap := marshalJSONMap(t, ChannelModel{
		ID: 1, ChannelID: 2, Name: "gpt-test",
		MaxContextTokens: 128000, MaxOutputTokens: 4096, Capabilities: []string{"vision"},
	})
	if modelMap["max_context_tokens"] != float64(128000) || modelMap["max_output_tokens"] != float64(4096) {
		t.Fatalf("ChannelModel metadata JSON mismatch: %+v", modelMap)
	}
	caps, ok := modelMap["capabilities"].([]any)
	if !ok || len(caps) != 1 || caps[0] != "vision" {
		t.Fatalf("ChannelModel capabilities JSON mismatch: %+v", modelMap["capabilities"])
	}

	detailWithoutMeta := marshalJSONMap(t, ChannelDetail{
		ID:            1,
		ChannelConfig: ChannelConfig{Name: "chan"},
		Models:        []string{"gpt-test"},
	})
	if _, ok := detailWithoutMeta["model_meta"]; ok {
		t.Fatalf("ChannelDetail with nil ModelMeta should omit model_meta: %+v", detailWithoutMeta)
	}
	detailWithMeta := marshalJSONMap(t, ChannelDetail{
		ID:            1,
		ChannelConfig: ChannelConfig{Name: "chan"},
		Models:        []string{"gpt-test"},
		ModelMeta: map[string]ChannelModelMeta{
			"gpt-test": {MaxContextTokens: 128000, Capabilities: []string{"vision"}},
		},
	})
	metaEntries, ok := detailWithMeta["model_meta"].(map[string]any)
	if !ok || len(metaEntries) != 1 || metaEntries["gpt-test"] == nil {
		t.Fatalf("ChannelDetail model_meta JSON mismatch: %+v", detailWithMeta["model_meta"])
	}

	itemWithoutMeta := marshalJSONMap(t, GroupItem{ID: 1, GroupID: 2, ChannelGrantID: 3})
	for _, key := range []string{"max_context_tokens", "max_output_tokens", "capabilities"} {
		if _, ok := itemWithoutMeta[key]; ok {
			t.Fatalf("GroupItem zero metadata should omit %q: %+v", key, itemWithoutMeta)
		}
	}
	itemWithMeta := marshalJSONMap(t, GroupItem{
		ID: 1, MaxContextTokens: 128000, MaxOutputTokens: 4096, Capabilities: []string{"vision"},
	})
	if itemWithMeta["max_context_tokens"] != float64(128000) || itemWithMeta["max_output_tokens"] != float64(4096) {
		t.Fatalf("GroupItem metadata JSON mismatch: %+v", itemWithMeta)
	}
	if caps, ok := itemWithMeta["capabilities"].([]any); !ok || len(caps) != 1 || caps[0] != "vision" {
		t.Fatalf("GroupItem capabilities JSON mismatch: %+v", itemWithMeta["capabilities"])
	}

	candidateWithoutMeta := marshalJSONMap(t, ChannelGrantCandidate{ID: 1, Available: true})
	for _, key := range []string{"max_context_tokens", "max_output_tokens", "capabilities"} {
		if _, ok := candidateWithoutMeta[key]; ok {
			t.Fatalf("ChannelGrantCandidate zero metadata should omit %q: %+v", key, candidateWithoutMeta)
		}
	}
	candidateWithMeta := marshalJSONMap(t, ChannelGrantCandidate{
		ID: 1, MaxContextTokens: 32000, Capabilities: []string{"reasoning"},
	})
	if candidateWithMeta["max_context_tokens"] != float64(32000) {
		t.Fatalf("ChannelGrantCandidate metadata JSON mismatch: %+v", candidateWithMeta)
	}
}

func TestChannelProbeResultJSONShape(t *testing.T) {
	checkedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	resultMap := marshalJSONMap(t, ChannelProbeResult{
		OK:         true,
		ChannelID:  7,
		Model:      "gpt-test",
		KeyName:    "default",
		Protocol:   ProtocolOpenAIChatCompletion,
		StatusCode: 200,
		LatencyMS:  123,
		Message:    "",
		CheckedAt:  checkedAt,
	})
	expectedKeys := []string{"ok", "channel_id", "model", "key_name", "protocol", "status_code", "latency_ms", "message", "checked_at"}
	if len(resultMap) != len(expectedKeys) {
		t.Fatalf("ChannelProbeResult JSON keys = %d, want %d: %+v", len(resultMap), len(expectedKeys), resultMap)
	}
	for _, key := range expectedKeys {
		if _, ok := resultMap[key]; !ok {
			t.Fatalf("ChannelProbeResult JSON missing %q: %+v", key, resultMap)
		}
	}
	if resultMap["ok"] != true || resultMap["channel_id"] != float64(7) || resultMap["model"] != "gpt-test" ||
		resultMap["key_name"] != "default" || resultMap["protocol"] != float64(ProtocolOpenAIChatCompletion) ||
		resultMap["status_code"] != float64(200) || resultMap["latency_ms"] != float64(123) ||
		resultMap["message"] != "" || resultMap["checked_at"] != "2026-12-20T10:00:00Z" {
		t.Fatalf("ChannelProbeResult JSON values mismatch: %+v", resultMap)
	}
}
