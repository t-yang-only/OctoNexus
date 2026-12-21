package proxyengine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	maxSubscriptionBodyBytes = 8 << 20 // 8 MiB 防御性上限，防止异常超大响应耗尽内存。
	defaultSubscriptionUA    = "clash.meta"
)

// SubscriptionUserInfo 保存从响应头 subscription-userinfo 解析出的流量与到期信息。
type SubscriptionUserInfo struct {
	UploadBytes   int64
	DownloadBytes int64
	TotalBytes    int64
	ExpireAt      int64
}

// FetchResult 是拉取 Clash 订阅后的原始结果。
type FetchResult struct {
	Body     []byte
	UserInfo SubscriptionUserInfo
}

// ParsedNode 表示一条从 Clash YAML 成功转换为 sing-box outbound 的节点。
type ParsedNode struct {
	NodeKey      string
	Name         string
	Protocol     string
	Server       string
	Port         int
	Region       string
	OutboundJSON string
}

// ParseResult 是 Clash 订阅解析输出。
type ParseResult struct {
	Nodes          []ParsedNode
	SkippedCount   int
	SkippedReasons []string
}

// FetchSubscription 拉取 Clash 订阅内容并解析 subscription-userinfo 头。
// 仅允许 http/https 协议，限制响应体不超过 8 MiB。
func FetchSubscription(ctx context.Context, rawURL, userAgent string, client *http.Client) (*FetchResult, error) {
	trimmedURL := strings.TrimSpace(rawURL)
	if trimmedURL == "" {
		return nil, errors.New("subscription url is empty")
	}
	parsedURL, err := url.Parse(trimmedURL)
	if err != nil || parsedURL.Host == "" {
		return nil, errors.New("invalid subscription url")
	}
	scheme := strings.ToLower(parsedURL.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("subscription url scheme must be http or https, got %q", parsedURL.Scheme)
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, trimmedURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build subscription request: %w", err)
	}
	ua := strings.TrimSpace(userAgent)
	if ua == "" {
		ua = defaultSubscriptionUA
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/x-yaml, text/yaml, text/plain, */*")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch subscription failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("subscription returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSubscriptionBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read subscription body: %w", err)
	}
	if len(body) > maxSubscriptionBodyBytes {
		return nil, fmt.Errorf("subscription response exceeds %d bytes", maxSubscriptionBodyBytes)
	}

	return &FetchResult{
		Body:     body,
		UserInfo: ParseSubscriptionUserInfo(resp.Header.Get("Subscription-Userinfo")),
	}, nil
}

// ParseSubscriptionUserInfo 解析类似 "upload=123; download=456; total=789; expire=1735689600" 的订阅流量头。
func ParseSubscriptionUserInfo(header string) SubscriptionUserInfo {
	var info SubscriptionUserInfo
	for _, part := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		val, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if err != nil || val < 0 {
			continue
		}
		switch key {
		case "upload":
			info.UploadBytes = val
		case "download":
			info.DownloadBytes = val
		case "total":
			info.TotalBytes = val
		case "expire":
			info.ExpireAt = val
		}
	}
	return info
}

type clashConfigDoc struct {
	Proxies []map[string]any `yaml:"proxies"`
}

// ParseClashSubscription 解析 Clash YAML（兼容 Base64 包装的 Clash YAML）并生成稳定 node_key 与 sing-box outbound JSON。
func ParseClashSubscription(subID uint, raw []byte) (*ParseResult, error) {
	payload := decodeMaybeBase64YAML(raw)
	var doc clashConfigDoc
	if err := yaml.Unmarshal(payload, &doc); err != nil {
		return nil, fmt.Errorf("parse clash yaml: %w", err)
	}
	if len(doc.Proxies) == 0 {
		return nil, errors.New("no proxies found in clash subscription")
	}

	type stagedNode struct {
		baseKey      string
		canonicalKey string
		name         string
		meta         nodeFingerprintMeta
		outbound     map[string]any
		order        int
	}

	result := &ParseResult{
		Nodes: make([]ParsedNode, 0, len(doc.Proxies)),
	}
	staged := make([]stagedNode, 0, len(doc.Proxies))
	buckets := make(map[string][]int, len(doc.Proxies))

	for idx, rawProxy := range doc.Proxies {
		norm := normalizeYAMLMap(rawProxy)
		name := strings.TrimSpace(asString(norm["name"]))
		if name == "" {
			name = fmt.Sprintf("node-%d", idx+1)
		}
		outbound, meta, err := convertClashProxy(norm)
		if err != nil {
			result.SkippedCount++
			if len(result.SkippedReasons) < 20 {
				result.SkippedReasons = append(result.SkippedReasons, fmt.Sprintf("%s: %v", name, err))
			}
			continue
		}
		canonicalBytes, err := json.Marshal(outbound)
		if err != nil {
			result.SkippedCount++
			if len(result.SkippedReasons) < 20 {
				result.SkippedReasons = append(result.SkippedReasons, fmt.Sprintf("%s: marshal outbound: %v", name, err))
			}
			continue
		}
		baseKey := computeStableNodeKey(subID, meta)
		pos := len(staged)
		staged = append(staged, stagedNode{
			baseKey:      baseKey,
			canonicalKey: string(canonicalBytes) + "\x00" + name,
			name:         name,
			meta:         meta,
			outbound:     outbound,
			order:        pos,
		})
		buckets[baseKey] = append(buckets[baseKey], pos)
	}

	// 同订阅内指纹完全重复时，按规范化配置+名称排序后再分配 _2/_3 序号，确保节点顺序重排时 node_key 保持确定性。
	assignedKeys := make([]string, len(staged))
	for baseKey, indices := range buckets {
		if len(indices) == 1 {
			assignedKeys[indices[0]] = baseKey
			continue
		}
		sort.Slice(indices, func(i, j int) bool {
			return staged[indices[i]].canonicalKey < staged[indices[j]].canonicalKey
		})
		for rank, pos := range indices {
			if rank == 0 {
				assignedKeys[pos] = baseKey
			} else {
				assignedKeys[pos] = fmt.Sprintf("%s_%d", baseKey, rank+1)
			}
		}
	}

	for i := range staged {
		item := staged[i]
		nodeKey := assignedKeys[i]
		item.outbound["tag"] = nodeKey
		encoded, err := json.Marshal(item.outbound)
		if err != nil {
			result.SkippedCount++
			continue
		}
		result.Nodes = append(result.Nodes, ParsedNode{
			NodeKey:      nodeKey,
			Name:         item.name,
			Protocol:     item.meta.Protocol,
			Server:       item.meta.Server,
			Port:         item.meta.Port,
			Region:       ClassifyRegion(item.name),
			OutboundJSON: string(encoded),
		})
	}

	if len(result.Nodes) == 0 {
		return nil, fmt.Errorf("no supported proxy nodes parsed (skipped %d)", result.SkippedCount)
	}
	return result, nil
}

func decodeMaybeBase64YAML(raw []byte) []byte {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return raw
	}
	if strings.Contains(trimmed, "proxies:") {
		return raw
	}
	compact := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, trimmed)
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		decoded, err := enc.DecodeString(compact)
		if err == nil && strings.Contains(string(decoded), "proxies:") {
			return decoded
		}
	}
	return raw
}

type nodeFingerprintMeta struct {
	Protocol         string
	Server           string
	Port             int
	Credential       string
	SNI              string
	Transport        string
	Path             string
	Flow             string
	RealityPublicKey string
}

// computeStableNodeKey 基于连接与传输指纹生成稳定 node_key (n_<12hex>)，不依赖展示名称。
func computeStableNodeKey(subID uint, m nodeFingerprintMeta) string {
	raw := strings.Join([]string{
		strconv.FormatUint(uint64(subID), 10),
		strings.ToLower(strings.TrimSpace(m.Protocol)),
		strings.ToLower(strings.TrimSpace(m.Server)),
		strconv.Itoa(m.Port),
		strings.TrimSpace(m.Credential),
		strings.ToLower(strings.TrimSpace(m.SNI)),
		strings.ToLower(strings.TrimSpace(m.Transport)),
		strings.TrimSpace(m.Path),
		strings.ToLower(strings.TrimSpace(m.Flow)),
		strings.TrimSpace(m.RealityPublicKey),
	}, "|")
	sum := sha256.Sum256([]byte(raw))
	return "n_" + hex.EncodeToString(sum[:6])
}

func convertClashProxy(p map[string]any) (map[string]any, nodeFingerprintMeta, error) {
	rawType := strings.ToLower(strings.TrimSpace(asString(p["type"])))
	server := strings.TrimSpace(asString(p["server"]))
	port := asInt(p["port"])
	if server == "" || port <= 0 || port > 65535 {
		return nil, nodeFingerprintMeta{}, errors.New("missing or invalid server/port")
	}

	switch rawType {
	case "ss", "shadowsocks":
		return convertShadowsocks(p, server, port)
	case "vmess":
		return convertVMess(p, server, port)
	case "vless":
		return convertVLESS(p, server, port)
	case "trojan":
		return convertTrojan(p, server, port)
	case "hysteria2", "hy2":
		return convertHysteria2(p, server, port)
	case "tuic":
		return convertTUIC(p, server, port)
	case "socks5", "socks":
		return convertSocks(p, server, port)
	case "http", "https":
		return convertHTTP(p, server, port, rawType == "https")
	default:
		return nil, nodeFingerprintMeta{}, fmt.Errorf("unsupported protocol %q", rawType)
	}
}

func convertShadowsocks(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	method := strings.TrimSpace(asString(p["cipher"]))
	if method == "" {
		method = strings.TrimSpace(asString(p["method"]))
	}
	password := asString(p["password"])
	if method == "" || password == "" {
		return nil, nodeFingerprintMeta{}, errors.New("shadowsocks requires cipher and password")
	}

	out := map[string]any{
		"type":        "shadowsocks",
		"server":      server,
		"server_port": port,
		"method":      method,
		"password":    password,
	}

	plugin := strings.ToLower(strings.TrimSpace(asString(p["plugin"])))
	pluginOpts := asMap(p["plugin-opts"])
	sni := ""
	path := ""
	switch plugin {
	case "":
	case "obfs", "obfs-local":
		out["plugin"] = "obfs-local"
		var parts []string
		if mode := strings.TrimSpace(asString(pluginOpts["mode"])); mode != "" {
			parts = append(parts, "obfs="+mode)
		}
		if host := strings.TrimSpace(asString(pluginOpts["host"])); host != "" {
			parts = append(parts, "obfs-host="+host)
			sni = host
		}
		if len(parts) > 0 {
			out["plugin_opts"] = strings.Join(parts, ";")
		}
	case "v2ray-plugin":
		out["plugin"] = "v2ray-plugin"
		var parts []string
		if mode := strings.TrimSpace(asString(pluginOpts["mode"])); mode != "" {
			parts = append(parts, "mode="+mode)
		}
		if asBool(pluginOpts["tls"]) {
			parts = append(parts, "tls")
		}
		if host := strings.TrimSpace(asString(pluginOpts["host"])); host != "" {
			parts = append(parts, "host="+host)
			sni = host
		}
		if pth := strings.TrimSpace(asString(pluginOpts["path"])); pth != "" {
			parts = append(parts, "path="+pth)
			path = pth
		}
		if asBool(pluginOpts["mux"]) {
			parts = append(parts, "mux=1")
		}
		if len(parts) > 0 {
			out["plugin_opts"] = strings.Join(parts, ";")
		}
	default:
		return nil, nodeFingerprintMeta{}, fmt.Errorf("unsupported shadowsocks plugin %q", plugin)
	}

	meta := nodeFingerprintMeta{
		Protocol:   "shadowsocks",
		Server:     server,
		Port:       port,
		Credential: method + ":" + password,
		SNI:        sni,
		Transport:  plugin,
		Path:       path,
	}
	return out, meta, nil
}

func convertVMess(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	uuid := strings.TrimSpace(asString(p["uuid"]))
	if uuid == "" {
		return nil, nodeFingerprintMeta{}, errors.New("vmess requires uuid")
	}
	security := strings.TrimSpace(asString(p["cipher"]))
	if security == "" {
		security = "auto"
	}
	out := map[string]any{
		"type":        "vmess",
		"server":      server,
		"server_port": port,
		"uuid":        uuid,
		"security":    security,
		"alter_id":    asInt(p["alterId"]),
	}
	sni := firstNonEmpty(asString(p["servername"]), asString(p["sni"]))
	if asBool(p["tls"]) {
		out["tls"] = buildTLSConfig(p, server, sni, false)
	}
	transport, trType, trPath, err := buildTransportConfig(p)
	if err != nil {
		return nil, nodeFingerprintMeta{}, err
	}
	if transport != nil {
		out["transport"] = transport
	}
	meta := nodeFingerprintMeta{
		Protocol:   "vmess",
		Server:     server,
		Port:       port,
		Credential: uuid,
		SNI:        sni,
		Transport:  trType,
		Path:       trPath,
	}
	return out, meta, nil
}

func convertVLESS(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	uuid := strings.TrimSpace(asString(p["uuid"]))
	if uuid == "" {
		return nil, nodeFingerprintMeta{}, errors.New("vless requires uuid")
	}
	out := map[string]any{
		"type":            "vless",
		"server":          server,
		"server_port":     port,
		"uuid":            uuid,
		"packet_encoding": "xudp",
	}
	flow := strings.TrimSpace(asString(p["flow"]))
	if flow != "" {
		out["flow"] = flow
	}

	sni := firstNonEmpty(asString(p["servername"]), asString(p["sni"]))
	realityOpts := asMap(p["reality-opts"])
	realityPub := strings.TrimSpace(asString(realityOpts["public-key"]))
	if asBool(p["tls"]) || realityPub != "" {
		tlsCfg := buildTLSConfig(p, server, sni, realityPub != "")
		if realityPub != "" {
			reality := map[string]any{
				"enabled":    true,
				"public_key": realityPub,
			}
			if shortID := strings.TrimSpace(asString(realityOpts["short-id"])); shortID != "" {
				reality["short_id"] = shortID
			}
			tlsCfg["reality"] = reality
			// sing-box reality 强制要求启用 uTLS 指纹。
			if _, ok := tlsCfg["utls"]; !ok {
				tlsCfg["utls"] = map[string]any{
					"enabled":     true,
					"fingerprint": "chrome",
				}
			}
		}
		out["tls"] = tlsCfg
	}

	transport, trType, trPath, err := buildTransportConfig(p)
	if err != nil {
		return nil, nodeFingerprintMeta{}, err
	}
	if transport != nil {
		out["transport"] = transport
	}

	meta := nodeFingerprintMeta{
		Protocol:         "vless",
		Server:           server,
		Port:             port,
		Credential:       uuid,
		SNI:              sni,
		Transport:        trType,
		Path:             trPath,
		Flow:             flow,
		RealityPublicKey: realityPub,
	}
	return out, meta, nil
}

func convertTrojan(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	password := asString(p["password"])
	if password == "" {
		return nil, nodeFingerprintMeta{}, errors.New("trojan requires password")
	}
	sni := firstNonEmpty(asString(p["sni"]), asString(p["servername"]))
	out := map[string]any{
		"type":        "trojan",
		"server":      server,
		"server_port": port,
		"password":    password,
		"tls":         buildTLSConfig(p, server, sni, false),
	}
	transport, trType, trPath, err := buildTransportConfig(p)
	if err != nil {
		return nil, nodeFingerprintMeta{}, err
	}
	if transport != nil {
		out["transport"] = transport
	}
	meta := nodeFingerprintMeta{
		Protocol:   "trojan",
		Server:     server,
		Port:       port,
		Credential: password,
		SNI:        sni,
		Transport:  trType,
		Path:       trPath,
	}
	return out, meta, nil
}

func convertHysteria2(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	password := firstNonEmpty(asString(p["password"]), asString(p["auth"]))
	if password == "" {
		return nil, nodeFingerprintMeta{}, errors.New("hysteria2 requires password")
	}
	sni := firstNonEmpty(asString(p["sni"]), asString(p["servername"]))
	out := map[string]any{
		"type":        "hysteria2",
		"server":      server,
		"server_port": port,
		"password":    password,
		"tls":         buildTLSConfig(p, server, sni, false),
	}
	if up := parseMbps(p["up"]); up > 0 {
		out["up_mbps"] = up
	}
	if down := parseMbps(p["down"]); down > 0 {
		out["down_mbps"] = down
	}
	obfsType := strings.TrimSpace(asString(p["obfs"]))
	obfsPass := strings.TrimSpace(asString(p["obfs-password"]))
	if obfsType != "" {
		obfs := map[string]any{"type": obfsType}
		if obfsPass != "" {
			obfs["password"] = obfsPass
		}
		out["obfs"] = obfs
	}
	meta := nodeFingerprintMeta{
		Protocol:   "hysteria2",
		Server:     server,
		Port:       port,
		Credential: password,
		SNI:        sni,
		Transport:  obfsType,
	}
	return out, meta, nil
}

func convertTUIC(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	uuid := strings.TrimSpace(asString(p["uuid"]))
	password := asString(p["password"])
	if uuid == "" {
		return nil, nodeFingerprintMeta{}, errors.New("tuic requires uuid")
	}
	sni := firstNonEmpty(asString(p["sni"]), asString(p["servername"]))
	out := map[string]any{
		"type":        "tuic",
		"server":      server,
		"server_port": port,
		"uuid":        uuid,
		"tls":         buildTLSConfig(p, server, sni, false),
	}
	if password != "" {
		out["password"] = password
	}
	if cc := strings.TrimSpace(asString(p["congestion-controller"])); cc != "" {
		out["congestion_control"] = cc
	}
	if relay := strings.TrimSpace(asString(p["udp-relay-mode"])); relay != "" {
		out["udp_relay_mode"] = relay
	}
	meta := nodeFingerprintMeta{
		Protocol:   "tuic",
		Server:     server,
		Port:       port,
		Credential: uuid + ":" + password,
		SNI:        sni,
	}
	return out, meta, nil
}

func convertSocks(p map[string]any, server string, port int) (map[string]any, nodeFingerprintMeta, error) {
	username := asString(p["username"])
	password := asString(p["password"])
	out := map[string]any{
		"type":        "socks",
		"server":      server,
		"server_port": port,
		"version":     "5",
	}
	if username != "" {
		out["username"] = username
	}
	if password != "" {
		out["password"] = password
	}
	meta := nodeFingerprintMeta{
		Protocol:   "socks",
		Server:     server,
		Port:       port,
		Credential: username + ":" + password,
	}
	return out, meta, nil
}

func convertHTTP(p map[string]any, server string, port int, forceTLS bool) (map[string]any, nodeFingerprintMeta, error) {
	username := asString(p["username"])
	password := asString(p["password"])
	sni := firstNonEmpty(asString(p["sni"]), asString(p["servername"]))
	out := map[string]any{
		"type":        "http",
		"server":      server,
		"server_port": port,
	}
	if username != "" {
		out["username"] = username
	}
	if password != "" {
		out["password"] = password
	}
	if forceTLS || asBool(p["tls"]) {
		out["tls"] = buildTLSConfig(p, server, sni, false)
	}
	meta := nodeFingerprintMeta{
		Protocol:   "http",
		Server:     server,
		Port:       port,
		Credential: username + ":" + password,
		SNI:        sni,
	}
	return out, meta, nil
}

func buildTLSConfig(p map[string]any, server, sni string, requireUTLS bool) map[string]any {
	tlsCfg := map[string]any{
		"enabled": true,
	}
	if sni != "" {
		tlsCfg["server_name"] = sni
	} else if server != "" {
		tlsCfg["server_name"] = server
	}
	if asBool(p["skip-cert-verify"]) {
		tlsCfg["insecure"] = true
	}
	if alpn := asStringSlice(p["alpn"]); len(alpn) > 0 {
		tlsCfg["alpn"] = alpn
	}
	fp := strings.TrimSpace(asString(p["client-fingerprint"]))
	if fp == "" && requireUTLS {
		fp = "chrome"
	}
	if fp != "" {
		tlsCfg["utls"] = map[string]any{
			"enabled":     true,
			"fingerprint": fp,
		}
	}
	return tlsCfg
}

func buildTransportConfig(p map[string]any) (map[string]any, string, string, error) {
	network := strings.ToLower(strings.TrimSpace(asString(p["network"])))
	switch network {
	case "", "tcp":
		return nil, "", "", nil
	case "ws":
		wsOpts := asMap(p["ws-opts"])
		tr := map[string]any{"type": "ws"}
		path := strings.TrimSpace(asString(wsOpts["path"]))
		if path != "" {
			tr["path"] = path
		}
		if hdrs := asStringMap(wsOpts["headers"]); len(hdrs) > 0 {
			tr["headers"] = hdrs
		}
		if ed := asInt(wsOpts["max-early-data"]); ed > 0 {
			tr["max_early_data"] = ed
		}
		if edh := strings.TrimSpace(asString(wsOpts["early-data-header-name"])); edh != "" {
			tr["early_data_header_name"] = edh
		}
		return tr, "ws", path, nil
	case "grpc":
		grpcOpts := asMap(p["grpc-opts"])
		serviceName := strings.TrimSpace(asString(grpcOpts["grpc-service-name"]))
		tr := map[string]any{"type": "grpc"}
		if serviceName != "" {
			tr["service_name"] = serviceName
		}
		return tr, "grpc", serviceName, nil
	case "h2", "http":
		h2Opts := asMap(p["h2-opts"])
		if len(h2Opts) == 0 {
			h2Opts = asMap(p["http-opts"])
		}
		tr := map[string]any{"type": "http"}
		path := strings.TrimSpace(asString(h2Opts["path"]))
		if path == "" {
			if paths := asStringSlice(h2Opts["path"]); len(paths) > 0 {
				path = paths[0]
			}
		}
		if path != "" {
			tr["path"] = path
		}
		if hosts := asStringSlice(h2Opts["host"]); len(hosts) > 0 {
			tr["host"] = hosts
		}
		return tr, "http", path, nil
	case "httpupgrade":
		wsOpts := asMap(p["ws-opts"])
		tr := map[string]any{"type": "httpupgrade"}
		path := strings.TrimSpace(asString(wsOpts["path"]))
		if path != "" {
			tr["path"] = path
		}
		if hdrs := asStringMap(wsOpts["headers"]); len(hdrs) > 0 {
			if host := hdrs["Host"]; host != "" {
				tr["host"] = host
			}
		}
		return tr, "httpupgrade", path, nil
	default:
		return nil, "", "", fmt.Errorf("unsupported transport network %q", network)
	}
}

var mbpsPattern = regexp.MustCompile(`(?i)^\s*([0-9]+(?:\.[0-9]+)?)\s*(g|gbps|m|mbps|k|kbps)?\s*$`)

// parseMbps 将 Clash Hysteria2 的 up/down 带宽配置("100 Mbps", "1 Gbps", 200)规范化为 sing-box 整数 Mbps。
func parseMbps(v any) int {
	if v == nil {
		return 0
	}
	if n := asInt(v); n > 0 {
		return n
	}
	s := strings.TrimSpace(asString(v))
	if s == "" {
		return 0
	}
	matches := mbpsPattern.FindStringSubmatch(s)
	if len(matches) < 2 {
		return 0
	}
	num, err := strconv.ParseFloat(matches[1], 64)
	if err != nil || num <= 0 {
		return 0
	}
	unit := strings.ToLower(matches[2])
	switch unit {
	case "g", "gbps":
		num *= 1000
	case "k", "kbps":
		num /= 1000
	}
	result := int(num + 0.5)
	if result < 1 {
		return 1
	}
	return result
}

type regionRule struct {
	code     string
	keywords []string
}

var regionRules = []regionRule{
	{code: "HK", keywords: []string{"🇭🇰", "香港", "hong kong", "hongkong", " hk ", "hk-", "-hk", "hk_", "hkg"}},
	{code: "TW", keywords: []string{"🇹🇼", "台湾", "台灣", "taiwan", "台北", "新北", " tw ", "tw-", "-tw", "tw_", "tpe"}},
	{code: "JP", keywords: []string{"🇯🇵", "日本", "东京", "東京", "大阪", "japan", "tokyo", "osaka", " jp ", "jp-", "-jp", "jp_", "nrt", "kix"}},
	{code: "SG", keywords: []string{"🇸🇬", "新加坡", "狮城", "獅城", "singapore", " sg ", "sg-", "-sg", "sg_", "sin"}},
	{code: "US", keywords: []string{"🇺🇸", "美国", "美國", "洛杉矶", "圣何塞", "西雅图", "纽约", "硅谷", "united states", "america", "los angeles", "san jose", "seattle", "new york", "silicon", " us ", "us-", "-us", "us_", "usa"}},
	{code: "KR", keywords: []string{"🇰🇷", "韩国", "韓國", "首尔", "首爾", "korea", "seoul", " kr ", "kr-", "-kr", "kr_", "icn"}},
	{code: "UK", keywords: []string{"🇬🇧", "英国", "英國", "伦敦", "倫敦", "united kingdom", "britain", "london", " uk ", "uk-", "-uk", "uk_", "lhr"}},
	{code: "DE", keywords: []string{"🇩🇪", "德国", "德國", "法兰克福", "法蘭克福", "germany", "frankfurt", " de ", "de-", "-de", "de_", "fra"}},
	{code: "FR", keywords: []string{"🇫🇷", "法国", "法國", "巴黎", "france", "paris", " fr ", "fr-", "-fr", "fr_"}},
	{code: "NL", keywords: []string{"🇳🇱", "荷兰", "荷蘭", "阿姆斯特丹", "netherlands", "amsterdam", " nl ", "nl-", "-nl", "nl_"}},
	{code: "CA", keywords: []string{"🇨🇦", "加拿大", "多伦多", "温哥华", "canada", "toronto", "vancouver", " ca ", "ca-", "-ca", "ca_"}},
	{code: "AU", keywords: []string{"🇦🇺", "澳大利亚", "澳洲", "悉尼", "australia", "sydney", " au ", "au-", "-au", "au_"}},
}

// ClassifyRegion 按节点名称自动归类常见地区码，用于派生地区级 urltest 容灾组。
func ClassifyRegion(name string) string {
	padded := " " + strings.ToLower(strings.TrimSpace(name)) + " "
	for _, rule := range regionRules {
		for _, kw := range rule.keywords {
			if strings.Contains(padded, kw) {
				return rule.code
			}
		}
	}
	return "Other"
}

func normalizeYAMLMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[strings.ToLower(strings.TrimSpace(k))] = v
	}
	return out
}

func asString(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint64:
		return strconv.FormatUint(val, 10)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(val)
	default:
		return fmt.Sprint(val)
	}
}

func asInt(v any) int {
	switch val := v.(type) {
	case int:
		return val
	case int64:
		return int(val)
	case uint64:
		return int(val)
	case float64:
		return int(val)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(val))
		return n
	default:
		return 0
	}
}

func asBool(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(val))
		return b
	case int:
		return val != 0
	default:
		return false
	}
}

func asMap(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return normalizeYAMLMap(m)
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[strings.ToLower(strings.TrimSpace(asString(k)))] = val
		}
		return out
	default:
		return nil
	}
}

func asStringMap(v any) map[string]string {
	raw := asMap(v)
	if len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, val := range raw {
		if k == "host" {
			out["Host"] = asString(val)
		} else {
			out[k] = asString(val)
		}
	}
	return out
}

func asStringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if trimmed := strings.TrimSpace(asString(item)); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case string:
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return []string{trimmed}
		}
		return nil
	default:
		return nil
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
