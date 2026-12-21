package handlers

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/gin-gonic/gin"
)

const (
	monitorTokenDateFormat          = "20060102" // 接口与聚合统一使用的日期格式。
	monitorTokenDefaultDays         = 7          // 未指定日期范围且未传 days 时的默认天数。
	monitorTokenMaxDays             = 365        // days 参数允许的最大值。
	monitorTokenUnknownName         = "unknown"  // 名称缺失时的兜底展示名。
	monitorTokenChannelKeySeparator = " · "      // 渠道名与凭据名的展示分隔符。
)

func init() {
	router.NewGroupRouter("/api/v1/monitor").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/tokens", http.MethodGet).
				Handle(getMonitorTokens),
		).
		AddRoute(
			router.NewRoute("/channel-status", http.MethodGet).
				Handle(getMonitorChannelStatus),
		).
		AddRoute(
			router.NewRoute("/channel-status/targets", http.MethodPut).
				Handle(putMonitorChannelStatusTargets),
		).
		AddRoute(
			router.NewRoute("/channel-status/mode", http.MethodPut).
				Handle(putMonitorChannelStatusMode),
		).
		AddRoute(
			router.NewRoute("/channel-status/delete", http.MethodPost).
				Handle(postMonitorChannelStatusDelete),
		).
		AddRoute(
			router.NewRoute("/clients", http.MethodGet).
				Handle(getMonitorClients),
		)
}

// monitorTokenSummary 是查询区间内全部数据的汇总。
type monitorTokenSummary struct {
	TotalTokens  int64   `json:"total_tokens"`  // 输入 + 输出 token。
	InputTokens  int64   `json:"input_tokens"`  // 输入 token。
	OutputTokens int64   `json:"output_tokens"` // 输出 token。
	CachedTokens int64   `json:"cached_tokens"` // 命中缓存的输入 token。
	Requests     int64   `json:"requests"`      // 成功 + 失败请求数。
	Success      int64   `json:"success"`       // 成功请求数。
	Failed       int64   `json:"failed"`        // 失败请求数, 含取消。
	Cost         float64 `json:"cost"`          // 累计费用。
}

// monitorTokenSeries 是单个分组或渠道凭据在查询区间内的聚合序列。
type monitorTokenSeries struct {
	ID           string  `json:"id"`            // 序列稳定标识。
	Name         string  `json:"name"`          // 展示名: 分组名或 "渠道名 · 凭据名"。
	GroupID      int     `json:"group_id"`      // 分组主键, 仅分组维度非零。
	ChannelID    int     `json:"channel_id"`    // 渠道主键, 仅凭据维度非零。
	KeyID        int     `json:"key_id"`        // 渠道凭据主键, 仅凭据维度非零。
	ChannelName  string  `json:"channel_name"`  // 渠道名称, 仅凭据维度非零。
	KeyName      string  `json:"key_name"`      // 渠道凭据名称, 仅凭据维度非零。
	TotalTokens  int64   `json:"total_tokens"`  // 输入 + 输出 token。
	InputTokens  int64   `json:"input_tokens"`  // 输入 token。
	OutputTokens int64   `json:"output_tokens"` // 输出 token。
	CachedTokens int64   `json:"cached_tokens"` // 命中缓存的输入 token。
	Requests     int64   `json:"requests"`      // 成功 + 失败请求数。
	Success      int64   `json:"success"`       // 成功请求数。
	Failed       int64   `json:"failed"`        // 失败请求数, 含取消。
	Cost         float64 `json:"cost"`          // 累计费用。
}

// monitorTokenDayValue 是某天某个序列的 token 值。
type monitorTokenDayValue struct {
	SeriesID    string `json:"series_id"`    // 序列稳定标识。
	Name        string `json:"name"`         // 序列展示名。
	TotalTokens int64  `json:"total_tokens"` // 当天该序列的输入 + 输出 token, 无数据为 0。
}

