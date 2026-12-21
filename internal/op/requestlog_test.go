package op

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// initRequestLogTestDB 为每个测试创建独立的 SQLite 数据库并刷新设置缓存。
func initRequestLogTestDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "requestlog.db")
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatalf("init db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	if err := settingRefreshCache(context.Background()); err != nil {
		t.Fatalf("refresh settings: %v", err)
	}
}

func seedRequestLogs(t *testing.T, logs ...*model.RequestLog) {
	t.Helper()
	if err := db.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed request logs: %v", err)
	}
}

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestTruncateLogBody(t *testing.T) {
	short := "hello body"
	if got := truncateLogBody(short); got != short {
		t.Fatalf("truncateLogBody(short) = %q, want %q", got, short)
	}

	long := strings.Repeat("a", requestLogBodyLimit+100)
	got := truncateLogBody(long)
	if !strings.HasSuffix(got, "\n...(truncated)") {
		t.Fatalf("truncated body missing marker")
	}
	if len(got) > requestLogBodyLimit+len("\n...(truncated)") {
		t.Fatalf("truncated body too long: %d", len(got))
	}

	// 截断不能切在 UTF-8 多字节字符中间。
	multi := strings.Repeat("中", requestLogBodyLimit/3+10)
	gotMulti := truncateLogBody(multi)
	if !utf8.ValidString(gotMulti) {
		t.Fatalf("truncated multi-byte body is not valid UTF-8")
	}

	binary := string([]byte{0x89, 'P', 'N', 'G', 0x00, 0x01})
	if got := compactLogBody(binary); got != fmt.Sprintf("<binary body omitted: %d bytes>", len(binary)) {
		t.Fatalf("compactLogBody(binary) = %q", got)
	}
	if got := compactLogBody(""); got != "" {
		t.Fatalf("compactLogBody(empty) = %q", got)
	}
}

func TestRequestLogCutoffNaturalDay(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 20, 15, 30, 45, 123, loc)

	got := requestLogCutoffAt(7, now)
	want := time.Date(2026, 12, 13, 0, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("cutoff(7) = %s, want %s", got.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if got := requestLogCutoffAt(1, now); !got.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, loc)) {
		t.Fatalf("cutoff(1) = %s", got.Format(time.RFC3339))
	}
	if got := requestLogCutoffAt(0, now); !got.Equal(time.Date(2026, 12, 20, 0, 0, 0, 0, loc)) {
		t.Fatalf("cutoff(0) = %s", got.Format(time.RFC3339))
	}
}

