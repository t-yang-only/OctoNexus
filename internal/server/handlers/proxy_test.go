package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

func TestProxySubscriptionCRUDMaskingAndAntiWipe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupSettingBackupHandlerDB(t)

	// Mock Clash subscription server that first serves 2 valid nodes, then returns an HTML challenge page.
	serveHTML := false
	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Subscription-Userinfo", "upload=100; download=200; total=1000; expire=1800000000")
		if serveHTML {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>Just a moment...</body></html>"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`
proxies:
  - name: "🇭🇰 HK 01"
    type: trojan
    server: hk1.example.com
    port: 443
    password: p1
  - name: "🇭🇰 HK 02"
    type: trojan
    server: hk2.example.com
    port: 443
    password: p2
`))
	}))
	defer subSrv.Close()

	engine := gin.New()
	engine.GET("/api/v1/proxy/subscriptions", listProxySubscriptions)
	engine.POST("/api/v1/proxy/subscriptions", createProxySubscription)
	engine.PUT("/api/v1/proxy/subscriptions/:id", updateProxySubscription)
	engine.POST("/api/v1/proxy/subscriptions/:id/refresh", refreshProxySubscription)
	engine.GET("/api/v1/proxy/nodes", listProxyNodes)
	engine.POST("/api/v1/proxy/nodes/test", testProxyNodes)
	engine.GET("/api/v1/setting/list", getSettingList)

	secretSubURL := subSrv.URL + "/sub/verysecrettoken123456?token=topsecret999"

	// 1. Create subscription with refresh_now=true.
	body, _ := json.Marshal(map[string]any{
		"name":        "MainAirport",
		"url":         secretSubURL,
		"refresh_now": true,
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/proxy/subscriptions", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("create sub status = %d, body = %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "topsecret999") {
		t.Fatalf("response leaked raw subscription token: %s", w.Body.String())
	}

	// 2. Edit name with empty URL must preserve original DB URL.
	putBody, _ := json.Marshal(map[string]any{
		"name": "RenamedAirport",
		"url":  "",
	})
	wPut := httptest.NewRecorder()
	reqPut := httptest.NewRequest(http.MethodPut, "/api/v1/proxy/subscriptions/1", bytes.NewReader(putBody))
	reqPut.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wPut, reqPut)
	if wPut.Code != http.StatusOK {
		t.Fatalf("update sub status = %d, body = %s", wPut.Code, wPut.Body.String())
	}
	var subRow model.ProxySubscription
	if err := db.GetDB().First(&subRow, 1).Error; err != nil {
		t.Fatalf("load sub: %v", err)
	}
	if subRow.URL != secretSubURL || subRow.Name != "RenamedAirport" {
		t.Fatalf("expected URL preserved and name updated, got name=%q url=%q", subRow.Name, subRow.URL)
	}

	// 3. Passing masked placeholder URL must be rejected.
	badPut, _ := json.Marshal(map[string]any{
		"name": "RenamedAirport",
		"url":  subSrv.URL + "/sub/very****456?[REDACTED]",
	})
	wBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPut, "/api/v1/proxy/subscriptions/1", bytes.NewReader(badPut))
	reqBad.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wBad, reqBad)
	if wBad.Code == http.StatusOK {
		t.Fatalf("expected masked placeholder URL to be rejected, got 200")
	}

	// 4. Anti-wipe: when upstream returns HTML (0 valid nodes), existing 2 active nodes MUST remain active!
	serveHTML = true
	wRef := httptest.NewRecorder()
	engine.ServeHTTP(wRef, httptest.NewRequest(http.MethodPost, "/api/v1/proxy/subscriptions/1/refresh", nil))
	if wRef.Code == http.StatusOK {
		t.Fatalf("expected error on HTML response, got 200")
	}
	var activeCount int64
	db.GetDB().Model(&model.ProxyNode{}).Where("subscription_id = 1 AND status = ?", model.ProxyNodeStatusActive).Count(&activeCount)
	if activeCount != 2 {
		t.Fatalf("anti-wipe failed: active nodes = %d, want 2", activeCount)
	}

	// 5. Batch test > MaxProxyBatchTestTargets must be rejected.
	tooMany := make([]string, op.MaxProxyBatchTestTargets+1)
	for i := range tooMany {
		tooMany[i] = "node:n_000000000001"
	}
	testBody, _ := json.Marshal(map[string]any{"targets": tooMany})
	wTest := httptest.NewRecorder()
	reqTest := httptest.NewRequest(http.MethodPost, "/api/v1/proxy/nodes/test", bytes.NewReader(testBody))
	reqTest.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wTest, reqTest)
	if wTest.Code == http.StatusOK {
		t.Fatalf("expected batch test > limit to fail")
	}

	// 6. Setting list MUST mask singbox_auth_password.
	_ = op.SettingSetString(model.SettingKeySingboxAuthPassword, "internal_secret_xyz")
	wSet := httptest.NewRecorder()
	engine.ServeHTTP(wSet, httptest.NewRequest(http.MethodGet, "/api/v1/setting/list", nil))
	if strings.Contains(wSet.Body.String(), "internal_secret_xyz") {
		t.Fatalf("setting/list leaked singbox_auth_password")
	}
}
