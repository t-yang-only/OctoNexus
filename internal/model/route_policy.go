package model

import (
	"fmt"
	"strings"
)

// 分组路由策略来源。
const (
	GroupRoutePolicyModeCustom  = "custom"  // 使用分组自身的 RelayConfig, 忽略全局与渠道覆盖。
	GroupRoutePolicyModeInherit = "inherit" // 从全局默认开始, 再叠加命中渠道的 RoutePolicy。
)

// NormalizeGroupRoutePolicyMode 规范化路由策略来源: 留空回落为 custom。
func NormalizeGroupRoutePolicyMode(mode string) string {
	trimmed := strings.TrimSpace(mode)
	if trimmed == "" {
		return GroupRoutePolicyModeCustom
	}
	return trimmed
}

// ValidGroupRoutePolicyMode 判断路由策略来源是否合法。
func ValidGroupRoutePolicyMode(mode string) bool {
	return mode == GroupRoutePolicyModeCustom || mode == GroupRoutePolicyModeInherit
}

// RoutePolicy 是渠道级的路由策略覆盖, 仅非空字段生效; 全部字段为空表示不覆盖。
type RoutePolicy struct {
	MemberMaxAttempts                     *int `json:"member_max_attempts,omitempty" binding:"omitempty,min=1"`                        // 单个成员包含首次请求的总尝试次数。
	MemberRetryIntervalSeconds            *int `json:"member_retry_interval_seconds,omitempty" binding:"omitempty,min=1"`              // 同一成员相邻两次尝试之间的等待秒数。
	MemberNonStreamResponseTimeoutSeconds *int `json:"member_non_stream_response_timeout_seconds,omitempty" binding:"omitempty,min=1"` // 单个成员返回完整非流式响应的超时秒数。
	MemberStreamFirstEventTimeoutSeconds  *int `json:"member_stream_first_event_timeout_seconds,omitempty" binding:"omitempty,min=1"`  // 单个成员返回首个有效流事件的超时秒数。
	MemberCooldownSeconds                 *int `json:"member_cooldown_seconds,omitempty" binding:"omitempty,min=1"`                    // 单个成员耗尽尝试后被跳过的秒数。
	MemberAffinitySeconds                 *int `json:"member_affinity_seconds,omitempty" binding:"omitempty,min=0"`                    // 成员亲和秒数, 0 表示不保持。
	MaxTotalAttempts                      *int `json:"max_total_attempts,omitempty" binding:"omitempty,min=1,max=1000"`                // 单次请求总尝试次数上限。
}

// Validate 校验已填写的覆盖字段范围; 空字段不参与校验。
func (p RoutePolicy) Validate() error {
	if p.MemberMaxAttempts != nil && *p.MemberMaxAttempts < 1 {
		return fmt.Errorf("member max attempts must be at least 1")
	}
	if p.MemberRetryIntervalSeconds != nil && *p.MemberRetryIntervalSeconds < 1 {
		return fmt.Errorf("member retry interval seconds must be at least 1")
	}
	if p.MemberNonStreamResponseTimeoutSeconds != nil && *p.MemberNonStreamResponseTimeoutSeconds < 1 {
		return fmt.Errorf("member non-stream response timeout seconds must be at least 1")
	}
	if p.MemberStreamFirstEventTimeoutSeconds != nil && *p.MemberStreamFirstEventTimeoutSeconds < 1 {
		return fmt.Errorf("member stream first event timeout seconds must be at least 1")
	}
	if p.MemberCooldownSeconds != nil && *p.MemberCooldownSeconds < 1 {
		return fmt.Errorf("member cooldown seconds must be at least 1")
	}
	if p.MemberAffinitySeconds != nil && *p.MemberAffinitySeconds < 0 {
		return fmt.Errorf("member affinity seconds must not be negative")
	}
	if p.MaxTotalAttempts != nil && (*p.MaxTotalAttempts < 1 || *p.MaxTotalAttempts > MaxGroupTotalAttempts) {
		return fmt.Errorf("max total attempts must be between 1 and %d", MaxGroupTotalAttempts)
	}
	return nil
}

// NormalizeRoutePolicy 校验渠道级覆盖策略; 空指针保持为空, 交由继承链补充。
func NormalizeRoutePolicy(p *RoutePolicy) error {
	if p == nil {
		return nil
	}
	return p.Validate()
}

// Apply 把非空覆盖字段叠加到基础配置上, 未填写的字段保持基础配置的值。
func (p RoutePolicy) Apply(base GroupRelayConfig) GroupRelayConfig {
	if p.MemberMaxAttempts != nil {
		base.MemberMaxAttempts = *p.MemberMaxAttempts
	}
	if p.MemberRetryIntervalSeconds != nil {
		base.MemberRetryIntervalSeconds = *p.MemberRetryIntervalSeconds
	}
	if p.MemberNonStreamResponseTimeoutSeconds != nil {
		base.MemberNonStreamResponseTimeoutSeconds = *p.MemberNonStreamResponseTimeoutSeconds
	}
	if p.MemberStreamFirstEventTimeoutSeconds != nil {
		base.MemberStreamFirstEventTimeoutSeconds = *p.MemberStreamFirstEventTimeoutSeconds
	}
	if p.MemberCooldownSeconds != nil {
		base.MemberCooldownSeconds = *p.MemberCooldownSeconds
	}
	if p.MemberAffinitySeconds != nil {
		base.MemberAffinitySeconds = *p.MemberAffinitySeconds
	}
	if p.MaxTotalAttempts != nil {
		base.MaxTotalAttempts = *p.MaxTotalAttempts
	}
	return base
}

// IsEmpty 判断覆盖策略是否未填写任何字段。
func (p RoutePolicy) IsEmpty() bool {
	return p.MemberMaxAttempts == nil &&
		p.MemberRetryIntervalSeconds == nil &&
		p.MemberNonStreamResponseTimeoutSeconds == nil &&
		p.MemberStreamFirstEventTimeoutSeconds == nil &&
		p.MemberCooldownSeconds == nil &&
		p.MemberAffinitySeconds == nil &&
		p.MaxTotalAttempts == nil
}
