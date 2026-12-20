package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/relay"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func init() {
	router.NewGroupRouter("/api/v1/log").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/overview/stream", http.MethodGet).
				Handle(streamOverview),
		).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(listRequestLog),
		).
		AddRoute(
			router.NewRoute("/summary", http.MethodGet).
				Handle(summaryRequestLog),
		).
		AddRoute(
			router.NewRoute("/stats", http.MethodGet).
				Handle(statsRequestLog),
		).
		AddRoute(
			router.NewRoute("/site-action-targets", http.MethodGet).
				Handle(getRequestLogSiteActionTargets),
		).
		AddRoute(
			router.NewRoute("/detail/:id", http.MethodGet).
				Handle(detailRequestLog),
		).
		AddRoute(
			router.NewRoute("/request-body/:id", http.MethodGet).
				Handle(getRequestBody),
		).
		AddRoute(
			router.NewRoute("/response-body/:id", http.MethodGet).
				Handle(getResponseBody),
		).
		AddRoute(
			router.NewRoute("/log-response-body/:id", http.MethodGet).
				Handle(getLogResponseBody),
		).
		AddRoute(
			router.NewRoute("/stop/:id", http.MethodPost).
				Handle(stopRequest),
		).
		AddRoute(
			router.NewRoute("/stop/:id/:round", http.MethodPost).
				Handle(stopRequest),
		).
		AddRoute(
			router.NewRoute("/cleanup", http.MethodPost).
				Handle(cleanupRequestLog),
		).
		AddRoute(
			router.NewRoute("/clear", http.MethodDelete).
				Handle(clearLog),
	)
}