func TestRequestLogSummaryAndCleared(t *testing.T) {
	initRequestLogTestDB(t)
	ctx := context.Background()

	now := time.Now()
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, now.Location())
	day1 := startOfToday
	day2 := startOfToday.AddDate(0, 0, -1)
	seeded := []*model.RequestLog{
		{
			RequestID:             1,
			Status:                "success",
			StartedAt:             day2,
			Duration:              int64(100 * time.Millisecond),
			FirstTokenDuration:    int64(40 * time.Millisecond),
			Model:                 "group-a",
			ClientReasoningEffort: "high",
			ReasoningEffort:       "low",
			Protocol:              1,
			GroupID:               1,
			APIKeyID:              1,
			APIKeyName:            "key-a",
			PromptTokens:          100,
			CompletionTokens:      20,
			CachedTokens:          10,
			WriteCachedTokens:     5,
			Cost:                  0.5,
			ChannelID:             11,
			ChannelName:           "chan-a",
			KeyName:               "k1",
			TargetChannelKey:      "chan-a · k1",
			TargetModel:           "model-a",
			TargetProtocol:        2,
			RequestBody:           model.TextBody("req-a"),
			ResponseBody:          model.TextBody("resp-a"),
		},
		{
			RequestID:      2,
			Status:         "failed",
			StartedAt:      day1.AddDate(0, 0, -2),
			Duration:       int64(300 * time.Millisecond),
			Model:          "group-a",
			Protocol:       1,
			PromptTokens:   50,
			Cost:           0.25,
			ChannelID:      12,
			ChannelName:    "chan-b",
			TargetModel:    "model-b",
			RequestBody:    model.TextBody("req-b"),
			ResponseBody:   model.TextBody("resp-b"),
			Error:          "boom",
			APIKeyName:     "key-b",
			TargetProtocol: 2,
		},
		{
			RequestID:          3,
			Status:             "success",
			StartedAt:          day1,
			Duration:           int64(200 * time.Millisecond),
			FirstTokenDuration: int64(100 * time.Millisecond),
			Model:              "group-b",
			Protocol:           1,
			PromptTokens:       30,
			CompletionTokens:   10,
			Cost:               0.125,
			ChannelID:          11,
			ChannelName:        "chan-a",
			TargetModel:        "model-a",
			RequestBody:        model.TextBody("req-c"),
			ResponseBody:       model.TextBody("resp-c"),
			TargetProtocol:     2,
		},
	}
	seedRequestLogs(t, seeded...)

	before, err := RequestLogSummary(ctx, model.LogQuery{})
	if err != nil {
		t.Fatalf("summary before clear: %v", err)
	}
	if before.Requests != 3 || before.Success != 2 || before.Failed != 1 || before.Canceled != 0 {
		t.Fatalf("unexpected counts: %+v", before)
	}
	if before.InputToken != 180 || before.CachedToken != 10 || before.OutputToken != 30 {
		t.Fatalf("unexpected tokens: %+v", before)
	}
	if !almostEqual(before.Cost, 0.875) {
		t.Fatalf("cost = %v, want 0.875", before.Cost)
	}
	if before.WaitTime != 600 || before.AvgWaitTime != 200 {
		t.Fatalf("wait time = %d avg = %d", before.WaitTime, before.AvgWaitTime)
	}
	if before.FirstTokenTime != 70 {
		t.Fatalf("first token time = %d, want 70", before.FirstTokenTime)
	}
	if before.ChannelCount != 2 || before.ModelCount != 2 {
		t.Fatalf("channel_count=%d model_count=%d", before.ChannelCount, before.ModelCount)
	}
	if before.FirstStartedAt != day1.AddDate(0, 0, -2).Unix() || before.LastStartedAt != day1.Unix() {
		t.Fatalf("time bounds = %d..%d", before.FirstStartedAt, before.LastStartedAt)
	}
	if len(before.ByDay) != 3 ||
		before.ByDay[0].Date != day1.AddDate(0, 0, -2).Format("20060102") ||
		before.ByDay[1].Date != day1.AddDate(0, 0, -1).Format("20060102") ||
		before.ByDay[2].Date != day1.Format("20060102") {
		t.Fatalf("unexpected by_day: %+v", before.ByDay)
	}
	if before.ByDay[0].Cost != 0.25 || before.ByDay[1].Cost != 0.5 || before.ByDay[2].Cost != 0.125 {
		t.Fatalf("unexpected by_day cost: %+v", before.ByDay)
	}
	if len(before.ByModel) != 2 || before.ByModel[0].Name != "model-a" || before.ByModel[0].Requests != 2 || !almostEqual(before.ByModel[0].Cost, 0.625) {
		t.Fatalf("unexpected by_model: %+v", before.ByModel)
	}
	if len(before.ByChannel) != 2 || before.ByChannel[0].Name != "chan-a" || before.ByChannel[0].Requests != 2 || before.ByChannel[0].Cached != 10 {
		t.Fatalf("unexpected by_channel: %+v", before.ByChannel)
	}

	// 多选渠道过滤同时作用于列表和汇总。
	filtered, err := RequestLogSummary(ctx, model.LogQuery{ChannelIDs: []int{11}})
	if err != nil {
		t.Fatalf("filtered summary: %v", err)
	}
	if filtered.Requests != 2 || !almostEqual(filtered.Cost, 0.625) || filtered.ChannelCount != 1 {
		t.Fatalf("unexpected filtered summary: %+v", filtered)
	}
	filteredList, err := RequestLogList(ctx, model.LogQuery{ChannelIDs: []int{11, 12}})
	if err != nil {
		t.Fatalf("filtered list: %v", err)
	}
	if filteredList.Total != 3 {
		t.Fatalf("filtered list total = %d, want 3", filteredList.Total)
	}
	filteredList, err = RequestLogList(ctx, model.LogQuery{ChannelIDs: []int{12}})
	if err != nil {
		t.Fatalf("filtered list channel 12: %v", err)
	}
	if filteredList.Total != 1 || filteredList.Items[0].RequestID != 2 {
		t.Fatalf("unexpected channel 12 list: %+v", filteredList)
	}

	cleared, err := RequestLogClear(ctx)
	if err != nil {
		t.Fatalf("clear logs: %v", err)
	}
	if cleared != 3 {
		t.Fatalf("cleared = %d, want 3", cleared)
	}
	if again, err := RequestLogClear(ctx); err != nil || again != 0 {
		t.Fatalf("second clear = %d, err=%v", again, err)
	}

	list, err := RequestLogList(ctx, model.LogQuery{})
	if err != nil {
		t.Fatalf("list after clear: %v", err)
	}
	if list.Total != 0 || len(list.Items) != 0 {
		t.Fatalf("history still visible after clear: total=%d items=%d", list.Total, len(list.Items))
	}
	stats, err := RequestLogStats(ctx)
	if err != nil {
		t.Fatalf("stats after clear: %v", err)
	}
	if stats.Total != 0 || stats.Retention != 7 || stats.OldestAt != 0 || stats.NewestAt != 0 {
		t.Fatalf("unexpected stats after clear: %+v", stats)
	}

	after, err := RequestLogSummary(ctx, model.LogQuery{})
	if err != nil {
		t.Fatalf("summary after clear: %v", err)
	}
	if after.Requests != before.Requests || after.Success != before.Success || after.Failed != before.Failed ||
		after.InputToken != before.InputToken || after.OutputToken != before.OutputToken ||
		!almostEqual(after.Cost, before.Cost) || after.ChannelCount != before.ChannelCount || after.ModelCount != before.ModelCount {
		t.Fatalf("summary changed after clear: before=%+v after=%+v", before, after)
	}
	if len(after.ByModel) != len(before.ByModel) || len(after.ByChannel) != len(before.ByChannel) || len(after.ByDay) != len(before.ByDay) {
		t.Fatalf("summary buckets changed after clear: before=%+v after=%+v", before, after)
	}
	if !almostEqual(after.ByModel[0].Cost, before.ByModel[0].Cost) || !almostEqual(after.ByDay[2].Cost, before.ByDay[2].Cost) {
		t.Fatalf("summary bucket cost changed after clear: before=%+v after=%+v", before, after)
	}

	stored := make([]model.RequestLog, 0)
	if err := db.GetDB().Order("id ASC").Find(&stored).Error; err != nil {
		t.Fatalf("read cleared rows: %v", err)
	}
	if len(stored) != 3 {
		t.Fatalf("stored rows = %d, want 3", len(stored))
	}
	for _, row := range stored {
		if !row.Cleared || row.RequestBody != "" || row.ResponseBody != "" {
			t.Fatalf("row %d not cleared correctly: cleared=%v request_body=%q response_body=%q", row.ID, row.Cleared, row.RequestBody, row.ResponseBody)
		}
	}

	// 清空后新增的日志重新出现在历史列表, 统计继续累加。
	seedRequestLogs(t, &model.RequestLog{
		RequestID:    4,
		Status:       "success",
		StartedAt:    day1,
		Model:        "group-c",
		PromptTokens: 10,
		Cost:         0.1,
		ChannelID:    12,
		ChannelName:  "chan-b",
		TargetModel:  "model-c",
	})
	list, err = RequestLogList(ctx, model.LogQuery{})
	if err != nil {
		t.Fatalf("list after new log: %v", err)
	}
	if list.Total != 1 || list.Items[0].RequestID != 4 {
		t.Fatalf("unexpected list after new log: %+v", list)
	}
	afterNew, err := RequestLogSummary(ctx, model.LogQuery{})
	if err != nil {
		t.Fatalf("summary after new log: %v", err)
	}
	if afterNew.Requests != before.Requests+1 || afterNew.InputToken != before.InputToken+10 || !almostEqual(afterNew.Cost, before.Cost+0.1) {
		t.Fatalf("summary after new log = %+v", afterNew)
	}
	stats, err = RequestLogStats(ctx)
	if err != nil {
		t.Fatalf("stats after new log: %v", err)
	}
	if stats.Total != 1 || stats.OldestAt == 0 || stats.NewestAt == 0 {
		t.Fatalf("unexpected stats after new log: %+v", stats)
	}
}

