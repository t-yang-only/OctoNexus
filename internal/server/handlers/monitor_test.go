package handlers

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

func monitorFloatEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func callMonitorTokensHandler(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, target, nil)
	getMonitorTokens(c)
	return rec
}

func decodeMonitorTokensResponse(t *testing.T, rec *httptest.ResponseRecorder) (monitorTokenResponse, map[string]any) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope failed: %v, body = %s", err, rec.Body.String())
	}
	if envelope.Code != http.StatusOK {
		t.Fatalf("envelope code = %d, body = %s", envelope.Code, rec.Body.String())
	}
	var data monitorTokenResponse
	if err := json.Unmarshal(envelope.Data, &data); err != nil {
		t.Fatalf("decode monitor data failed: %v, data = %s", err, envelope.Data)
	}
	var raw map[string]any
	if err := json.Unmarshal(envelope.Data, &raw); err != nil {
		t.Fatalf("decode monitor raw data failed: %v", err)
	}
	return data, raw
}

func requireJSONKeys(t *testing.T, object map[string]any, keys ...string) {
	t.Helper()
	if len(object) != len(keys) {
		t.Fatalf("JSON keys = %v, want exactly %v", object, keys)
	}
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			t.Fatalf("JSON missing key %q: %v", key, object)
		}
	}
}

