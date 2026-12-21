package proxyengine

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

func TestResolveEffectiveProxyPrecedenceAndFallbackChain(t *testing.T) {
	rt := RuntimeSnapshot{
		Enabled:      true,
		Running:      true,
		ListenPort:   10808,
		AuthPassword: "pw_secret",
		ActiveUsers: map[string]struct{}{
			"n_active1":  {},
			"g_sub1_hk":  {},
			"g_sub1_all": {},
			"g_sub2_all": {},
		},
	}

	nodesByKey := map[string]model.ProxyNode{
		"n_missing_hk": {SubscriptionID: 1, NodeKey: "n_missing_hk", Region: "HK", Status: model.ProxyNodeStatusMissing},
		"n_missing_jp": {SubscriptionID: 2, NodeKey: "n_missing_jp", Region: "JP", Status: model.ProxyNodeStatusMissing},
		"n_missing_s3": {SubscriptionID: 3, NodeKey: "n_missing_s3", Region: "US", Status: model.ProxyNodeStatusMissing},
	}
	lookup := func(k string) (model.ProxyNode, bool) {
		n, ok := nodesByKey[k]
		return n, ok
	}

	// 1. Legacy compatibility: ProxyMode="" falls back to old Proxy/ChannelProxy fields.
	out, err := ResolveEffectiveProxy(ResolveInput{
		Channel:        model.Channel{ChannelConfig: model.ChannelConfig{Proxy: true, ChannelProxy: "http://legacy:7890"}},
		GlobalProxyURL: "http://sys:7890",
		Runtime:        rt,
	})
	if err != nil || out.Mode != model.ProxyModeManual || out.ProxyURL != "http://legacy:7890" {
		t.Fatalf("legacy manual mismatch: %+v err=%v", out, err)
	}

	// 2. Key-level node overrides channel-level direct.
	out, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{ProxyMode: model.ProxyModeDirect}},
		ChannelKey: &model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{
			ProxyMode:   model.ProxyModeNode,
			ProxyTarget: "node:n_active1",
		}},
		Runtime: rt,
	})
	if err != nil || out.ProxyURL != "http://n_active1:pw_secret@127.0.0.1:10808" {
		t.Fatalf("key node override mismatch: %+v err=%v", out, err)
	}

	// 3. Group target strips "group:" prefix in Basic Auth username (no colon!).
	out, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{
			ProxyMode:   model.ProxyModeNode,
			ProxyTarget: "group:g_sub1_hk",
		}},
		Runtime: rt,
	})
	if err != nil || out.ProxyURL != "http://g_sub1_hk:pw_secret@127.0.0.1:10808" {
		t.Fatalf("group url mismatch: %+v err=%v", out, err)
	}

	// 4. Default fallback=fail: missing node MUST error and never leak direct IP.
	_, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{
			ProxyMode:     model.ProxyModeNode,
			ProxyTarget:   "node:n_missing_hk",
			ProxyFallback: model.ProxyFallbackFail,
		}},
		Runtime:    rt,
		NodeLookup: lookup,
	})
	if err == nil {
		t.Fatalf("expected error on missing node with fallback=fail")
	}

	// 5. Fallback=group chain: same sub + same region -> g_sub1_hk.
	out, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{
			ProxyMode:     model.ProxyModeNode,
			ProxyTarget:   "node:n_missing_hk",
			ProxyFallback: model.ProxyFallbackGroup,
		}},
		Runtime:    rt,
		NodeLookup: lookup,
	})
	if err != nil || out.AuthUser != "g_sub1_hk" || out.FallbackUsed != "group:g_sub1_hk" {
		t.Fatalf("expected region group fallback, got %+v err=%v", out, err)
	}

	// 6. Fallback=group chain: no JP group -> falls back to g_sub2_all.
	out, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{
			ProxyMode:     model.ProxyModeNode,
			ProxyTarget:   "node:n_missing_jp",
			ProxyFallback: model.ProxyFallbackGroup,
		}},
		Runtime:    rt,
		NodeLookup: lookup,
	})
	if err != nil || out.AuthUser != "g_sub2_all" || out.FallbackUsed != "group:g_sub2_all" {
		t.Fatalf("expected sub all group fallback, got %+v err=%v", out, err)
	}

	// 7. Fallback=group chain: neither region nor all group exists -> fail!
	_, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{
			ProxyMode:     model.ProxyModeNode,
			ProxyTarget:   "node:n_missing_s3",
			ProxyFallback: model.ProxyFallbackGroup,
		}},
		Runtime:    rt,
		NodeLookup: lookup,
	})
	if err == nil {
		t.Fatalf("expected fail when neither region nor all group available")
	}

	// 8. Explicit fallback=direct returns direct mode.
	out, err = ResolveEffectiveProxy(ResolveInput{
		Channel: model.Channel{ChannelConfig: model.ChannelConfig{
			ProxyMode:     model.ProxyModeNode,
			ProxyTarget:   "node:n_missing_s3",
			ProxyFallback: model.ProxyFallbackDirect,
		}},
		Runtime:    rt,
		NodeLookup: lookup,
	})
	if err != nil || out.Mode != model.ProxyModeDirect || out.FallbackUsed != model.ProxyFallbackDirect {
		t.Fatalf("expected direct fallback, got %+v err=%v", out, err)
	}
}

func TestExitProbeThroughSinglePortFallbackAndAuth(t *testing.T) {
	var seenProxyAuth string
	// Mock HTTP proxy that inspects Proxy-Authorization and returns distinct responses per URL.
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenProxyAuth = r.Header.Get("Proxy-Authorization")
		if strings.Contains(r.URL.String(), "primary-fail") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("fl=29f123\nh=1.1.1.1\nip=203.0.113.88\nts=1700000000\n"))
	}))
	defer proxyServer.Close()

	parsed, err := url.Parse(proxyServer.URL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}

	endpoints := []ExitProbeEndpoint{
		{
			Name:  "primary",
			URL:   "http://primary-fail.invalid/ip",
			Parse: DefaultExitProbeEndpoints[0].Parse,
		},
		{
			Name:  "cloudflare-trace",
			URL:   "http://fallback-trace.invalid/cdn-cgi/trace",
			Parse: DefaultExitProbeEndpoints[1].Parse,
		},
	}

	res := TestExitThroughSinglePort(context.Background(), port, "g_sub1_hk", "super_secret_pw", endpoints...)
	if !res.OK || res.ExitIP != "203.0.113.88" || res.Endpoint != "cloudflare-trace" {
		t.Fatalf("unexpected test result: %+v", res)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("g_sub1_hk:super_secret_pw"))
	if seenProxyAuth != wantAuth {
		t.Fatalf("Proxy-Authorization = %q, want %q", seenProxyAuth, wantAuth)
	}
}
