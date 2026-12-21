package op

import (
	"encoding/json"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func legacyV1DumpJSON(t *testing.T) []byte {
	t.Helper()
	payload := map[string]any{
		"version":       1,
		"exported_at":   "2026-05-11T09:06:20+08:00",
		"include_logs":  true,
		"include_stats": true,
		"channels": []any{
			map[string]any{
				"id":      11,
				"name":    "Legacy OpenAI",
				"type":    0,
				"enabled": true,
				"base_urls": []any{
					map[string]any{"url": "https://legacy-openai.example.invalid/v1/", "delay": 20},
					map[string]any{"url": "https://legacy-openai.example.invalid", "delay": 0},
				},
				"keys": []any{
					map[string]any{"id": 101, "channel_id": 11, "enabled": true, "channel_key": "sk-legacy-key-1", "remark": "primary"},
				},
				"model":          "gpt-legacy-a,gpt-legacy-b",
				"custom_model":   "gpt-legacy-c",
				"proxy":          true,
				"channel_proxy":  "socks5h://proxy.example.invalid:1080",
				"param_override": `{"temperature":0.2}`,
				"match_regex":    "^gpt-",
				"custom_header":  []any{map[string]any{"header_key": "X-Legacy", "header_value": "1"}},
			},
			map[string]any{
				"id":      12,
				"name":    "Legacy Anthropic",
				"type":    2,
				"enabled": true,
				"base_urls": []any{
					map[string]any{"url": "https://legacy-anthropic.example.invalid", "delay": 0},
				},
				"model": "claude-legacy",
			},
		},
		"channel_keys": []any{
			map[string]any{"id": 102, "channel_id": 12, "enabled": false, "channel_key": "sk-ant-legacy", "remark": "disabled-key"},
		},
		"groups": []any{
			map[string]any{
				"id":                   21,
				"name":                 "legacy-model",
				"mode":                 3,
				"match_regex":          "^legacy",
				"first_token_time_out": 45,
				"session_keep_time":    120,
			},
		},
		"group_items": []any{
			map[string]any{"id": 201, "group_id": 21, "channel_id": 11, "model_name": "gpt-legacy-a", "priority": 1},
			map[string]any{"id": 202, "group_id": 21, "channel_id": 12, "model_name": "claude-legacy", "priority": 2},
			map[string]any{"id": 203, "group_id": 21, "channel_id": 12, "model_name": "missing-model", "priority": 3},
		},
		"llm_infos": []any{
			map[string]any{"name": "GPT-Legacy-A", "input": 1.5, "output": 6, "cache_read": 0.3, "cache_write": 0},
		},
		"api_keys": []any{
			map[string]any{"id": 31, "name": "legacy-key", "api_key": "sk-client-legacy", "enabled": true, "supported_models": "legacy-model, other-model"},
		},
		"settings": []any{
			map[string]any{"key": "proxy_url", "value": "socks5h://proxy.example.invalid:1080"},
			map[string]any{"key": "relay_log_keep_period", "value": "14"},
			map[string]any{"key": "circuit_breaker_cooldown", "value": "60"},
		},
		"relay_logs": []any{
			map[string]any{
				"id": 9001, "time": 1770000000, "request_model_name": "legacy-model",
				"request_api_key_name": "legacy-key", "channel": 11, "channel_name": "Legacy OpenAI",
				"actual_model_name": "gpt-legacy-a", "input_tokens": 10, "output_tokens": 20,
				"ftut": 120, "use_time": 500, "cost": 0.01, "request_content": `{"model":"legacy-model"}`,
				"response_content": `{"id":"chatcmpl-1"}`, "total_attempts": 1,
			},
		},
		"stats_total": []any{map[string]any{"id": 1, "input_token": 10, "output_token": 20, "request_success": 1}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal legacy fixture: %v", err)
	}
	return raw
}

func TestDecodeLegacyV1DBDumpConversion(t *testing.T) {
	raw := legacyV1DumpJSON(t)
	dump, handled, err := DecodeLegacyDBDump(raw)
	if err != nil {
		t.Fatalf("DecodeLegacyDBDump failed: %v", err)
	}
	if !handled || dump.Version != dbDumpVersion {
		t.Fatalf("handled=%v version=%d want handled version %d", handled, dump.Version, dbDumpVersion)
	}
	if len(dump.Channels) != 2 {
		t.Fatalf("channels=%d want 2", len(dump.Channels))
	}
	ch := dump.Channels[0]
	if ch.ID != 11 || ch.Name != "Legacy OpenAI" || ch.BaseURL != "https://legacy-openai.example.invalid" {
		t.Fatalf("unexpected channel conversion: %+v", ch.ChannelConfig)
	}
	if !ch.Proxy || ch.ChannelProxy != "socks5h://proxy.example.invalid:1080" || ch.ParamOverride != `{"temperature":0.2}` || ch.MatchRegex != "^gpt-" {
		t.Fatalf("channel extra config lost: %+v", ch.ChannelConfig)
	}
	if len(ch.CustomHeader) != 1 || ch.CustomHeader[0].HeaderKey != "X-Legacy" {
		t.Fatalf("custom headers lost: %+v", ch.CustomHeader)
	}
	if len(dump.ChannelKeys) != 2 {
		t.Fatalf("channel keys=%d want 2", len(dump.ChannelKeys))
	}
	if dump.ChannelKeys[0].ChannelID != 11 || dump.ChannelKeys[0].Key != "sk-legacy-key-1" || dump.ChannelKeys[0].Name != "primary" {
		t.Fatalf("key conversion wrong: %+v", dump.ChannelKeys[0])
	}
	if dump.ChannelKeys[1].Enabled {
		t.Fatalf("disabled legacy key became enabled: %+v", dump.ChannelKeys[1])
	}
	if len(dump.ChannelModels) != 5 {
		t.Fatalf("channel models=%d want 5", len(dump.ChannelModels))
	}
	if len(dump.ChannelGrants) < 4 {
		t.Fatalf("channel grants=%d want at least 4", len(dump.ChannelGrants))
	}
	protocolsByModelID := make(map[int]model.Protocol)
	for _, cm := range dump.ChannelModels {
		protocolsByModelID[cm.ID] = 0
	}
	for _, g := range dump.ChannelGrants {
		protocolsByModelID[g.ChannelModelID] |= g.Protocols
	}
	for _, cm := range dump.ChannelModels {
		want := model.ProtocolOpenAIChatCompletion
		if cm.ChannelID == 12 {
			want = model.ProtocolAnthropicMessage
		}
		if protocolsByModelID[cm.ID] != want {
			t.Fatalf("model %q protocol=%d want %d", cm.Name, protocolsByModelID[cm.ID], want)
		}
	}
	if len(dump.Groups) != 1 {
		t.Fatalf("groups=%d want 1", len(dump.Groups))
	}
	group := dump.Groups[0]
	if group.ID != 21 || group.Name != "legacy-model" || group.Mode != model.GroupModeFailover || group.MatchRegex != "^legacy" {
		t.Fatalf("group conversion wrong: %+v", group)
	}
	if group.RelayConfig.MemberStreamFirstEventTimeoutSeconds != 45 || group.RelayConfig.MemberAffinitySeconds != 120 {
		t.Fatalf("legacy group relay settings not mapped: %+v", group.RelayConfig)
	}
	// 第 3 条引用了不存在的旧模型, 会自动补建模型/授权(如果渠道有 key), 但 Anthropic 渠道只有禁用的 key,
	// ensureLegacyGrant 仍使用该 key; 所以 3 条分组项都保留。
	if len(dump.GroupItems) != 3 {
		t.Fatalf("group items=%d want 3", len(dump.GroupItems))
	}
	validGrants := make(map[int]bool)
	for _, g := range dump.ChannelGrants {
		validGrants[g.ID] = true
	}
	for _, it := range dump.GroupItems {
		if !validGrants[it.ChannelGrantID] {
			t.Fatalf("group item references missing grant: %+v", it)
		}
	}
	if len(dump.APIKeys) != 1 || len(dump.APIKeys[0].SupportedModels) != 2 || dump.APIKeys[0].SupportedModels[0] != "legacy-model" {
		t.Fatalf("api key conversion wrong: %+v", dump.APIKeys)
	}
	settings := make(map[string]string)
	for _, s := range dump.Settings {
		settings[string(s.Key)] = s.Value
	}
	if settings["proxy_url"] == "" || settings["log_retention_days"] != "14" {
		t.Fatalf("legacy settings not mapped: %+v", settings)
	}
	if _, exists := settings["circuit_breaker_cooldown"]; exists {
		t.Fatalf("obsolete setting should be skipped: %+v", settings)
	}
	if len(dump.RequestLogs) != 1 || dump.RequestLogs[0].ID != 9001 || dump.RequestLogs[0].Model != "legacy-model" || dump.RequestLogs[0].Status != "success" {
		t.Fatalf("legacy logs not converted: %+v", dump.RequestLogs)
	}
}

func TestDecodeLegacyV3DBDumpImportToFreshDB(t *testing.T) {
	ctx := setupBackupTestDB(t)
	payload := map[string]any{
		"version": 3,
		"channels": []any{
			map[string]any{
				"id": 5, "name": "v3-channel", "type": "openai_responses", "enabled": true,
				"base_url": "https://v3.example.invalid", "key": "sk-v3",
				"models": []any{map[string]any{"id": 55, "channel_id": 5, "name": "gpt-v3-model", "source": "manual"}},
			},
		},
		"channel_models": []any{
			map[string]any{"id": 55, "channel_id": 5, "name": "gpt-v3-model", "source": "manual"},
		},
		"groups": []any{
			map[string]any{
				"id": 7, "name": "v3-group", "mode": "failover",
				"relay_config": map[string]any{"member_max_attempts": 3, "member_retry_interval_seconds": 2,
					"member_non_stream_response_timeout_seconds": 90, "member_stream_first_event_timeout_seconds": 20,
					"member_cooldown_seconds": 30, "member_affinity_seconds": 60},
			},
		},
		"group_items": []any{
			map[string]any{"id": 70, "group_id": 7, "channel_model_id": 55, "priority": 1},
		},
		"stats_daily": []any{map[string]any{"date": "20260101", "request_success": 2}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal v3 fixture: %v", err)
	}
	dump, handled, err := DecodeLegacyDBDump(raw)
	if err != nil || !handled {
		t.Fatalf("DecodeLegacyDBDump handled=%v err=%v", handled, err)
	}
	result, err := DBImportIncremental(ctx, dump)
	if err != nil {
		t.Fatalf("DBImportIncremental failed: %v", err)
	}
	if result.RowsAffected["channels"] != 1 || result.RowsAffected["groups"] != 1 || result.RowsAffected["group_items"] != 1 {
		t.Fatalf("unexpected rows affected: %+v", result.RowsAffected)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
	group, err := GroupGetByName("v3-group")
	if err != nil {
		t.Fatalf("GroupGetByName failed: %v", err)
	}
	if len(group.Items) != 1 || !group.Items[0].Available || group.Items[0].ModelName != "gpt-v3-model" {
		t.Fatalf("imported group item not routeable: %+v", group)
	}
	if group.Items[0].Protocols != model.ProtocolOpenAIResponse {
		t.Fatalf("protocol=%d want response", group.Items[0].Protocols)
	}
	channel, err := ChannelDetailGet(5)
	if err != nil {
		t.Fatalf("ChannelDetailGet failed: %v", err)
	}
	if channel.Name != "v3-channel" || len(channel.Keys) != 1 || channel.Keys[0].Key != "sk-v3" || len(channel.Models) != 1 || channel.Models[0] != "gpt-v3-model" {
		t.Fatalf("imported channel wrong: %+v", channel)
	}
}

func TestDecodeLegacyDBDumpIgnoresCurrentVersion(t *testing.T) {
	// 该测试只验证 op 层对非旧格式不误判; 信封解包由 handler 测试覆盖。
	if _, handled, err := DecodeLegacyDBDump([]byte(`{"version":6,"channels":[],"groups":[]}`)); err != nil || handled {
		t.Fatalf("v6 dump mistakenly handled as legacy: handled=%v err=%v", handled, err)
	}
}