func TestMonitorTokensGroupDimensionShapeFillSort(t *testing.T) {
	setupSettingBackupHandlerDB(t)
	ctx := context.Background()
	day1 := time.Date(2025, 1, 1, 12, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	day4 := day1.AddDate(0, 0, 3)

	// 分组 qwen 总量最大; deepseek 跨两天并含已保存 + 未保存的实时增量; free 无分组主键走名称键。
	op.StatsGroupDailyAdd(day4, 2, "qwen", op.StatsMonitorDelta{
		InputToken: 300, OutputToken: 100, InputCost: 0.8, OutputCost: 0.2, RequestSuccess: 1,
	})
	op.StatsGroupDailyAdd(day1, 1, "deepseek", op.StatsMonitorDelta{
		InputToken: 100, OutputToken: 50, CachedToken: 20, InputCost: 0.1, OutputCost: 0.2, RequestSuccess: 1,
	})
	op.StatsGroupDailyAdd(day2, 1, "deepseek", op.StatsMonitorDelta{
		InputToken: 10, OutputToken: 5, InputCost: 0.005, OutputCost: 0.005, RequestFailed: 1,
	})
	if err := op.StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("StatsMonitorSaveDB failed: %v", err)
	}
	// 保存后的实时增量只在缓存中, 接口必须合并展示。
	op.StatsGroupDailyAdd(day1, 1, "deepseek", op.StatsMonitorDelta{
		InputToken: 5, InputCost: 0.025, OutputCost: 0.025, RequestSuccess: 1,
	})
	op.StatsGroupDailyAdd(day1, 0, "free", op.StatsMonitorDelta{
		InputToken: 10, OutputToken: 10, InputCost: 0.01, OutputCost: 0.01, RequestSuccess: 1,
	})

	rec := callMonitorTokensHandler(t, "/api/v1/monitor/tokens?start_date=20250101&end_date=20250104")
	data, raw := decodeMonitorTokensResponse(t, rec)
	if data.Dimension != "group" || data.StartDate != "20250101" || data.EndDate != "20250104" {
		t.Fatalf("unexpected metadata: %+v", data)
	}
	requireJSONKeys(t, raw, "dimension", "start_date", "end_date", "summary", "series", "days")

	// summary 覆盖区间全部数据。
	if data.Summary.TotalTokens != 590 || data.Summary.InputTokens != 425 || data.Summary.OutputTokens != 165 ||
		data.Summary.CachedTokens != 20 || data.Summary.Requests != 5 || data.Summary.Success != 4 ||
		data.Summary.Failed != 1 || !monitorFloatEqual(data.Summary.Cost, 1.38) {
		t.Fatalf("unexpected summary: %+v", data.Summary)
	}
	summaryRaw, _ := raw["summary"].(map[string]any)
	requireJSONKeys(t, summaryRaw, "total_tokens", "input_tokens", "output_tokens", "cached_tokens", "requests", "success", "failed", "cost")

	if len(data.Series) != 3 {
		t.Fatalf("series len = %d, want 3: %+v", len(data.Series), data.Series)
	}
	wantOrder := []string{"group:2", "group:1", "name:free"}
	wantNames := []string{"qwen", "deepseek", "free"}
	for i, item := range data.Series {
		if item.ID != wantOrder[i] || item.Name != wantNames[i] {
			t.Fatalf("series[%d] = %+v, want id=%s name=%s", i, item, wantOrder[i], wantNames[i])
		}
	}
	qwen, deepseek, free := data.Series[0], data.Series[1], data.Series[2]
	if qwen.GroupID != 2 || qwen.ChannelID != 0 || qwen.KeyID != 0 || qwen.ChannelName != "" || qwen.KeyName != "" ||
		qwen.TotalTokens != 400 || qwen.InputTokens != 300 || qwen.OutputTokens != 100 ||
		qwen.Requests != 1 || qwen.Success != 1 || qwen.Failed != 0 || !monitorFloatEqual(qwen.Cost, 1.0) {
		t.Fatalf("unexpected qwen series: %+v", qwen)
	}
	if deepseek.GroupID != 1 || deepseek.TotalTokens != 170 || deepseek.InputTokens != 115 || deepseek.OutputTokens != 55 ||
		deepseek.CachedTokens != 20 || deepseek.Requests != 3 || deepseek.Success != 2 || deepseek.Failed != 1 ||
		!monitorFloatEqual(deepseek.Cost, 0.36) {
		t.Fatalf("unexpected deepseek series: %+v", deepseek)
	}
	if free.GroupID != 0 || free.TotalTokens != 20 || free.Requests != 1 || !monitorFloatEqual(free.Cost, 0.02) {
		t.Fatalf("unexpected free series: %+v", free)
	}
	seriesRaw, _ := raw["series"].([]any)
	firstSeriesRaw, _ := seriesRaw[0].(map[string]any)
	requireJSONKeys(t, firstSeriesRaw,
		"id", "name", "group_id", "channel_id", "key_id", "channel_name", "key_name",
		"total_tokens", "input_tokens", "output_tokens", "cached_tokens", "requests", "success", "failed", "cost")

	// 缺失日期补零, values 每天为每个 series 给出一项且顺序一致。
	if len(data.Days) != 4 {
		t.Fatalf("days len = %d, want 4", len(data.Days))
	}
	wantDates := []string{"20250101", "20250102", "20250103", "20250104"}
	wantDayTotals := []int64{175, 15, 0, 400}
	wantDayValues := [][]int64{
		{0, 155, 20},
		{0, 15, 0},
		{0, 0, 0},
		{400, 0, 0},
	}
	for i, day := range data.Days {
		if day.Date != wantDates[i] || day.TotalTokens != wantDayTotals[i] {
			t.Fatalf("day[%d] = %+v, want date=%s total=%d", i, day, wantDates[i], wantDayTotals[i])
		}
		if len(day.Values) != 3 {
			t.Fatalf("day[%d] values len = %d, want 3", i, len(day.Values))
		}
		for j, value := range day.Values {
			if value.SeriesID != wantOrder[j] || value.Name != wantNames[j] || value.TotalTokens != wantDayValues[i][j] {
				t.Fatalf("day[%d].values[%d] = %+v, want id=%s name=%s total=%d",
					i, j, value, wantOrder[j], wantNames[j], wantDayValues[i][j])
			}
		}
	}
	day1Raw := data.Days[0]
	if day1Raw.InputTokens != 115 || day1Raw.OutputTokens != 60 || day1Raw.CachedTokens != 20 ||
		day1Raw.Requests != 3 || !monitorFloatEqual(day1Raw.Cost, 0.37) {
		t.Fatalf("unexpected day1 totals: %+v", day1Raw)
	}
	day3 := data.Days[2]
	if day3.InputTokens != 0 || day3.OutputTokens != 0 || day3.CachedTokens != 0 || day3.Requests != 0 || day3.Cost != 0 {
		t.Fatalf("missing day should be zero-filled: %+v", day3)
	}
	daysRaw, _ := raw["days"].([]any)
	dayRaw, _ := daysRaw[0].(map[string]any)
	requireJSONKeys(t, dayRaw, "date", "total_tokens", "input_tokens", "output_tokens", "cached_tokens", "requests", "cost", "values")
	dayValuesRaw, _ := dayRaw["values"].([]any)
	valueRaw, _ := dayValuesRaw[0].(map[string]any)
	requireJSONKeys(t, valueRaw, "series_id", "name", "total_tokens")
}

