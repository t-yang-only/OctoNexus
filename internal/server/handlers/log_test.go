package handlers

import (
	"net/http/httptest"
	"testing"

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
