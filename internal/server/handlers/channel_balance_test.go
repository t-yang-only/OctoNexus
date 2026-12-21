package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/auth"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

func TestChannelBalanceHandlerAuthAndValidation(t *testing.T) {
	setupSettingBackupHandlerDB(t)
	ctx := context.Background()

	created, err := op.ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    "handler-balance-unsupported",
			Enabled: true,
			BaseURL: "https://balance.example.com",
		},
		Keys:   []model.ChannelKeyConfig{{Name: "default", Key: "sk-handler-balance-secret", Enabled: true}},
		Models: []string{"balance-model"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "balance-model", KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}, ctx)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/api/v1/channel/balance", middleware.Auth(), getChannelBalance)

	token, _, err := auth.GenerateJWTToken(3600)
	if err != nil || token == "" {
		t.Fatalf("GenerateJWTToken: %v", err)
	}

	doRequest := func(target string, withAuth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if withAuth {
			req.AddCookie(&http.Cookie{Name: "auth", Value: token})
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}

	// 未携带登录 Cookie 时由 Auth 中间件拒绝。
	if rec := doRequest("/api/v1/channel/balance?channel_id=1", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d want 401 body=%s", rec.Code, rec.Body.String())
	}

	// 参数缺失, 非数字, 零与负数均按非法参数拒绝。
	for _, query := range []string{"", "?channel_id=", "?channel_id=abc", "?channel_id=0", "?channel_id=-3"} {
		rec := doRequest("/api/v1/channel/balance"+query, true)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("query %q status=%d want 400 body=%s", query, rec.Code, rec.Body.String())
		}
	}

	// 渠道不存在返回 404。
	if rec := doRequest("/api/v1/channel/balance?channel_id=999999", true); rec.Code != http.StatusNotFound {
		t.Fatalf("missing channel status=%d want 404 body=%s", rec.Code, rec.Body.String())
	}

	// 不支持的渠道返回 200 与 unsupported 条目, 且响应不含凭据明文。
	rec := doRequest("/api/v1/channel/balance?channel_id="+strconv.Itoa(created.ID), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("balance status=%d want 200 body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-handler-balance-secret") {
		t.Fatalf("handler response leaked key: %s", rec.Body.String())
	}
	var envelope struct {
		Code    int                    `json:"code"`    // 业务状态码。
		Message string                 `json:"message"` // 提示信息。
		Data    []model.ChannelBalance `json:"data"`    // 余额条目。
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if envelope.Code != http.StatusOK || len(envelope.Data) != 1 {
		t.Fatalf("unexpected envelope: %+v", envelope)
	}
	entry := envelope.Data[0]
	if entry.KeyName != "default" || !entry.Enabled || entry.Supported || entry.Provider != "" ||
		entry.Message != "provider is not supported" || entry.CheckedAt <= 0 {
		t.Fatalf("unexpected balance entry: %+v", entry)
	}
}
