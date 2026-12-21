package proxyengine

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bestruirui/octopus/internal/model"
)

// ResolveInput 封装一次代理路由决策所需的完整上下文。
type ResolveInput struct {
	Channel        model.Channel
	ChannelKey     *model.ChannelKey // 可为 nil（例如渠道级拉取模型或未绑定具体 Key 时）。
	GlobalProxyURL string
	Runtime        RuntimeSnapshot
	NodeLookup     func(nodeKey string) (model.ProxyNode, bool) // 仅降级策略为 group 时用于查询节点所属订阅与地区。
}

// ResolveOutput 描述最终解析出的代理方式与 URL。
type ResolveOutput struct {
	Mode          string // direct | system | manual | node
	ProxyURL      string // direct 时为空串；其他模式为最终代理 URL（node 模式为 http://<auth_user>:<pass>@127.0.0.1:<port>）。
	AuthUser      string // 仅 node 模式非空，记录实际命中的 auth_user（便于观测/诊断）。
	FallbackUsed  string // 若触发了降级，记录降级路径（如 "group:g_sub1_hk" / "group:g_sub1_all" / "direct"）。
}

// ResolveEffectiveProxy 按优先级解析本次上游请求的最终出口代理:
//  1. 优先级: Key 级代理配置 (proxy_mode != inherit) > 渠道级代理配置 > 全局系统代理 > 直连；
//  2. 向后兼容: 渠道 proxy_mode 为空时，沿用旧字段 (proxy=false -> direct, proxy=true & channel_proxy=="" -> system, 否则 manual)；
//  3. 节点模式失效降级链:
//     - fail (默认): 明确报错，触发分组故障转移，绝不静默直连泄漏宿主机 IP；
//     - group: 同订阅同地区容灾组 -> 同订阅 all 容灾组 -> fail；
//     - direct: 显式允许回退直连。
func ResolveEffectiveProxy(in ResolveInput) (ResolveOutput, error) {
	mode, manualURL, target, fallback := selectEffectiveRule(in.Channel, in.ChannelKey)

	switch mode {
	case model.ProxyModeDirect:
		return ResolveOutput{Mode: model.ProxyModeDirect}, nil

	case model.ProxyModeSystem:
		sysURL := strings.TrimSpace(in.GlobalProxyURL)
		if sysURL == "" {
			return ResolveOutput{}, errors.New("system proxy_url is empty")
		}
		return ResolveOutput{Mode: model.ProxyModeSystem, ProxyURL: sysURL}, nil

	case model.ProxyModeManual:
		if manualURL == "" {
			return ResolveOutput{}, errors.New("manual proxy url is empty")
		}
		return ResolveOutput{Mode: model.ProxyModeManual, ProxyURL: manualURL}, nil

	case model.ProxyModeNode:
		return resolveNodeProxy(target, fallback, in.Runtime, in.NodeLookup)

	default:
		return ResolveOutput{}, fmt.Errorf("unsupported proxy mode: %q", mode)
	}
}

func selectEffectiveRule(ch model.Channel, key *model.ChannelKey) (mode, manualURL, target, fallback string) {
	// 先计算渠道级有效规则与降级策略。
	chMode := strings.ToLower(strings.TrimSpace(ch.ProxyMode))
	if chMode == "" {
		switch {
		case !ch.Proxy:
			chMode = model.ProxyModeDirect
		case strings.TrimSpace(ch.ChannelProxy) == "":
			chMode = model.ProxyModeSystem
		default:
			chMode = model.ProxyModeManual
		}
	}
	chFallback := strings.ToLower(strings.TrimSpace(ch.ProxyFallback))
	if chFallback == "" || chFallback == model.ProxyFallbackInherit {
		chFallback = model.ProxyFallbackFail
	}

	mode = chMode
	manualURL = strings.TrimSpace(ch.ChannelProxy)
	target = strings.TrimSpace(ch.ProxyTarget)
	fallback = chFallback

	if key == nil {
		return mode, manualURL, target, fallback
	}

	keyMode := strings.ToLower(strings.TrimSpace(key.ProxyMode))
	if keyMode == "" || keyMode == model.ProxyModeInherit {
		return mode, manualURL, target, fallback
	}

	mode = keyMode
	manualURL = strings.TrimSpace(key.ProxyURL)
	target = strings.TrimSpace(key.ProxyTarget)
	keyFallback := strings.ToLower(strings.TrimSpace(key.ProxyFallback))
	if keyFallback != "" && keyFallback != model.ProxyFallbackInherit {
		fallback = keyFallback
	}
	return mode, manualURL, target, fallback
}