// monitorTokenDay 是查询区间内某一天的全量聚合, 缺失日期补零。
type monitorTokenDay struct {
	Date         string                 `json:"date"`          // 日期, 格式 YYYYMMDD。
	TotalTokens  int64                  `json:"total_tokens"`  // 输入 + 输出 token。
	InputTokens  int64                  `json:"input_tokens"`  // 输入 token。
	OutputTokens int64                  `json:"output_tokens"` // 输出 token。
	CachedTokens int64                  `json:"cached_tokens"` // 命中缓存的输入 token。
	Requests     int64                  `json:"requests"`      // 成功 + 失败请求数。
	Cost         float64                `json:"cost"`          // 累计费用。
	Values       []monitorTokenDayValue `json:"values"`        // 每个返回序列一项, 顺序与 series 一致。
}

// monitorTokenResponse 是 GET /api/v1/monitor/tokens 的响应数据。
type monitorTokenResponse struct {
	Dimension string               `json:"dimension"`  // 聚合维度: group 或 key。
	StartDate string               `json:"start_date"` // 开始日期, 格式 YYYYMMDD。
	EndDate   string               `json:"end_date"`   // 结束日期, 格式 YYYYMMDD。
	Summary   monitorTokenSummary  `json:"summary"`    // 区间全量汇总, 不受 limit 影响。
	Series    []monitorTokenSeries `json:"series"`     // 序列列表, 按 total_tokens 倒序后截断。
	Days      []monitorTokenDay    `json:"days"`       // 逐日数据, 缺失日期补零。
}

// monitorTokenQuery 是解析校验后的查询参数。
type monitorTokenQuery struct {
	Dimension string // 聚合维度: group 或 key。
	StartDate string // 开始日期, 格式 YYYYMMDD。
	EndDate   string // 结束日期, 格式 YYYYMMDD。
	Limit     int    // 序列截断数量, 0 表示全部返回。
}

// parseMonitorTokenDate 严格校验 YYYYMMDD 格式且必须为真实存在的本地日期。
func parseMonitorTokenDate(raw string) (time.Time, error) {
	if len(raw) != 8 {
		return time.Time{}, fmt.Errorf("invalid date %q: expected YYYYMMDD", raw)
	}
	parsed, err := time.ParseInLocation(monitorTokenDateFormat, raw, time.Local)
	if err != nil || parsed.Format(monitorTokenDateFormat) != raw {
		return time.Time{}, fmt.Errorf("invalid date: %q", raw)
	}
	return parsed, nil
}

// parseMonitorTokenDays 解析 days 参数: 缺省为 7, 显式提供时必须为 1..365。
func parseMonitorTokenDays(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return monitorTokenDefaultDays, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 1 || days > monitorTokenMaxDays {
		return 0, fmt.Errorf("invalid days %q: must be an integer between 1 and %d", raw, monitorTokenMaxDays)
	}
	return days, nil
}

