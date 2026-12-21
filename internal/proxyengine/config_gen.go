package proxyengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

const (
	defaultURLTestURL       = "https://www.gstatic.com/generate_204"
	defaultURLTestTolerance = 50
)

// ProxyGroup 表示自动派生的 urltest 容灾组（按订阅或按订阅+地区）。
// AuthUser 严格不含冒号与前缀（如 g_sub1_hk / g_sub1_all），可直接作为 sing-box auth_user 与 outbound.tag。
type ProxyGroup struct {
	Target         string   `json:"target"`          // 持久化绑定值，如 group:g_sub1_hk。
	AuthUser       string   `json:"auth_user"`       // sing-box 认证用户名与 outbound tag，如 g_sub1_hk。
	SubscriptionID uint     `json:"subscription_id"` // 所属订阅 ID。
	Name           string   `json:"name"`            // 展示名，如 "机场A · HK 自动"。
	Region         string   `json:"region"`          // 地区码或 "ALL"。
	NodeKeys       []string `json:"node_keys"`       // 成员节点 node_key 列表（有序）。
	NodeCount      int      `json:"node_count"`      // 成员节点数。
}

// ConfigOptions 定义生成 sing-box JSON 配置所需的输入。
type ConfigOptions struct {
	ListenPort      int
	AuthPassword    string
	URLTestInterval string
	Nodes           []model.ProxyNode
	SubNames        map[uint]string
	LegacyDNS       bool // true 时使用 sing-box 1.11 兼容 DNS 字段；默认 false 使用 1.12+ schema。
}

// GeneratedConfig 是编译好的 sing-box 单端口分流配置与摘要。
type GeneratedConfig struct {
	JSON            []byte
	Hash            string
	ActiveNodeCount int
	Groups          []ProxyGroup
	ActiveUsers     map[string]struct{}
}

// GroupAuthUserAll 返回指定订阅全部节点自动容灾组的 sing-box 认证用户名（无冒号）。
func GroupAuthUserAll(subID uint) string {
	return fmt.Sprintf("g_sub%d_all", subID)
}

// GroupAuthUserRegion 返回指定订阅+地区自动容灾组的 sing-box 认证用户名（无冒号）。
func GroupAuthUserRegion(subID uint, region string) string {
	clean := strings.ToLower(strings.TrimSpace(region))
	if clean == "" {
		clean = "other"
	}
	return fmt.Sprintf("g_sub%d_%s", subID, clean)
}

// DeriveURLTestGroups 根据活跃节点按订阅与地区派生 urltest 容灾组。
// 仅在节点数 >= 2 时派生组（节省内存与探测流量），且排除无意义的 Other 地区单组（由 all 覆盖）。
func DeriveURLTestGroups(nodes []model.ProxyNode, subNames map[uint]string) []ProxyGroup {
	bySub := make(map[uint][]string)
	bySubRegion := make(map[uint]map[string][]string)

	for _, node := range nodes {
		if node.Status != model.ProxyNodeStatusActive || strings.TrimSpace(node.NodeKey) == "" {
			continue
		}
		bySub[node.SubscriptionID] = append(bySub[node.SubscriptionID], node.NodeKey)
		region := strings.TrimSpace(node.Region)
		if region == "" || strings.EqualFold(region, "Other") {
			continue
		}
		if bySubRegion[node.SubscriptionID] == nil {
			bySubRegion[node.SubscriptionID] = make(map[string][]string)
		}
		bySubRegion[node.SubscriptionID][region] = append(bySubRegion[node.SubscriptionID][region], node.NodeKey)
	}

	subIDs := make([]uint, 0, len(bySub))
	for subID := range bySub {
		subIDs = append(subIDs, subID)
	}
	sort.Slice(subIDs, func(i, j int) bool { return subIDs[i] < subIDs[j] })

	groups := make([]ProxyGroup, 0)
	for _, subID := range subIDs {
		subLabel := strings.TrimSpace(subNames[subID])
		if subLabel == "" {
			subLabel = fmt.Sprintf("Sub #%d", subID)
		}

		allKeys := append([]string(nil), bySub[subID]...)
		sort.Strings(allKeys)
		if len(allKeys) >= 2 {
			authUser := GroupAuthUserAll(subID)
			groups = append(groups, ProxyGroup{
				Target:         model.ProxyTargetPrefixGroup + authUser,
				AuthUser:       authUser,
				SubscriptionID: subID,
				Name:           subLabel + " · ALL",
				Region:         "ALL",
				NodeKeys:       allKeys,
				NodeCount:      len(allKeys),
			})
		}

		regionMap := bySubRegion[subID]
		regions := make([]string, 0, len(regionMap))
		for region := range regionMap {
			regions = append(regions, region)
		}
		sort.Strings(regions)
		for _, region := range regions {
			keys := append([]string(nil), regionMap[region]...)
			sort.Strings(keys)
			if len(keys) < 2 {
				continue
			}
			authUser := GroupAuthUserRegion(subID, region)
			groups = append(groups, ProxyGroup{
				Target:         model.ProxyTargetPrefixGroup + authUser,
				AuthUser:       authUser,
				SubscriptionID: subID,
				Name:           fmt.Sprintf("%s · %s", subLabel, region),
				Region:         region,
				NodeKeys:       keys,
				NodeCount:      len(keys),
			})
		}
	}
	return groups
}

