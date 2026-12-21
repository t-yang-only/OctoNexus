package model

import "fmt"

// Token 监控相关设置键, 单独成文件以独立于主设置定义。
const (
	SettingKeyStatsMonitorBackfilled SettingKey = "stats_monitor_backfilled" // Token 监控日聚合是否已回填历史日志
)

// DefaultMonitorSettings 返回 Token 监控相关的默认设置, 由主设置列表合并。
func DefaultMonitorSettings() []Setting {
	return []Setting{
		{Key: SettingKeyStatsMonitorBackfilled, Value: "false"}, // 默认尚未从 request_logs 回填
	}
}

// ValidateMonitorSetting 校验 Token 监控相关设置值; 非监控设置键返回 nil。
func ValidateMonitorSetting(setting Setting) error {
	switch setting.Key {
	case SettingKeyStatsMonitorBackfilled:
		if setting.Value != "true" && setting.Value != "false" {
			return fmt.Errorf("setting value must be true or false")
		}
		return nil
	default:
		return nil
	}
}