func TestRequestLogAsyncFlushAndBodies(t *testing.T) {
	initRequestLogTestDB(t)
	ctx := context.Background()
	RequestLogInit()
	RequestLogInit() // 重复调用无副作用。

	now := time.Now()
	longRequest := strings.Repeat("x", requestLogBodyLimit+10)
	longResponse := strings.Repeat("y", requestLogBodyLimit+20)
	binaryBody := string([]byte{0xff, 0xfe, 0x00, 0x01})
	entries := []*model.RequestLog{
		{
			RequestID:             101,
			Status:                "success",
			StartedAt:             now,
			Duration:              int64(123456789),
			FirstTokenDuration:    int64(456789),
			StreamDuration:        int64(789),
			ResponseDuration:      int64(111),
			Model:                 "group-model",
			ClientReasoningEffort: "high",
			ReasoningEffort:       "low",
			Protocol:              1,
			GroupID:               3,
			APIKeyID:              2,
			APIKeyName:            "ak",
			PromptTokens:          10,
			CompletionTokens:      5,
			CachedTokens:          1,
			WriteCachedTokens:     2,
			Cost:                  0.01234,
			OutputChars:           9,
			Round:                 2,
			ChannelID:             1,
			ChannelName:           "ch",
			KeyName:               "k",
			TargetChannelKey:      "ch · k",
			TargetModel:           "target-model",
			TargetProtocol:        2,
			RequestBody:           model.TextBody(longRequest),
			ResponseBody:          model.TextBody(longResponse),
		},
		{
			RequestID:    102,
			Status:       "failed",
			StartedAt:    now.Add(-time.Second),
			Model:        "group-model",
			ChannelID:    2,
			ChannelName:  "ch2",
			Error:        "boom",
			RequestBody:  model.TextBody("req-102"),
			ResponseBody: model.TextBody("resp-102"),
		},
		{
			RequestID:    103,
			Status:       "canceled",
			StartedAt:    now.Add(-2 * time.Second),
			RequestBody:  model.TextBody(binaryBody),
			ResponseBody: model.TextBody(binaryBody),
		},
	}
	for _, entry := range entries {
		RequestLogEnqueue(entry)
	}
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := RequestLogFlush(flushCtx); err != nil {
		t.Fatalf("flush request logs: %v", err)
	}

	var stored []model.RequestLog
	if err := db.GetDB().Order("id ASC").Find(&stored).Error; err != nil {
		t.Fatalf("read stored logs: %v", err)
	}
	if len(stored) != 3 {
		t.Fatalf("stored logs = %d, want 3", len(stored))
	}
	first := stored[0]
	if first.RequestID != 101 || first.Status != "success" || first.ChannelID != 1 || first.ChannelName != "ch" ||
		first.KeyName != "k" || first.TargetChannelKey != "ch · k" || first.TargetModel != "target-model" ||
		first.ClientReasoningEffort != "high" || first.ReasoningEffort != "low" ||
		!almostEqual(first.Cost, 0.01234) || first.PromptTokens != 10 || first.CompletionTokens != 5 ||
		first.CachedTokens != 1 || first.WriteCachedTokens != 2 || first.Round != 2 {
		t.Fatalf("unexpected first stored log: %+v", first)
	}
	if !strings.HasSuffix(string(first.RequestBody), "\n...(truncated)") || !strings.HasSuffix(string(first.ResponseBody), "\n...(truncated)") {
		t.Fatalf("bodies were not truncated")
	}
	if len(first.RequestBody) > requestLogBodyLimit+len("\n...(truncated)") || len(first.ResponseBody) > requestLogBodyLimit+len("\n...(truncated)") {
		t.Fatalf("truncated bodies exceed limit")
	}
	if stored[2].RequestBody != model.TextBody(fmt.Sprintf("<binary body omitted: %d bytes>", len(binaryBody))) {
		t.Fatalf("binary body not omitted: %q", stored[2].RequestBody)
	}

	reqBody, respBody := RequestLogBodies(ctx, 101)
	if reqBody != string(first.RequestBody) || respBody != string(first.ResponseBody) {
		t.Fatalf("RequestLogBodies mismatch")
	}
	reqBody, respBody = RequestLogBodies(ctx, 102)
	if reqBody != "req-102" || respBody != "resp-102" {
		t.Fatalf("RequestLogBodies(102) = %q %q", reqBody, respBody)
	}
	if missingReq, missingResp := RequestLogBodies(ctx, 999); missingReq != "" || missingResp != "" {
		t.Fatalf("RequestLogBodies(999) = %q %q", missingReq, missingResp)
	}

	resp, err := RequestLogResponseBody(ctx, stored[1].ID)
	if err != nil || resp != "resp-102" {
		t.Fatalf("RequestLogResponseBody = %q, err=%v", resp, err)
	}
	detail, err := RequestLogDetail(ctx, stored[1].ID)
	if err != nil {
		t.Fatalf("RequestLogDetail: %v", err)
	}
	if detail.RequestID != 102 || detail.RequestBody != "req-102" || detail.ResponseBody != "resp-102" || detail.Error != "boom" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	if _, err := RequestLogDetail(ctx, 9999); err == nil {
		t.Fatalf("expected error for missing detail")
	}
}