func TestMonitorTokensKeyDimensionAndLimit(t *testing.T) {
	setupSettingBackupHandlerDB(t)
	ctx := context.Background()
	day1 := time.Date(2025, 2, 1, 10, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	day3 := day1.AddDate(0, 0, 2)

	// 有凭据主键: 名称快照取最新日期。
	op.StatsKeyDailyAdd(day1, 9, "chan-a", 3, "key-a", op.StatsMonitorDelta{
		InputToken: 100, InputCost: 0.1, RequestSuccess: 1,
	})
	op.StatsKeyDailyAdd(day2, 9, "chan-a", 3, "key-a", op.StatsMonitorDelta{
		OutputToken: 10, InputCost: 0.01, RequestFailed: 1,
	})
	if err := op.StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("StatsMonitorSaveDB failed: %v", err)
	}
	// 保存后实时累加并更新名称快照。
	op.StatsKeyDailyAdd(day2, 9, "chan-renamed", 3, "key-a2", op.StatsMonitorDelta{
		InputToken: 5, OutputToken: 5, InputCost: 0.02, RequestSuccess: 1,
	})
	// 无凭据主键: 渠道名为空时展示名回落到凭据名。
	op.StatsKeyDailyAdd(day1, 4, "", 0, "legacy", op.StatsMonitorDelta{
		InputToken: 200, OutputToken: 50, InputCost: 0.15, OutputCost: 0.05, RequestSuccess: 1,
	})
	// 无凭据主键但有渠道名: 展示名为 "渠道名 · 凭据名"。
	op.StatsKeyDailyAdd(day3, 5, "chan-b", 0, "fallback", op.StatsMonitorDelta{
		InputToken: 50, InputCost: 0.05, RequestSuccess: 1,
	})
	// 全空名称: 回落到 unknown。
	op.StatsKeyDailyAdd(day1, 0, "", 0, "", op.StatsMonitorDelta{InputToken: 1, RequestSuccess: 1})

	rec := callMonitorTokensHandler(t, "/api/v1/monitor/tokens?dimension=key&start_date=20250201&end_date=20250203")
	data, _ := decodeMonitorTokensResponse(t, rec)
	if data.Dimension != "key" || data.StartDate != "20250201" || data.EndDate != "20250203" {
		t.Fatalf("unexpected metadata: %+v", data)
	}
	if data.Summary.TotalTokens != 421 || data.Summary.InputTokens != 356 || data.Summary.OutputTokens != 65 ||
		data.Summary.Requests != 6 || data.Summary.Success != 5 || data.Summary.Failed != 1 ||
		!monitorFloatEqual(data.Summary.Cost, 0.38) {
		t.Fatalf("unexpected summary: %+v", data.Summary)
	}
	if len(data.Series) != 4 {
		t.Fatalf("series len = %d, want 4: %+v", len(data.Series), data.Series)
	}
	wantOrder := []string{"keyname:4:legacy", "key:3", "keyname:5:fallback", "keyname:0:unknown"}
	wantNames := []string{"legacy", "chan-renamed · key-a2", "chan-b · fallback", "unknown"}
	for i, item := range data.Series {
		if item.ID != wantOrder[i] || item.Name != wantNames[i] {
			t.Fatalf("series[%d] = %+v, want id=%s name=%s", i, item, wantOrder[i], wantNames[i])
		}
	}
	legacy, key3, fallback, unknown := data.Series[0], data.Series[1], data.Series[2], data.Series[3]
	if legacy.ChannelID != 4 || legacy.KeyID != 0 || legacy.ChannelName != "" || legacy.KeyName != "legacy" ||
		legacy.GroupID != 0 || legacy.TotalTokens != 250 || !monitorFloatEqual(legacy.Cost, 0.2) {
		t.Fatalf("unexpected legacy series: %+v", legacy)
	}
	if key3.ChannelID != 9 || key3.KeyID != 3 || key3.ChannelName != "chan-renamed" || key3.KeyName != "key-a2" ||
		key3.GroupID != 0 || key3.TotalTokens != 120 || key3.InputTokens != 105 || key3.OutputTokens != 15 ||
		key3.Requests != 3 || key3.Success != 2 || key3.Failed != 1 || !monitorFloatEqual(key3.Cost, 0.13) {
		t.Fatalf("unexpected key:3 series: %+v", key3)
	}
	if fallback.ChannelID != 5 || fallback.KeyID != 0 || fallback.ChannelName != "chan-b" || fallback.KeyName != "fallback" ||
		fallback.TotalTokens != 50 {
		t.Fatalf("unexpected fallback series: %+v", fallback)
	}
	if unknown.ChannelID != 0 || unknown.KeyID != 0 || unknown.ChannelName != "" || unknown.KeyName != "unknown" ||
		unknown.TotalTokens != 1 {
		t.Fatalf("unexpected unknown series: %+v", unknown)
	}

	if len(data.Days) != 3 {
		t.Fatalf("days len = %d, want 3", len(data.Days))
	}
	wantValues := [][]int64{
		{250, 100, 0, 1},
		{0, 20, 0, 0},
		{0, 0, 50, 0},
	}
	for i, day := range data.Days {
		if len(day.Values) != 4 {
			t.Fatalf("day[%d] values len = %d, want 4", i, len(day.Values))
		}
		for j, value := range day.Values {
			if value.SeriesID != wantOrder[j] || value.Name != wantNames[j] || value.TotalTokens != wantValues[i][j] {
				t.Fatalf("day[%d].values[%d] = %+v, want id=%s total=%d", i, j, value, wantOrder[j], wantValues[i][j])
			}
		}
	}
	if data.Days[0].TotalTokens != 351 || data.Days[1].TotalTokens != 20 || data.Days[2].TotalTokens != 50 {
		t.Fatalf("unexpected day totals: %+v", data.Days)
	}

	// limit 仅截断 series 与 days[].values, summary 与 days 汇总仍为全量。
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?dimension=key&start_date=20250201&end_date=20250203&limit=2")
	limited, _ := decodeMonitorTokensResponse(t, rec)
	if limited.Summary.TotalTokens != data.Summary.TotalTokens ||
		limited.Summary.InputTokens != data.Summary.InputTokens ||
		limited.Summary.OutputTokens != data.Summary.OutputTokens ||
		limited.Summary.CachedTokens != data.Summary.CachedTokens ||
		limited.Summary.Requests != data.Summary.Requests ||
		limited.Summary.Success != data.Summary.Success ||
		limited.Summary.Failed != data.Summary.Failed ||
		!monitorFloatEqual(limited.Summary.Cost, data.Summary.Cost) {
		t.Fatalf("limited summary changed: %+v vs %+v", limited.Summary, data.Summary)
	}
	if len(limited.Series) != 2 || limited.Series[0].ID != wantOrder[0] || limited.Series[1].ID != wantOrder[1] {
		t.Fatalf("limited series mismatch: %+v", limited.Series)
	}
	for i, day := range limited.Days {
		if day.TotalTokens != data.Days[i].TotalTokens || len(day.Values) != 2 ||
			day.Values[0].SeriesID != wantOrder[0] || day.Values[1].SeriesID != wantOrder[1] {
			t.Fatalf("limited day[%d] mismatch: %+v", i, day)
		}
	}

	// limit=0 与缺省一致返回全部。
	for _, query := range []string{"", "&limit=0", "&limit=10"} {
		rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?dimension=key&start_date=20250201&end_date=20250203"+query)
		all, _ := decodeMonitorTokensResponse(t, rec)
		if len(all.Series) != 4 {
			t.Fatalf("query %q series len = %d, want 4", query, len(all.Series))
		}
	}
}

