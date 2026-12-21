package proxyengine

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

const sampleClashYAML = `
proxies:
  - name: "🇭🇰 香港 01 | 1x"
    type: ss
    server: hk1.example.com
    port: 8388
    cipher: aes-256-gcm
    password: ss-secret-password
    plugin: obfs
    plugin-opts:
      mode: tls
      host: bing.com

  - name: "🇺🇸 美国 01"
    type: vmess
    server: us1.example.com
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    alterId: 0
    cipher: auto
    tls: true
    servername: us1.example.com
    client-fingerprint: chrome
    network: ws
    ws-opts:
      path: /ws-api
      headers:
        Host: us1.example.com

  - name: "🇯🇵 东京 Reality"
    type: vless
    server: jp1.example.com
    port: 443
    uuid: 22222222-2222-2222-2222-222222222222
    tls: true
    flow: xtls-rprx-vision
    servername: www.apple.com
    client-fingerprint: firefox
    reality-opts:
      public-key: pubkey_abc123
      short-id: 01ab

  - name: "🇸🇬 新加坡 Trojan"
    type: trojan
    server: sg1.example.com
    port: 443
    password: trojan-pass
    sni: sg1.example.com
    network: grpc
    grpc-opts:
      grpc-service-name: api-grpc

  - name: "🇬🇧 伦敦 Hy2"
    type: hysteria2
    server: uk1.example.com
    port: 8443
    password: hy2-password
    sni: uk1.example.com
    up: "100 Mbps"
    down: "1 Gbps"
    obfs: salamander
    obfs-password: sal-secret

  - name: "Unsupported WireGuard"
    type: wireguard
    server: wg.example.com
    port: 51820
`

func TestParseClashSubscriptionProtocolsAndSchema(t *testing.T) {
	res, err := ParseClashSubscription(1, []byte(sampleClashYAML))
	if err != nil {
		t.Fatalf("ParseClashSubscription: %v", err)
	}
	if len(res.Nodes) != 5 {
		t.Fatalf("parsed nodes = %d, want 5", len(res.Nodes))
	}
	if res.SkippedCount != 1 {
		t.Fatalf("skipped = %d, want 1", res.SkippedCount)
	}

	byProto := make(map[string]ParsedNode)
	for _, n := range res.Nodes {
		byProto[n.Protocol] = n
		if !strings.HasPrefix(n.NodeKey, "n_") || strings.Contains(n.NodeKey, ":") {
			t.Fatalf("invalid node_key: %q", n.NodeKey)
		}
	}

	// Shadowsocks obfs -> obfs-local
	var ssMap map[string]any
	if err := json.Unmarshal([]byte(byProto["shadowsocks"].OutboundJSON), &ssMap); err != nil {
		t.Fatalf("unmarshal ss: %v", err)
	}
	if ssMap["plugin"] != "obfs-local" || byProto["shadowsocks"].Region != "HK" {
		t.Fatalf("unexpected ss conversion: %+v region=%s", ssMap, byProto["shadowsocks"].Region)
	}

	// VLESS Reality + uTLS + flow
	var vlessMap map[string]any
	if err := json.Unmarshal([]byte(byProto["vless"].OutboundJSON), &vlessMap); err != nil {
		t.Fatalf("unmarshal vless: %v", err)
	}
	if vlessMap["flow"] != "xtls-rprx-vision" {
		t.Fatalf("vless flow = %v", vlessMap["flow"])
	}
	tlsMap, _ := vlessMap["tls"].(map[string]any)
	realityMap, _ := tlsMap["reality"].(map[string]any)
	utlsMap, _ := tlsMap["utls"].(map[string]any)
	if realityMap["public_key"] != "pubkey_abc123" || utlsMap["fingerprint"] != "firefox" {
		t.Fatalf("unexpected vless tls/reality: %+v", tlsMap)
	}

	// Hysteria2 numeric up_mbps / down_mbps
	var hy2Map map[string]any
	if err := json.Unmarshal([]byte(byProto["hysteria2"].OutboundJSON), &hy2Map); err != nil {
		t.Fatalf("unmarshal hy2: %v", err)
	}
	if hy2Map["up_mbps"] != float64(100) || hy2Map["down_mbps"] != float64(1000) {
		t.Fatalf("unexpected hy2 mbps: up=%v down=%v", hy2Map["up_mbps"], hy2Map["down_mbps"])
	}

	// Base64-wrapped Clash YAML should yield identical node keys.
	encoded := base64.StdEncoding.EncodeToString([]byte(sampleClashYAML))
	resB64, err := ParseClashSubscription(1, []byte(encoded))
	if err != nil {
		t.Fatalf("ParseClashSubscription base64: %v", err)
	}
	if len(resB64.Nodes) != len(res.Nodes) || resB64.Nodes[0].NodeKey != res.Nodes[0].NodeKey {
		t.Fatalf("base64 parse mismatch")
	}
}

