package model

import (
	"fmt"
	"strconv"
	"strings"
)

// 站点同步相关设置键, 单独成文件以独立于主设置定义。
const (
	SettingKeySiteSyncInterval                 SettingKey = "site_sync_interval"                   // 站点账号同步间隔(小时)
	SettingKeySiteCheckinInterval              SettingKey = "site_checkin_interval"                // 站点自动签到间隔(小时)
	SettingKeyProjectedChannelAutoGroupEnabled SettingKey = "projected_channel_auto_group_enabled" // 全局站点投影渠道自动分组模式(0关闭/1模糊/2精确/3正则, 兼容旧 true/false)
	SettingKeyStatsSiteModelBackfilled         SettingKey = "stats_site_model_backfilled"          // 站点渠道小时聚合是否已回填历史日志
)

// DefaultSiteSettings 返回站点同步相关的默认设置, 由主设置列表合并。
func DefaultSiteSettings() []Setting {
	return []Setting{
		{Key: SettingKeySiteSyncInterval, Value: "12"},                // 默认12小时同步一次站点账号信息
		{Key: SettingKeySiteCheckinInterval, Value: "24"},             // 默认24小时自动签到一次
		{Key: SettingKeyProjectedChannelAutoGroupEnabled, Value: "0"}, // 默认不强制站点投影渠道自动分组
		{Key: SettingKeyStatsSiteModelBackfilled, Value: "false"},
	}
}

// ValidateSiteSetting 校验站点同步相关设置值; 非站点设置键返回 nil。
func ValidateSiteSetting(setting Setting) error {
	switch setting.Key {
	case SettingKeySiteSyncInterval, SettingKeySiteCheckinInterval:
		value, err := strconv.Atoi(strings.TrimSpace(setting.Value))
		if err != nil {
			return fmt.Errorf("setting value must be an integer")
		}
		if value <= 0 {
			return fmt.Errorf("setting value must be greater than 0")
		}
		return nil
	case SettingKeyStatsSiteModelBackfilled:
		if setting.Value != "true" && setting.Value != "false" {
			return fmt.Errorf("setting value must be true or false")
		}
		return nil
	case SettingKeyProjectedChannelAutoGroupEnabled:
		if _, ok := ParseAutoGroupSettingValue(setting.Value); !ok {
			return fmt.Errorf("setting value must be one of 0, 1, 2, 3, true, false")
		}
		return nil
	default:
		return nil
	}
}
