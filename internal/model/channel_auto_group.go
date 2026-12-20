package model

import (
	"strconv"
	"strings"
)

// AutoGroupType 渠道自动分组模式; 0 关闭, 1 模糊匹配, 2 精确匹配, 3 正则匹配。
type AutoGroupType int

const (
	AutoGroupTypeNone  AutoGroupType = 0 // 不自动分组
	AutoGroupTypeFuzzy AutoGroupType = 1 // 模糊匹配
	AutoGroupTypeExact AutoGroupType = 2 // 准确匹配
	AutoGroupTypeRegex AutoGroupType = 3 // 正则匹配
)

func (t AutoGroupType) Valid() bool {
	switch t {
	case AutoGroupTypeNone, AutoGroupTypeFuzzy, AutoGroupTypeExact, AutoGroupTypeRegex:
		return true
	default:
		return false
	}
}

// ParseAutoGroupSettingValue 解析自动分组设置值; 兼容旧版布尔开关 true/false,
// 其中 "true" 映射为模糊匹配, 实际匹配时仍会优先应用分组自身的 match_regex。
func ParseAutoGroupSettingValue(value string) (AutoGroupType, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "false":
		return AutoGroupTypeNone, true
	case "true":
		return AutoGroupTypeFuzzy, true
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return AutoGroupTypeNone, false
	}
	mode := AutoGroupType(parsed)
	if !mode.Valid() {
		return AutoGroupTypeNone, false
	}
	return mode, true
}