// parseMonitorTokenQuery 解析查询参数并按以下规则确定日期区间:
//   - dimension 缺省为 group, 仅接受 group / key;
//   - start_date 与 end_date 同时提供时直接使用, 忽略 days;
//   - 仅提供 start_date 时, end_date 推断为本地今天;
//   - 仅提供 end_date 时, start_date 推断为 end_date-(days-1), days 缺省为 7;
//   - 两者都未提供时, end_date 为本地今天, start_date 为今天-(days-1);
//   - limit 缺省或为 0 表示不截断, 负数或非整数返回错误。
func parseMonitorTokenQuery(c *gin.Context) (monitorTokenQuery, error) {
	dimension := strings.TrimSpace(c.Query("dimension"))
	if dimension == "" {
		dimension = "group"
	}
	if dimension != "group" && dimension != "key" {
		return monitorTokenQuery{}, fmt.Errorf("invalid dimension %q: must be group or key", dimension)
	}

	limit := 0
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed < 0 {
			return monitorTokenQuery{}, fmt.Errorf("invalid limit %q: must be a non-negative integer", rawLimit)
		}
		limit = parsed
	}

	rawStart := strings.TrimSpace(c.Query("start_date"))
	rawEnd := strings.TrimSpace(c.Query("end_date"))
	now := time.Now().In(time.Local)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	var start, end time.Time
	var err error
	switch {
	case rawStart != "" && rawEnd != "":
		if start, err = parseMonitorTokenDate(rawStart); err != nil {
			return monitorTokenQuery{}, err
		}
		if end, err = parseMonitorTokenDate(rawEnd); err != nil {
			return monitorTokenQuery{}, err
		}
	case rawStart != "":
		if start, err = parseMonitorTokenDate(rawStart); err != nil {
			return monitorTokenQuery{}, err
		}
		end = today
	case rawEnd != "":
		days, daysErr := parseMonitorTokenDays(c.Query("days"))
		if daysErr != nil {
			return monitorTokenQuery{}, daysErr
		}
		if end, err = parseMonitorTokenDate(rawEnd); err != nil {
			return monitorTokenQuery{}, err
		}
		start = end.AddDate(0, 0, -(days - 1))
	default:
		days, daysErr := parseMonitorTokenDays(c.Query("days"))
		if daysErr != nil {
			return monitorTokenQuery{}, daysErr
		}
		end = today
		start = today.AddDate(0, 0, -(days - 1))
	}
	if start.After(end) {
		return monitorTokenQuery{}, fmt.Errorf("start_date must be less than or equal to end_date")
	}
	return monitorTokenQuery{
		Dimension: dimension,
		StartDate: start.Format(monitorTokenDateFormat),
		EndDate:   end.Format(monitorTokenDateFormat),
		Limit:     limit,
	}, nil
}

func getMonitorTokens(c *gin.Context) {
	query, err := parseMonitorTokenQuery(c)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	result, err := buildMonitorTokenResponse(c.Request.Context(), query)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}

// monitorTokenSeriesState 在聚合阶段保存序列累计值与最新元数据快照。
type monitorTokenSeriesState struct {
	series            monitorTokenSeries
	latestDate        string
	latestGroupID     int
	latestGroupName   string
	latestChannelID   int
	latestKeyID       int
	latestChannelName string
	latestKeyName     string
}

// monitorTokenDayTotals 是某一天的全量计数。
type monitorTokenDayTotals struct {
	totalTokens  int64
	inputTokens  int64
	outputTokens int64
	cachedTokens int64
	requests     int64
	cost         float64
}

