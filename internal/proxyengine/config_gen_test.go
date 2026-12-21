package proxyengine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func makeTestNodes() []model.ProxyNode {
	return []model.ProxyNode{
		{
			SubscriptionID: 1,
			NodeKey:        "n_hk0000000001",
			Name:           "香港 01",
			Protocol:       "trojan",
			Region:         "HK",
			Status:         model.ProxyNodeStatusActive,
			OutboundJSON:   `{"type":"trojan","tag":"n_hk0000000001","server":"hk1.example.com","server_port":443,"password":"p1","tls":{"enabled":true,"server_name":"hk1.example.com"}}`,
		},
		{
			SubscriptionID: 1,
			NodeKey:        "n_hk0000000002",
			Name:           "香港 02",
			Protocol:       "trojan",
			Region:         "HK",
			Status:         model.ProxyNodeStatusActive,
			OutboundJSON:   `{"type":"trojan","tag":"n_hk0000000002","server":"hk2.example.com","server_port":443,"password":"p2","tls":{"enabled":true,"server_name":"hk2.example.com"}}`,
		},
		{
			SubscriptionID: 1,
			NodeKey:        "n_us0000000001",
			Name:           "美国 01",
			Protocol:       "trojan",
			Region:         "US",
			Status:         model.ProxyNodeStatusActive,
			OutboundJSON:   `{"type":"trojan","tag":"n_us0000000001","server":"us1.example.com","server_port":443,"password":"p3","tls":{"enabled":true,"server_name":"us1.example.com"}}`,
		},
		{
			SubscriptionID: 1,
			NodeKey:        "n_dead00000001",
			Name:           "失效节点",
			Protocol:       "trojan",
			Region:         "HK",
			Status:         model.ProxyNodeStatusMissing,
			OutboundJSON:   `{"type":"trojan","tag":"n_dead00000001","server":"dead.example.com","server_port":443,"password":"p4"}`,
		},
	}
}

func TestGenerateSingboxConfigSecurityAndURLTestRules(t *testing.T) {
	nodes := makeTestNodes()
	gen, err := GenerateSingboxConfig(ConfigOptions{
		ListenPort:      10808,
		AuthPassword:    "secretpass123456",
		URLTestInterval: "10m",
		Nodes:           nodes,
		SubNames:        map[uint]string{1: "TestSub"},
	})
	if err != nil {
		t.Fatalf("GenerateSingboxConfig: %v", err)
	}

	// Only 3 active nodes; 2 groups expected: g_sub1_all (3 nodes) and g_sub1_hk (2 nodes).
	// US only has 1 node (< 2) so no US region group should be derived.
	if gen.ActiveNodeCount != 3 {
		t.Fatalf("ActiveNodeCount = %d, want 3", gen.ActiveNodeCount)
	}
	if len(gen.Groups) != 2 {
		t.Fatalf("Groups len = %d, want 2: %+v", len(gen.Groups), gen.Groups)
	}

	var doc map[string]any
	if err := json.Unmarshal(gen.JSON, &doc); err != nil {
		t.Fatalf("unmarshal generated json: %v", err)
	}

	// 1. Single mixed inbound on 127.0.0.1:10808, all usernames free of colons.
	inbounds := doc["inbounds"].([]any)
	if len(inbounds) != 1 {
		t.Fatalf("inbounds len = %d, want 1", len(inbounds))
	}
	inb := inbounds[0].(map[string]any)
	if inb["type"] != "mixed" || inb["listen"] != "127.0.0.1" || inb["listen_port"] != float64(10808) {
		t.Fatalf("unexpected inbound: %+v", inb)
	}
	users := inb["users"].([]any)
	if len(users) != 5 { // 3 nodes + 2 groups
		t.Fatalf("users len = %d, want 5", len(users))
	}
	for _, rawU := range users {
		u := rawU.(map[string]any)["username"].(string)
		if strings.Contains(u, ":") {
			t.Fatalf("auth_user must not contain colon: %q", u)
		}
	}

	// 2. urltest must explicitly set interrupt_exist_connections=false and interval=10m.
	urltestFound := 0
	for _, rawOB := range doc["outbounds"].([]any) {
		ob := rawOB.(map[string]any)
		if ob["type"] == "urltest" {
			urltestFound++
			if ob["interrupt_exist_connections"] != false {
				t.Fatalf("urltest must set interrupt_exist_connections=false: %+v", ob)
			}
			if ob["interval"] != "10m" {
				t.Fatalf("urltest interval = %v, want 10m", ob["interval"])
			}
		}
		if ob["type"] == "direct" {
			t.Fatalf("active config should not contain direct outbound: %+v", ob)
		}
	}
	if urltestFound != 2 {
		t.Fatalf("urltestFound = %d, want 2", urltestFound)
	}

	// 3. Final route rule MUST be unconditional reject (never direct fallback!).
	route := doc["route"].(map[string]any)
	rules := route["rules"].([]any)
	lastRule := rules[len(rules)-1].(map[string]any)
	if lastRule["action"] != "reject" || len(lastRule) != 1 {
		t.Fatalf("final route rule must be unconditional reject, got %+v", lastRule)
	}

	// 4. Changing only display Name must NOT change config hash (skip unnecessary reload).
	nodesRenamed := makeTestNodes()
	nodesRenamed[0].Name = "香港 01 | 2.5x 新名字"
	genRenamed, err := GenerateSingboxConfig(ConfigOptions{
		ListenPort:      10808,
		AuthPassword:    "secretpass123456",
		URLTestInterval: "10m",
		Nodes:           nodesRenamed,
		SubNames:        map[uint]string{1: "RenamedSub"},
	})
	if err != nil {
		t.Fatalf("GenerateSingboxConfig renamed: %v", err)
	}
	if gen.Hash != genRenamed.Hash {
		t.Fatalf("config hash changed after display-name-only update: %s != %s", gen.Hash, genRenamed.Hash)
	}
}
