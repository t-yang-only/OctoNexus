package op

import "github.com/bestruirui/octopus/internal/model"

// RoutePolicyDefaults 返回全局默认路由策略。
// 设置缺失, 为空或内容非法时安全回落到代码内置默认值, 不阻断转发。
func RoutePolicyDefaults() model.GroupRelayConfig {
	config := model.DefaultGroupRelayConfig()
	raw, err := SettingGetString(model.SettingKeyRoutePolicyDefaults)
	if err != nil {
		return config
	}
	parsed, err := model.ParseRoutePolicyDefaults(raw)
	if err != nil {
		return config
	}
	return parsed
}

// ResolveRoutePolicy 解析分组命中渠道后实际生效的 Relay 路由策略。
//   - 分组策略来源为 custom(默认, 含未知值)时只使用分组自身 RelayConfig, 忽略全局设置与渠道覆盖;
//   - 为 inherit 时先取全局 route_policy_defaults, 再叠加目标渠道 RoutePolicy 中非空的字段;
//   - 结果统一规范化并限制取值范围, 分组或渠道缺失时也能安全返回可用配置。
func ResolveRoutePolicy(group *model.Group, channel *model.Channel) model.GroupRelayConfig {
	if group == nil {
		config := RoutePolicyDefaults()
		model.NormalizeGroupRelayConfig(&config)
		return config
	}
	mode := model.NormalizeGroupRoutePolicyMode(group.RoutePolicyMode)
	if mode == model.GroupRoutePolicyModeInherit {
		config := RoutePolicyDefaults()
		if channel != nil && !channel.RoutePolicy.IsEmpty() {
			config = channel.RoutePolicy.Apply(config)
		}
		model.NormalizeGroupRelayConfig(&config)
		return config
	}
	config := group.RelayConfig
	model.NormalizeGroupRelayConfig(&config)
	return config
}