// buildMonitorTokenResponse 读取监控日聚合行并生成契约要求的 summary/series/days。
// limit 仅截断返回的 series 与 days[].values, summary 与 days 汇总仍覆盖区间内全部数据。
func buildMonitorTokenResponse(ctx context.Context, query monitorTokenQuery) (monitorTokenResponse, error) {
	states := make(map[string]*monitorTokenSeriesState)
	dayTotals := make(map[string]*monitorTokenDayTotals)
	daySeriesTokens := make(map[string]map[string]int64)
	var summary monitorTokenSummary

	accumulate := func(seriesID string, date string, inputToken, outputToken, cachedToken, success, failed int64, cost float64) {
		totalTokens := inputToken + outputToken
		requests := success + failed
		state, ok := states[seriesID]
		if !ok {
			state = &monitorTokenSeriesState{series: monitorTokenSeries{ID: seriesID}}
			states[seriesID] = state
		}
		state.series.InputTokens += inputToken
		state.series.OutputTokens += outputToken
		state.series.TotalTokens += totalTokens
		state.series.CachedTokens += cachedToken
		state.series.Success += success
		state.series.Failed += failed
		state.series.Requests += requests
		state.series.Cost += cost

		summary.InputTokens += inputToken
		summary.OutputTokens += outputToken
		summary.TotalTokens += totalTokens
		summary.CachedTokens += cachedToken
		summary.Success += success
		summary.Failed += failed
		summary.Requests += requests
		summary.Cost += cost

		totals, ok := dayTotals[date]
		if !ok {
			totals = &monitorTokenDayTotals{}
			dayTotals[date] = totals
		}
		totals.totalTokens += totalTokens
		totals.inputTokens += inputToken
		totals.outputTokens += outputToken
		totals.cachedTokens += cachedToken
		totals.requests += requests
		totals.cost += cost

		seriesMap, ok := daySeriesTokens[date]
		if !ok {
			seriesMap = make(map[string]int64)
			daySeriesTokens[date] = seriesMap
		}
		seriesMap[seriesID] += totalTokens
	}

	if query.Dimension == "group" {
		rows, err := op.StatsMonitorGroupDailyList(ctx, query.StartDate, query.EndDate)
		if err != nil {
			return monitorTokenResponse{}, err
		}
		for _, row := range rows {
			groupID := row.GroupID
			groupName := strings.TrimSpace(row.GroupName)
			if groupName == "" {
				groupName = monitorTokenUnknownName
			}
			seriesID := strings.TrimSpace(row.GroupKey)
			if seriesID == "" {
				if groupID > 0 {
					seriesID = fmt.Sprintf("group:%d", groupID)
				} else {
					seriesID = "name:" + groupName
				}
			}
			accumulate(seriesID, row.Date, row.InputToken, row.OutputToken, row.CachedToken,
				row.RequestSuccess, row.RequestFailed, row.InputCost+row.OutputCost)
			state := states[seriesID]
			if row.Date >= state.latestDate {
				state.latestDate = row.Date
				if groupID > 0 {
					state.latestGroupID = groupID
				}
				if trimmed := strings.TrimSpace(row.GroupName); trimmed != "" &&
					(trimmed != monitorTokenUnknownName || state.latestGroupName == "") {
					state.latestGroupName = trimmed
				}
			}
		}
		for _, state := range states {
			state.series.GroupID = state.latestGroupID
			state.series.Name = state.latestGroupName
			if state.series.Name == "" {
				state.series.Name = monitorTokenUnknownName
			}
		}
	} else {
		rows, err := op.StatsMonitorKeyDailyList(ctx, query.StartDate, query.EndDate)
		if err != nil {
			return monitorTokenResponse{}, err
		}
		for _, row := range rows {
			channelID := row.ChannelID
			keyID := row.KeyID
			keyName := strings.TrimSpace(row.KeyName)
			if keyName == "" {
				keyName = monitorTokenUnknownName
			}
			channelName := strings.TrimSpace(row.ChannelName)
			seriesID := strings.TrimSpace(row.KeyKey)
			if seriesID == "" {
				if keyID > 0 {
					seriesID = fmt.Sprintf("key:%d", keyID)
				} else {
					seriesID = fmt.Sprintf("keyname:%d:%s", channelID, keyName)
				}
			}
			accumulate(seriesID, row.Date, row.InputToken, row.OutputToken, row.CachedToken,
				row.RequestSuccess, row.RequestFailed, row.InputCost+row.OutputCost)
			state := states[seriesID]
			if row.Date >= state.latestDate {
				state.latestDate = row.Date
				if channelID > 0 {
					state.latestChannelID = channelID
				}
				if keyID > 0 {
					state.latestKeyID = keyID
				}
				if channelName != "" {
					state.latestChannelName = channelName
				}
				if raw := strings.TrimSpace(row.KeyName); raw != "" &&
					(raw != monitorTokenUnknownName || state.latestKeyName == "") {
					state.latestKeyName = raw
				}
			}
		}
		for _, state := range states {
			channelName := strings.TrimSpace(state.latestChannelName)
			keyName := strings.TrimSpace(state.latestKeyName)
			if keyName == "" {
				keyName = monitorTokenUnknownName
			}
			state.series.ChannelID = state.latestChannelID
			state.series.KeyID = state.latestKeyID
			state.series.ChannelName = channelName
			state.series.KeyName = keyName
			if channelName != "" {
				state.series.Name = channelName + monitorTokenChannelKeySeparator + keyName
			} else {
				state.series.Name = keyName
			}
		}
	}

	series := make([]monitorTokenSeries, 0, len(states))
	for _, state := range states {
		series = append(series, state.series)
	}
	sort.Slice(series, func(i, j int) bool {
		if series[i].TotalTokens != series[j].TotalTokens {
			return series[i].TotalTokens > series[j].TotalTokens
		}
		if series[i].Name != series[j].Name {
			return series[i].Name < series[j].Name
		}
		return series[i].ID < series[j].ID
	})
	if query.Limit > 0 && len(series) > query.Limit {
		series = series[:query.Limit]
	}

	startDate, err := parseMonitorTokenDate(query.StartDate)
	if err != nil {
		return monitorTokenResponse{}, err
	}
	endDate, err := parseMonitorTokenDate(query.EndDate)
	if err != nil {
		return monitorTokenResponse{}, err
	}
	days := make([]monitorTokenDay, 0)
	for day := startDate; !day.After(endDate); day = day.AddDate(0, 0, 1) {
		date := day.Format(monitorTokenDateFormat)
		dayEntry := monitorTokenDay{
			Date:   date,
			Values: make([]monitorTokenDayValue, 0, len(series)),
		}
		if totals, ok := dayTotals[date]; ok {
			dayEntry.TotalTokens = totals.totalTokens
			dayEntry.InputTokens = totals.inputTokens
			dayEntry.OutputTokens = totals.outputTokens
			dayEntry.CachedTokens = totals.cachedTokens
			dayEntry.Requests = totals.requests
			dayEntry.Cost = totals.cost
		}
		tokensBySeries := daySeriesTokens[date]
		for _, item := range series {
			value := int64(0)
			if tokensBySeries != nil {
				value = tokensBySeries[item.ID]
			}
			dayEntry.Values = append(dayEntry.Values, monitorTokenDayValue{
				SeriesID:    item.ID,
				Name:        item.Name,
				TotalTokens: value,
			})
		}
		days = append(days, dayEntry)
	}

	return monitorTokenResponse{
		Dimension: query.Dimension,
		StartDate: query.StartDate,
		EndDate:   query.EndDate,
		Summary:   summary,
		Series:    series,
		Days:      days,
	}, nil
}