// getRequestLogSiteActionTargets 返回指定渠道日志可执行的站点模型禁用元数据。
// 兼容 channel_ids 与旧版 ids 查询参数; 未绑定站点的渠道不会出现在结果中。
func getRequestLogSiteActionTargets(c *gin.Context) {
	raw := strings.TrimSpace(c.Query("channel_ids"))
	if raw == "" {
		raw = strings.TrimSpace(c.Query("ids"))
	}
	if raw == "" {
		resp.Success(c, gin.H{})
		return
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 200 {
		resp.Error(c, http.StatusBadRequest, "too many channel ids")
		return
	}
	ids := make([]int, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.Atoi(part)
		if err != nil || id <= 0 {
			resp.Error(c, http.StatusBadRequest, "invalid channel id")
			return
		}
		ids = append(ids, id)
	}
	result, err := op.RequestLogSiteActionTargets(c.Request.Context(), ids)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}

// stopRequest 按是否提供轮次参数, 中止单个轮次或整个请求。
func stopRequest(c *gin.Context) {
	requestID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	if roundText := c.Param("round"); roundText != "" {
		round, err := strconv.Atoi(roundText)
		if err != nil || round < 1 {
			resp.Error(c, http.StatusBadRequest, "invalid round")
			return
		}
		relay.Interrupt(requestID, round)
	} else {
		relay.CancelRequest(requestID)
	}
	c.Status(http.StatusNoContent)
}

// clearLog 清空历史记录: 进程内已完成记录释放内存, 持久化日志仅从历史列表隐藏并清掉正文, 统计信息保留。
func clearLog(c *gin.Context) {
	relay.Clear()
	deleted, err := op.RequestLogClear(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	runtime.GC()
	resp.Success(c, gin.H{"deleted": deleted})
}

// cleanupRequestLog 按当前保留天数清理过期日志, 供设置页手动触发。
func cleanupRequestLog(c *gin.Context) {
	deleted, days, err := op.RequestLogCleanup(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, gin.H{"deleted": deleted, "retention": days})
}

// listRequestLog 按条件分页返回持久化日志概览。
func listRequestLog(c *gin.Context) {
	query, err := parseLogQuery(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	result, err := op.RequestLogList(c.Request.Context(), query)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}

// summaryRequestLog 按与列表相同的条件汇总调用数据(包含已清空历史以保留统计)。
func summaryRequestLog(c *gin.Context) {
	query, err := parseLogQuery(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	summary, err := op.RequestLogSummary(c.Request.Context(), query)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, summary)
}

// statsRequestLog 返回持久化日志的存量情况(仅未清空条目)与当前保留天数。
func statsRequestLog(c *gin.Context) {
	stats, err := op.RequestLogStats(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, stats)
}

// detailRequestLog 返回单条日志的完整内容, 含请求体与响应体。
func detailRequestLog(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid log id")
		return
	}
	entry, err := op.RequestLogDetail(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			resp.Error(c, http.StatusNotFound, "log not found")
			return
		}
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, entry)
}

// parseLogQuery 读取列表与汇总共用的筛选条件; 非法数值按未设置处理, channel_ids 非法时报错。
func parseLogQuery(c *gin.Context) (model.LogQuery, error) {
	query := model.LogQuery{
		Status:  c.Query("status"),
		Model:   c.Query("model"),
		Channel: c.Query("channel"),
		Keyword: c.Query("keyword"),
	}
	channelIDs, err := parseChannelIDs(c.Query("channel_ids"))
	if err != nil {
		return model.LogQuery{}, err
	}
	query.ChannelIDs = channelIDs
	if value, err := strconv.ParseInt(c.Query("start_at"), 10, 64); err == nil {
		query.StartAt = value
	}
	if value, err := strconv.ParseInt(c.Query("end_at"), 10, 64); err == nil {
		query.EndAt = value
	}
	if value, err := strconv.Atoi(c.Query("api_key_id")); err == nil {
		query.APIKeyID = value
	}
	if value, err := strconv.Atoi(c.Query("page")); err == nil {
		query.Page = value
	}
	if value, err := strconv.Atoi(c.Query("page_size")); err == nil {
		query.PageSize = value
	}
	return query, nil
}

// parseChannelIDs 解析逗号分隔的渠道 ID 多选筛选项, 空段忽略。
func parseChannelIDs(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	ids := make([]int, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.Atoi(part)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid channel_ids: %q", part)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// getRequestBody 返回指定请求的原始请求体, 记录已出内存时回落到持久化日志。
func getRequestBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	resp.Success(c, relay.RequestBody(id))
}

// getResponseBody 返回指定请求当前保存的响应体, 记录已出内存时回落到持久化日志。
func getResponseBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request id")
		return
	}
	resp.Success(c, relay.ResponseBody(id))
}

// getLogResponseBody 按日志主键返回响应体, 避免详情弹窗读取体积巨大的请求体。
func getLogResponseBody(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid log id")
		return
	}
	body, err := op.RequestLogResponseBody(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			resp.Error(c, http.StatusNotFound, "log not found")
			return
		}
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, body)
}

// streamOverview 逐条发送建立连接时的概览及后续请求更新。
func streamOverview(c *gin.Context) {
	prepareSSE(c)
	snapshot, updates := relay.OpenRequestStream()
	defer relay.CloseRequestStream(updates)
	if len(snapshot) == 0 {
		// Flush a real SSE comment so proxies forward the empty-state response immediately.
		if _, err := c.Writer.Write([]byte(": connected\n\n")); err != nil {
			return
		}
		c.Writer.Flush()
	}
	for _, request := range snapshot {
		if err := sse.Encode(c.Writer, sse.Event{Event: "log", Data: request}); err != nil {
			return
		}
		c.Writer.Flush()
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := c.Writer.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			c.Writer.Flush()
		case request, ok := <-updates:
			if !ok {
				return
			}
			if err := sse.Encode(c.Writer, sse.Event{Event: "log", Data: request}); err != nil {
				return
			}
			c.Writer.Flush()
		}
	}
}

// prepareSSE 设置实时日志连接需要的响应头。
func prepareSSE(c *gin.Context) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
}
