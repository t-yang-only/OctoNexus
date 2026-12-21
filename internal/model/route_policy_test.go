package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func intPtr(value int) *int { return &value }

func TestGroupModeLoadBalanceAndRelayConfigAttemptLimit(t *testing.T) {
	if !GroupModeLoadBalance.Valid() || !GroupModeManual.Valid() || !GroupModeFailover.Valid() {
		t.Fatalf("defined group modes should be valid")
	}
	if GroupMode("unknown").Valid() {
		t.Fatalf("unknown group mode should be invalid")
	}
	defaults := DefaultGroupRelayConfig()
	if defaults.MaxTotalAttempts != 8 {
		t.Fatalf("default max_total_attempts = %d, want 8", defaults.MaxTotalAttempts)
	}

	for _, value := range []int{0, -1, -100} {
		config := defaults
		config.MaxTotalAttempts = value
		NormalizeGroupRelayConfig(&config)
		if config.MaxTotalAttempts != defaults.MaxTotalAttempts {
			t.Fatalf("max_total_attempts %d normalized to %d, want %d", value, config.MaxTotalAttempts, defaults.MaxTotalAttempts)
		}
	}
	config := defaults
	config.MaxTotalAttempts = MaxGroupTotalAttempts + 5
	NormalizeGroupRelayConfig(&config)
	if config.MaxTotalAttempts != MaxGroupTotalAttempts {
		t.Fatalf("oversized max_total_attempts normalized to %d, want %d", config.MaxTotalAttempts, MaxGroupTotalAttempts)
	}
	if err := ValidateGroupRelayConfig(GroupRelayConfig{MaxTotalAttempts: MaxGroupTotalAttempts + 1}); err == nil {
		t.Fatalf("max_total_attempts above limit should be invalid")
	}
	if err := ValidateGroupRelayConfig(GroupRelayConfig{MemberMaxAttempts: -1}); err == nil {
		t.Fatalf("negative member_max_attempts should be invalid")
	}
	if err := ValidateGroupRelayConfig(GroupRelayConfig{}); err != nil {
		t.Fatalf("zero config should be accepted as missing values: %v", err)
	}
}

func TestRoutePolicyJSONValidationAndApply(t *testing.T) {
	policy := RoutePolicy{MaxTotalAttempts: intPtr(5), MemberAffinitySeconds: intPtr(0)}
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatalf("marshal route policy: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal route policy json: %v", err)
	}
	if len(decoded) != 2 || decoded["max_total_attempts"] != float64(5) || decoded["member_affinity_seconds"] != float64(0) {
		t.Fatalf("partial route policy JSON = %s", string(raw))
	}
	if err := NormalizeRoutePolicy(&policy); err != nil {
		t.Fatalf("valid route policy rejected: %v", err)
	}

	invalidCases := []RoutePolicy{
		{MemberMaxAttempts: intPtr(0)},
		{MemberRetryIntervalSeconds: intPtr(0)},
		{MemberNonStreamResponseTimeoutSeconds: intPtr(-1)},
		{MemberStreamFirstEventTimeoutSeconds: intPtr(0)},
		{MemberCooldownSeconds: intPtr(0)},
		{MemberAffinitySeconds: intPtr(-1)},
		{MaxTotalAttempts: intPtr(0)},
		{MaxTotalAttempts: intPtr(MaxGroupTotalAttempts + 1)},
	}
	for i, invalid := range invalidCases {
		if err := NormalizeRoutePolicy(&invalid); err == nil {
			t.Fatalf("invalid route policy case %d should be rejected: %+v", i, invalid)
		}
	}
	if err := NormalizeRoutePolicy(nil); err != nil {
		t.Fatalf("nil route policy should be a no-op: %v", err)
	}

	base := DefaultGroupRelayConfig()
	applied := RoutePolicy{
		MemberMaxAttempts:     intPtr(9),
		MemberCooldownSeconds: intPtr(12),
		MaxTotalAttempts:      intPtr(3),
	}.Apply(base)
	if applied.MemberMaxAttempts != 9 || applied.MemberCooldownSeconds != 12 || applied.MaxTotalAttempts != 3 {
		t.Fatalf("overlay fields not applied: %+v", applied)
	}
	if applied.MemberRetryIntervalSeconds != base.MemberRetryIntervalSeconds ||
		applied.MemberNonStreamResponseTimeoutSeconds != base.MemberNonStreamResponseTimeoutSeconds ||
		applied.MemberStreamFirstEventTimeoutSeconds != base.MemberStreamFirstEventTimeoutSeconds ||
		applied.MemberAffinitySeconds != base.MemberAffinitySeconds {
		t.Fatalf("unset overlay fields should preserve base: %+v", applied)
	}
	if err := (RoutePolicy{MaxTotalAttempts: intPtr(4)}).Validate(); err != nil {
		t.Fatalf("valid single-field policy rejected: %v", err)
	}

	channelRaw, err := json.Marshal(ChannelConfig{Name: "route-policy-channel"})
	if err != nil {
		t.Fatalf("marshal channel config: %v", err)
	}
	if !strings.Contains(string(channelRaw), `"route_policy":{}`) {
		t.Fatalf("channel config JSON missing route_policy: %s", string(channelRaw))
	}
}