func parseMonitorWindowDays(raw string, defaultDays int, maxDays int) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultDays, nil
	}
	days, err := strconv.Atoi(trimmed)
	if err != nil || days < 1 || days > maxDays {
		return 0, fmt.Errorf("invalid days %q: must be an integer between 1 and %d", trimmed, maxDays)
	}
	return days, nil
}

func getMonitorChannelStatus(c *gin.Context) {
	days, err := parseMonitorWindowDays(c.Query("days"), 7, 90)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	limit := 60
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsed, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsed < 1 || parsed > 120 {
			resp.Error(c, http.StatusBadRequest, fmt.Sprintf("invalid limit %q: must be between 1 and 120", rawLimit))
			return
		}
		limit = parsed
	}
	result, err := op.RequestLogChannelModelStatus(c.Request.Context(), days, limit)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}

type putMonitorChannelStatusTargetsReq struct {
	Targets []model.ChannelStatusTarget `json:"targets"`
}

func putMonitorChannelStatusTargets(c *gin.Context) {
	var body putMonitorChannelStatusTargetsReq
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	saved, err := op.MonitorChannelStatusTargetsSave(c.Request.Context(), body.Targets)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, gin.H{"targets": saved})
}

type putMonitorChannelStatusModeReq struct {
	Mode string `json:"mode"`
}

func putMonitorChannelStatusMode(c *gin.Context) {
	var body putMonitorChannelStatusModeReq
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	saved, err := op.MonitorChannelStatusModeSave(c.Request.Context(), body.Mode)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, gin.H{"discovery_mode": saved})
}

type postMonitorChannelStatusDeleteReq struct {
	ChannelID int    `json:"channel_id"`
	ModelName string `json:"model_name"`
}

func postMonitorChannelStatusDelete(c *gin.Context) {
	var body postMonitorChannelStatusDeleteReq
	if err := c.ShouldBindJSON(&body); err != nil {
		resp.Error(c, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	targets, err := op.MonitorChannelStatusItemDelete(c.Request.Context(), body.ChannelID, body.ModelName)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	resp.Success(c, gin.H{"targets": targets})
}

func getMonitorClients(c *gin.Context) {
	days, err := parseMonitorWindowDays(c.Query("days"), 7, 90)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	result, err := op.RequestLogClientAnalytics(c.Request.Context(), days)
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp.Success(c, result)
}
