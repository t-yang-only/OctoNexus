package handlers

import (
	"net/http"
	"strconv"

	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

func init() {
	// 全部代理分流与订阅管理接口仅允许管理员 JWT 会话访问（middleware.Auth）。
	router.NewGroupRouter("/api/v1/proxy").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/engine/status", http.MethodGet).
				Handle(getProxyEngineStatus),
		).
		AddRoute(
			router.NewRoute("/engine/config", http.MethodPut).
				Use(middleware.RequireJSON()).
				Handle(updateProxyEngineConfig),
		).
		AddRoute(
			router.NewRoute("/engine/restart", http.MethodPost).
				Handle(restartProxyEngine),
		).
		AddRoute(
			router.NewRoute("/subscriptions", http.MethodGet).
				Handle(listProxySubscriptions),
		).
		AddRoute(
			router.NewRoute("/subscriptions", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(createProxySubscription),
		).
		AddRoute(
			router.NewRoute("/subscriptions/:id", http.MethodPut).
				Use(middleware.RequireJSON()).
				Handle(updateProxySubscription),
		).
		AddRoute(
			router.NewRoute("/subscriptions/:id", http.MethodDelete).
				Handle(deleteProxySubscription),
		).
		AddRoute(
			router.NewRoute("/subscriptions/:id/refresh", http.MethodPost).
				Handle(refreshProxySubscription),
		).
		AddRoute(
			router.NewRoute("/nodes", http.MethodGet).
				Handle(listProxyNodes),
		).
		AddRoute(
			router.NewRoute("/nodes/test", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(testProxyNodes),
		)
}

func getProxyEngineStatus(c *gin.Context) {
	resp.Success(c, op.ProxyEngineStatus())
}

func updateProxyEngineConfig(c *gin.Context) {
	var body op.ProxyEngineConfigInput
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	res, err := op.ProxyEngineUpdateConfig(c.Request.Context(), body)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, op.SanitizeProxyText(err.Error()))
		return
	}
	payload := op.ProxyEngineStatus()
	if res != nil {
		payload["reload_action"] = res.Action
	}
	resp.Success(c, payload)
}

func restartProxyEngine(c *gin.Context) {
	if err := op.ProxyEngineRestart(c.Request.Context()); err != nil {
		resp.Error(c, http.StatusBadGateway, op.SanitizeProxyText(err.Error()))
		return
	}
	resp.Success(c, op.ProxyEngineStatus())
}

func listProxySubscriptions(c *gin.Context) {
	subs, err := op.ProxySubscriptionList(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, subs)
}

func createProxySubscription(c *gin.Context) {
	var body op.ProxySubscriptionInput
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	res, err := op.ProxySubscriptionCreate(c.Request.Context(), body)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, op.SanitizeProxyText(err.Error(), body.URL))
		return
	}
	resp.Success(c, res)
}

func updateProxySubscription(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	var body op.ProxySubscriptionInput
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	view, err := op.ProxySubscriptionUpdate(c.Request.Context(), uint(id), body)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, op.SanitizeProxyText(err.Error(), body.URL))
		return
	}
	resp.Success(c, view)
}

func deleteProxySubscription(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	affectedChannels, affectedKeys, err := op.ProxySubscriptionDelete(c.Request.Context(), uint(id))
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, gin.H{
		"affected_channels": affectedChannels,
		"affected_keys":     affectedKeys,
	})
}

func refreshProxySubscription(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidParam)
		return
	}
	res, err := op.ProxySubscriptionRefresh(c.Request.Context(), uint(id))
	if err != nil {
		resp.Error(c, http.StatusBadGateway, op.SanitizeProxyText(err.Error()))
		return
	}
	resp.Success(c, res)
}

func listProxyNodes(c *gin.Context) {
	payload, err := op.ProxyNodesAndGroupsList(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, payload)
}

func testProxyNodes(c *gin.Context) {
	var body struct {
		Target  string   `json:"target"`
		Targets []string `json:"targets"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	targets := body.Targets
	if len(targets) == 0 && body.Target != "" {
		targets = []string{body.Target}
	}
	results, err := op.ProxyTargetsTest(c.Request.Context(), targets)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, op.SanitizeProxyText(err.Error()))
		return
	}
	resp.Success(c, gin.H{"results": results})
}
