package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/resp"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/bestruirui/octopus/internal/task"
	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
)

func init() {
	router.NewGroupRouter("/api/v1/setting").
		Use(middleware.Auth()).
		AddRoute(
			router.NewRoute("/list", http.MethodGet).
				Handle(getSettingList),
		).
		AddRoute(
			router.NewRoute("/set", http.MethodPost).
				Use(middleware.RequireJSON()).
				Handle(setSetting),
		).
		AddRoute(
			router.NewRoute("/export", http.MethodGet).
				Handle(exportDB),
		).
		AddRoute(
			router.NewRoute("/import", http.MethodPost).
				Handle(importDB),
		)
}

func getSettingList(c *gin.Context) {
	settings, err := op.SettingList(c.Request.Context())
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	// singbox_auth_password 与 jwt_secret 属于内部机密，列表接口脱敏不回显明文。
	for i := range settings {
		if settings[i].Key == model.SettingKeySingboxAuthPassword {
			settings[i].Value = ""
		}
	}
	resp.Success(c, settings)
}

func setSetting(c *gin.Context) {
	var setting model.Setting
	if err := c.ShouldBindJSON(&setting); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if setting.Key == model.SettingKeySingboxAuthPassword {
		resp.Error(c, http.StatusBadRequest, "singbox_auth_password is managed automatically")
		return
	}
	if err := setting.Validate(); err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := op.SettingSetString(setting.Key, setting.Value); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	switch setting.Key {
	case model.SettingKeyModelInfoUpdateInterval:
		hours, err := strconv.Atoi(setting.Value)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		task.Update(string(setting.Key), time.Duration(hours)*time.Hour)
	case model.SettingKeySiteSyncInterval, model.SettingKeySiteCheckinInterval:
		hours, err := strconv.Atoi(strings.TrimSpace(setting.Value))
		if err != nil || hours <= 0 {
			resp.Error(c, http.StatusBadRequest, "interval must be a positive integer")
			return
		}
		task.Update(string(setting.Key), time.Duration(hours)*time.Hour)
	case model.SettingKeyLogRetentionDays:
		// 修改保留天数后异步清理一次, 不必等下一个整点; 设为 0 时清理自身会跳过。
		go op.RequestLogCleanupTask()
	}
	resp.Success(c, setting)
}

func exportDB(c *gin.Context) {
	includeLogs := parseBoolQuery(c, "include_logs", false)
	includeStats := parseBoolQuery(c, "include_stats", false)
	format := strings.ToLower(strings.TrimSpace(c.DefaultQuery("format", "json")))
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "zip" {
		resp.Error(c, http.StatusBadRequest, "invalid format")
		return
	}

	timestamp := time.Now().Format("20060102150405")
	if format == "zip" {
		filename := "octonexus-export-" + timestamp + ".zip"
		c.Header("Content-Type", "application/zip")
		c.Header("Content-Disposition", "attachment; filename=\""+filename+"\"")
		c.Header("X-Content-Type-Options", "nosniff")
		wrapper := &countingResponseWriter{ResponseWriter: c.Writer}
		if err := op.DBExportZip(c.Request.Context(), wrapper, includeLogs, includeStats); err != nil {
			if wrapper.bytesWritten == 0 {
				// 尚未写出任何字节, 可以退回标准 JSON 错误响应。
				c.Header("Content-Type", "application/json")
				c.Writer.Header().Del("Content-Disposition")
				resp.Error(c, http.StatusInternalServerError, err.Error())
				return
			}
			// 响应头与部分字节已发送, 无法再切换为 JSON 错误, 记录日志由客户端感知下载被截断。
			log.Warnf("zip export failed mid-stream: %v", err)
		}
		return
	}

	dump, err := op.DBExportAllWithOptions(c.Request.Context(), op.DBExportOptions{
		IncludeLogs:  includeLogs,
		IncludeStats: includeStats,
	})
	if err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}

	c.Header("Content-Type", "application/json")
	c.Header("Content-Disposition", "attachment; filename=\"octonexus-export-"+timestamp+".json\"")
	c.Header("X-Content-Type-Options", "nosniff")
	c.JSON(http.StatusOK, dump)
}

