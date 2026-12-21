package model

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// 渠道与凭据级代理模式。
const (
	ProxyModeInherit = "inherit" // 仅凭据级使用: 继承所属渠道的代理配置。
	ProxyModeDirect  = "direct"  // 强制直连。
	ProxyModeSystem  = "system"  // 使用系统全局代理 (settings.proxy_url)。
	ProxyModeManual  = "manual"  // 使用手动填写的代理 URL (http/https/socks5/socks5h)。
	ProxyModeNode    = "node"    // 使用内置 sing-box 单端口分流到指定订阅节点或自动容灾组。
)

// 绑定订阅节点失效或引擎不可用时的降级策略。
const (
	ProxyFallbackInherit = "inherit" // 仅凭据级使用: 继承渠道的降级策略。
	ProxyFallbackFail    = "fail"    // 默认: 严格报错并走分组故障转移，绝不静默直连泄漏真实 IP。
	ProxyFallbackGroup   = "group"   // 降级链: 同订阅同地区容灾组 -> 同订阅全部节点组 -> fail。
	ProxyFallbackDirect  = "direct"  // 显式允许回退直连。
)

// 代理节点同步状态。
const (
	ProxyNodeStatusActive  = "active"  // 最新订阅中存在且可用。
	ProxyNodeStatusMissing = "missing" // 订阅刷新后该节点消失，保留绑定记录供告警与降级。
)

// ProxyTargetPrefix 区分单节点与自动容灾组目标；写入 sing-box auth_user 时必须去掉前缀避免包含冒号。
const (
	ProxyTargetPrefixNode  = "node:"
	ProxyTargetPrefixGroup = "group:"
)

// ProxySubscription 保存一条 Clash 订阅源配置及最近同步元数据。
type ProxySubscription struct {
	ID                    uint       `json:"id" gorm:"primaryKey;autoIncrement"`
	Name                  string     `json:"name" gorm:"size:128;uniqueIndex;not null"`
	URL                   string     `json:"url" gorm:"type:text;not null"`
	Enabled               bool       `json:"enabled" gorm:"not null;default:true"`
	FetchViaProxy         bool       `json:"fetch_via_proxy" gorm:"not null;default:false"`
	UserAgent             string     `json:"user_agent" gorm:"size:128;not null;default:''"`
	UpdateIntervalMinutes int        `json:"update_interval_minutes" gorm:"not null;default:360"` // 默认每 6 小时自动更新; 0 表示仅手动刷新。
	NodeCount             int        `json:"node_count" gorm:"not null;default:0"`
	SkippedCount          int        `json:"skipped_count" gorm:"not null;default:0"`
	UploadBytes           int64      `json:"upload_bytes" gorm:"not null;default:0"`
	DownloadBytes         int64      `json:"download_bytes" gorm:"not null;default:0"`
	TotalBytes            int64      `json:"total_bytes" gorm:"not null;default:0"`
	ExpireAt              int64      `json:"expire_at" gorm:"not null;default:0"` // Unix 秒; 0 表示未知或永不过期。
	LastSyncedAt          *time.Time `json:"last_synced_at,omitempty"`
	LastError             string     `json:"last_error" gorm:"type:text"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

func (ProxySubscription) TableName() string { return "proxy_subscriptions" }

// ProxyNode 保存从 Clash 订阅解析并转换为 sing-box outbound 的单个出口节点。
type ProxyNode struct {
	ID             uint       `json:"id" gorm:"primaryKey;autoIncrement"`
	SubscriptionID uint       `json:"subscription_id" gorm:"not null;index:idx_proxy_nodes_sub"`
	NodeKey        string     `json:"node_key" gorm:"size:64;uniqueIndex;not null"` // 稳定标识 n_<12hex>[_N]，同时作为 sing-box auth_user 与 outbound.tag。
	Name           string     `json:"name" gorm:"size:255;not null"`
	Protocol       string     `json:"protocol" gorm:"size:32;not null"`
	Server         string     `json:"server" gorm:"size:255;not null"`
	Port           int        `json:"port" gorm:"not null"`
	Region         string     `json:"region" gorm:"size:16;not null;default:'Other';index:idx_proxy_nodes_region"`
	OutboundJSON   string     `json:"-" gorm:"type:text;not null"` // 包含节点凭据，不下发给前端列表接口。
	Status         string     `json:"status" gorm:"size:16;not null;default:'active';index:idx_proxy_nodes_status"`
	LastLatencyMS  int        `json:"last_latency_ms" gorm:"not null;default:0"` // 0 未测，-1 失败，>0 延迟毫秒。
	LastExitIP     string     `json:"last_exit_ip" gorm:"size:64;not null;default:''"`
	LastCheckedAt  *time.Time `json:"last_checked_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func (ProxyNode) TableName() string { return "proxy_nodes" }

// NormalizeChannelProxyMode 规范化渠道级代理模式; 空串保持兼容语义(由旧 proxy / channel_proxy 字段推导)。
func NormalizeChannelProxyMode(mode string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	switch trimmed {
	case "", ProxyModeDirect, ProxyModeSystem, ProxyModeManual, ProxyModeNode:
		return trimmed, nil
	default:
		return "", fmt.Errorf("invalid channel proxy_mode: %q", mode)
	}
}

// NormalizeKeyProxyMode 规范化凭据级代理模式; 空串按 inherit 处理。
func NormalizeKeyProxyMode(mode string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	switch trimmed {
	case "", ProxyModeInherit:
		return ProxyModeInherit, nil
	case ProxyModeDirect, ProxyModeSystem, ProxyModeManual, ProxyModeNode:
		return trimmed, nil
	default:
		return "", fmt.Errorf("invalid key proxy_mode: %q", mode)
	}
}

// NormalizeProxyFallback 规范化节点失效降级策略。
func NormalizeProxyFallback(fallback string, allowInherit bool) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(fallback))
	if trimmed == "" {
		if allowInherit {
			return ProxyFallbackInherit, nil
		}
		return ProxyFallbackFail, nil
	}
	switch trimmed {
	case ProxyFallbackFail, ProxyFallbackGroup, ProxyFallbackDirect:
		return trimmed, nil
	case ProxyFallbackInherit:
		if allowInherit {
			return ProxyFallbackInherit, nil
		}
	}
	return "", fmt.Errorf("invalid proxy_fallback: %q", fallback)
}