func TestStableNodeKeyInvarianceAndCollisionProtection(t *testing.T) {
	yamlA := `
proxies:
  - name: "香港 01 | 1.0x"
    type: vless
    server: hk.example.com
    port: 443
    uuid: 33333333-3333-3333-3333-333333333333
    tls: true
    servername: sni-a.example.com
    network: ws
    ws-opts:
      path: /v1
`
	yamlRenamed := strings.ReplaceAll(yamlA, "香港 01 | 1.0x", "香港 01 | 2.0x 维护后")
	resA, err := ParseClashSubscription(2, []byte(yamlA))
	if err != nil {
		t.Fatalf("parse A: %v", err)
	}
	resRenamed, err := ParseClashSubscription(2, []byte(yamlRenamed))
	if err != nil {
		t.Fatalf("parse renamed: %v", err)
	}
	if resA.Nodes[0].NodeKey != resRenamed.Nodes[0].NodeKey {
		t.Fatalf("node_key changed after rename: %q != %q", resA.Nodes[0].NodeKey, resRenamed.Nodes[0].NodeKey)
	}

	// Different SNI or WS path must produce distinct node keys.
	yamlDiffPath := strings.ReplaceAll(yamlA, "/v1", "/v2")
	resDiff, err := ParseClashSubscription(2, []byte(yamlDiffPath))
	if err != nil {
		t.Fatalf("parse diff path: %v", err)
	}
	if resA.Nodes[0].NodeKey == resDiff.Nodes[0].NodeKey {
		t.Fatalf("expected different node_key for different ws path")
	}

	// Exact duplicate proxies in same subscription must get deterministic unique keys.
	yamlDup := `
proxies:
  - name: "Dup A"
    type: trojan
    server: dup.example.com
    port: 443
    password: same
  - name: "Dup B"
    type: trojan
    server: dup.example.com
    port: 443
    password: same
`
	resDup, err := ParseClashSubscription(3, []byte(yamlDup))
	if err != nil {
		t.Fatalf("parse dup: %v", err)
	}
	if len(resDup.Nodes) != 2 || resDup.Nodes[0].NodeKey == resDup.Nodes[1].NodeKey {
		t.Fatalf("expected collision protection, got %+v", resDup.Nodes)
	}
	if resDup.Nodes[1].NodeKey != resDup.Nodes[0].NodeKey+"_2" {
		t.Fatalf("second key = %q, want %q", resDup.Nodes[1].NodeKey, resDup.Nodes[0].NodeKey+"_2")
	}
}

func TestSubscriptionUserInfoAndURLMasking(t *testing.T) {
	info := ParseSubscriptionUserInfo("upload=1024; download=2048; total=1048576; expire=1799999999")
	if info.UploadBytes != 1024 || info.DownloadBytes != 2048 || info.TotalBytes != 1048576 || info.ExpireAt != 1799999999 {
		t.Fatalf("unexpected userinfo: %+v", info)
	}

	masked := model.MaskSubscriptionURL("https://sub.example.com/api/v1/client/subscribe/verylongsecrettoken12345?token=abc&flag=clash")
	if strings.Contains(masked, "abc") || strings.Contains(masked, "verylongsecrettoken12345") {
		t.Fatalf("URL not masked properly: %q", masked)
	}
	if !strings.Contains(masked, "sub.example.com") || !strings.Contains(masked, "?[REDACTED]") {
		t.Fatalf("unexpected masked format: %q", masked)
	}
}
