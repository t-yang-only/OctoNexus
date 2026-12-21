package model

import "testing"

func TestStatsMonitorTableNamesAndSettingDefaults(t *testing.T) {
	if got := (StatsGroupDaily{}).TableName(); got != "stats_group_dailies" {
		t.Fatalf("StatsGroupDaily.TableName() = %q, want stats_group_dailies", got)
	}
	if got := (StatsKeyDaily{}).TableName(); got != "stats_key_dailies" {
		t.Fatalf("StatsKeyDaily.TableName() = %q, want stats_key_dailies", got)
	}

	defaults := make(map[SettingKey]string)
	for _, setting := range DefaultSettings() {
		defaults[setting.Key] = setting.Value
	}
	if got, ok := defaults[SettingKeyStatsMonitorBackfilled]; !ok || got != "false" {
		t.Fatalf("default stats_monitor_backfilled = %q (present=%v), want false", got, ok)
	}
	for _, value := range []string{"true", "false"} {
		if err := (&Setting{Key: SettingKeyStatsMonitorBackfilled, Value: value}).Validate(); err != nil {
			t.Fatalf("stats_monitor_backfilled %q should be valid: %v", value, err)
		}
	}
	for _, value := range []string{"", "1", "TRUE", "yes"} {
		if err := (&Setting{Key: SettingKeyStatsMonitorBackfilled, Value: value}).Validate(); err == nil {
			t.Fatalf("stats_monitor_backfilled %q should be invalid", value)
		}
	}
}
