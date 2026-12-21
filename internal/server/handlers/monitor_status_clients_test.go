package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

func TestMonitorChannelStatusAndClientsHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupSettingBackupHandlerDB(t)

	conn := db.GetDB()
	ch := model.Channel{Name: "Claude-VIP", Enabled: true, BaseURL: "https://example.com"}
	if err := conn.Create(&ch).Error; err != nil {
		t.Fatalf("create channel: %v", err)
	}

	now := time.Now()
	logs := []model.RequestLog{
		{
			RequestID:          1,
			Status:             "success",
			StartedAt:          now.Add(-20 * time.Minute),
			Duration:           int64(1200 * time.Millisecond),
			FirstTokenDuration: int64(300 * time.Millisecond),
			StreamDuration:     int64(900 * time.Millisecond),
			Model:              "claude-sonnet",
			TargetModel:        "claude-sonnet-4-6",
			TargetProtocol:     uint8(model.ProtocolAnthropicMessage),
			ChannelID:          ch.ID,
			ChannelName:        ch.Name,
			APIKeyName:         "dev-key",
			PromptTokens:       100,
			CompletionTokens:   90,
			Cost:               0.015,
			ClientIP:           "203.0.113.10",
			ClientType:         "Claude Code",
			UserAgent:          "claude-cli/1.0",
		},
		{
			RequestID:          2,
			Status:             "success",
			StartedAt:          now.Add(-10 * time.Minute),
			Duration:           int64(1800 * time.Millisecond),
			FirstTokenDuration: int64(400 * time.Millisecond),
			StreamDuration:     int64(1400 * time.Millisecond),
			Model:              "claude-sonnet",
			TargetModel:        "claude-sonnet-4-6",
			TargetProtocol:     uint8(model.ProtocolAnthropicMessage),
			ChannelID:          ch.ID,
			ChannelName:        ch.Name,
			APIKeyName:         "dev-key",
			PromptTokens:       200,
			CompletionTokens:   140,
			Cost:               0.025,
			ClientIP:           "203.0.113.10",
			ClientType:         "Claude Code",
			UserAgent:          "claude-cli/1.0",
		},
		{
			RequestID:      3,
			Status:         "failed",
			StartedAt:      now.Add(-5 * time.Minute),
			Duration:       int64(600 * time.Millisecond),
			Model:          "claude-sonnet",
			TargetModel:    "claude-sonnet-4-6",
			TargetProtocol: uint8(model.ProtocolAnthropicMessage),
			ChannelID:      ch.ID,
			ChannelName:    ch.Name,
			APIKeyName:     "ops-key",
			ClientIP:       "198.51.100.22",
			ClientType:     "Codex CLI",
			UserAgent:      "codex_cli_rs/0.21",
			Error:          "upstream 502 bad gateway",
		},
	}
	if err := conn.Create(&logs).Error; err != nil {
		t.Fatalf("create request logs: %v", err)
	}

	engine := gin.New()
	engine.GET("/api/v1/monitor/channel-status", getMonitorChannelStatus)
	engine.PUT("/api/v1/monitor/channel-status/targets", putMonitorChannelStatusTargets)
	engine.PUT("/api/v1/monitor/channel-status/mode", putMonitorChannelStatusMode)
	engine.POST("/api/v1/monitor/channel-status/delete", postMonitorChannelStatusDelete)
	engine.GET("/api/v1/monitor/clients", getMonitorClients)

	// 1. Auto-discovery mode when no targets saved yet.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/monitor/channel-status?days=7", nil)
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET channel-status status = %d, body = %s", w.Code, w.Body.String())
	}
	var statusResp struct {
		Data op.ChannelStatusMonitorResult `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("unmarshal channel-status: %v", err)
	}
	if statusResp.Data.Mode != "auto" {
		t.Fatalf("mode = %q, want auto", statusResp.Data.Mode)
	}
	if len(statusResp.Data.Items) != 1 {
		t.Fatalf("items len = %d, want 1", len(statusResp.Data.Items))
	}
	card := statusResp.Data.Items[0]
	if card.ChannelName != "Claude-VIP" || card.ModelName != "claude-sonnet-4-6" {
		t.Fatalf("unexpected card header: %+v", card)
	}
	if card.Requests != 3 || card.Success != 2 || card.Failed != 1 {
		t.Fatalf("unexpected counts: %+v", card)
	}
	if card.AvgTPS <= 0 || card.AvgTTFTMS <= 0 || card.P95LatencyMS <= 0 {
		t.Fatalf("expected positive speed/latency metrics, got %+v", card)
	}
	if len(card.Recent) != 3 {
		t.Fatalf("recent len = %d, want 3", len(card.Recent))
	}

	// 2. Pin an uncalled target and verify union behavior: pinned target + actually called model both appear,
	//    while uncalled & unpinned models never appear.
	putBody, _ := json.Marshal(map[string]any{
		"targets": []map[string]any{
			{"channel_id": ch.ID, "model_name": "claude-opus-4-6", "label": "固定监控"},
		},
	})
	wPut := httptest.NewRecorder()
	reqPut := httptest.NewRequest(http.MethodPut, "/api/v1/monitor/channel-status/targets", bytes.NewReader(putBody))
	reqPut.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wPut, reqPut)
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT targets status = %d, body = %s", wPut.Code, wPut.Body.String())
	}

	wPinned := httptest.NewRecorder()
	engine.ServeHTTP(wPinned, httptest.NewRequest(http.MethodGet, "/api/v1/monitor/channel-status?days=7", nil))
	if wPinned.Code != http.StatusOK {
		t.Fatalf("GET pinned channel-status status = %d", wPinned.Code)
	}
	var pinnedResp struct {
		Data op.ChannelStatusMonitorResult `json:"data"`
	}
	if err := json.Unmarshal(wPinned.Body.Bytes(), &pinnedResp); err != nil {
		t.Fatalf("unmarshal pinned status: %v", err)
	}
	if pinnedResp.Data.Mode != "pinned" || len(pinnedResp.Data.Items) != 2 {
		t.Fatalf("unexpected pinned union result: %+v", pinnedResp.Data)
	}
	if !pinnedResp.Data.Items[0].Pinned || pinnedResp.Data.Items[0].ModelName != "claude-opus-4-6" || pinnedResp.Data.Items[0].Label != "固定监控" {
		t.Fatalf("expected pinned target first, got %+v", pinnedResp.Data.Items[0])
	}
	if pinnedResp.Data.Items[1].Pinned || pinnedResp.Data.Items[1].ModelName != "claude-sonnet-4-6" || pinnedResp.Data.Items[1].Requests != 3 {
		t.Fatalf("expected called model second, got %+v", pinnedResp.Data.Items[1])
	}

	// 3. Client IP & Client Type analytics.
	wClients := httptest.NewRecorder()
	engine.ServeHTTP(wClients, httptest.NewRequest(http.MethodGet, "/api/v1/monitor/clients?days=7", nil))
	if wClients.Code != http.StatusOK {
		t.Fatalf("GET clients status = %d, body = %s", wClients.Code, wClients.Body.String())
	}
	var clientsResp struct {
		Data op.ClientAnalyticsResult `json:"data"`
	}
	if err := json.Unmarshal(wClients.Body.Bytes(), &clientsResp); err != nil {
		t.Fatalf("unmarshal clients: %v", err)
	}
	if clientsResp.Data.Summary.TotalRequests != 3 || clientsResp.Data.Summary.UniqueIPs != 2 || clientsResp.Data.Summary.UniqueClientTypes != 2 {
		t.Fatalf("unexpected client summary: %+v", clientsResp.Data.Summary)
	}
	if len(clientsResp.Data.ByClientType) != 2 || clientsResp.Data.ByClientType[0].ClientType != "Claude Code" {
		t.Fatalf("unexpected by_client_type: %+v", clientsResp.Data.ByClientType)
	}
	if len(clientsResp.Data.ByClientIP) != 2 || clientsResp.Data.ByClientIP[0].ClientIP != "203.0.113.10" {
		t.Fatalf("unexpected by_client_ip: %+v", clientsResp.Data.ByClientIP)
	}

	// 4. Switch to manual mode: only pinned target appears, auto-discovered model is excluded.
	modeBody, _ := json.Marshal(map[string]any{"mode": "manual"})
	wMode := httptest.NewRecorder()
	reqMode := httptest.NewRequest(http.MethodPut, "/api/v1/monitor/channel-status/mode", bytes.NewReader(modeBody))
	reqMode.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wMode, reqMode)
	if wMode.Code != http.StatusOK {
		t.Fatalf("PUT mode status = %d, body = %s", wMode.Code, wMode.Body.String())
	}
	wManual := httptest.NewRecorder()
	engine.ServeHTTP(wManual, httptest.NewRequest(http.MethodGet, "/api/v1/monitor/channel-status?days=7", nil))
	var manualResp struct {
		Data op.ChannelStatusMonitorResult `json:"data"`
	}
	if err := json.Unmarshal(wManual.Body.Bytes(), &manualResp); err != nil {
		t.Fatalf("unmarshal manual status: %v", err)
	}
	if manualResp.Data.DiscoveryMode != "manual" || len(manualResp.Data.Items) != 1 || manualResp.Data.Items[0].ModelName != "claude-opus-4-6" {
		t.Fatalf("expected only pinned target in manual mode, got %+v", manualResp.Data)
	}

	// 5. Switch back to auto mode, delete auto-discovered item, confirm hidden until a newer request arrives.
	modeAutoBody, _ := json.Marshal(map[string]any{"mode": "auto"})
	wAuto := httptest.NewRecorder()
	reqAuto := httptest.NewRequest(http.MethodPut, "/api/v1/monitor/channel-status/mode", bytes.NewReader(modeAutoBody))
	reqAuto.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wAuto, reqAuto)
	if wAuto.Code != http.StatusOK {
		t.Fatalf("PUT auto mode status = %d", wAuto.Code)
	}

	delBody, _ := json.Marshal(map[string]any{"channel_id": ch.ID, "model_name": "claude-sonnet-4-6"})
	wDel := httptest.NewRecorder()
	reqDel := httptest.NewRequest(http.MethodPost, "/api/v1/monitor/channel-status/delete", bytes.NewReader(delBody))
	reqDel.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusOK {
		t.Fatalf("POST delete item status = %d, body = %s", wDel.Code, wDel.Body.String())
	}

	wAfterDel := httptest.NewRecorder()
	engine.ServeHTTP(wAfterDel, httptest.NewRequest(http.MethodGet, "/api/v1/monitor/channel-status?days=7", nil))
	var afterDelResp struct {
		Data op.ChannelStatusMonitorResult `json:"data"`
	}
	_ = json.Unmarshal(wAfterDel.Body.Bytes(), &afterDelResp)
	if len(afterDelResp.Data.Items) != 1 || afterDelResp.Data.Items[0].ModelName != "claude-opus-4-6" {
		t.Fatalf("expected deleted auto item hidden, got %+v", afterDelResp.Data.Items)
	}

	// Simulate a fresh request arriving after dismissal -> auto re-established!
	freshLog := model.RequestLog{
		RequestID:      4,
		Status:         "success",
		StartedAt:      time.Now().Add(2 * time.Second),
		Duration:       int64(500 * time.Millisecond),
		Model:          "claude-sonnet",
		TargetModel:    "claude-sonnet-4-6",
		TargetProtocol: uint8(model.ProtocolAnthropicMessage),
		ChannelID:      ch.ID,
		ChannelName:    ch.Name,
		APIKeyName:     "dev-key",
	}
	if err := conn.Create(&freshLog).Error; err != nil {
		t.Fatalf("create fresh request log: %v", err)
	}
	wReappear := httptest.NewRecorder()
	engine.ServeHTTP(wReappear, httptest.NewRequest(http.MethodGet, "/api/v1/monitor/channel-status?days=7", nil))
	var reappearResp struct {
		Data op.ChannelStatusMonitorResult `json:"data"`
	}
	_ = json.Unmarshal(wReappear.Body.Bytes(), &reappearResp)
	if len(reappearResp.Data.Items) != 2 || reappearResp.Data.Items[1].Requests != 1 {
		t.Fatalf("expected auto item to re-establish with 1 fresh call, got %+v", reappearResp.Data.Items)
	}
}