func TestMonitorTokensValidationAndDateDefaults(t *testing.T) {
	setupSettingBackupHandlerDB(t)

	invalidQueries := []string{
		"?dimension=model",
		"?days=0",
		"?days=366",
		"?days=abc",
		"?days=-1",
		"?start_date=2025-01-01",
		"?start_date=2025011",
		"?end_date=20250230",
		"?start_date=20250105&end_date=20250101",
		"?start_date=20991231",
		"?end_date=20250105&days=0",
		"?end_date=20250105&days=abc",
		"?start_date=bad&end_date=20250101",
		"?limit=-1",
		"?limit=abc",
	}
	for _, query := range invalidQueries {
		rec := callMonitorTokensHandler(t, "/api/v1/monitor/tokens"+query)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("query %q status = %d, want 400, body = %s", query, rec.Code, rec.Body.String())
		}
	}

	now := time.Now().In(time.Local)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	todayStr := today.Format("20060102")

	// 无参数: 默认 7 天且无数据时数组非 null、summary 全零、缺失日期补零。
	rec := callMonitorTokensHandler(t, "/api/v1/monitor/tokens")
	data, raw := decodeMonitorTokensResponse(t, rec)
	if data.Dimension != "group" || data.EndDate != todayStr ||
		data.StartDate != today.AddDate(0, 0, -6).Format("20060102") {
		t.Fatalf("default range = %s..%s dim=%s", data.StartDate, data.EndDate, data.Dimension)
	}
	if data.Summary != (monitorTokenSummary{}) {
		t.Fatalf("empty summary should be zero: %+v", data.Summary)
	}
	if data.Series == nil || len(data.Series) != 0 {
		t.Fatalf("empty series should be non-nil empty array: %#v", data.Series)
	}
	if daysRaw, ok := raw["series"].([]any); !ok || len(daysRaw) != 0 {
		t.Fatalf("raw series should be JSON array: %#v", raw["series"])
	}
	if len(data.Days) != 7 {
		t.Fatalf("default days len = %d, want 7", len(data.Days))
	}
	for i, day := range data.Days {
		wantDate := today.AddDate(0, 0, -(6 - i)).Format("20060102")
		if day.Date != wantDate || day.TotalTokens != 0 || day.Requests != 0 || day.Cost != 0 {
			t.Fatalf("day[%d] = %+v, want date %s zeroed", i, day, wantDate)
		}
		if day.Values == nil || len(day.Values) != 0 {
			t.Fatalf("day[%d] values should be non-nil empty array: %#v", i, day.Values)
		}
	}

	// days=1 与 days=365 边界。
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?days=1")
	oneDay, _ := decodeMonitorTokensResponse(t, rec)
	if oneDay.StartDate != todayStr || oneDay.EndDate != todayStr || len(oneDay.Days) != 1 {
		t.Fatalf("days=1 range mismatch: %+v", oneDay)
	}
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?days=365")
	year, _ := decodeMonitorTokensResponse(t, rec)
	if year.StartDate != today.AddDate(0, 0, -364).Format("20060102") || len(year.Days) != 365 {
		t.Fatalf("days=365 range mismatch: start=%s days=%d", year.StartDate, len(year.Days))
	}

	// 同时提供起止日期时忽略 days(即使 days 超出范围)。
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?start_date=20250101&end_date=20250102&days=999")
	explicit, _ := decodeMonitorTokensResponse(t, rec)
	if explicit.StartDate != "20250101" || explicit.EndDate != "20250102" || len(explicit.Days) != 2 {
		t.Fatalf("explicit range mismatch: %+v", explicit)
	}

	// 仅提供 end_date: start_date 由 days(缺省 7) 推断。
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?end_date=20250110")
	endOnly, _ := decodeMonitorTokensResponse(t, rec)
	if endOnly.StartDate != "20250104" || endOnly.EndDate != "20250110" || len(endOnly.Days) != 7 {
		t.Fatalf("end-only range mismatch: %+v", endOnly)
	}
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?end_date=20250110&days=3")
	endOnly3, _ := decodeMonitorTokensResponse(t, rec)
	if endOnly3.StartDate != "20250108" || endOnly3.EndDate != "20250110" || len(endOnly3.Days) != 3 {
		t.Fatalf("end-only days=3 mismatch: %+v", endOnly3)
	}

	// 仅提供 start_date: end_date 推断为本地今天。
	startInput := today.AddDate(0, 0, -2).Format("20060102")
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?start_date="+startInput)
	startOnly, _ := decodeMonitorTokensResponse(t, rec)
	if startOnly.StartDate != startInput || startOnly.EndDate != todayStr || len(startOnly.Days) != 3 {
		t.Fatalf("start-only range mismatch: %+v", startOnly)
	}

	// key 维度无数据时同样返回空数组。
	rec = callMonitorTokensHandler(t, "/api/v1/monitor/tokens?dimension=key&start_date=20250101&end_date=20250102")
	keyEmpty, _ := decodeMonitorTokensResponse(t, rec)
	if keyEmpty.Dimension != "key" || keyEmpty.Series == nil || len(keyEmpty.Series) != 0 ||
		len(keyEmpty.Days) != 2 || keyEmpty.Days[0].Values == nil || len(keyEmpty.Days[0].Values) != 0 {
		t.Fatalf("empty key dimension mismatch: %+v", keyEmpty)
	}
}