func TestRoutePolicyDefaultsSettingValidationAndRoundtrip(t *testing.T) {
	defaults := DefaultGroupRelayConfig()
	if got := DefaultRoutePolicyDefaultsJSON(); got == "" {
		t.Fatalf("default route policy JSON is empty")
	}
	parsed, err := ParseRoutePolicyDefaults(DefaultRoutePolicyDefaultsJSON())
	if err != nil {
		t.Fatalf("parse default route policy: %v", err)
	}
	if parsed != defaults {
		t.Fatalf("parsed default route policy = %+v, want %+v", parsed, defaults)
	}

	found := false
	for _, setting := range DefaultSettings() {
		if setting.Key == SettingKeyRoutePolicyDefaults {
			found = true
			if setting.Value != DefaultRoutePolicyDefaultsJSON() {
				t.Fatalf("default setting route_policy_defaults = %q", setting.Value)
			}
		}
	}
	if !found {
		t.Fatalf("DefaultSettings missing route_policy_defaults")
	}

	// 保存完整配置时校验通过并保持规范 JSON。
	complete := `{"member_max_attempts":4,"member_retry_interval_seconds":2,"member_non_stream_response_timeout_seconds":90,"member_stream_first_event_timeout_seconds":15,"member_cooldown_seconds":30,"member_affinity_seconds":0,"max_total_attempts":6}`
	setting := &Setting{Key: SettingKeyRoutePolicyDefaults, Value: complete}
	if err := setting.Validate(); err != nil {
		t.Fatalf("valid route policy setting rejected: %v", err)
	}
	roundtrip, err := NormalizeRoutePolicyDefaultsValue(setting.Value)
	if err != nil {
		t.Fatalf("normalize route policy setting: %v", err)
	}
	if roundtrip != setting.Value || roundtrip != complete {
		t.Fatalf("canonical route policy JSON = %q, want %q", roundtrip, complete)
	}
	decoded, err := ParseRoutePolicyDefaults(roundtrip)
	if err != nil {
		t.Fatalf("parse canonical route policy: %v", err)
	}
	if decoded.MemberMaxAttempts != 4 || decoded.MemberRetryIntervalSeconds != 2 ||
		decoded.MemberNonStreamResponseTimeoutSeconds != 90 || decoded.MemberStreamFirstEventTimeoutSeconds != 15 ||
		decoded.MemberCooldownSeconds != 30 || decoded.MemberAffinitySeconds != 0 || decoded.MaxTotalAttempts != 6 {
		t.Fatalf("roundtrip route policy mismatch: %+v", decoded)
	}

	// 缺省字段由规范化补齐为完整配置。
	partial := &Setting{Key: SettingKeyRoutePolicyDefaults, Value: `{"member_max_attempts":5}`}
	if err := partial.Validate(); err != nil {
		t.Fatalf("partial route policy setting rejected: %v", err)
	}
	partialParsed, err := ParseRoutePolicyDefaults(partial.Value)
	if err != nil {
		t.Fatalf("parse normalized partial setting: %v", err)
	}
	if partialParsed.MemberMaxAttempts != 5 || partialParsed.MaxTotalAttempts != defaults.MaxTotalAttempts ||
		partialParsed.MemberRetryIntervalSeconds != defaults.MemberRetryIntervalSeconds {
		t.Fatalf("normalized partial policy mismatch: %+v", partialParsed)
	}

	for _, invalid := range []string{
		"",
		"not-json",
		"null",
		"[]",
		`{"member_max_attempts":0}`,
		`{"member_max_attempts":-1}`,
		`{"max_total_attempts":0}`,
		`{"max_total_attempts":1001}`,
		`{"member_cooldown_seconds":"3"}`,
	} {
		bad := &Setting{Key: SettingKeyRoutePolicyDefaults, Value: invalid}
		if err := bad.Validate(); err == nil {
			t.Fatalf("invalid route policy setting %q should be rejected", invalid)
		}
		if _, err := NormalizeRoutePolicyDefaultsValue(invalid); err == nil {
			t.Fatalf("invalid route policy value %q should be rejected", invalid)
		}
	}
}

func TestGroupRoutePolicyModeNormalization(t *testing.T) {
	if got := NormalizeGroupRoutePolicyMode(""); got != GroupRoutePolicyModeCustom {
		t.Fatalf("empty mode normalized to %q, want custom", got)
	}
	if got := NormalizeGroupRoutePolicyMode(" inherit "); got != GroupRoutePolicyModeInherit {
		t.Fatalf("trimmed mode = %q, want inherit", got)
	}
	for _, valid := range []string{GroupRoutePolicyModeCustom, GroupRoutePolicyModeInherit} {
		if !ValidGroupRoutePolicyMode(valid) {
			t.Fatalf("mode %q should be valid", valid)
		}
	}
	if ValidGroupRoutePolicyMode("other") {
		t.Fatalf("unknown route policy mode should be invalid")
	}
}
