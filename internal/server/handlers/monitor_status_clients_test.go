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
}
