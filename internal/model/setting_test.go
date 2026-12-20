package model

import "testing"

func TestDefaultSettingsIncludeLogAndJWTKeys(t *testing.T) {
	defaults := make(map[SettingKey]string)
	for _, setting := range DefaultSettings() {
		defaults[setting.Key] = setting.Value
	}
	if got := defaults[SettingKeyLogRetentionDays]; got != "7" {
		t.Fatalf("default log_retention_days = %q, want 7", got)
	}
	if got, ok := defaults[SettingKeyJWTSecret]; !ok || got != "" {
		t.Fatalf("default jwt_secret = %q (present=%v), want empty", got, ok)
	}
}

func TestSettingValidateLogRetentionAndJWTSecret(t *testing.T) {
	for _, value := range []string{"0", "1", "7", "3650"} {
		if err := (&Setting{Key: SettingKeyLogRetentionDays, Value: value}).Validate(); err != nil {
			t.Fatalf("log_retention_days %q should be valid: %v", value, err)
		}
	}
	for _, value := range []string{"-1", "3651", "abc", ""} {
		if err := (&Setting{Key: SettingKeyLogRetentionDays, Value: value}).Validate(); err == nil {
			t.Fatalf("log_retention_days %q should be invalid", value)
		}
	}

	for _, value := range []string{"", "generated-secret-value"} {
		if err := (&Setting{Key: SettingKeyJWTSecret, Value: value}).Validate(); err != nil {
			t.Fatalf("jwt_secret %q should be valid: %v", value, err)
		}
	}

	// 既有校验保持不变, 包括 socks5h 代理与模型过滤正则。
	if err := (&Setting{Key: SettingKeyProxyURL, Value: "socks5h://127.0.0.1:1080"}).Validate(); err != nil {
		t.Fatalf("socks5h proxy should stay valid: %v", err)
	}
	if err := (&Setting{Key: SettingKeyProxyURL, Value: "socks4://127.0.0.1:1080"}).Validate(); err == nil {
		t.Fatalf("socks4 proxy should be rejected")
	}
	if err := (&Setting{Key: SettingKeyModelFilter, Value: "^gpt-5\\.4$"}).Validate(); err != nil {
		t.Fatalf("valid model filter should pass: %v", err)
	}
	if err := (&Setting{Key: SettingKeyModelFilter, Value: "("}).Validate(); err == nil {
		t.Fatalf("invalid model filter should be rejected")
	}
}