// ParseProxyTarget 解析并规范化目标字符串 ("node:<key>" 或 "group:<key>"), 返回 (kind, authUser, error)。
// authUser 严格不含冒号，可直接用作 sing-box auth_user 与 HTTP Basic Auth 用户名。
func ParseProxyTarget(raw string) (string, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", fmt.Errorf("proxy target is empty")
	}
	var kind, id string
	switch {
	case strings.HasPrefix(trimmed, ProxyTargetPrefixNode):
		kind = "node"
		id = strings.TrimSpace(strings.TrimPrefix(trimmed, ProxyTargetPrefixNode))
	case strings.HasPrefix(trimmed, ProxyTargetPrefixGroup):
		kind = "group"
		id = strings.TrimSpace(strings.TrimPrefix(trimmed, ProxyTargetPrefixGroup))
	default:
		return "", "", fmt.Errorf("proxy target must start with %q or %q", ProxyTargetPrefixNode, ProxyTargetPrefixGroup)
	}
	if id == "" || strings.ContainsAny(id, ":@/\\ \t\r\n") {
		return "", "", fmt.Errorf("invalid proxy target identifier: %q", raw)
	}
	return kind, id, nil
}

// MaskSubscriptionURL 对订阅 URL 中的查询参数、凭据与长路径令牌做脱敏展示，避免在列表/日志中暴露 token。
func MaskSubscriptionURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "[REDACTED_URL]"
	}
	var b strings.Builder
	if parsed.Scheme != "" {
		b.WriteString(parsed.Scheme)
		b.WriteString("://")
	}
	if parsed.User != nil {
		b.WriteString("***@")
	}
	b.WriteString(parsed.Host)
	if parsed.Path != "" && parsed.Path != "/" {
		segments := strings.Split(parsed.Path, "/")
		for i, seg := range segments {
			if seg == "" {
				continue
			}
			// 较长或疑似 token 的路径段做中间打码。
			if len(seg) > 12 {
				segments[i] = seg[:4] + "****" + seg[len(seg)-3:]
			}
		}
		b.WriteString(strings.Join(segments, "/"))
	}
	if parsed.RawQuery != "" {
		b.WriteString("?[REDACTED]")
	}
	return b.String()
}
