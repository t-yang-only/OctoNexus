package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Token 与状态监控相关设置键, 单独成文件以独立于主设置定义。
const (
	SettingKeyStatsMonitorBackfilled        SettingKey = "stats_monitor_backfilled"         // Token 监控日聚合是否已回填历史日志
	SettingKeyMonitorChannelStatusTargets   SettingKey = "monitor_channel_status_targets"   // 渠道状态页固定展示的渠道+模型目标列表(JSON)
	SettingKeyMonitorChannelStatusMode      SettingKey = "monitor_channel_status_mode"      // 渠道监控模式: auto(有调用自动建立) | manual(仅手动配置)
	SettingKeyMonitorChannelStatusDismissed SettingKey = "monitor_channel_status_dismissed" // 已手动删除的自动监控项及其删除时间戳(JSON map)
)

const (
	MonitorChannelStatusModeAuto   = "auto"
	MonitorChannelStatusModeManual = "manual"

	maxMonitorStatusTargets   = 100
	maxMonitorStatusDismissed = 500
	maxMonitorStatusLabel     = 48
)

// ChannelStatusTarget 表示监控页固定追踪的一组「渠道 + 上游模型」目标。
type ChannelStatusTarget struct {
	ChannelID int    `json:"channel_id"`
	ModelName string `json:"model_name"`
	Label     string `json:"label,omitempty"`
}

// ParseMonitorChannelStatusTargets 解析并规范化渠道状态目标 JSON; 空串返回空切片。
func ParseMonitorChannelStatusTargets(raw string) ([]ChannelStatusTarget, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []ChannelStatusTarget{}, nil
	}
	var items []ChannelStatusTarget
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return nil, fmt.Errorf("monitor_channel_status_targets must be a valid JSON array: %w", err)
	}
	return NormalizeMonitorChannelStatusTargets(items)
}

// NormalizeMonitorChannelStatusTargets 校验、去空白并按 (channel_id, model_name) 去重。
func NormalizeMonitorChannelStatusTargets(items []ChannelStatusTarget) ([]ChannelStatusTarget, error) {
	if len(items) > maxMonitorStatusTargets {
		return nil, fmt.Errorf("at most %d channel status targets are allowed", maxMonitorStatusTargets)
	}
	type targetKey struct {
		channelID int
		modelName string
	}
	seen := make(map[targetKey]struct{}, len(items))
	result := make([]ChannelStatusTarget, 0, len(items))
	for _, item := range items {
		modelName := strings.TrimSpace(item.ModelName)
		if item.ChannelID <= 0 {
			return nil, fmt.Errorf("channel_id must be a positive integer")
		}
		if modelName == "" {
			return nil, fmt.Errorf("model_name must not be empty")
		}
		key := targetKey{channelID: item.ChannelID, modelName: modelName}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		label := strings.TrimSpace(item.Label)
		if runes := []rune(label); len(runes) > maxMonitorStatusLabel {
			label = string(runes[:maxMonitorStatusLabel])
		}
		result = append(result, ChannelStatusTarget{
			ChannelID: item.ChannelID,
			ModelName: modelName,
			Label:     label,
		})
	}
	return result, nil
}

// MarshalMonitorChannelStatusTargets 将规范化后的目标列表编码为紧凑 JSON。
func MarshalMonitorChannelStatusTargets(items []ChannelStatusTarget) (string, error) {
	normalized, err := NormalizeMonitorChannelStatusTargets(items)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// NormalizeMonitorChannelStatusMode 规范化渠道监控模式（默认 auto）。
func NormalizeMonitorChannelStatusMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", MonitorChannelStatusModeAuto:
		return MonitorChannelStatusModeAuto, nil
	case MonitorChannelStatusModeManual:
		return MonitorChannelStatusModeManual, nil
	default:
		return "", fmt.Errorf("monitor_channel_status_mode must be auto or manual")
	}
}

// ParseMonitorChannelStatusDismissed 解析已删除自动监控项的时间戳映射（key 为 "<channel_id>:<model_name>"）。
func ParseMonitorChannelStatusDismissed(raw string) (map[string]int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]int64{}, nil
	}
	var parsed map[string]int64
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, fmt.Errorf("monitor_channel_status_dismissed must be a valid JSON object: %w", err)
	}
	result := make(map[string]int64, len(parsed))
	for k, ts := range parsed {
		cleanKey := strings.TrimSpace(k)
		if cleanKey == "" || ts <= 0 {
			continue
		}
		result[cleanKey] = ts
	}
	return result, nil
}

// DefaultMonitorSettings 返回监控相关的默认设置, 由主设置列表合并。
func DefaultMonitorSettings() []Setting {
	return []Setting{
		{Key: SettingKeyStatsMonitorBackfilled, Value: "false"},
		{Key: SettingKeyMonitorChannelStatusTargets, Value: "[]"},
		{Key: SettingKeyMonitorChannelStatusMode, Value: MonitorChannelStatusModeAuto},
		{Key: SettingKeyMonitorChannelStatusDismissed, Value: "{}"},
	}
}

// ValidateMonitorSetting 校验监控相关设置值; 非监控设置键返回 nil。
func ValidateMonitorSetting(setting Setting) error {
	switch setting.Key {
	case SettingKeyStatsMonitorBackfilled:
		if setting.Value != "true" && setting.Value != "false" {
			return fmt.Errorf("setting value must be true or false")
		}
		return nil
	case SettingKeyMonitorChannelStatusTargets:
		_, err := ParseMonitorChannelStatusTargets(setting.Value)
		return err
	case SettingKeyMonitorChannelStatusMode:
		_, err := NormalizeMonitorChannelStatusMode(setting.Value)
		return err
	case SettingKeyMonitorChannelStatusDismissed:
		_, err := ParseMonitorChannelStatusDismissed(setting.Value)
		return err
	default:
		return nil
	}
}
