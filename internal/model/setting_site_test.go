package model

import "testing"

func TestParseAutoGroupSettingValue(t *testing.T) {
	cases := []struct {
		raw  string
		want AutoGroupType
		ok   bool
	}{
		{raw: "", want: AutoGroupTypeNone, ok: true},
		{raw: "false", want: AutoGroupTypeNone, ok: true},
		{raw: "true", want: AutoGroupTypeFuzzy, ok: true},
		{raw: " 0 ", want: AutoGroupTypeNone, ok: true},
		{raw: "1", want: AutoGroupTypeFuzzy, ok: true},
		{raw: "2", want: AutoGroupTypeExact, ok: true},
		{raw: "3", want: AutoGroupTypeRegex, ok: true},
		{raw: "4", want: AutoGroupTypeNone, ok: false},
		{raw: "abc", want: AutoGroupTypeNone, ok: false},
	}
	for _, tc := range cases {
		got, ok := ParseAutoGroupSettingValue(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("ParseAutoGroupSettingValue(%q) = (%v,%v), want (%v,%v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
	for _, mode := range []AutoGroupType{AutoGroupTypeNone, AutoGroupTypeFuzzy, AutoGroupTypeExact, AutoGroupTypeRegex} {
		if !mode.Valid() {
			t.Fatalf("mode %v should be valid", mode)
		}
	}
	if AutoGroupType(4).Valid() {
		t.Fatalf("mode 4 should be invalid")
	}
}

func TestValidateSiteSetting(t *testing.T) {
	valid := []Setting{
		{Key: SettingKeySiteSyncInterval, Value: "12"},
		{Key: SettingKeySiteCheckinInterval, Value: "24"},
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "0"},
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "true"},
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "false"},
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "3"},
		{Key: SettingKeyStatsSiteModelBackfilled, Value: "true"},
		{Key: SettingKeyStatsSiteModelBackfilled, Value: "false"},
		{Key: SettingKeyModelFilter, Value: "anything"},
	}
	for _, setting := range valid {
		if err := ValidateSiteSetting(setting); err != nil {
			t.Fatalf("ValidateSiteSetting(%+v) unexpected error: %v", setting, err)
		}
	}
	invalid := []Setting{
		{Key: SettingKeySiteSyncInterval, Value: "0"},
		{Key: SettingKeySiteSyncInterval, Value: "-2"},
		{Key: SettingKeySiteSyncInterval, Value: "abc"},
		{Key: SettingKeySiteCheckinInterval, Value: "0"},
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "4"},
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "maybe"},
		{Key: SettingKeyStatsSiteModelBackfilled, Value: "1"},
	}
	for _, setting := range invalid {
		if err := ValidateSiteSetting(setting); err == nil {
			t.Fatalf("ValidateSiteSetting(%+v) should fail", setting)
		}
	}
}

func TestDefaultSiteSettings(t *testing.T) {
	defaults := map[SettingKey]string{}
	for _, setting := range DefaultSiteSettings() {
		defaults[setting.Key] = setting.Value
	}
	if defaults[SettingKeySiteSyncInterval] != "12" {
		t.Fatalf("site sync interval default = %q, want 12", defaults[SettingKeySiteSyncInterval])
	}
	if defaults[SettingKeySiteCheckinInterval] != "24" {
		t.Fatalf("site checkin interval default = %q, want 24", defaults[SettingKeySiteCheckinInterval])
	}
	if defaults[SettingKeyProjectedChannelAutoGroupEnabled] != "0" {
		t.Fatalf("projected auto group default = %q, want 0", defaults[SettingKeyProjectedChannelAutoGroupEnabled])
	}
}