func importDB(c *gin.Context) {
	var dump model.DBDump

	contentType := c.GetHeader("Content-Type")
	if strings.Contains(contentType, "multipart/form-data") {
		fh, err := c.FormFile("file")
		if err != nil {
			resp.Error(c, http.StatusBadRequest, "missing upload file field 'file'")
			return
		}
		f, err := fh.Open()
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		defer f.Close()
		body, err := io.ReadAll(f)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		if err := decodeDBDump(body, &dump); err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
		if err := decodeDBDump(body, &dump); err != nil {
			resp.Error(c, http.StatusBadRequest, err.Error())
			return
		}
	}

	seenLLMNames := make(map[string]struct{}, len(dump.LLMInfos))
	for i := range dump.LLMInfos {
		dump.LLMInfos[i].Name = strings.ToLower(strings.TrimSpace(dump.LLMInfos[i].Name))
		if dump.LLMInfos[i].Name == "" {
			resp.Error(c, http.StatusBadRequest, "model price name cannot be empty")
			return
		}
		if _, ok := seenLLMNames[dump.LLMInfos[i].Name]; ok {
			resp.Error(c, http.StatusBadRequest, "duplicate model price: "+dump.LLMInfos[i].Name)
			return
		}
		seenLLMNames[dump.LLMInfos[i].Name] = struct{}{}
	}
	for i := range dump.Groups {
		if dump.Groups[i].Mode == "" {
			dump.Groups[i].Mode = model.GroupModeManual
		}
		dump.Groups[i].RoutePolicyMode = model.NormalizeGroupRoutePolicyMode(dump.Groups[i].RoutePolicyMode)
		model.NormalizeGroupRelayConfig(&dump.Groups[i].RelayConfig)
		if !dump.Groups[i].Mode.Valid() {
			resp.Error(c, http.StatusBadRequest, "invalid group relay mode")
			return
		}
		if !model.ValidGroupRoutePolicyMode(dump.Groups[i].RoutePolicyMode) {
			resp.Error(c, http.StatusBadRequest, "invalid group route policy mode")
			return
		}
	}

	result, err := op.DBImportIncremental(c.Request.Context(), &dump)
	if err != nil {
		resp.Error(c, http.StatusBadRequest, err.Error())
		return
	}

	if err := op.InitCache(); err != nil {
		resp.Error(c, http.StatusInternalServerError, err.Error())
		return
	}
	// 导入备份后重新同步代理订阅缓存与 sing-box 引擎（若备份中的二进制路径失效会自动回退探测）。
	if err := op.ProxyPoolInit(c.Request.Context()); err != nil {
		log.Warnf("proxy pool resync after db import failed: %v", err)
	}

	resp.Success(c, result)
}

func decodeDBDump(body []byte, dump *model.DBDump) error {
	if dump == nil {
		return json.Unmarshal(body, &struct{}{})
	}

	// 兼容包装在标准响应信封里的旧版备份, 交由 op 层识别并转换。
	data := body
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err == nil {
		if _, hasVersion := envelope["version"]; !hasVersion {
			if _, hasChannels := envelope["channels"]; !hasChannels {
				if payload, ok := envelope["data"]; ok {
					var inner map[string]json.RawMessage
					if json.Unmarshal(payload, &inner) == nil && len(inner) > 0 {
						data = payload
					}
				}
			}
		}
	}
	if converted, handled, err := op.DecodeLegacyDBDump(data); err != nil {
		return err
	} else if handled {
		*dump = *converted
		return nil
	}

	if err := json.Unmarshal(data, dump); err != nil {
		return err
	}

	if dump.Version == 0 &&
		len(dump.Channels) == 0 &&
		len(dump.ChannelKeys) == 0 &&
		len(dump.ChannelModels) == 0 &&
		len(dump.ChannelGrants) == 0 &&
		len(dump.Groups) == 0 &&
		len(dump.GroupItems) == 0 &&
		len(dump.Settings) == 0 &&
		len(dump.APIKeys) == 0 &&
		len(dump.LLMInfos) == 0 &&
		len(dump.Sites) == 0 &&
		len(dump.SiteAccounts) == 0 &&
		len(dump.SiteTokens) == 0 &&
		len(dump.SiteUserGroups) == 0 &&
		len(dump.SiteModels) == 0 &&
		len(dump.SiteChannelBindings) == 0 &&
		len(dump.RequestLogs) == 0 &&
		len(dump.StatsDaily) == 0 &&
		len(dump.StatsHourly) == 0 &&
		len(dump.StatsTotal) == 0 &&
		len(dump.StatsAPIKey) == 0 &&
		len(dump.StatsSiteModelHourly) == 0 &&
		len(dump.StatsGroupDaily) == 0 &&
		len(dump.StatsKeyDaily) == 0 {
		var wrapper struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(body, &wrapper); err == nil && len(wrapper.Data) > 0 {
			inner := wrapper.Data
			if converted, handled, err := op.DecodeLegacyDBDump(inner); err != nil {
				return err
			} else if handled {
				*dump = *converted
				return nil
			}
			return json.Unmarshal(inner, dump)
		}
	}

	return nil
}

// parseBoolQuery 宽松解析布尔查询参数, 兼容常见真值写法; 未提供或无法识别时回退到默认值。
func parseBoolQuery(c *gin.Context, key string, fallback bool) bool {
	raw, ok := c.GetQuery(key)
	if !ok {
		return fallback
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "t", "yes", "y", "on":
		return true
	case "0", "false", "f", "no", "n", "off", "":
		return false
	default:
		return fallback
	}
}

// countingResponseWriter 包装 gin.ResponseWriter 统计已写出的字节数,
// 供流式导出失败时判断是否还能返回 JSON 错误响应。
type countingResponseWriter struct {
	gin.ResponseWriter
	bytesWritten int64
}

func (w *countingResponseWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytesWritten += int64(n)
	return n, err
}

func (w *countingResponseWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	w.bytesWritten += int64(n)
	return n, err
}
