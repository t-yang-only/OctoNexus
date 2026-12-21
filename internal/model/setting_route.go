package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 路由策略相关设置键, 单独成文件以独立于主设置定义。
const SettingKeyRoutePolicyDefaults SettingKey = "route_policy_defaults" // 全局默认路由策略, 完整 GroupRelayConfig 的 JSON。

// DefaultRoutePolicyDefaultsJSON 返回默认全局路由策略的 JSON 表示。
func DefaultRoutePolicyDefaultsJSON() string {
	payload, err := json.Marshal(DefaultGroupRelayConfig())
	if err != nil {
		return "{}"
	}
	return string(payload)
}

// DefaultRoutePolicySettings 返回路由策略相关的默认设置, 由主设置列表合并。
func DefaultRoutePolicySettings() []Setting {
	return []Setting{
		{Key: SettingKeyRoutePolicyDefaults, Value: DefaultRoutePolicyDefaultsJSON()},
	}
}

// ParseRoutePolicyDefaults 解析并规范化全局默认路由策略 JSON。
// 空值, 非 JSON 对象, 类型不符或范围非法均返回错误, 由读取侧决定回落默认值。
func ParseRoutePolicyDefaults(raw string) (GroupRelayConfig, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return GroupRelayConfig{}, fmt.Errorf("route policy defaults is required")
	}
	if !strings.HasPrefix(trimmed, "{") {
		return GroupRelayConfig{}, fmt.Errorf("route policy defaults must be a JSON object")
	}
	// 先按指针覆盖结构解析, 以区分"未提供"(nil)与显式写入的 0; 后者在范围校验中会被拒绝。
	var override RoutePolicy
	if err := json.Unmarshal([]byte(trimmed), &override); err != nil {
		return GroupRelayConfig{}, fmt.Errorf("route policy defaults is invalid: %w", err)
	}
	if err := override.Validate(); err != nil {
		return GroupRelayConfig{}, fmt.Errorf("route policy defaults is invalid: %w", err)
	}
	config := override.Apply(GroupRelayConfig{})
	NormalizeGroupRelayConfig(&config)
	return config, nil
}

// NormalizeRoutePolicyDefaultsValue 校验并规范化全局默认路由策略 JSON, 输出补全后的规范 JSON。
func NormalizeRoutePolicyDefaultsValue(raw string) (string, error) {
	config, err := ParseRoutePolicyDefaults(raw)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("encode route policy defaults: %w", err)
	}
	return string(payload), nil
}
