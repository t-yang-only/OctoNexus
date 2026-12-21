package handlers

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

func setupSettingBackupHandlerDB(t *testing.T) {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "setting-handler.db")
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() {
		if dbpkg.GetDB() != nil {
			_ = dbpkg.Close()
		}
	})
	if err := dbpkg.GetDB().AutoMigrate(&model.Group{}); err != nil {
		t.Fatalf("AutoMigrate group failed: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
}

func newSettingTestContext(method, target string, body *bytes.Buffer, contentType string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	var reader *bytes.Buffer
	if body != nil {
		reader = body
	} else {
		reader = bytes.NewBuffer(nil)
	}
	c.Request = httptest.NewRequest(method, target, reader)
	if contentType != "" {
		c.Request.Header.Set("Content-Type", contentType)
	}
	return c, rec
}

func TestDecodeDBDumpEnvelopeWithV6Fields(t *testing.T) {
	gin.SetMode(gin.TestMode)

	envelope := []byte(`{"code":200,"message":"success","data":{"version":6,"sites":[{"id":1,"name":"site-a","platform":"new-api","base_url":"https://example.com","enabled":true}]}}`)
	var dump model.DBDump
	if err := decodeDBDump(envelope, &dump); err != nil {
		t.Fatalf("decode envelope v6 failed: %v", err)
	}
	if dump.Version != 6 || len(dump.Sites) != 1 || dump.Sites[0].Name != "site-a" {
		t.Fatalf("unexpected unwrapped v6 dump: version=%d sites=%+v", dump.Version, dump.Sites)
	}

	// 仅带 request_logs 的 v6 响应体也须识别为外层 envelope。
	logEnvelope := []byte(`{"code":200,"message":"success","data":{"version":6,"request_logs":[{"id":5,"status":"success","model":"g"}]}}`)
	dump = model.DBDump{}
	if err := decodeDBDump(logEnvelope, &dump); err != nil {
		t.Fatalf("decode envelope v6 logs failed: %v", err)
	}
	if dump.Version != 6 || len(dump.RequestLogs) != 1 || dump.RequestLogs[0].ID != 5 {
		t.Fatalf("unexpected unwrapped log dump: %+v", dump)
	}

	// 顶层 v6 站点转储(非 envelope)必须直接解析, 不能被误当作 wrapper。
	direct := []byte(`{"version":6,"sites":[{"id":2,"name":"site-b","platform":"new-api","base_url":"https://example.com","enabled":true}]}`)
	dump = model.DBDump{}
	if err := decodeDBDump(direct, &dump); err != nil {
		t.Fatalf("decode direct v6 failed: %v", err)
	}
	if dump.Version != 6 || len(dump.Sites) != 1 || dump.Sites[0].Name != "site-b" {
		t.Fatalf("unexpected direct v6 dump: %+v", dump)
	}

	// version=0 但带新字段的转储不能被当作 envelope 解包。
	legacyOnlySites := []byte(`{"version":0,"sites":[{"id":3,"name":"site-c","platform":"new-api","base_url":"https://example.com","enabled":true}]}`)
	dump = model.DBDump{}
	if err := decodeDBDump(legacyOnlySites, &dump); err != nil {
		t.Fatalf("decode legacy sites dump failed: %v", err)
	}
	if len(dump.Sites) != 1 || dump.Sites[0].Name != "site-c" {
		t.Fatalf("legacy sites dump was not parsed directly: %+v", dump)
	}
}

func seedExportHandlerFixture(t *testing.T) {
	t.Helper()
	conn := dbpkg.GetDB()
	if err := conn.Create(&model.Channel{
		ID: 1,
		ChannelConfig: model.ChannelConfig{
			Name: "handler-channel", Dialect: model.DialectGeneric, Enabled: true,
			BaseURL: "https://handler.example.com", AutoGroup: model.AutoGroupTypeNone,
		},
	}).Error; err != nil {
		t.Fatalf("seed channel failed: %v", err)
	}
	if err := conn.Create(&model.ChannelKey{
		ID: 1, ChannelID: 1,
		ChannelKeyConfig: model.ChannelKeyConfig{Name: "handler-key", Key: "sk-handler-key", Enabled: true},
	}).Error; err != nil {
		t.Fatalf("seed channel key failed: %v", err)
	}
	if err := conn.Create(&model.ChannelModel{ID: 1, ChannelID: 1, Name: "gpt-handler"}).Error; err != nil {
		t.Fatalf("seed channel model failed: %v", err)
	}
	if err := conn.Create(&model.ChannelGrant{
		ID: 1, ChannelModelID: 1, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion,
	}).Error; err != nil {
		t.Fatalf("seed channel grant failed: %v", err)
	}
	if err := conn.Create(&model.Site{
		ID: 1, Name: "handler-site", Platform: model.SitePlatformNewAPI,
		BaseURL: "https://handler-site.example.com", Enabled: true,
	}).Error; err != nil {
		t.Fatalf("seed site failed: %v", err)
	}
	if err := conn.Create(&model.StatsTotal{
		ID: 1, StatsMetrics: model.StatsMetrics{InputToken: 42, OutputToken: 24, RequestSuccess: 1},
	}).Error; err != nil {
		t.Fatalf("seed stats total failed: %v", err)
	}
	if err := conn.Create(&model.RequestLog{
		ID: 1, RequestID: 1, Status: "success",
		StartedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
		Model:     "gpt-handler", APIKeyID: 1, APIKeyName: "handler-client",
		PromptTokens: 12, CompletionTokens: 3, Cost: 0.05,
		ChannelID: 1, ChannelName: "handler-channel", KeyName: "handler-key",
		TargetChannelKey: "handler-channel · handler-key", TargetModel: "gpt-handler", TargetProtocol: 2,
		RequestBody: model.TextBody(`{"input":"hi"}`),
	}).Error; err != nil {
		t.Fatalf("seed request log failed: %v", err)
	}
}

func TestExportDBHandlerParamsAndFormats(t *testing.T) {
	setupSettingBackupHandlerDB(t)
	seedExportHandlerFixture(t)

	// 非法 format 返回 400 标准错误 envelope。
	c, rec := newSettingTestContext(http.MethodGet, "/api/v1/setting/export?format=xml", nil, "")
	exportDB(c)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid format status = %d, want 400", rec.Code)
	}
	var errEnvelope struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errEnvelope); err != nil {
		t.Fatalf("decode invalid format response failed: %v", err)
	}
	if errEnvelope.Code != http.StatusBadRequest || !strings.Contains(errEnvelope.Message, "invalid format") {
		t.Fatalf("unexpected invalid format envelope: %+v", errEnvelope)
	}

	// 默认 JSON 导出: 不包含统计与日志。
	c, rec = newSettingTestContext(http.MethodGet, "/api/v1/setting/export", nil, "")
	exportDB(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("json export status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("json export Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "octonexus-export-") || !strings.Contains(cd, ".json") {
		t.Fatalf("json export Content-Disposition = %q", cd)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("json export X-Content-Type-Options = %q", rec.Header().Get("X-Content-Type-Options"))
	}
	var dump model.DBDump
	if err := json.Unmarshal(rec.Body.Bytes(), &dump); err != nil {
		t.Fatalf("decode json export failed: %v", err)
	}
	if dump.Version != 6 || dump.IncludeLogs || dump.IncludeStats {
		t.Fatalf("unexpected default json export metadata: version=%d logs=%v stats=%v",
			dump.Version, dump.IncludeLogs, dump.IncludeStats)
	}
	if len(dump.Channels) != 1 || len(dump.Sites) != 1 || len(dump.StatsTotal) != 0 || len(dump.RequestLogs) != 0 {
		t.Fatalf("unexpected default json export rows: channels=%d sites=%d stats=%d logs=%d",
			len(dump.Channels), len(dump.Sites), len(dump.StatsTotal), len(dump.RequestLogs))
	}

	// 宽松布尔值解析 + JSON 同时包含日志与统计。
	query := url.Values{}
	query.Set("format", "json")
	query.Set("include_logs", " YES ")
	query.Set("include_stats", "1")
	c, rec = newSettingTestContext(http.MethodGet, "/api/v1/setting/export?"+query.Encode(), nil, "")
	exportDB(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("json export with flags status = %d", rec.Code)
	}
	dump = model.DBDump{}
	if err := json.Unmarshal(rec.Body.Bytes(), &dump); err != nil {
		t.Fatalf("decode json export with flags failed: %v", err)
	}
	if !dump.IncludeLogs || !dump.IncludeStats || len(dump.RequestLogs) != 1 || len(dump.StatsTotal) != 1 {
		t.Fatalf("unexpected flagged json export: logs=%v stats=%v requestLogs=%d statsTotal=%d",
			dump.IncludeLogs, dump.IncludeStats, len(dump.RequestLogs), len(dump.StatsTotal))
	}

	// ZIP 流式导出: 头信息、归档条目与内容。
	query = url.Values{}
	query.Set("format", "ZIP")
	query.Set("include_logs", "true")
	query.Set("include_stats", "true")
	c, rec = newSettingTestContext(http.MethodGet, "/api/v1/setting/export?"+query.Encode(), nil, "")
	exportDB(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("zip export status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/zip") {
		t.Fatalf("zip export Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "octonexus-export-") || !strings.Contains(cd, ".zip") {
		t.Fatalf("zip export Content-Disposition = %q", cd)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("zip export X-Content-Type-Options = %q", rec.Header().Get("X-Content-Type-Options"))
	}
	zipData := rec.Body.Bytes()
	reader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		t.Fatalf("zip export is not a valid zip: %v", err)
	}
	entries := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatalf("open zip entry %s failed: %v", file.Name, err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			_ = rc.Close()
			t.Fatalf("read zip entry %s failed: %v", file.Name, err)
		}
		_ = rc.Close()
		entries[file.Name] = buf.Bytes()
	}
	if _, ok := entries["config.json"]; !ok {
		t.Fatalf("zip export missing config.json")
	}
	logsRaw, ok := entries["request_logs.ndjson"]
	if !ok {
		t.Fatalf("zip export missing request_logs.ndjson")
	}
	var config model.DBDump
	if err := json.Unmarshal(entries["config.json"], &config); err != nil {
		t.Fatalf("decode zip config.json failed: %v", err)
	}
	if config.Version != 6 || !config.IncludeLogs || !config.IncludeStats || len(config.StatsTotal) != 1 || len(config.RequestLogs) != 0 {
		t.Fatalf("unexpected zip config dump: version=%d logs=%v stats=%v statsRows=%d logRows=%d",
			config.Version, config.IncludeLogs, config.IncludeStats, len(config.StatsTotal), len(config.RequestLogs))
	}
	lines := strings.Split(strings.TrimSpace(string(logsRaw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("zip ndjson lines = %d, want 1", len(lines))
	}
	var logRow model.RequestLog
	if err := json.Unmarshal([]byte(lines[0]), &logRow); err != nil {
		t.Fatalf("decode zip ndjson row failed: %v", err)
	}
	if logRow.ID != 1 || logRow.Status != "success" || logRow.Model != "gpt-handler" {
		t.Fatalf("unexpected zip ndjson row: %+v", logRow)
	}

	// 尚未写出任何字节时 ZIP 导出失败应退回 JSON 错误响应。
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	c, rec = newSettingTestContext(http.MethodGet, "/api/v1/setting/export?format=zip", nil, "")
	c.Request = c.Request.WithContext(canceledCtx)
	exportDB(c)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("canceled zip export status = %d, want 500", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("canceled zip export Content-Type = %q", ct)
	}
	errEnvelope = struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &errEnvelope); err != nil {
		t.Fatalf("decode canceled zip response failed: %v", err)
	}
	if errEnvelope.Code != http.StatusInternalServerError || !strings.Contains(errEnvelope.Message, "context canceled") {
		t.Fatalf("unexpected canceled zip error envelope: %+v", errEnvelope)
	}
}

func TestImportDBHandlerMultipartAndJSON(t *testing.T) {
	setupSettingBackupHandlerDB(t)

	dump := model.DBDump{
		Version: 6,
		Channels: []model.Channel{{
			ID: 1,
			ChannelConfig: model.ChannelConfig{
				Name: "imported-channel", Dialect: model.DialectGeneric, Enabled: true,
				BaseURL: "https://import.example.com", AutoGroup: model.AutoGroupTypeNone,
			},
		}},
		Sites: []model.Site{{
			ID: 1, Name: "imported-site", Platform: model.SitePlatformNewAPI,
			BaseURL: "https://import.example.com", Enabled: true,
		}},
		LLMInfos: []model.LLMInfo{{Name: "gpt-import", LLMPrice: model.LLMPrice{Input: 1, Output: 2}}},
		Settings: []model.Setting{{Key: model.SettingKeyLogRetentionDays, Value: "21"}},
		StatsTotal: []model.StatsTotal{{
			ID: 1, StatsMetrics: model.StatsMetrics{InputToken: 9, OutputToken: 8},
		}},
	}
	payload, err := json.Marshal(map[string]any{
		"code": 200, "message": "success", "data": dump,
	})
	if err != nil {
		t.Fatalf("marshal import envelope failed: %v", err)
	}

	var multipartBody bytes.Buffer
	writer := multipart.NewWriter(&multipartBody)
	part, err := writer.CreateFormFile("file", "backup.json")
	if err != nil {
		t.Fatalf("create form file failed: %v", err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatalf("write multipart payload failed: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer failed: %v", err)
	}

	c, rec := newSettingTestContext(http.MethodPost, "/api/v1/setting/import", &multipartBody, writer.FormDataContentType())
	importDB(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("multipart import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			RowsAffected map[string]int64 `json:"rows_affected"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode multipart import response failed: %v", err)
	}
	if envelope.Code != http.StatusOK || envelope.Data.RowsAffected["channels"] != 1 ||
		envelope.Data.RowsAffected["sites"] != 1 || envelope.Data.RowsAffected["llm_infos"] != 1 ||
		envelope.Data.RowsAffected["settings"] != 1 || envelope.Data.RowsAffected["stats_total"] != 1 ||
		envelope.Data.RowsAffected["request_logs"] != 0 {
		t.Fatalf("unexpected multipart import result: %+v", envelope)
	}
	if value, err := op.SettingGetString(model.SettingKeyLogRetentionDays); err != nil || value != "21" {
		t.Fatalf("cache not refreshed after import: value=%q err=%v", value, err)
	}
	if channel, err := op.ChannelGet(1); err != nil || channel.Name != "imported-channel" {
		t.Fatalf("channel cache not refreshed after import: %+v err=%v", channel, err)
	}

	// 原始 JSON 导入(非 multipart): 版本 5 兼容。
	rawV5 := []byte(`{"version":5,"channels":[{"id":2,"name":"raw-v5-channel","dialect":"generic","enabled":true,"base_url":"https://raw.example.com","auto_group":0}]}`)
	c, rec = newSettingTestContext(http.MethodPost, "/api/v1/setting/import", bytes.NewBuffer(rawV5), "application/json")
	importDB(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("raw JSON import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	envelope = struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			RowsAffected map[string]int64 `json:"rows_affected"`
		} `json:"data"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode raw import response failed: %v", err)
	}
	if envelope.Data.RowsAffected["channels"] != 1 || envelope.Data.RowsAffected["sites"] != 0 {
		t.Fatalf("unexpected raw import result: %+v", envelope)
	}

	// 重复模型价格名称校验保持原样, 返回 400 且不写入。
	dupPrices := []byte(`{"version":6,"llm_infos":[{"name":"GPT-Dup","input":1},{"name":"gpt-dup","input":2}]}`)
	c, rec = newSettingTestContext(http.MethodPost, "/api/v1/setting/import", bytes.NewBuffer(dupPrices), "application/json")
	importDB(c)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate price import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "duplicate model price: gpt-dup") {
		t.Fatalf("unexpected duplicate price response: %s", rec.Body.String())
	}

	// 不支持的版本返回 400。
	badVersion := []byte(`{"version":99,"channels":[{"id":3,"name":"bad-version","dialect":"generic","enabled":true,"base_url":"https://bad.example.com"}]}`)
	c, rec = newSettingTestContext(http.MethodPost, "/api/v1/setting/import", bytes.NewBuffer(badVersion), "application/json")
	importDB(c)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unsupported version import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var channelCount int64
	if err := dbpkg.GetDB().Model(&model.Channel{}).Count(&channelCount).Error; err != nil {
		t.Fatalf("count channels failed: %v", err)
	}
	if channelCount != 2 {
		t.Fatalf("channel count after failed imports = %d, want 2", channelCount)
	}
}
