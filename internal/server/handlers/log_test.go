package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/gin-gonic/gin"
)

func TestParseLogQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("GET", "/api/v1/log/list?start_at=100&end_at=200&status=success&model=group-a&channel=chan-a&keyword=foo&channel_ids=1,3&api_key_id=2&page=2&page_size=50", nil)

	query, err := parseLogQuery(ctx)
	if err != nil {
		t.Fatalf("parseLogQuery: %v", err)
	}
	if query.StartAt != 100 || query.EndAt != 200 || query.Status != "success" || query.Model != "group-a" ||
		query.Channel != "chan-a" || query.Keyword != "foo" || query.APIKeyID != 2 || query.Page != 2 || query.PageSize != 50 {
		t.Fatalf("unexpected query: %+v", query)
	}
	if len(query.ChannelIDs) != 2 || query.ChannelIDs[0] != 1 || query.ChannelIDs[1] != 3 {
		t.Fatalf("unexpected channel_ids: %+v", query.ChannelIDs)
	}

	ctx, _ = gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("GET", "/api/v1/log/summary", nil)
	query, err = parseLogQuery(ctx)
	if err != nil {
		t.Fatalf("parse empty query: %v", err)
	}
	if len(query.ChannelIDs) != 0 || query.Page != 0 || query.PageSize != 0 {
		t.Fatalf("unexpected empty query: %+v", query)
	}

	ctx, _ = gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("GET", "/api/v1/log/list?channel_ids=1,abc", nil)
	if _, err := parseLogQuery(ctx); err == nil {
		t.Fatalf("invalid channel_ids should fail")
	}
}

func TestDetailRequestLogIncludesFidelityFields(t *testing.T) {
	setupSettingBackupHandlerDB(t)
	row := model.RequestLog{
		RequestID:               501,
		Status:                  "success",
		StartedAt:               time.Now(),
		Model:                   "group-detail",
		RequestBody:             model.TextBody(`{"client":"request"}`),
		ResponseBody:            model.TextBody(`{"client":"response"}`),
		EffectiveRequestBody:    model.TextBody(`{"effective":"request"}`),
		EffectiveRequestHeaders: model.TextBody("Authorization: [REDACTED]\nX-Custom: value\n"),
		EffectiveRequestURL:     "https://upstream.example/v1/chat?key=[REDACTED]&foo=bar",
		UpstreamResponseBody:    model.TextBody(`{"raw":"upstream"}`),
	}
	if err := dbpkg.GetDB().Create(&row).Error; err != nil {
		t.Fatalf("seed request log failed: %v", err)
	}

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/log/detail/%d", row.ID), nil)
	c.Params = gin.Params{{Key: "id", Value: strconv.FormatUint(row.ID, 10)}}
	detailRequestLog(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode detail envelope: %v", err)
	}
	want := map[string]string{
		"request_body":              `{"client":"request"}`,
		"response_body":             `{"client":"response"}`,
		"effective_request_body":    `{"effective":"request"}`,
		"effective_request_headers": "Authorization: [REDACTED]\nX-Custom: value\n",
		"effective_request_url":     "https://upstream.example/v1/chat?key=[REDACTED]&foo=bar",
		"upstream_response_body":    `{"raw":"upstream"}`,
	}
	for key, expected := range want {
		raw, ok := envelope.Data[key]
		if !ok {
			t.Fatalf("detail response missing %q: %s", key, rec.Body.String())
		}
		var actual string
		if err := json.Unmarshal(raw, &actual); err != nil {
			t.Fatalf("decode detail field %q: %v", key, err)
		}
		if actual != expected {
			t.Fatalf("detail field %q = %q, want %q", key, actual, expected)
		}
	}
}