func TestRequestLogFidelityPersistenceTruncationAndDetail(t *testing.T) {
	initRequestLogTestDB(t)
	ctx := context.Background()
	RequestLogInit()

	longEffectiveRequestBody := strings.Repeat("e", requestLogBodyLimit+100)
	longEffectiveHeaders := "X-Long: " + strings.Repeat("h", requestLogBodyLimit+100)
	longUpstreamResponse := strings.Repeat("u", requestLogBodyLimit+200)
	longEffectiveURL := "https://upstream.example/v1/chat?q=" + strings.Repeat("q", requestLogURLLimit+100)
	entry := &model.RequestLog{
		RequestID:               301,
		Status:                  "success",
		StartedAt:               time.Now(),
		Model:                   "group-fidelity",
		RequestBody:             model.TextBody(`{"client":"request"}`),
		ResponseBody:            model.TextBody(`{"client":"response"}`),
		EffectiveRequestBody:    model.TextBody(longEffectiveRequestBody),
		EffectiveRequestHeaders: model.TextBody(longEffectiveHeaders),
		EffectiveRequestURL:     longEffectiveURL,
		UpstreamResponseBody:    model.TextBody(longUpstreamResponse),
	}
	RequestLogEnqueue(entry)
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := RequestLogFlush(flushCtx); err != nil {
		t.Fatalf("flush request logs: %v", err)
	}

	var stored model.RequestLog
	if err := db.GetDB().Where("request_id = ?", 301).First(&stored).Error; err != nil {
		t.Fatalf("read stored fidelity log: %v", err)
	}
	for name, value := range map[string]string{
		"effective_request_body":    string(stored.EffectiveRequestBody),
		"effective_request_headers": string(stored.EffectiveRequestHeaders),
		"upstream_response_body":    string(stored.UpstreamResponseBody),
	} {
		if !strings.HasSuffix(value, "\n...(truncated)") {
			t.Fatalf("%s was not truncated: len=%d", name, len(value))
		}
		if len(value) > requestLogBodyLimit+len("\n...(truncated)") {
			t.Fatalf("%s exceeds truncation cap: len=%d", name, len(value))
		}
	}
	if !strings.HasSuffix(stored.EffectiveRequestURL, "...(truncated)") || len(stored.EffectiveRequestURL) > requestLogURLLimit {
		t.Fatalf("effective_request_url not capped: len=%d", len(stored.EffectiveRequestURL))
	}

	detail, err := RequestLogDetail(ctx, stored.ID)
	if err != nil {
		t.Fatalf("RequestLogDetail: %v", err)
	}
	if detail.EffectiveRequestBody != stored.EffectiveRequestBody ||
		detail.EffectiveRequestHeaders != stored.EffectiveRequestHeaders ||
		detail.EffectiveRequestURL != stored.EffectiveRequestURL ||
		detail.UpstreamResponseBody != stored.UpstreamResponseBody {
		t.Fatalf("detail fidelity fields mismatch: %+v", detail)
	}
	detailRaw, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	var detailMap map[string]any
	if err := json.Unmarshal(detailRaw, &detailMap); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	for _, key := range []string{
		"request_body", "response_body",
		"effective_request_body", "effective_request_headers", "effective_request_url", "upstream_response_body",
	} {
		if _, ok := detailMap[key]; !ok {
			t.Fatalf("detail JSON missing field %q: %s", key, string(detailRaw))
		}
	}

	// 列表查询不读取也不返回详情大字段。
	list, err := RequestLogList(ctx, model.LogQuery{})
	if err != nil {
		t.Fatalf("RequestLogList: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("list items = %d, want 1", len(list.Items))
	}
	item := list.Items[0]
	if item.RequestBody != "" || item.ResponseBody != "" ||
		item.EffectiveRequestBody != "" || item.EffectiveRequestHeaders != "" ||
		item.EffectiveRequestURL != "" || item.UpstreamResponseBody != "" {
		t.Fatalf("list query should omit detail fields: %+v", item)
	}
	listRaw, err := json.Marshal(list.Items[0])
	if err != nil {
		t.Fatalf("marshal list item: %v", err)
	}
	if strings.Contains(string(listRaw), "effective_request") || strings.Contains(string(listRaw), "upstream_response") {
		t.Fatalf("list item JSON leaks hidden fields: %s", string(listRaw))
	}

	if _, err := RequestLogClear(ctx); err != nil {
		t.Fatalf("RequestLogClear: %v", err)
	}
	var cleared model.RequestLog
	if err := db.GetDB().Where("id = ?", stored.ID).First(&cleared).Error; err != nil {
		t.Fatalf("read cleared row: %v", err)
	}
	if !cleared.Cleared || cleared.RequestBody != "" || cleared.ResponseBody != "" ||
		cleared.EffectiveRequestBody != "" || cleared.EffectiveRequestHeaders != "" ||
		cleared.EffectiveRequestURL != "" || cleared.UpstreamResponseBody != "" {
		t.Fatalf("cleared row still keeps bodies: %+v", cleared)
	}
}

func TestRequestLogCleanupNaturalDay(t *testing.T) {
	initRequestLogTestDB(t)
	ctx := context.Background()

	cutoff7 := requestLogCutoff(7)
	seedRequestLogs(t,
		&model.RequestLog{RequestID: 1, Status: "success", StartedAt: cutoff7.Add(-time.Hour), Model: "m"},
		&model.RequestLog{RequestID: 2, Status: "success", StartedAt: cutoff7.Add(time.Hour), Model: "m"},
		&model.RequestLog{RequestID: 3, Status: "success", StartedAt: time.Now(), Model: "m"},
	)

	deleted, days, err := RequestLogCleanup(ctx)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if days != 7 || deleted != 1 {
		t.Fatalf("cleanup deleted=%d days=%d, want 1/7", deleted, days)
	}
	var remaining []model.RequestLog
	if err := db.GetDB().Order("request_id ASC").Find(&remaining).Error; err != nil {
		t.Fatalf("read remaining: %v", err)
	}
	if len(remaining) != 2 || remaining[0].RequestID != 2 || remaining[1].RequestID != 3 {
		t.Fatalf("unexpected remaining rows: %+v", remaining)
	}

	// 自定义保留天数按自然日边界删除对应旧记录。
	if err := SettingSetString(model.SettingKeyLogRetentionDays, "3"); err != nil {
		t.Fatalf("set retention: %v", err)
	}
	cutoff3 := requestLogCutoff(3)
	seedRequestLogs(t,
		&model.RequestLog{RequestID: 10, Status: "success", StartedAt: cutoff3.Add(-time.Minute), Model: "m"},
		&model.RequestLog{RequestID: 11, Status: "success", StartedAt: cutoff3.Add(time.Minute), Model: "m"},
	)
	deleted, days, err = RequestLogCleanup(ctx)
	if err != nil {
		t.Fatalf("cleanup 3 days: %v", err)
	}
	// 缩短保留期后, 之前保留的 6 天前记录与新增的 3 天前记录一并清除。
	if days != 3 || deleted != 2 {
		t.Fatalf("cleanup3 deleted=%d days=%d, want 2/3", deleted, days)
	}
	remaining = remaining[:0]
	if err := db.GetDB().Order("request_id ASC").Find(&remaining).Error; err != nil {
		t.Fatalf("read remaining after cleanup3: %v", err)
	}
	if len(remaining) != 2 || remaining[0].RequestID != 3 || remaining[1].RequestID != 11 {
		t.Fatalf("unexpected remaining after cleanup3: %+v", remaining)
	}

	// 0 表示永久保留。
	if err := SettingSetString(model.SettingKeyLogRetentionDays, "0"); err != nil {
		t.Fatalf("set retention 0: %v", err)
	}
	seedRequestLogs(t, &model.RequestLog{RequestID: 20, Status: "success", StartedAt: time.Now().AddDate(-9, 0, 0), Model: "m"})
	deleted, days, err = RequestLogCleanup(ctx)
	if err != nil {
		t.Fatalf("cleanup unlimited: %v", err)
	}
	if days != 0 || deleted != 0 {
		t.Fatalf("cleanup unlimited deleted=%d days=%d, want 0/0", deleted, days)
	}
	var old model.RequestLog
	if err := db.GetDB().Where("request_id = ?", 20).First(&old).Error; err != nil {
		t.Fatalf("retention 0 should keep old row: %v", err)
	}
	if RequestLogRetentionDays() != 0 {
		t.Fatalf("retention days = %d, want 0", RequestLogRetentionDays())
	}

	// 恢复删除保留天数后, 清理任务同步执行一次并能删除旧记录。
	if err := SettingSetString(model.SettingKeyLogRetentionDays, "2"); err != nil {
		t.Fatalf("set retention 2: %v", err)
	}
	RequestLogCleanupTask()
	if err := db.GetDB().Where("request_id = ?", 20).First(&old).Error; err == nil {
		t.Fatalf("cleanup task should have removed old row")
	}
}