func TestDecodeDBDumpEnvelopeWithMonitorOnlyFields(t *testing.T) {
	gin.SetMode(gin.TestMode)

	envelope := []byte(`{"code":200,"message":"success","data":{"version":6,"stats_group_daily":[{"date":"20250101","group_key":"group:1","group_name":"deepseek","input_token":10}],"stats_key_daily":[{"date":"20250101","key_key":"key:2","channel_id":3,"key_id":2,"input_token":5}]}}`)
	var dump model.DBDump
	if err := decodeDBDump(envelope, &dump); err != nil {
		t.Fatalf("decode envelope with monitor fields failed: %v", err)
	}
	if dump.Version != 6 || len(dump.StatsGroupDaily) != 1 || len(dump.StatsKeyDaily) != 1 {
		t.Fatalf("unexpected unwrapped monitor dump: version=%d group=%d key=%d",
			dump.Version, len(dump.StatsGroupDaily), len(dump.StatsKeyDaily))
	}
	if dump.StatsGroupDaily[0].GroupKey != "group:1" || dump.StatsKeyDaily[0].KeyKey != "key:2" {
		t.Fatalf("unexpected monitor rows: %+v %+v", dump.StatsGroupDaily, dump.StatsKeyDaily)
	}

	direct := []byte(`{"version":6,"stats_key_daily":[{"date":"20250102","key_key":"key:9","key_name":"primary"}]}`)
	dump = model.DBDump{}
	if err := decodeDBDump(direct, &dump); err != nil {
		t.Fatalf("decode direct monitor dump failed: %v", err)
	}
	if dump.Version != 6 || len(dump.StatsKeyDaily) != 1 || dump.StatsKeyDaily[0].KeyKey != "key:9" {
		t.Fatalf("unexpected direct monitor dump: %+v", dump)
	}

	// 空转储不能误识别为 envelope。
	var empty model.DBDump
	if err := decodeDBDump([]byte(`{"version":0}`), &empty); err != nil {
		t.Fatalf("decode empty dump failed: %v", err)
	}
}
