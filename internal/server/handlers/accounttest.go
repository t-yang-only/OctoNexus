package handlers

import (
	"net/http"

	"github.com/bestruirui/octopus/internal/accounttest"
	"github.com/bestruirui/octopus/internal/relay"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/account-test").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/targets", http.MethodGet).
				Handle(getAccountTestTargets),
		).
		AddRoute(
			router.NewRoute("/fingerprint/status", http.MethodGet).
				Handle(getFingerprintStatus),
		).
		AddRoute(
			router.NewRoute("/fingerprint/refresh", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(refreshFingerprintData),
		).
		AddRoute(
			router.NewRoute("/fingerprint/run", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(runFingerprintTest),
		).
		AddRoute(
			router.NewRoute("/history", http.MethodGet).
				Handle(listFingerprintHistory),
		).
		AddRoute(
			router.NewRoute("/history", http.MethodDelete).
				Handle(clearFingerprintHistory),
		).
		AddRoute(
			router.NewRoute("/history/:id", http.MethodDelete).
				Handle(deleteFingerprintHistoryBatch),
		).
		AddRoute(
			router.NewRoute("/capability/catalog", http.MethodGet).
				Handle(getCapabilityCatalog),
		).
		AddRoute(
			router.NewRoute("/capability/run", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(runCapabilityBenchmark),
		).
		AddRoute(
			router.NewRoute("/capability/history", http.MethodGet).
				Handle(listCapabilityHistory),
		).
		AddRoute(
			router.NewRoute("/capability/history", http.MethodDelete).
				Handle(clearCapabilityHistory),
		).
		AddRoute(
			router.NewRoute("/capability/history/:id", http.MethodDelete).
				Handle(deleteCapabilityHistoryBatch),
		)
}

func getAccountTestTargets(c *gin.Context) {
	resp.Success(c, accounttest.ListTargets())
}

func getFingerprintStatus(c *gin.Context) {
	resp.Success(c, accounttest.Fingerprints.Status())
}

func refreshFingerprintData(c *gin.Context) {
	resp.Success(c, accounttest.Fingerprints.Refresh(c.Request.Context()))
}

func runFingerprintTest(c *gin.Context) {
	var request accounttest.FingerprintRunRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := relay.RunChannelFingerprint(c.Request.Context(), request)
	if err != nil {
		handleProbeError(c, err)
		return
	}
	if result.Status != "cancelled" {
		if err := accounttest.AppendHistory(result); err != nil {
			log.Warn("failed to save account test history", "error", err)
		}
	}
	resp.Success(c, result)
}

func listFingerprintHistory(c *gin.Context) {
	resp.Success(c, accounttest.ListHistory())
}

func clearFingerprintHistory(c *gin.Context) {
	if err := accounttest.ClearHistory(); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func deleteFingerprintHistoryBatch(c *gin.Context) {
	if err := accounttest.DeleteHistoryBatch(c.Param("id")); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func getCapabilityCatalog(c *gin.Context) {
	catalog, err := accounttest.CapabilityCatalogData()
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, "capability catalog is unavailable")
		return
	}
	resp.Success(c, catalog)
}

func runCapabilityBenchmark(c *gin.Context) {
	var request accounttest.CapabilityRunRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := relay.RunCapabilityBenchmark(c.Request.Context(), request)
	if err != nil {
		handleProbeError(c, err)
		return
	}
	if result.Status != "cancelled" {
		if err := accounttest.AppendCapabilityHistory(result); err != nil {
			log.Warn("failed to save capability test history", "error", err)
		}
	}
	resp.Success(c, result)
}

func listCapabilityHistory(c *gin.Context) {
	resp.Success(c, accounttest.ListCapabilityHistory())
}

func clearCapabilityHistory(c *gin.Context) {
	if err := accounttest.ClearCapabilityHistory(); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}

func deleteCapabilityHistoryBatch(c *gin.Context) {
	if err := accounttest.DeleteCapabilityHistoryBatch(c.Param("id")); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, nil)
}
