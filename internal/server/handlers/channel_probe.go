package handlers

import (
	"errors"
	"net/http"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/relay"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/channel").
		Use(middleware.Auth()).
		Use(middleware.RequireJSON()).
		AddRoute(
			router.NewRoute("/test", http.MethodPost).
				Handle(testChannelModel),
		).
		AddRoute(
			router.NewRoute("/probe-concurrency", http.MethodPost).
				Handle(probeChannelKeyConcurrency),
		)
}

// channelTestRequest 是模型探测请求: key_name 留空时自动选择第一个启用凭据, protocol 为 0 时自动选择授权内协议。
type channelTestRequest struct {
	ChannelID int    `json:"channel_id" binding:"required"` // 渠道主键。
	Model     string `json:"model" binding:"required"`      // 被探测的渠道模型名称。
	KeyName   string `json:"key_name"`                      // 指定使用的渠道凭据名称; 留空自动选择。
	Protocol  uint8  `json:"protocol"`                      // 指定协议位; 0 表示自动选择。
}

// channelConcurrencyProbeRequest 是单 Key 并发上限探测请求。
// 支持已保存渠道（传 channel_id + key_name）与未保存表单草稿（传 channel + key + model）。
type channelConcurrencyProbeRequest struct {
	ChannelID int                  `json:"channel_id"`        // 已保存渠道主键; 草稿态可为 0。
	Channel   *model.ChannelConfig `json:"channel,omitempty"` // 草稿渠道配置; 提供且 key 非空时优先使用。
	Key       string               `json:"key,omitempty"`     // 草稿凭据明文; 已保存态留空。
	KeyName   string               `json:"key_name"`          // 凭据名称。
	Model     string               `json:"model"`             // 测试模型; 已保存态留空时自动选取该凭据首个可用模型。
	Protocol  uint8                `json:"protocol"`          // 指定协议位; 0 自动选择并自动兼容。
	MaxProbe  int                  `json:"max_probe"`         // 并发探测天花板; 默认 16, 上限 64。
}

// testChannelModel 对指定渠道模型发起一次最小上游探测。
// 参数或配置错误按 ProbeError 的状态码返回 400/404; 真正发出上游请求后的失败仍以 200 返回
// 带 ok=false 与 status_code/message 的结果, 便于界面直接展示探测结论。
func testChannelModel(c *gin.Context) {
	var request channelTestRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := relay.ProbeChannelModel(c.Request.Context(), request.ChannelID, request.Model, request.KeyName, model.Protocol(request.Protocol))
	if err != nil {
		handleProbeError(c, err)
		return
	}
	resp.Success(c, result)
}

// probeChannelKeyConcurrency 自动探测单个渠道 Key 的并发上限并返回各轮探测明细与推荐值。
func probeChannelKeyConcurrency(c *gin.Context) {
	var request channelConcurrencyProbeRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		resp.Error(c, http.StatusBadRequest, resp.ErrInvalidJSON)
		return
	}
	result, err := relay.ProbeChannelKeyConcurrency(c.Request.Context(), relay.ConcurrencyProbeInput{
		ChannelID: request.ChannelID,
		Channel:   request.Channel,
		Key:       request.Key,
		KeyName:   request.KeyName,
		Model:     request.Model,
		Protocol:  model.Protocol(request.Protocol),
		MaxProbe:  request.MaxProbe,
	})
	if err != nil {
		handleProbeError(c, err)
		return
	}
	resp.Success(c, result)
}

func handleProbeError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	message := err.Error()
	var probeErr *relay.ProbeError
	if errors.As(err, &probeErr) {
		status = probeErr.StatusCode
		message = probeErr.Message
	}
	resp.Error(c, status, message)
}
