package handlers

import (
	"testing"

	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

func TestSiteAndAutoGroupRoutesRegistered(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	if err := router.RegisterAll(engine); err != nil {
		t.Fatalf("RegisterAll failed: %v", err)
	}
	registered := make(map[string]bool)
	for _, route := range engine.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	expected := []string{
		"GET /api/v1/channel/balance",
		"POST /api/v1/channel/test",
		"GET /api/v1/site/list",
		"GET /api/v1/site/archived",
		"GET /api/v1/site/last-sync-time",
		"GET /api/v1/site/last-checkin-time",
		"GET /api/v1/site/:id/available-models",
		"POST /api/v1/site/import/all-api-hub",
		"POST /api/v1/site/import/metapi",
		"POST /api/v1/site/account/sync/:id",
		"POST /api/v1/site/account/checkin/:id",
		"POST /api/v1/site/sync-all",
		"POST /api/v1/site/checkin-all",
		"POST /api/v1/site/create",
		"POST /api/v1/site/update",
		"POST /api/v1/site/enable",
		"POST /api/v1/site/detect",
		"POST /api/v1/site/batch",
		"POST /api/v1/site/batch/edit",
		"POST /api/v1/site/account/create",
		"POST /api/v1/site/account/update",
		"POST /api/v1/site/account/enable",
		"DELETE /api/v1/site/delete/:id",
		"POST /api/v1/site/archive/:id",
		"POST /api/v1/site/restore/:id",
		"DELETE /api/v1/site/account/delete/:id",
		"GET /api/v1/site-channel/list",
		"GET /api/v1/site-channel/:siteId",
		"GET /api/v1/site-channel/:siteId/account/:accountId",
		"GET /api/v1/site-channel/:siteId/account/:accountId/model-history",
		"POST /api/v1/site-channel/:siteId/account/:accountId/keys",
		"PUT /api/v1/site-channel/:siteId/account/:accountId/source-keys",
		"PUT /api/v1/site-channel/:siteId/account/:accountId/group-projection",
		"PUT /api/v1/site-channel/:siteId/account/:accountId/model-routes",
		"PUT /api/v1/site-channel/:siteId/account/:accountId/model-disabled",
		"PUT /api/v1/site-channel/:siteId/account/:accountId/projected-channel-settings",
		"POST /api/v1/site-channel/:siteId/account/:accountId/manual-models",
		"POST /api/v1/site-channel/:siteId/account/:accountId/manual-models/delete",
		"POST /api/v1/site-channel/:siteId/account/:accountId/model-routes/reset",
		"GET /api/v1/group/auto-group/config",
		"PUT /api/v1/group/auto-group/config",
		"POST /api/v1/group/auto-group/run",
		"GET /api/v1/monitor/tokens",
	}
	for _, key := range expected {
		if !registered[key] {
			t.Fatalf("expected route %s to be registered", key)
		}
	}
}