func resolveNodeProxy(
	rawTarget string,
	fallback string,
	rt RuntimeSnapshot,
	nodeLookup func(nodeKey string) (model.ProxyNode, bool),
) (ResolveOutput, error) {
	kind, authUser, err := model.ParseProxyTarget(rawTarget)
	if err != nil {
		return handleNodeFallback(fallback, "", "", rt, err)
	}

	// 仅在 sing-box 运行中、端口与密码有效且 authUser 在活跃路由表中时直接放行。
	if rt.Enabled && rt.Running && rt.ListenPort > 0 && rt.AuthPassword != "" {
		if _, ok := rt.ActiveUsers[authUser]; ok {
			return ResolveOutput{
				Mode:     model.ProxyModeNode,
				ProxyURL: BuildSinglePortProxyURL(rt.ListenPort, authUser, rt.AuthPassword),
				AuthUser: authUser,
			}, nil
		}
	}

	var reason error
	if !rt.Enabled || !rt.Running {
		reason = fmt.Errorf("sing-box proxy engine is not running for target %q", rawTarget)
	} else {
		reason = fmt.Errorf("proxy target %q is missing or inactive", rawTarget)
	}

	var subID uint
	var region string
	if kind == "node" && nodeLookup != nil {
		if node, ok := nodeLookup(authUser); ok {
			subID = node.SubscriptionID
			region = node.Region
		}
	} else if kind == "group" {
		// 若绑定的是地区组 g_sub<id>_<region>，降级时可回退到同订阅 all 组。
		subID, region = parseGroupAuthUser(authUser)
	}
	return handleNodeFallback(fallback, fmtSubIDRegion(subID), region, rt, reason)
}

func handleNodeFallback(fallback, subIDStr, region string, rt RuntimeSnapshot, cause error) (ResolveOutput, error) {
	switch fallback {
	case model.ProxyFallbackDirect:
		return ResolveOutput{
			Mode:         model.ProxyModeDirect,
			FallbackUsed: model.ProxyFallbackDirect,
		}, nil

	case model.ProxyFallbackGroup:
		if rt.Enabled && rt.Running && rt.ListenPort > 0 && rt.AuthPassword != "" && subIDStr != "" {
			var subID uint
			_, _ = fmt.Sscanf(subIDStr, "%d", &subID)
			if subID > 0 {
				// 降级链: 同订阅同地区容灾组 -> 同订阅 all 容灾组 -> fail。
				candidates := make([]string, 0, 2)
				if cleanRegion := strings.TrimSpace(region); cleanRegion != "" && !strings.EqualFold(cleanRegion, "Other") && !strings.EqualFold(cleanRegion, "ALL") {
					candidates = append(candidates, GroupAuthUserRegion(subID, cleanRegion))
				}
				candidates = append(candidates, GroupAuthUserAll(subID))

				for _, candidate := range candidates {
					if _, ok := rt.ActiveUsers[candidate]; ok {
						return ResolveOutput{
							Mode:         model.ProxyModeNode,
							ProxyURL:     BuildSinglePortProxyURL(rt.ListenPort, candidate, rt.AuthPassword),
							AuthUser:     candidate,
							FallbackUsed: model.ProxyTargetPrefixGroup + candidate,
						}, nil
					}
				}
			}
		}
		return ResolveOutput{}, fmt.Errorf("%w (group fallback unavailable)", cause)

	default:
		// 默认 fail: 严格报错并交由上层分组做故障转移，绝不静默直连。
		return ResolveOutput{}, cause
	}
}

// BuildSinglePortProxyURL 构造指向本机 sing-box 单端口分流器的 HTTP 代理地址。
// authUser 已保证不含冒号（无 node:/group: 前缀），不会破坏 Basic Auth 语法。
func BuildSinglePortProxyURL(listenPort int, authUser, authPassword string) string {
	return fmt.Sprintf("http://%s:%s@127.0.0.1:%d", authUser, authPassword, listenPort)
}

func fmtSubIDRegion(subID uint) string {
	if subID == 0 {
		return ""
	}
	return fmt.Sprintf("%d", subID)
}

func parseGroupAuthUser(authUser string) (uint, string) {
	if !strings.HasPrefix(authUser, "g_sub") {
		return 0, ""
	}
	rest := strings.TrimPrefix(authUser, "g_sub")
	parts := strings.SplitN(rest, "_", 2)
	if len(parts) != 2 {
		return 0, ""
	}
	var subID uint
	if _, err := fmt.Sscanf(parts[0], "%d", &subID); err != nil || subID == 0 {
		return 0, ""
	}
	return subID, parts[1]
}
