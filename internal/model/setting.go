package model

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/dlclark/regexp2"
)

type SettingKey string

const (
	SettingKeyProxyURL                SettingKey = "proxy_url"
	SettingKeyStatsSaveInterval       SettingKey = "stats_save_interval"        // 将统计信息写入数据库的周期(分钟)
	SettingKeyModelInfoUpdateInterval SettingKey = "model_info_update_interval" // 模型信息更新间隔(小时)
	SettingKeyLogRetentionDays        SettingKey = "log_retention_days"         // 请求日志保留天数, 0 表示永久保留
	SettingKeyJWTSecret               SettingKey = "jwt_secret"                 // JWT 签名密钥, 为空时首次使用自动生成并持久化
	SettingKeyCORSAllowOrigins        SettingKey = "cors_allow_origins"         // 跨域白名单(逗号分隔, 如 "example.com,example2.com"). 为空不允许跨域, "*"允许所有
	SettingKeyModelFilter             SettingKey = "model_filter"               // 渠道获取模型时的全局过滤表达式; 留空表示不过滤
)

type Setting struct {
	Key   SettingKey `json:"key" gorm:"primaryKey"`
	Value string     `json:"value" gorm:"not null"`
}

func DefaultSettings() []Setting {
	settings := []Setting{
		{Key: SettingKeyProxyURL, Value: ""},
		{Key: SettingKeyStatsSaveInterval, Value: "10"},       // 默认10分钟保存一次统计信息
		{Key: SettingKeyCORSAllowOrigins, Value: ""},          // CORS 默认不允许跨域，设置为 "*" 才允许所有来源
		{Key: SettingKeyModelInfoUpdateInterval, Value: "24"}, // 默认24小时更新一次模型信息
		{Key: SettingKeyLogRetentionDays, Value: "7"},         // 默认保留7天请求日志
		{Key: SettingKeyJWTSecret, Value: ""},                 // 默认留空, 首次使用时生成并持久化
		{Key: SettingKeyModelFilter, Value: ""},               // 默认不过滤模型
	}
	settings = append(settings, DefaultRoutePolicySettings()...)
	settings = append(settings, DefaultSiteSettings()...)
	settings = append(settings, DefaultProxySettings()...)
	return append(settings, DefaultMonitorSettings()...)
}

func (s *Setting) Validate() error {
	switch s.Key {
	case SettingKeyModelInfoUpdateInterval:
		_, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("model info update interval must be an integer")
		}
		return nil
	case SettingKeyLogRetentionDays:
		days, err := strconv.Atoi(s.Value)
		if err != nil {
			return fmt.Errorf("log retention days must be an integer")
		}
		if days < 0 || days > 3650 {
			return fmt.Errorf("log retention days must be between 0 and 3650")
		}
		return nil
	case SettingKeyJWTSecret:
		// JWT 密钥允许任意字符串, 空值表示首次使用时自动生成。
		return nil
	case SettingKeyModelFilter:
		if s.Value == "" {
			return nil
		}
		// 与渠道侧一致用 ECMAScript 方言校验, 避免设置能存但探测时编译失败。
		if _, err := regexp2.Compile(s.Value, regexp2.ECMAScript); err != nil {
			return fmt.Errorf("model filter regex is invalid: %w", err)
		}
		return nil
	case SettingKeyRoutePolicyDefaults:
		normalized, err := NormalizeRoutePolicyDefaultsValue(s.Value)
		if err != nil {
			return err
		}
		s.Value = normalized
		return nil
	case SettingKeyProxyURL:
		if s.Value == "" {
			return nil
		}
		parsedURL, err := url.Parse(s.Value)
		if err != nil {
			return fmt.Errorf("proxy URL is invalid: %w", err)
		}
		validSchemes := map[string]bool{
			"http":    true,
			"https":   true,
			"socks5":  true,
			"socks5h": true,
		}
		if !validSchemes[parsedURL.Scheme] {
			return fmt.Errorf("proxy URL scheme must be http, https, socks5, or socks5h")
		}
		if parsedURL.Host == "" {
			return fmt.Errorf("proxy URL must have a host")
		}
		return nil
	}

	if err := ValidateSiteSetting(*s); err != nil {
		return err
	}
	if err := ValidateProxySetting(*s); err != nil {
		return err
	}
	return ValidateMonitorSetting(*s)
}