// GenerateSingboxConfig 生成完整且确定性的 sing-box 单端口多出口 JSON 配置。
// 安全要求:
//   - 仅监听 127.0.0.1:<port> 单个 mixed 入站;
//   - 每个活跃节点和自动 urltest 组分配唯一无冒号 auth_user;
//   - 路由末尾使用无条件 action:"reject" 拦截未匹配流量，严禁兜底 direct 防止真实 IP 泄漏;
//   - urltest 显式设置 interrupt_exist_connections:false 防止切节点打断活跃 SSE 流;
//   - 输出不含节点展示名称或订阅流量元数据，保证仅名称/流量头变化时 Hash 一致、免重载。
func GenerateSingboxConfig(opts ConfigOptions) (*GeneratedConfig, error) {
	if opts.ListenPort < 1024 || opts.ListenPort > 65535 {
		return nil, fmt.Errorf("invalid listen port: %d", opts.ListenPort)
	}
	if strings.TrimSpace(opts.AuthPassword) == "" {
		return nil, errors.New("auth password is required")
	}
	if strings.ContainsAny(opts.AuthPassword, ":@ \t\r\n") {
		return nil, errors.New("auth password contains forbidden characters")
	}

	interval := strings.TrimSpace(opts.URLTestInterval)
	if interval == "" {
		interval = model.DefaultSingboxURLTestInterval
	}
	if d, err := time.ParseDuration(interval); err != nil || d < model.MinSingboxURLTestInterval || d > model.MaxSingboxURLTestInterval {
		interval = model.DefaultSingboxURLTestInterval
	}

	activeNodes := make([]model.ProxyNode, 0, len(opts.Nodes))
	for _, n := range opts.Nodes {
		if n.Status != model.ProxyNodeStatusActive {
			continue
		}
		if strings.TrimSpace(n.NodeKey) == "" || strings.TrimSpace(n.OutboundJSON) == "" {
			continue
		}
		if strings.ContainsAny(n.NodeKey, ":@ \t\r\n") {
			continue
		}
		activeNodes = append(activeNodes, n)
	}
	sort.Slice(activeNodes, func(i, j int) bool { return activeNodes[i].NodeKey < activeNodes[j].NodeKey })

	groups := DeriveURLTestGroups(activeNodes, opts.SubNames)

	users := make([]map[string]any, 0, len(activeNodes)+len(groups))
	outbounds := make([]map[string]any, 0, len(activeNodes)+len(groups))
	rules := make([]map[string]any, 0, len(activeNodes)+len(groups)+1)
	activeUsers := make(map[string]struct{}, len(activeNodes)+len(groups))

	for _, node := range activeNodes {
		var ob map[string]any
		if err := json.Unmarshal([]byte(node.OutboundJSON), &ob); err != nil {
			continue
		}
		ob["tag"] = node.NodeKey
		outbounds = append(outbounds, ob)
		users = append(users, map[string]any{
			"username": node.NodeKey,
			"password": opts.AuthPassword,
		})
		rules = append(rules, map[string]any{
			"auth_user": []string{node.NodeKey},
			"outbound":  node.NodeKey,
		})
		activeUsers[node.NodeKey] = struct{}{}
	}

	for _, grp := range groups {
		// 过滤出确实已加入 outbounds 的成员，防止单个 JSON 异常导致 sing-box check 失败。
		members := make([]string, 0, len(grp.NodeKeys))
		for _, mk := range grp.NodeKeys {
			if _, ok := activeUsers[mk]; ok {
				members = append(members, mk)
			}
		}
		if len(members) < 2 {
			continue
		}
		outbounds = append(outbounds, map[string]any{
			"type":                        "urltest",
			"tag":                         grp.AuthUser,
			"outbounds":                   members,
			"url":                         defaultURLTestURL,
			"interval":                    interval,
			"tolerance":                   defaultURLTestTolerance,
			"interrupt_exist_connections": false,
		})
		users = append(users, map[string]any{
			"username": grp.AuthUser,
			"password": opts.AuthPassword,
		})
		rules = append(rules, map[string]any{
			"auth_user": []string{grp.AuthUser},
			"outbound":  grp.AuthUser,
		})
		activeUsers[grp.AuthUser] = struct{}{}
	}

	// 兜底拒绝规则：所有未匹配授权用户的流量一律 reject，绝不兜底 direct 泄漏宿主机真实 IP。
	rules = append(rules, map[string]any{
		"action": "reject",
	})

	// 若尚未有任何可用节点，保留占位入站（无有效用户且全部 reject），保证 sing-box check 仍合法。
	if len(outbounds) == 0 {
		outbounds = append(outbounds, map[string]any{
			"type": "direct",
			"tag":  "unused-placeholder",
		})
	}

	inbound := map[string]any{
		"type":        "mixed",
		"tag":         "mixed-in",
		"listen":      "127.0.0.1",
		"listen_port": opts.ListenPort,
	}
	if len(users) > 0 {
		inbound["users"] = users
	}

	var dnsCfg map[string]any
	routeCfg := map[string]any{
		"rules": rules,
	}
	if opts.LegacyDNS {
		dnsCfg = map[string]any{
			"servers": []map[string]any{
				{"tag": "dns-local", "address": "local"},
			},
			"strategy": "prefer_ipv4",
		}
	} else {
		dnsCfg = map[string]any{
			"servers": []map[string]any{
				{"tag": "dns-local", "type": "local"},
			},
			"strategy": "prefer_ipv4",
		}
		routeCfg["default_domain_resolver"] = "dns-local"
	}

	doc := map[string]any{
		"log": map[string]any{
			"level":     "warn",
			"timestamp": true,
		},
		"dns":       dnsCfg,
		"inbounds":  []map[string]any{inbound},
		"outbounds": outbounds,
		"route":     routeCfg,
	}

	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal sing-box config: %w", err)
	}
	sum := sha256.Sum256(encoded)

	return &GeneratedConfig{
		JSON:            encoded,
		Hash:            hex.EncodeToString(sum[:]),
		ActiveNodeCount: len(activeNodes),
		Groups:          groups,
		ActiveUsers:     activeUsers,
	}, nil
}
