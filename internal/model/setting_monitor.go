package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Token 与状态监控相关设置键, 单独成文件以独立于主设置定义。
const (
	SettingKeyStatsMonitorBackfilled      SettingKey = "stats_monitor_backfilled"       // Token 监控日聚合是否已回填历史日志
	SettingKeyMonitorChannelStatusTargets SettingKey = "monitor_channel_status_targets" // 渠道状态页固定展示的渠道+模型目标列表(JSON)
)

const (
	maxMonitorStatusTargets = 100
	maxMonitorStatusLabel   = 48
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

// DefaultMonitorSettings 返回监控相关的默认设置, 由主设置列表合并。
func DefaultMonitorSettings() []Setting {
	return []Setting{
		{Key: SettingKeyStatsMonitorBackfilled, Value: "false"},
		{Key: SettingKeyMonitorChannelStatusTargets, Value: "[]"},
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
	default:
		return nil
	}
}
