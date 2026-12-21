package model

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// sing-box 单端口分流代理引擎相关设置键。
const (
	SettingKeySingboxEnabled         SettingKey = "singbox_enabled"          // 是否启用内置 sing-box 单端口分流引擎
	SettingKeySingboxBinaryPath      SettingKey = "singbox_binary_path"      // sing-box 可执行文件路径; 留空自动探测
	SettingKeySingboxListenPort      SettingKey = "singbox_listen_port"      // 本地 mixed 入站监听端口(固定绑定 127.0.0.1)
	SettingKeySingboxAuthPassword    SettingKey = "singbox_auth_password"    // 单端口内部认证密钥(首次启用自动生成，前端不暴露明文)
	SettingKeySingboxURLTestInterval SettingKey = "singbox_urltest_interval" // 自动容灾组探测间隔(5m~60m)
)

const (
	DefaultSingboxListenPort      = 10808
	DefaultSingboxURLTestInterval = "5m"
	MinSingboxURLTestInterval     = 5 * time.Minute
	MaxSingboxURLTestInterval     = 60 * time.Minute
)

// DefaultProxySettings 返回代理分流引擎相关默认设置。
func DefaultProxySettings() []Setting {
	return []Setting{
		{Key: SettingKeySingboxEnabled, Value: "false"},
		{Key: SettingKeySingboxBinaryPath, Value: ""},
		{Key: SettingKeySingboxListenPort, Value: strconv.Itoa(DefaultSingboxListenPort)},
		{Key: SettingKeySingboxAuthPassword, Value: ""},
		{Key: SettingKeySingboxURLTestInterval, Value: DefaultSingboxURLTestInterval},
	}
}

// ValidateProxySetting 校验代理分流引擎相关设置值; 非代理引擎键返回 nil。
func ValidateProxySetting(setting Setting) error {
	switch setting.Key {
	case SettingKeySingboxEnabled:
		if setting.Value != "true" && setting.Value != "false" {
			return fmt.Errorf("singbox_enabled must be true or false")
		}
		return nil
	case SettingKeySingboxBinaryPath:
		// 留空允许自动探测; 非空时仅拒绝控制字符。
		if strings.ContainsAny(setting.Value, "\r\n\x00") {
			return fmt.Errorf("singbox_binary_path contains invalid characters")
		}
		return nil
	case SettingKeySingboxListenPort:
		port, err := strconv.Atoi(strings.TrimSpace(setting.Value))
		if err != nil || port < 1024 || port > 65535 {
			return fmt.Errorf("singbox_listen_port must be an integer between 1024 and 65535")
		}
		return nil
	case SettingKeySingboxAuthPassword:
		if setting.Value == "" {
			return nil
		}
		if strings.ContainsAny(setting.Value, ":@ \t\r\n") {
			return fmt.Errorf("singbox_auth_password must not contain ':', '@' or whitespace")
		}
		return nil
	case SettingKeySingboxURLTestInterval:
		d, err := time.ParseDuration(strings.TrimSpace(setting.Value))
		if err != nil {
			return fmt.Errorf("singbox_urltest_interval must be a valid duration (e.g. 5m, 10m)")
		}
		if d < MinSingboxURLTestInterval || d > MaxSingboxURLTestInterval {
			return fmt.Errorf("singbox_urltest_interval must be between 5m and 60m")
		}
		return nil
	default:
		return nil
	}
}
