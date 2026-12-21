package op

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func openFreshBackupTestDB(t *testing.T) {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "backup.db")
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	// 迁移 006 会移除 groups.match_regex, 生产环境由迁移 015 补回;
	// 与现有站点测试一致, 这里再 AutoMigrate 一次补齐该列。
	if err := dbpkg.GetDB().AutoMigrate(&model.Group{}); err != nil {
		t.Fatalf("AutoMigrate group failed: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
}

func setupBackupTestDB(t *testing.T) context.Context {
	t.Helper()
	openFreshBackupTestDB(t)
	t.Cleanup(func() {
		if dbpkg.GetDB() != nil {
			_ = dbpkg.Close()
		}
	})
	return context.Background()
}

func mustCreateBackupRow(t *testing.T, value any) {
	t.Helper()
	if err := dbpkg.GetDB().Create(value).Error; err != nil {
		t.Fatalf("create %T failed: %v", value, err)
	}
}

func mustUpdateBackupColumns(t *testing.T, modelValue any, id any, updates map[string]any) {
	t.Helper()
	if err := dbpkg.GetDB().Model(modelValue).Where("id = ?", id).UpdateColumns(updates).Error; err != nil {
		t.Fatalf("update %T failed: %v", modelValue, err)
	}
}

func ptrInt(v int) *int { return &v }

func seedBackupRoundtripFixture(t *testing.T) {
	t.Helper()

	// 渠道配置与统计; 故意设置禁用状态、图片路径、AutoGroup 与 MatchRegex 验证完整往返。
	channel := model.Channel{
		ID: 10,
		ChannelConfig: model.ChannelConfig{
			Name:                      "chan-main",
			Dialect:                   model.DialectGeneric,
			Enabled:                   false,
			BaseURL:                   "https://upstream.example.com",
			OpenAIChatCompletionPath:  "/v1/chat/completions",
			OpenAIResponsePath:        "/v1/responses",
			AnthropicMessagePath:      "/v1/messages",
			OpenAIImageGenerationPath: "/custom/images/generations",
			OpenAIImageEditPath:       "/custom/images/edits",
			OpenAIImageVariationPath:  "/custom/images/variations",
			Proxy:                     true,
			ChannelProxy:              "socks5h://proxy.example.com:1080",
			CustomHeader:              []model.CustomHeader{{HeaderKey: "X-Test", HeaderValue: "v1"}},
			ParamOverride:             `{"temperature":0.5}`,
			WSMode:                    model.ChannelWSModeOff,
			MatchRegex:                `^gpt-`,
			AutoGroup:                 model.AutoGroupTypeExact,
			ScheduleEnabled:           true,
			ScheduleStart:             "09:00",
			ScheduleEnd:               "17:00",
			ScheduleDays:              []int{1, 5},
			ScheduleTimezone:          "Asia/Shanghai",
		},
		StatsMetrics: model.StatsMetrics{
			InputToken: 111, OutputToken: 222, InputCost: 1.25, OutputCost: 2.5,
			WaitTime: 333, RequestSuccess: 4, RequestFailed: 5,
		},
	}
	mustCreateBackupRow(t, &channel)
	mustUpdateBackupColumns(t, &model.Channel{}, 10, map[string]any{"enabled": false})

	disabledKey := model.ChannelKey{
		ID: 20, ChannelID: 10,
		ChannelKeyConfig: model.ChannelKeyConfig{Name: "key-disabled", Key: "sk-disabled-key", Enabled: false},
		StatsMetrics:     model.StatsMetrics{InputToken: 11, OutputToken: 22, RequestSuccess: 1},
	}
	mustCreateBackupRow(t, &disabledKey)
	mustUpdateBackupColumns(t, &model.ChannelKey{}, 20, map[string]any{"enabled": false})

	enabledKey := model.ChannelKey{
		ID: 21, ChannelID: 10,
		ChannelKeyConfig: model.ChannelKeyConfig{Name: "key-enabled", Key: "sk-enabled-key", Enabled: true},
		StatsMetrics:     model.StatsMetrics{InputToken: 33, OutputToken: 44, RequestSuccess: 2},
	}
	mustCreateBackupRow(t, &enabledKey)

	channelModel := model.ChannelModel{
		ID: 30, ChannelID: 10, Name: "gpt-5.4",
		MaxContextTokens: 128000, MaxOutputTokens: 8192, Capabilities: []string{"vision", "tools"},
		StatsMetrics: model.StatsMetrics{InputToken: 55, OutputToken: 66, RequestFailed: 1},
	}
	mustCreateBackupRow(t, &channelModel)

	grant := model.ChannelGrant{
		ID: 40, ChannelModelID: 30, ChannelKeyID: 20,
		Protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIImage,
	}
	mustCreateBackupRow(t, &grant)

	group := model.Group{
		ID:           50,
		Name:         "group-main",
		MatchRegex:   `^gpt-5\.4(-pro)?$`,
		Mode:         model.GroupModeFailover,
		ActiveItemID: 60,
		RelayConfig: model.GroupRelayConfig{
			MemberMaxAttempts:                     3,
			MemberRetryIntervalSeconds:            4,
			MemberNonStreamResponseTimeoutSeconds: 150,
			MemberStreamFirstEventTimeoutSeconds:  40,
			MemberCooldownSeconds:                 70,
			MemberAffinitySeconds:                 200,
		},
	}
	mustCreateBackupRow(t, &group)
	mustCreateBackupRow(t, &model.GroupItem{ID: 60, GroupID: 50, ChannelGrantID: 40, Priority: 1})

	mustCreateBackupRow(t, &model.LLMInfo{
		Name: "gpt-5.4",
		LLMPrice: model.LLMPrice{
			Input: 1.25, Output: 5.5, CacheRead: 0.25, CacheWrite: 0.5,
		},
	})

	apiKey := model.APIKey{
		ID: 70, Name: "key-main", APIKey: "sk-client-token", Enabled: false,
		ExpireAt: 1893456000, MaxCost: 100,
		SupportedModels: []string{"group-main", "gpt-5.4"},
	}
	mustCreateBackupRow(t, &apiKey)
	mustUpdateBackupColumns(t, &model.APIKey{}, 70, map[string]any{"enabled": false})

	// 清理 InitDB 迁移写入的默认设置, 换成固定测试数据。
	if err := dbpkg.GetDB().Where("key <> ?", "").Delete(&model.Setting{}).Error; err != nil {
		t.Fatalf("clear settings failed: %v", err)
	}
	settings := []model.Setting{
		{Key: model.SettingKeyLogRetentionDays, Value: "14"},
		{Key: model.SettingKeyProxyURL, Value: ""},
		{Key: model.SettingKeyModelFilter, Value: `^gpt-5`},
	}
	mustCreateBackupRow(t, &settings)

	mustCreateBackupRow(t, &model.StatsTotal{
		ID: 1,
		StatsMetrics: model.StatsMetrics{
			InputToken: 1000, OutputToken: 2000, InputCost: 1.5, OutputCost: 2.5,
			WaitTime: 3000, RequestSuccess: 4, RequestFailed: 1,
		},
	})
	mustCreateBackupRow(t, &model.StatsDaily{
		Date: "20261220",
		StatsMetrics: model.StatsMetrics{
			InputToken: 100, OutputToken: 200, InputCost: 0.15, OutputCost: 0.25,
			WaitTime: 300, RequestSuccess: 2, RequestFailed: 1,
		},
	})
	mustCreateBackupRow(t, &model.StatsHourly{
		Hour: 13, Date: "20261220",
		StatsMetrics: model.StatsMetrics{
			InputToken: 10, OutputToken: 20, InputCost: 0.015, OutputCost: 0.025,
			WaitTime: 30, RequestSuccess: 1,
		},
	})
	mustCreateBackupRow(t, &model.StatsAPIKey{
		APIKeyID: 70,
		StatsMetrics: model.StatsMetrics{
			InputToken: 100, OutputToken: 200, InputCost: 0.15, OutputCost: 0.25,
			WaitTime: 300, RequestSuccess: 2,
		},
	})

	// 站点与账号等新表。
	externalURL := "https://legacy.example.com/checkin/"
	legacySite := model.Site{
		ID:   100,
		Name: "legacy-site",
		// 旧平台值, 导入时应归一为 api 并补齐默认路由类型。
		Platform:           model.SitePlatform("openai"),
		BaseURL:            "https://legacy.example.com/",
		Enabled:            false,
		ExternalCheckinURL: &externalURL,
		IsPinned:           true,
		SortOrder:          3,
		GlobalWeight:       2.5,
		CustomHeader:       []model.CustomHeader{{HeaderKey: "X-Site", HeaderValue: "1"}},
		RouteBaseURLs: []model.SiteRouteBaseURL{{
			RouteType: model.SiteModelRouteTypeAnthropic,
			BaseURL:   "https://legacy.example.com/anthropic/",
		}},
		Tags: []string{"tag1", "tag2"},
	}
	mustCreateBackupRow(t, &legacySite)
	mustUpdateBackupColumns(t, &model.Site{}, 100, map[string]any{"enabled": false})

	modernSite := model.Site{
		ID: 101, Name: "modern-site", Platform: model.SitePlatformNewAPI,
		BaseURL: "https://modern.example.com", Enabled: true, GlobalWeight: 1,
	}
	mustCreateBackupRow(t, &modernSite)

	lastSyncAt := time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC)
	lastCheckinAt := time.Date(2026, 12, 19, 4, 5, 6, 0, time.UTC)
	nextCheckinAt := time.Date(2026, 12, 21, 4, 5, 6, 0, time.UTC)
	account := model.SiteAccount{
		ID:                         200,
		SiteID:                     100,
		Name:                       "main-account",
		CredentialType:             model.SiteCredentialTypeAccessToken,
		AccessToken:                "access-token-value",
		RefreshToken:               "refresh-token-value",
		TokenExpiresAt:             1893456000000,
		PlatformUserID:             ptrInt(42),
		Enabled:                    false,
		AutoSync:                   false,
		AutoCheckin:                false,
		RandomCheckin:              true,
		CheckinIntervalHours:       12,
		CheckinRandomWindowMinutes: 0,
		Balance:                    12.5,
		BalanceUsed:                3.25,
		TodayIncome:                0.75,
		NextAutoCheckinAt:          &nextCheckinAt,
		LastSyncAt:                 &lastSyncAt,
		LastCheckinAt:              &lastCheckinAt,
		LastSyncStatus:             model.SiteExecutionStatusSuccess,
		LastCheckinStatus:          model.SiteExecutionStatusFailed,
		LastSyncMessage:            "synced",
		LastCheckinMessage:         "checkin failed",
	}
	mustCreateBackupRow(t, &account)
	mustUpdateBackupColumns(t, &model.SiteAccount{}, 200, map[string]any{
		"enabled":                       false,
		"auto_sync":                     false,
		"auto_checkin":                  false,
		"checkin_random_window_minutes": 0,
	})

	readyToken := model.SiteToken{
		ID: 300, SiteAccountID: 200, Name: "ready-token", Token: "sk-test-ready-token",
		ValueStatus: model.SiteTokenValueStatusReady, GroupKey: "default", GroupName: "default",
		Enabled: false, Source: "manual", IsDefault: true,
	}
	mustCreateBackupRow(t, &readyToken)
	mustUpdateBackupColumns(t, &model.SiteToken{}, 300, map[string]any{"enabled": false})

	maskedToken := model.SiteToken{
		ID: 301, SiteAccountID: 200, Name: "masked-token", Token: "sk-****abcd",
		ValueStatus: model.SiteTokenValueStatusMaskedPending, GroupKey: "default", GroupName: "default",
		Enabled: true, Source: "sync",
	}
	mustCreateBackupRow(t, &maskedToken)

	suspendedAt := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	lastModelSync := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	lastModelSyncSuccess := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	userGroup := model.SiteUserGroup{
		ID: 400, SiteAccountID: 200, GroupKey: "default", Name: "default",
		ProjectionDisabled: false, ProjectionSuspended: true,
		ProjectionSuspendReason: "missing key", ProjectionSuspendedAt: &suspendedAt,
		ModelSyncStatus:  model.SiteGroupModelSyncStatusMissingKey,
		ModelSyncMessage: "missing key", ModelSyncAuthoritative: true,
		ModelSyncModelCount: 5, LastModelSyncAt: &lastModelSync,
		LastModelSyncSuccessAt: &lastModelSyncSuccess, ModelSyncFailureCount: 2,
	}
	mustCreateBackupRow(t, &userGroup)

	routeUpdatedAt := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	siteModel := model.SiteModel{
		ID: 500, SiteAccountID: 200, GroupKey: "default", ModelName: "claude-sonnet-4-5",
		Source: "sync", RouteType: model.SiteModelRouteTypeAnthropic,
		RouteSource: model.SiteModelRouteSourceManualOverride, ManualOverride: true,
		RouteRawPayload: `{"route":"anthropic"}`, RouteUpdatedAt: &routeUpdatedAt, Disabled: true,
	}
	mustCreateBackupRow(t, &siteModel)

	binding := model.SiteChannelBinding{
		ID: 600, SiteID: 100, SiteAccountID: 200, SiteUserGroupID: ptrInt(400),
		GroupKey: "default::anthropic", ChannelID: 10,
	}
	mustCreateBackupRow(t, &binding)

	mustCreateBackupRow(t, &model.StatsSiteModelHourly{
		Hour: 2026122013, SiteAccountID: 200, GroupKey: "default",
		ModelName: "claude-sonnet-4-5", Date: "20261220", LastRequestAt: 1893456000,
		StatsMetrics: model.StatsMetrics{InputToken: 77, OutputToken: 88, RequestSuccess: 3, RequestFailed: 1},
	})

	started := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	logs := []model.RequestLog{
		{
			ID: 700, RequestID: 1, Status: "success", StartedAt: started,
			Duration: int64(150 * time.Millisecond), FirstTokenDuration: int64(30 * time.Millisecond),
			Model: "group-main", ClientReasoningEffort: "high", ReasoningEffort: "low",
			Protocol: 2, GroupID: 50, APIKeyID: 70, APIKeyName: "key-main",
			PromptTokens: 100, CompletionTokens: 20, CachedTokens: 5, WriteCachedTokens: 2,
			Cost: 0.123, OutputChars: 10, Round: 1,
			ChannelID: 10, ChannelName: "chan-main", KeyName: "key-disabled",
			TargetChannelKey: "chan-main · key-disabled", TargetModel: "gpt-5.4", TargetProtocol: 2,
			Cleared: false, Error: "",
			RequestBody:  model.TextBody(`{"input":"hello"}`),
			ResponseBody: model.TextBody(`{"output":"world"}`),
		},
		{
			ID: 701, RequestID: 2, Status: "failed", StartedAt: started.Add(time.Second),
			Duration: int64(200 * time.Millisecond), Model: "group-main",
			Protocol: 2, GroupID: 50, APIKeyID: 70, APIKeyName: "key-main",
			PromptTokens: 5, CompletionTokens: 0, Cost: 0.001,
			ChannelID: 10, ChannelName: "chan-main", KeyName: "key-enabled",
			TargetChannelKey: "chan-main · key-enabled", TargetModel: "gpt-5.4", TargetProtocol: 2,
			Cleared: true, Error: "upstream failed",
			RequestBody: model.TextBody(`{"input":"second"}`),
		},
	}
	if err := dbpkg.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed request logs failed: %v", err)
	}
}

func TestDBExportImportV6Roundtrip(t *testing.T) {
	ctx := setupBackupTestDB(t)
	seedBackupRoundtripFixture(t)

	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{IncludeLogs: true, IncludeStats: true})
	if err != nil {
		t.Fatalf("DBExportAllWithOptions failed: %v", err)
	}
	if dump.Version != 6 || !dump.IncludeLogs || !dump.IncludeStats || dump.ExportedAt.IsZero() {
		t.Fatalf("unexpected dump metadata: version=%d logs=%v stats=%v exported=%v",
			dump.Version, dump.IncludeLogs, dump.IncludeStats, dump.ExportedAt)
	}
	if len(dump.Channels) != 1 || len(dump.ChannelKeys) != 2 || len(dump.ChannelModels) != 1 || len(dump.ChannelGrants) != 1 {
		t.Fatalf("unexpected official channel rows: %d/%d/%d/%d",
			len(dump.Channels), len(dump.ChannelKeys), len(dump.ChannelModels), len(dump.ChannelGrants))
	}
	if len(dump.Groups) != 1 || len(dump.GroupItems) != 1 || len(dump.LLMInfos) != 1 || len(dump.APIKeys) != 1 {
		t.Fatalf("unexpected official config rows: %d/%d/%d/%d",
			len(dump.Groups), len(dump.GroupItems), len(dump.LLMInfos), len(dump.APIKeys))
	}
	if len(dump.Settings) != 3 || len(dump.Sites) != 2 || len(dump.SiteAccounts) != 1 ||
		len(dump.SiteTokens) != 2 || len(dump.SiteUserGroups) != 1 || len(dump.SiteModels) != 1 ||
		len(dump.SiteChannelBindings) != 1 {
		t.Fatalf("unexpected site rows: settings=%d sites=%d accounts=%d tokens=%d groups=%d models=%d bindings=%d",
			len(dump.Settings), len(dump.Sites), len(dump.SiteAccounts), len(dump.SiteTokens),
			len(dump.SiteUserGroups), len(dump.SiteModels), len(dump.SiteChannelBindings))
	}
	if len(dump.StatsTotal) != 1 || len(dump.StatsDaily) != 1 || len(dump.StatsHourly) != 1 ||
		len(dump.StatsAPIKey) != 1 || len(dump.StatsSiteModelHourly) != 1 || len(dump.RequestLogs) != 2 {
		t.Fatalf("unexpected stats/log rows: total=%d daily=%d hourly=%d apikey=%d sitehourly=%d logs=%d",
			len(dump.StatsTotal), len(dump.StatsDaily), len(dump.StatsHourly), len(dump.StatsAPIKey),
			len(dump.StatsSiteModelHourly), len(dump.RequestLogs))
	}

	// 走一遍 JSON 编解码, 模拟实际备份文件导入。
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal dump failed: %v", err)
	}
	var payload model.DBDump
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal dump failed: %v", err)
	}

	// 切换到全新数据库, 验证 v6 数据可完整恢复。
	openFreshBackupTestDB(t)
	res, err := DBImportIncremental(ctx, &payload)
	if err != nil {
		t.Fatalf("DBImportIncremental failed: %v", err)
	}

	expectedAffected := map[string]int64{
		"channels": 1, "channel_keys": 2, "channel_models": 1, "channel_grants": 1,
		"groups": 1, "group_items": 1, "llm_infos": 1, "api_keys": 1, "settings": 3,
		"sites": 2, "site_accounts": 1, "site_tokens": 2, "site_user_groups": 1,
		"site_models": 1, "site_channel_bindings": 1,
		"stats_total": 1, "stats_daily": 1, "stats_hourly": 1, "stats_api_key": 1,
		"stats_site_model_hourly": 1, "request_logs": 2,
	}
	for table, want := range expectedAffected {
		got, ok := res.RowsAffected[table]
		if !ok {
			t.Fatalf("rows_affected missing table %q: %+v", table, res.RowsAffected)
		}
		if got != want {
			t.Fatalf("rows_affected[%s] = %d, want %d", table, got, want)
		}
	}

	conn := dbpkg.GetDB()

	var channel model.Channel
	if err := conn.First(&channel, 10).Error; err != nil {
		t.Fatalf("load channel failed: %v", err)
	}
	if channel.Name != "chan-main" || channel.Enabled || channel.AutoGroup != model.AutoGroupTypeExact ||
		channel.MatchRegex != `^gpt-` || channel.OpenAIImageGenerationPath != "/custom/images/generations" ||
		channel.OpenAIImageEditPath != "/custom/images/edits" || channel.OpenAIImageVariationPath != "/custom/images/variations" ||
		channel.ParamOverride != `{"temperature":0.5}` || channel.ChannelProxy != "socks5h://proxy.example.com:1080" ||
		channel.WSMode != model.ChannelWSModeOff ||
		len(channel.CustomHeader) != 1 || channel.CustomHeader[0].HeaderKey != "X-Test" ||
		!channel.ScheduleEnabled || channel.ScheduleStart != "09:00" || channel.ScheduleEnd != "17:00" ||
		channel.ScheduleTimezone != "Asia/Shanghai" || len(channel.ScheduleDays) != 2 ||
		channel.ScheduleDays[0] != 1 || channel.ScheduleDays[1] != 5 {
		t.Fatalf("channel roundtrip mismatch: %+v", channel)
	}
	if channel.InputToken != 111 || channel.OutputToken != 222 || channel.RequestFailed != 5 {
		t.Fatalf("channel stats roundtrip mismatch: %+v", channel.StatsMetrics)
	}

	var disabledKey, enabledKey model.ChannelKey
	if err := conn.Where("name = ?", "key-disabled").First(&disabledKey).Error; err != nil {
		t.Fatalf("load disabled key failed: %v", err)
	}
	if disabledKey.Enabled || disabledKey.ChannelID != 10 || disabledKey.InputToken != 11 {
		t.Fatalf("disabled channel key roundtrip mismatch: %+v", disabledKey)
	}
	if err := conn.Where("name = ?", "key-enabled").First(&enabledKey).Error; err != nil {
		t.Fatalf("load enabled key failed: %v", err)
	}
	if !enabledKey.Enabled || enabledKey.OutputToken != 44 {
		t.Fatalf("enabled channel key roundtrip mismatch: %+v", enabledKey)
	}

	var grant model.ChannelGrant
	if err := conn.First(&grant, 40).Error; err != nil {
		t.Fatalf("load grant failed: %v", err)
	}
	if grant.Protocols != model.ProtocolOpenAIChatCompletion|model.ProtocolOpenAIImage {
		t.Fatalf("grant protocols = %d", grant.Protocols)
	}

	var channelModel model.ChannelModel
	if err := conn.First(&channelModel, 30).Error; err != nil {
		t.Fatalf("load channel model failed: %v", err)
	}
	if channelModel.Name != "gpt-5.4" || channelModel.MaxContextTokens != 128000 ||
		channelModel.MaxOutputTokens != 8192 || len(channelModel.Capabilities) != 2 ||
		channelModel.Capabilities[0] != "vision" || channelModel.Capabilities[1] != "tools" ||
		channelModel.InputToken != 55 || channelModel.RequestFailed != 1 {
		t.Fatalf("channel model roundtrip mismatch: %+v", channelModel)
	}

	var group model.Group
	if err := conn.First(&group, 50).Error; err != nil {
		t.Fatalf("load group failed: %v", err)
	}
	if group.Name != "group-main" || group.MatchRegex != `^gpt-5\.4(-pro)?$` || group.Mode != model.GroupModeFailover ||
		group.ActiveItemID != 60 || group.RelayConfig.MemberMaxAttempts != 3 || group.RelayConfig.MemberAffinitySeconds != 200 {
		t.Fatalf("group roundtrip mismatch: %+v", group)
	}
	var groupItem model.GroupItem
	if err := conn.First(&groupItem, 60).Error; err != nil {
		t.Fatalf("load group item failed: %v", err)
	}
	if groupItem.GroupID != 50 || groupItem.ChannelGrantID != 40 || groupItem.Priority != 1 {
		t.Fatalf("group item roundtrip mismatch: %+v", groupItem)
	}

	var llm model.LLMInfo
	if err := conn.First(&llm, "name = ?", "gpt-5.4").Error; err != nil {
		t.Fatalf("load llm info failed: %v", err)
	}
	if llm.Input != 1.25 || llm.Output != 5.5 || llm.CacheRead != 0.25 || llm.CacheWrite != 0.5 {
		t.Fatalf("llm price roundtrip mismatch: %+v", llm)
	}

	var apiKey model.APIKey
	if err := conn.First(&apiKey, 70).Error; err != nil {
		t.Fatalf("load api key failed: %v", err)
	}
	if apiKey.Enabled || apiKey.APIKey != "sk-client-token" || len(apiKey.SupportedModels) != 2 || apiKey.SupportedModels[0] != "group-main" {
		t.Fatalf("api key roundtrip mismatch: %+v", apiKey)
	}

	var settings []model.Setting
	if err := conn.Find(&settings).Error; err != nil {
		t.Fatalf("load settings failed: %v", err)
	}
	settingValues := make(map[model.SettingKey]string, len(settings))
	for _, setting := range settings {
		settingValues[setting.Key] = setting.Value
	}
	if settingValues[model.SettingKeyLogRetentionDays] != "14" || settingValues[model.SettingKeyModelFilter] != `^gpt-5` {
		t.Fatalf("settings roundtrip mismatch: %+v", settingValues)
	}

	// 站点归一化与字段保留。
	var legacySite model.Site
	if err := conn.Where("name = ?", "legacy-site").First(&legacySite).Error; err != nil {
		t.Fatalf("load legacy site failed: %v", err)
	}
	if legacySite.Platform != model.SitePlatformAPI || legacySite.DefaultRouteType != model.SiteModelRouteTypeOpenAIChat {
		t.Fatalf("legacy site platform normalization mismatch: platform=%q default_route=%q", legacySite.Platform, legacySite.DefaultRouteType)
	}
	if legacySite.BaseURL != "https://legacy.example.com" || legacySite.Enabled || !legacySite.IsPinned ||
		legacySite.SortOrder != 3 || legacySite.GlobalWeight != 2.5 || len(legacySite.Tags) != 2 ||
		legacySite.ExternalCheckinURL == nil || *legacySite.ExternalCheckinURL != "https://legacy.example.com/checkin" ||
		len(legacySite.RouteBaseURLs) != 1 || legacySite.RouteBaseURLs[0].BaseURL != "https://legacy.example.com/anthropic" ||
		len(legacySite.CustomHeader) != 1 {
		t.Fatalf("legacy site roundtrip mismatch: %+v", legacySite)
	}
	var modernSite model.Site
	if err := conn.Where("name = ?", "modern-site").First(&modernSite).Error; err != nil {
		t.Fatalf("load modern site failed: %v", err)
	}
	if modernSite.Platform != model.SitePlatformNewAPI || !modernSite.Enabled {
		t.Fatalf("modern site roundtrip mismatch: %+v", modernSite)
	}

	var account model.SiteAccount
	if err := conn.Where("name = ?", "main-account").First(&account).Error; err != nil {
		t.Fatalf("load site account failed: %v", err)
	}
	if account.SiteID != legacySite.ID || account.Enabled || account.AutoSync || account.AutoCheckin || !account.RandomCheckin ||
		account.CheckinIntervalHours != 12 || account.CheckinRandomWindowMinutes != 0 ||
		account.TokenExpiresAt != 1893456000000 || account.PlatformUserID == nil || *account.PlatformUserID != 42 ||
		account.CredentialType != model.SiteCredentialTypeAccessToken || account.AccessToken != "access-token-value" ||
		account.LastSyncStatus != model.SiteExecutionStatusSuccess || account.LastCheckinStatus != model.SiteExecutionStatusFailed ||
		account.Balance != 12.5 || account.LastSyncAt == nil || account.LastSyncAt.Unix() != lastSyncUnix() {
		t.Fatalf("site account roundtrip mismatch: %+v", account)
	}

	var readyToken, maskedToken model.SiteToken
	if err := conn.Where("token = ?", "sk-test-ready-token").First(&readyToken).Error; err != nil {
		t.Fatalf("load ready token failed: %v", err)
	}
	if readyToken.SiteAccountID != account.ID || readyToken.Enabled || readyToken.ValueStatus != model.SiteTokenValueStatusReady ||
		!readyToken.IsDefault || readyToken.GroupKey != "default" {
		t.Fatalf("ready token roundtrip mismatch: %+v", readyToken)
	}
	if err := conn.Where("token = ?", "sk-****abcd").First(&maskedToken).Error; err != nil {
		t.Fatalf("load masked token failed: %v", err)
	}
	if maskedToken.SiteAccountID != account.ID || !maskedToken.Enabled || maskedToken.ValueStatus != model.SiteTokenValueStatusMaskedPending {
		t.Fatalf("masked token roundtrip mismatch: %+v", maskedToken)
	}

	var userGroup model.SiteUserGroup
	if err := conn.Where("site_account_id = ? AND group_key = ?", account.ID, "default").First(&userGroup).Error; err != nil {
		t.Fatalf("load site user group failed: %v", err)
	}
	if !userGroup.ProjectionSuspended || userGroup.ProjectionSuspendReason != "missing key" ||
		userGroup.ModelSyncStatus != model.SiteGroupModelSyncStatusMissingKey || userGroup.ModelSyncModelCount != 5 ||
		userGroup.ModelSyncFailureCount != 2 || userGroup.ProjectionSuspendedAt == nil || !userGroup.ModelSyncAuthoritative {
		t.Fatalf("site user group roundtrip mismatch: %+v", userGroup)
	}

	var siteModel model.SiteModel
	if err := conn.Where("site_account_id = ? AND model_name = ?", account.ID, "claude-sonnet-4-5").First(&siteModel).Error; err != nil {
		t.Fatalf("load site model failed: %v", err)
	}
	if siteModel.RouteType != model.SiteModelRouteTypeAnthropic || siteModel.RouteSource != model.SiteModelRouteSourceManualOverride ||
		!siteModel.ManualOverride || !siteModel.Disabled || siteModel.RouteRawPayload != `{"route":"anthropic"}` ||
		siteModel.RouteUpdatedAt == nil {
		t.Fatalf("site model roundtrip mismatch: %+v", siteModel)
	}

	var binding model.SiteChannelBinding
	if err := conn.Where("group_key = ?", "default::anthropic").First(&binding).Error; err != nil {
		t.Fatalf("load site binding failed: %v", err)
	}
	if binding.SiteID != legacySite.ID || binding.SiteAccountID != account.ID ||
		binding.SiteUserGroupID == nil || *binding.SiteUserGroupID != userGroup.ID || binding.ChannelID != 10 {
		t.Fatalf("site binding roundtrip mismatch: %+v", binding)
	}

	var statsTotal model.StatsTotal
	if err := conn.First(&statsTotal, 1).Error; err != nil {
		t.Fatalf("load stats total failed: %v", err)
	}
	if statsTotal.InputToken != 1000 || statsTotal.OutputToken != 2000 {
		t.Fatalf("stats total roundtrip mismatch: %+v", statsTotal)
	}
	var statsDaily model.StatsDaily
	if err := conn.First(&statsDaily, "date = ?", "20261220").Error; err != nil {
		t.Fatalf("load stats daily failed: %v", err)
	}
	if statsDaily.InputToken != 100 || statsDaily.RequestFailed != 1 {
		t.Fatalf("stats daily roundtrip mismatch: %+v", statsDaily)
	}
	var siteHourly model.StatsSiteModelHourly
	if err := conn.Where("hour = ? AND site_account_id = ? AND group_key = ? AND model_name = ?",
		2026122013, account.ID, "default", "claude-sonnet-4-5").First(&siteHourly).Error; err != nil {
		t.Fatalf("load site hourly stats failed: %v", err)
	}
	if siteHourly.InputToken != 77 || siteHourly.OutputToken != 88 || siteHourly.LastRequestAt != 1893456000 {
		t.Fatalf("site hourly stats roundtrip mismatch: %+v", siteHourly)
	}

	// 日志: JSON 标签隐藏正文/清空标记, 往返后保留主键与指标字段。
	var logs []model.RequestLog
	if err := conn.Order("id ASC").Find(&logs).Error; err != nil {
		t.Fatalf("load request logs failed: %v", err)
	}
	if len(logs) != 2 || logs[0].ID != 700 || logs[1].ID != 701 {
		t.Fatalf("request logs ids mismatch: %+v", logs)
	}
	if logs[0].Status != "success" || logs[0].Model != "group-main" || logs[0].Cost != 0.123 ||
		logs[0].PromptTokens != 100 || logs[0].ReasoningEffort != "low" || logs[0].TargetModel != "gpt-5.4" ||
		logs[0].TargetChannelKey != "chan-main · key-disabled" {
		t.Fatalf("request log roundtrip mismatch: %+v", logs[0])
	}
	if logs[0].RequestBody != "" || logs[0].ResponseBody != "" || logs[1].Cleared {
		t.Fatalf("JSON dump unexpectedly preserved hidden log fields: %+v %+v", logs[0], logs[1])
	}
	// 导入显式主键后 SQLite 自增序列应继续向后分配, 不与应用已有主键冲突。
	newLog := model.RequestLog{RequestID: 99, Status: "success", StartedAt: time.Now().UTC(), Model: "group-main"}
	if err := conn.Create(&newLog).Error; err != nil {
		t.Fatalf("create new request log after import failed: %v", err)
	}
	if newLog.ID <= 701 {
		t.Fatalf("new request log id = %d, want > 701", newLog.ID)
	}
}

func lastSyncUnix() int64 {
	return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC).Unix()
}

func TestDBImportV5CompatibilityAndUnsupportedVersion(t *testing.T) {
	ctx := setupBackupTestDB(t)

	v5JSON := `{
  "version": 5,
  "exported_at": "2026-01-02T03:04:05Z",
  "channels": [{
    "id": 1,
    "name": "v5-channel",
    "dialect": "generic",
    "enabled": true,
    "base_url": "https://v5.example.com",
    "custom_header": [],
    "auto_group": 1
  }],
  "channel_keys": [{"id": 1, "channel_id": 1, "name": "v5-key", "key": "sk-v5-key", "enabled": true}],
  "channel_models": [{"id": 1, "channel_id": 1, "name": "gpt-4o-mini"}],
  "channel_grants": [{"id": 1, "channel_model_id": 1, "channel_key_id": 1, "protocols": 2}],
  "groups": [{
    "id": 1,
    "name": "v5-group",
    "match_regex": "^gpt-4o",
    "mode": "manual",
    "active_item_id": 0,
    "relay_config": {
      "member_max_attempts": 2,
      "member_retry_interval_seconds": 3,
      "member_non_stream_response_timeout_seconds": 120,
      "member_stream_first_event_timeout_seconds": 30,
      "member_cooldown_seconds": 60,
      "member_affinity_seconds": 300
    },
    "items": null
  }],
  "group_items": [{"id": 1, "group_id": 1, "channel_grant_id": 1, "priority": 1}],
  "llm_infos": [{"name": "gpt-4o-mini", "input": 0.15, "output": 0.6, "cache_read": 0.075, "cache_write": 0.1}],
  "api_keys": [{"id": 1, "name": "v5-client", "api_key": "sk-v5-client", "enabled": true, "supported_models": ["v5-group"]}],
  "settings": [{"key": "log_retention_days", "value": "9"}],
  "stats_total": [{"ID": 1, "input_token": 10, "output_token": 20, "input_cost": 0.1, "output_cost": 0.2, "wait_time": 300, "request_success": 2, "request_failed": 1}],
  "stats_daily": [{"date": "20260101", "input_token": 10, "output_token": 20, "input_cost": 0.1, "output_cost": 0.2, "wait_time": 300, "request_success": 2, "request_failed": 1}],
  "stats_hourly": [{"hour": 5, "date": "20260101", "input_token": 10, "output_token": 20, "input_cost": 0.1, "output_cost": 0.2, "wait_time": 300, "request_success": 2, "request_failed": 1}],
  "stats_api_key": [{"api_key_id": 1, "input_token": 10, "output_token": 20, "input_cost": 0.1, "output_cost": 0.2, "wait_time": 300, "request_success": 2, "request_failed": 1}]
}`
	var dump model.DBDump
	if err := json.Unmarshal([]byte(v5JSON), &dump); err != nil {
		t.Fatalf("unmarshal v5 dump failed: %v", err)
	}
	res, err := DBImportIncremental(ctx, &dump)
	if err != nil {
		t.Fatalf("import v5 dump failed: %v", err)
	}
	if len(dump.Sites) != 0 || len(dump.RequestLogs) != 0 || len(dump.StatsSiteModelHourly) != 0 {
		t.Fatalf("v5 dump should default new tables to empty: %+v", dump)
	}
	for _, table := range []string{"sites", "site_accounts", "site_tokens", "site_user_groups", "site_models",
		"site_channel_bindings", "stats_site_model_hourly", "request_logs"} {
		if got, ok := res.RowsAffected[table]; !ok || got != 0 {
			t.Fatalf("rows_affected[%s] = %d (ok=%v), want 0", table, got, ok)
		}
	}

	conn := dbpkg.GetDB()
	var channel model.Channel
	if err := conn.First(&channel, 1).Error; err != nil {
		t.Fatalf("load v5 channel failed: %v", err)
	}
	if channel.Name != "v5-channel" || channel.OpenAIChatCompletionPath != "/v1/chat/completions" ||
		channel.OpenAIImageGenerationPath != "/v1/images/generations" || channel.AutoGroup != model.AutoGroupTypeFuzzy {
		t.Fatalf("v5 channel mismatch: %+v", channel)
	}
	var group model.Group
	if err := conn.First(&group, 1).Error; err != nil {
		t.Fatalf("load v5 group failed: %v", err)
	}
	if group.MatchRegex != "^gpt-4o" || group.Mode != model.GroupModeManual {
		t.Fatalf("v5 group mismatch: %+v", group)
	}
	var llm model.LLMInfo
	if err := conn.First(&llm, "name = ?", "gpt-4o-mini").Error; err != nil {
		t.Fatalf("load v5 llm info failed: %v", err)
	}
	var v5ChannelModel model.ChannelModel
	if err := conn.First(&v5ChannelModel, 1).Error; err != nil {
		t.Fatalf("load v5 channel model failed: %v", err)
	}
	if v5ChannelModel.Name != "gpt-4o-mini" || v5ChannelModel.MaxContextTokens != 0 ||
		v5ChannelModel.MaxOutputTokens != 0 || len(v5ChannelModel.Capabilities) != 0 {
		t.Fatalf("v5 channel model metadata should default to zero: %+v", v5ChannelModel)
	}
	if llm.Input != 0.15 || llm.Output != 0.6 || llm.CacheRead != 0.075 || llm.CacheWrite != 0.1 {
		t.Fatalf("v5 llm prices mismatch: %+v", llm)
	}
	var statsTotal model.StatsTotal
	if err := conn.First(&statsTotal, 1).Error; err != nil {
		t.Fatalf("load v5 stats total failed: %v", err)
	}
	if statsTotal.InputToken != 10 || statsTotal.RequestFailed != 1 {
		t.Fatalf("v5 stats total mismatch: %+v", statsTotal)
	}
	var setting model.Setting
	if err := conn.Where("key = ?", model.SettingKeyLogRetentionDays).First(&setting).Error; err != nil {
		t.Fatalf("load v5 setting failed: %v", err)
	}
	if setting.Value != "9" {
		t.Fatalf("v5 setting value = %q", setting.Value)
	}

	// 不支持的版本必须拒绝且不修改数据库。
	beforeChannels := int64(0)
	if err := conn.Model(&model.Channel{}).Count(&beforeChannels).Error; err != nil {
		t.Fatalf("count channels failed: %v", err)
	}
	for _, version := range []int{4, 7} {
		bad := &model.DBDump{
			Version: version,
			Channels: []model.Channel{{
				ID:            99,
				ChannelConfig: model.ChannelConfig{Name: "should-not-insert", Dialect: model.DialectGeneric, Enabled: true, BaseURL: "https://bad.example.com"},
			}},
		}
		if _, err := DBImportIncremental(ctx, bad); err == nil || !strings.Contains(err.Error(), "unsupported dump version") {
			t.Fatalf("version %d import error = %v, want unsupported dump version", version, err)
		}
	}
	afterChannels := int64(0)
	if err := conn.Model(&model.Channel{}).Count(&afterChannels).Error; err != nil {
		t.Fatalf("count channels failed: %v", err)
	}
	if afterChannels != beforeChannels {
		t.Fatalf("unsupported version changed channels: %d -> %d", beforeChannels, afterChannels)
	}
}

func TestDBImportValidationAndRollback(t *testing.T) {
	ctx := setupBackupTestDB(t)
	conn := dbpkg.GetDB()

	// 渠道配置校验失败: 在事务前拒绝, 数据库保持不变。
	invalidChannel := &model.DBDump{
		Version: 6,
		Channels: []model.Channel{{
			ID: 1,
			ChannelConfig: model.ChannelConfig{
				Name: "bad-channel", Dialect: model.DialectGeneric, Enabled: true, BaseURL: "   ",
			},
		}},
	}
	if _, err := DBImportIncremental(ctx, invalidChannel); err == nil || !strings.Contains(err.Error(), "channel base url is required") {
		t.Fatalf("invalid channel import error = %v", err)
	}
	var count int64
	if err := conn.Model(&model.Channel{}).Count(&count).Error; err != nil {
		t.Fatalf("count channels failed: %v", err)
	}
	if count != 0 {
		t.Fatalf("invalid channel import inserted %d rows", count)
	}

	// 分组模式非法: 同样在事务前拒绝。
	invalidGroup := &model.DBDump{
		Version: 6,
		Groups:  []model.Group{{ID: 1, Name: "bad-group", Mode: model.GroupMode("broken")}},
	}
	if _, err := DBImportIncremental(ctx, invalidGroup); err == nil || !strings.Contains(err.Error(), "invalid group relay mode") {
		t.Fatalf("invalid group import error = %v", err)
	}
	if err := conn.Model(&model.Group{}).Count(&count).Error; err != nil {
		t.Fatalf("count groups failed: %v", err)
	}
	if count != 0 {
		t.Fatalf("invalid group import inserted %d rows", count)
	}

	// 事务中途失败(外键指向不存在的渠道)应回滚此前已插入的渠道与设置。
	rolledBack := &model.DBDump{
		Version: 6,
		Channels: []model.Channel{{
			ID: 1,
			ChannelConfig: model.ChannelConfig{
				Name: "rollback-channel", Dialect: model.DialectGeneric, Enabled: true, BaseURL: "https://rollback.example.com",
			},
		}},
		ChannelKeys: []model.ChannelKey{{
			ID: 1, ChannelID: 99999,
			ChannelKeyConfig: model.ChannelKeyConfig{Name: "orphan-key", Key: "sk-orphan", Enabled: true},
		}},
		Settings: []model.Setting{{Key: model.SettingKeyLogRetentionDays, Value: "77"}},
	}
	if _, err := DBImportIncremental(ctx, rolledBack); err == nil {
		t.Skip("SQLite foreign key enforcement is not active; skipping transactional rollback assertion")
	}
	if err := conn.Model(&model.Channel{}).Count(&count).Error; err != nil {
		t.Fatalf("count channels failed: %v", err)
	}
	if count != 0 {
		t.Fatalf("failed import did not rollback channels: count=%d", count)
	}
	var setting model.Setting
	if err := conn.Where("key = ?", model.SettingKeyLogRetentionDays).First(&setting).Error; err == nil && setting.Value == "77" {
		t.Fatalf("failed import did not rollback setting update")
	}
	var keyCount int64
	if err := conn.Model(&model.ChannelKey{}).Count(&keyCount).Error; err != nil {
		t.Fatalf("count channel keys failed: %v", err)
	}
	if keyCount != 0 {
		t.Fatalf("failed import inserted %d channel keys", keyCount)
	}
}

func seedBackupFlagFixture(t *testing.T, logCount int) {
	t.Helper()
	conn := dbpkg.GetDB()

	mustCreateBackupRow(t, &model.Channel{
		ID: 1,
		ChannelConfig: model.ChannelConfig{
			Name: "flag-channel", Dialect: model.DialectGeneric, Enabled: true,
			BaseURL: "https://flag.example.com", AutoGroup: model.AutoGroupTypeNone,
		},
	})
	mustCreateBackupRow(t, &model.ChannelKey{
		ID: 1, ChannelID: 1,
		ChannelKeyConfig: model.ChannelKeyConfig{Name: "flag-key", Key: "sk-flag-key", Enabled: true},
	})
	mustCreateBackupRow(t, &model.ChannelModel{ID: 1, ChannelID: 1, Name: "gpt-flag"})
	mustCreateBackupRow(t, &model.ChannelGrant{
		ID: 1, ChannelModelID: 1, ChannelKeyID: 1, Protocols: model.ProtocolOpenAIChatCompletion,
	})
	mustCreateBackupRow(t, &model.Group{ID: 1, Name: "flag-group", Mode: model.GroupModeManual})
	mustCreateBackupRow(t, &model.GroupItem{ID: 1, GroupID: 1, ChannelGrantID: 1, Priority: 1})
	mustCreateBackupRow(t, &model.LLMInfo{Name: "gpt-flag", LLMPrice: model.LLMPrice{Input: 1, Output: 2}})
	mustCreateBackupRow(t, &model.APIKey{ID: 1, Name: "flag-client", APIKey: "sk-flag-client", Enabled: true})
	if err := conn.Model(&model.Setting{}).Where("key = ?", model.SettingKeyLogRetentionDays).Update("value", "11").Error; err != nil {
		t.Fatalf("update setting failed: %v", err)
	}

	mustCreateBackupRow(t, &model.Site{
		ID: 1, Name: "flag-site", Platform: model.SitePlatformNewAPI,
		BaseURL: "https://flag.example.com", Enabled: true,
	})
	mustCreateBackupRow(t, &model.SiteAccount{
		ID: 1, SiteID: 1, Name: "flag-account", CredentialType: model.SiteCredentialTypeAPIKey,
		APIKey: "sk-flag-account", Enabled: true,
	})
	mustCreateBackupRow(t, &model.SiteToken{
		ID: 1, SiteAccountID: 1, Token: "sk-flag-token", ValueStatus: model.SiteTokenValueStatusReady,
		GroupKey: "default", GroupName: "default", Enabled: true,
	})
	mustCreateBackupRow(t, &model.SiteUserGroup{
		ID: 1, SiteAccountID: 1, GroupKey: "default", Name: "default",
		ModelSyncStatus: model.SiteGroupModelSyncStatusIdle,
	})
	mustCreateBackupRow(t, &model.SiteModel{
		ID: 1, SiteAccountID: 1, GroupKey: "default", ModelName: "gpt-flag",
		RouteType: model.SiteModelRouteTypeOpenAIChat, RouteSource: model.SiteModelRouteSourceSyncInferred,
	})
	mustCreateBackupRow(t, &model.SiteChannelBinding{
		ID: 1, SiteID: 1, SiteAccountID: 1, GroupKey: "default", ChannelID: 1,
	})

	mustCreateBackupRow(t, &model.StatsTotal{ID: 1, StatsMetrics: model.StatsMetrics{InputToken: 10}})
	mustCreateBackupRow(t, &model.StatsDaily{Date: "20261220", StatsMetrics: model.StatsMetrics{InputToken: 11}})
	mustCreateBackupRow(t, &model.StatsHourly{Hour: 7, Date: "20261220", StatsMetrics: model.StatsMetrics{InputToken: 12}})
	mustCreateBackupRow(t, &model.StatsAPIKey{APIKeyID: 1, StatsMetrics: model.StatsMetrics{InputToken: 13}})
	mustCreateBackupRow(t, &model.StatsSiteModelHourly{
		Hour: 2026122007, SiteAccountID: 1, GroupKey: "default", ModelName: "gpt-flag",
		Date: "20261220", StatsMetrics: model.StatsMetrics{InputToken: 14},
	})

	if logCount > 0 {
		logs := make([]model.RequestLog, 0, logCount)
		base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		for i := 1; i <= logCount; i++ {
			log := model.RequestLog{
				ID: uint64(i), RequestID: uint64(i), Status: "success",
				StartedAt: base.Add(time.Duration(i) * time.Second),
				Model:     "flag-group", APIKeyID: 1, APIKeyName: "flag-client",
				PromptTokens: int64(i), CompletionTokens: int64(i * 2),
				Cost:      0.01 * float64(i),
				ChannelID: 1, ChannelName: "flag-channel", KeyName: "flag-key",
				TargetChannelKey: "flag-channel · flag-key", TargetModel: "gpt-flag", TargetProtocol: 2,
			}
			if i == 1 {
				log.Cleared = true
				log.RequestBody = model.TextBody(`{"prompt":"hi"}`)
				log.ResponseBody = model.TextBody(`{"ok":true}`)
				log.EffectiveRequestBody = model.TextBody(`{"effective":"hi"}`)
				log.EffectiveRequestHeaders = model.TextBody("Authorization: [REDACTED]\n")
				log.EffectiveRequestURL = "https://upstream.example/v1/chat?key=[REDACTED]"
				log.UpstreamResponseBody = model.TextBody(`{"raw":"upstream"}`)
			}
			logs = append(logs, log)
		}
		if err := conn.CreateInBatches(&logs, 200).Error; err != nil {
			t.Fatalf("seed request logs failed: %v", err)
		}
	}
}

func TestDBExportOptionsIncludeFlags(t *testing.T) {
	ctx := setupBackupTestDB(t)
	seedBackupFlagFixture(t, 2)

	// 默认全部关闭: 不导出统计与日志。
	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
	if err != nil {
		t.Fatalf("export default options failed: %v", err)
	}
	if dump.Version != 6 || dump.IncludeLogs || dump.IncludeStats {
		t.Fatalf("unexpected default metadata: version=%d logs=%v stats=%v", dump.Version, dump.IncludeLogs, dump.IncludeStats)
	}
	if len(dump.RequestLogs) != 0 || len(dump.StatsTotal) != 0 || len(dump.StatsDaily) != 0 ||
		len(dump.StatsHourly) != 0 || len(dump.StatsAPIKey) != 0 || len(dump.StatsSiteModelHourly) != 0 {
		t.Fatalf("default export should omit stats and logs")
	}
	if len(dump.Channels) != 1 || len(dump.Sites) != 1 || len(dump.LLMInfos) != 1 || len(dump.Settings) == 0 {
		t.Fatalf("config tables should always be exported")
	}

	// 仅日志。
	dump, err = DBExportAllWithOptions(ctx, DBExportOptions{IncludeLogs: true})
	if err != nil {
		t.Fatalf("export logs only failed: %v", err)
	}
	if !dump.IncludeLogs || dump.IncludeStats || len(dump.RequestLogs) != 2 {
		t.Fatalf("logs-only export mismatch: logs=%v stats=%v logs=%d", dump.IncludeLogs, dump.IncludeStats, len(dump.RequestLogs))
	}
	if len(dump.StatsTotal) != 0 || len(dump.StatsSiteModelHourly) != 0 {
		t.Fatalf("logs-only export should omit stats")
	}
	if !dump.RequestLogs[0].Cleared || string(dump.RequestLogs[0].RequestBody) != `{"prompt":"hi"}` {
		t.Fatalf("in-memory logs export lost cleared/body: %+v", dump.RequestLogs[0])
	}

	// 仅统计。
	dump, err = DBExportAllWithOptions(ctx, DBExportOptions{IncludeStats: true})
	if err != nil {
		t.Fatalf("export stats only failed: %v", err)
	}
	if dump.IncludeLogs || !dump.IncludeStats || len(dump.RequestLogs) != 0 {
		t.Fatalf("stats-only export mismatch: logs=%v stats=%v", dump.IncludeLogs, dump.IncludeStats)
	}
	if len(dump.StatsTotal) != 1 || len(dump.StatsDaily) != 1 || len(dump.StatsHourly) != 1 ||
		len(dump.StatsAPIKey) != 1 || len(dump.StatsSiteModelHourly) != 1 {
		t.Fatalf("stats-only export missing stats: total=%d daily=%d hourly=%d apikey=%d sitehourly=%d",
			len(dump.StatsTotal), len(dump.StatsDaily), len(dump.StatsHourly),
			len(dump.StatsAPIKey), len(dump.StatsSiteModelHourly))
	}

	// 原有 DBExportAll 保持导出全部统计、不导出日志的兼容语义。
	legacyDump, err := DBExportAll(ctx)
	if err != nil {
		t.Fatalf("DBExportAll failed: %v", err)
	}
	if legacyDump.Version != 6 || legacyDump.IncludeLogs || !legacyDump.IncludeStats {
		t.Fatalf("DBExportAll metadata mismatch: version=%d logs=%v stats=%v",
			legacyDump.Version, legacyDump.IncludeLogs, legacyDump.IncludeStats)
	}
	if len(legacyDump.RequestLogs) != 0 || len(legacyDump.StatsTotal) != 1 || len(legacyDump.StatsSiteModelHourly) != 1 {
		t.Fatalf("DBExportAll data mismatch: logs=%d statsTotal=%d siteHourly=%d",
			len(legacyDump.RequestLogs), len(legacyDump.StatsTotal), len(legacyDump.StatsSiteModelHourly))
	}
}

func readZipEntries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader failed: %v", err)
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
		if err := rc.Close(); err != nil {
			t.Fatalf("close zip entry %s failed: %v", file.Name, err)
		}
		entries[file.Name] = buf.Bytes()
	}
	return entries
}

func TestDBExportZipConfigAndNDJSON(t *testing.T) {
	ctx := setupBackupTestDB(t)
	const logCount = 1005 // 超过单批 500 条, 验证跨批流式读取。
	seedBackupFlagFixture(t, logCount)

	var buf bytes.Buffer
	if err := DBExportZip(ctx, &buf, true, true); err != nil {
		t.Fatalf("DBExportZip failed: %v", err)
	}
	entries := readZipEntries(t, buf.Bytes())
	if len(entries) != 2 {
		t.Fatalf("zip entries = %d, want 2", len(entries))
	}
	configRaw, ok := entries["config.json"]
	if !ok {
		t.Fatalf("zip missing config.json")
	}
	ndjsonRaw, ok := entries["request_logs.ndjson"]
	if !ok {
		t.Fatalf("zip missing request_logs.ndjson when includeLogs=true")
	}

	var config model.DBDump
	if err := json.Unmarshal(configRaw, &config); err != nil {
		t.Fatalf("decode config.json failed: %v", err)
	}
	if config.Version != 6 || !config.IncludeLogs || !config.IncludeStats {
		t.Fatalf("config.json metadata mismatch: version=%d logs=%v stats=%v",
			config.Version, config.IncludeLogs, config.IncludeStats)
	}
	if len(config.RequestLogs) != 0 {
		t.Fatalf("config.json must not duplicate request_logs: %d", len(config.RequestLogs))
	}
	if len(config.StatsTotal) != 1 || len(config.StatsDaily) != 1 || len(config.StatsHourly) != 1 ||
		len(config.StatsAPIKey) != 1 || len(config.StatsSiteModelHourly) != 1 {
		t.Fatalf("config.json missing stats when includeStats=true")
	}

	// NDJSON 逐行解析: 行数、顺序、请求日志字段以及正文/清空标记。
	scanner := bufio.NewScanner(bytes.NewReader(ndjsonRaw))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var parsed []model.RequestLog
	lineNo := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		lineNo++
		var row model.RequestLog
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatalf("parse ndjson line %d failed: %v", lineNo, err)
		}
		parsed = append(parsed, row)
		if lineNo == 1 {
			var full struct {
				Cleared                 bool   `json:"cleared"`
				RequestBody             string `json:"request_body"`
				ResponseBody            string `json:"response_body"`
				EffectiveRequestBody    string `json:"effective_request_body"`
				EffectiveRequestHeaders string `json:"effective_request_headers"`
				EffectiveRequestURL     string `json:"effective_request_url"`
				UpstreamResponseBody    string `json:"upstream_response_body"`
			}
			if err := json.Unmarshal(line, &full); err != nil {
				t.Fatalf("parse first ndjson line full fields failed: %v", err)
			}
			if !full.Cleared || full.RequestBody != `{"prompt":"hi"}` || full.ResponseBody != `{"ok":true}` ||
				full.EffectiveRequestBody != `{"effective":"hi"}` ||
				full.EffectiveRequestHeaders != "Authorization: [REDACTED]\n" ||
				full.EffectiveRequestURL != "https://upstream.example/v1/chat?key=[REDACTED]" ||
				full.UpstreamResponseBody != `{"raw":"upstream"}` {
				t.Fatalf("first ndjson row hidden fields mismatch: %+v", full)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan ndjson failed: %v", err)
	}
	if len(parsed) != logCount {
		t.Fatalf("ndjson lines = %d, want %d", len(parsed), logCount)
	}
	for i := range parsed {
		if parsed[i].ID != uint64(i+1) {
			t.Fatalf("ndjson line %d id = %d, want %d", i+1, parsed[i].ID, i+1)
		}
	}
	if parsed[0].Model != "flag-group" || parsed[0].Cost != 0.01 || parsed[0].PromptTokens != 1 {
		t.Fatalf("first ndjson row mismatch: %+v", parsed[0])
	}
	if parsed[logCount-1].ID != logCount || parsed[logCount-1].Cost != 0.01*float64(logCount) {
		t.Fatalf("last ndjson row mismatch: %+v", parsed[logCount-1])
	}

	// includeLogs=false: 只有 config.json, 没有 request_logs.ndjson; 统计也可关闭。
	buf.Reset()
	if err := DBExportZip(ctx, &buf, false, false); err != nil {
		t.Fatalf("DBExportZip without logs/stats failed: %v", err)
	}
	entries = readZipEntries(t, buf.Bytes())
	if len(entries) != 1 {
		t.Fatalf("zip entries without logs = %d, want 1", len(entries))
	}
	if _, ok := entries["config.json"]; !ok {
		t.Fatalf("zip without logs missing config.json")
	}
	if _, ok := entries["request_logs.ndjson"]; ok {
		t.Fatalf("zip without logs should not contain request_logs.ndjson")
	}
	config = model.DBDump{}
	if err := json.Unmarshal(entries["config.json"], &config); err != nil {
		t.Fatalf("decode config.json failed: %v", err)
	}
	if config.IncludeLogs || config.IncludeStats || len(config.RequestLogs) != 0 ||
		len(config.StatsTotal) != 0 || len(config.StatsDaily) != 0 || len(config.StatsHourly) != 0 ||
		len(config.StatsAPIKey) != 0 || len(config.StatsSiteModelHourly) != 0 {
		t.Fatalf("config.json should omit stats/logs when both false: logs=%d total=%d",
			len(config.RequestLogs), len(config.StatsTotal))
	}

	// includeLogs=true, includeStats=false: 日志存在而配置内统计为空。
	buf.Reset()
	if err := DBExportZip(ctx, &buf, true, false); err != nil {
		t.Fatalf("DBExportZip logs only failed: %v", err)
	}
	entries = readZipEntries(t, buf.Bytes())
	if _, ok := entries["request_logs.ndjson"]; !ok {
		t.Fatalf("zip logs only missing request_logs.ndjson")
	}
	config = model.DBDump{}
	if err := json.Unmarshal(entries["config.json"], &config); err != nil {
		t.Fatalf("decode config.json failed: %v", err)
	}
	if !config.IncludeLogs || config.IncludeStats || len(config.StatsTotal) != 0 || len(config.StatsSiteModelHourly) != 0 {
		t.Fatalf("logs-only config stats mismatch: logs=%v stats=%v total=%d",
			config.IncludeLogs, config.IncludeStats, len(config.StatsTotal))
	}
}

type failingWriter struct {
	limit   int
	written int
	err     error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.written+len(p) > w.limit {
		return 0, w.err
	}
	w.written += len(p)
	return len(p), nil
}

func TestDBExportZipContextAndWriterErrors(t *testing.T) {
	ctx := setupBackupTestDB(t)
	seedBackupFlagFixture(t, 2)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	var buf bytes.Buffer
	if err := DBExportZip(canceled, &buf, true, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("DBExportZip canceled ctx error = %v, want context.Canceled", err)
	}

	boom := errors.New("write boom")
	writer := &failingWriter{limit: 32, err: boom}
	if err := DBExportZip(ctx, writer, true, true); err == nil {
		t.Fatalf("DBExportZip failing writer returned nil error")
	} else if !errors.Is(err, boom) {
		t.Fatalf("DBExportZip failing writer error = %v, want %v", err, boom)
	}
}

func TestDBImportIncrementalNaturalKeyConflicts(t *testing.T) {
	ctx := setupBackupTestDB(t)
	conn := dbpkg.GetDB()

	// 目标库已有同自然键数据与同主键日志。
	mustCreateBackupRow(t, &model.Channel{
		ID: 5,
		ChannelConfig: model.ChannelConfig{
			Name: "existing-chan", Dialect: model.DialectGeneric, Enabled: true,
			BaseURL: "https://existing.example.com", AutoGroup: model.AutoGroupTypeNone,
		},
		StatsMetrics: model.StatsMetrics{InputToken: 1},
	})
	mustCreateBackupRow(t, &model.Site{
		ID: 5, Name: "existing-site", Platform: model.SitePlatformNewAPI,
		BaseURL: "https://existing.example.com", Enabled: true,
	})
	mustCreateBackupRow(t, &model.SiteAccount{
		ID: 5, SiteID: 5, Name: "existing-account",
		CredentialType: model.SiteCredentialTypeAPIKey, APIKey: "sk-existing-account", Enabled: true,
	})
	mustCreateBackupRow(t, &model.SiteToken{
		ID: 5, SiteAccountID: 5, Token: "sk-existing", ValueStatus: model.SiteTokenValueStatusReady,
		GroupKey: "default", GroupName: "default", Enabled: true,
	})
	mustCreateBackupRow(t, &model.SiteUserGroup{
		ID: 5, SiteAccountID: 5, GroupKey: "default", Name: "default",
		ModelSyncStatus: model.SiteGroupModelSyncStatusIdle,
	})
	mustCreateBackupRow(t, &model.SiteModel{
		ID: 5, SiteAccountID: 5, GroupKey: "default", ModelName: "existing-model",
		RouteType: model.SiteModelRouteTypeOpenAIChat, RouteSource: model.SiteModelRouteSourceSyncInferred,
	})
	mustCreateBackupRow(t, &model.SiteChannelBinding{
		ID: 5, SiteID: 5, SiteAccountID: 5, GroupKey: "default", ChannelID: 5,
	})
	mustCreateBackupRow(t, &model.RequestLog{
		ID: 1, RequestID: 1, Status: "success",
		StartedAt: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC),
		Model:     "target-log",
	})

	dump := &model.DBDump{
		Version: 6,
		Channels: []model.Channel{
			{
				ID: 5,
				ChannelConfig: model.ChannelConfig{
					Name: "existing-chan", Dialect: model.DialectGeneric, Enabled: true,
					BaseURL: "https://existing.example.com", AutoGroup: model.AutoGroupTypeNone,
				},
				StatsMetrics: model.StatsMetrics{InputToken: 99},
			},
			{
				ID: 6,
				ChannelConfig: model.ChannelConfig{
					Name: "new-chan", Dialect: model.DialectGeneric, Enabled: true,
					BaseURL: "https://new.example.com", AutoGroup: model.AutoGroupTypeNone,
				},
				StatsMetrics: model.StatsMetrics{InputToken: 7},
			},
		},
		Sites: []model.Site{
			{
				ID: 100, Name: "existing-site", Platform: model.SitePlatformNewAPI,
				BaseURL: "https://existing.example.com", Enabled: true,
			},
			{
				ID: 101, Name: "new-site", Platform: model.SitePlatformNewAPI,
				BaseURL: "https://new.example.com", Enabled: true,
			},
		},
		SiteAccounts: []model.SiteAccount{
			{
				ID: 200, SiteID: 100, Name: "existing-account",
				CredentialType: model.SiteCredentialTypeAPIKey, APIKey: "sk-existing-account", Enabled: true,
			},
			{
				ID: 201, SiteID: 101, Name: "new-account",
				CredentialType: model.SiteCredentialTypeAPIKey, APIKey: "sk-new-account", Enabled: true,
			},
		},
		SiteTokens: []model.SiteToken{
			{
				ID: 300, SiteAccountID: 200, Token: "sk-existing",
				ValueStatus: model.SiteTokenValueStatusReady, GroupKey: "default", GroupName: "default", Enabled: true,
			},
			{
				ID: 301, SiteAccountID: 200, Token: "sk-new",
				ValueStatus: model.SiteTokenValueStatusReady, GroupKey: "default", GroupName: "default", Enabled: true,
			},
		},
		SiteUserGroups: []model.SiteUserGroup{
			{
				ID: 400, SiteAccountID: 200, GroupKey: "default", Name: "default",
				ModelSyncStatus: model.SiteGroupModelSyncStatusIdle,
			},
			{
				ID: 401, SiteAccountID: 201, GroupKey: "default", Name: "default",
				ModelSyncStatus: model.SiteGroupModelSyncStatusIdle,
			},
		},
		SiteModels: []model.SiteModel{
			{
				ID: 500, SiteAccountID: 200, GroupKey: "default", ModelName: "existing-model",
				RouteType: model.SiteModelRouteTypeOpenAIChat, RouteSource: model.SiteModelRouteSourceSyncInferred,
			},
			{
				ID: 501, SiteAccountID: 200, GroupKey: "default", ModelName: "new-model",
				RouteType: model.SiteModelRouteTypeOpenAIChat, RouteSource: model.SiteModelRouteSourceSyncInferred,
			},
		},
		SiteChannelBindings: []model.SiteChannelBinding{
			{
				ID: 600, SiteID: 100, SiteAccountID: 200, SiteUserGroupID: ptrInt(400),
				GroupKey: "default", ChannelID: 5,
			},
			{
				ID: 601, SiteID: 100, SiteAccountID: 200, SiteUserGroupID: ptrInt(400),
				GroupKey: "default::anthropic", ChannelID: 6,
			},
		},
		StatsSiteModelHourly: []model.StatsSiteModelHourly{
			{
				Hour: 2026122010, SiteAccountID: 200, GroupKey: "default",
				ModelName: "existing-model", Date: "20261220", StatsMetrics: model.StatsMetrics{InputToken: 5},
			},
			{
				Hour: 2026122010, SiteAccountID: 999, GroupKey: "default",
				ModelName: "orphan-model", Date: "20261220", StatsMetrics: model.StatsMetrics{InputToken: 9},
			},
		},
		RequestLogs: []model.RequestLog{
			{
				ID: 1, RequestID: 1, Status: "success",
				StartedAt: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC),
				Model:     "imported-conflict",
			},
			{
				ID: 2, RequestID: 2, Status: "success",
				StartedAt: time.Date(2026, 12, 20, 9, 0, 1, 0, time.UTC),
				Model:     "imported-new",
			},
		},
	}

	res, err := DBImportIncremental(ctx, dump)
	if err != nil {
		t.Fatalf("incremental import failed: %v", err)
	}
	expectedAffected := map[string]int64{
		"channels": 1, "sites": 1, "site_accounts": 1, "site_tokens": 1,
		"site_user_groups": 1, "site_models": 1, "site_channel_bindings": 1,
		"stats_site_model_hourly": 1, "request_logs": 1,
	}
	for table, want := range expectedAffected {
		if got := res.RowsAffected[table]; got != want {
			t.Fatalf("rows_affected[%s] = %d, want %d", table, got, want)
		}
	}

	// 官方渠道语义保持不变: 名称冲突跳过, 但统计按主键覆盖到已有渠道。
	var existingChannel model.Channel
	if err := conn.First(&existingChannel, 5).Error; err != nil {
		t.Fatalf("load existing channel failed: %v", err)
	}
	if existingChannel.Name != "existing-chan" || existingChannel.InputToken != 99 {
		t.Fatalf("existing channel stats update mismatch: %+v", existingChannel)
	}
	var newChannel model.Channel
	if err := conn.Where("name = ?", "new-chan").First(&newChannel).Error; err != nil {
		t.Fatalf("load new channel failed: %v", err)
	}
	if newChannel.ID != 6 {
		t.Fatalf("new channel id = %d, want 6", newChannel.ID)
	}

	var siteCount int64
	if err := conn.Model(&model.Site{}).Count(&siteCount).Error; err != nil || siteCount != 2 {
		t.Fatalf("site count = %d err=%v, want 2", siteCount, err)
	}
	var existingSite model.Site
	if err := conn.First(&existingSite, 5).Error; err != nil || existingSite.Name != "existing-site" {
		t.Fatalf("existing site mismatch: %+v err=%v", existingSite, err)
	}
	var newSite model.Site
	if err := conn.Where("name = ?", "new-site").First(&newSite).Error; err != nil {
		t.Fatalf("load new site failed: %v", err)
	}
	var newAccount model.SiteAccount
	if err := conn.Where("name = ?", "new-account").First(&newAccount).Error; err != nil {
		t.Fatalf("load new account failed: %v", err)
	}
	if newAccount.SiteID != newSite.ID {
		t.Fatalf("new account site id = %d, want %d", newAccount.SiteID, newSite.ID)
	}
	var accountCount int64
	if err := conn.Model(&model.SiteAccount{}).Count(&accountCount).Error; err != nil || accountCount != 2 {
		t.Fatalf("account count = %d err=%v, want 2", accountCount, err)
	}
	var tokenCount int64
	if err := conn.Model(&model.SiteToken{}).Count(&tokenCount).Error; err != nil || tokenCount != 2 {
		t.Fatalf("token count = %d err=%v, want 2", tokenCount, err)
	}
	var newToken model.SiteToken
	if err := conn.Where("token = ?", "sk-new").First(&newToken).Error; err != nil || newToken.SiteAccountID != 5 {
		t.Fatalf("new token mismatch: %+v err=%v", newToken, err)
	}
	var newSiteModel model.SiteModel
	if err := conn.Where("model_name = ?", "new-model").First(&newSiteModel).Error; err != nil || newSiteModel.SiteAccountID != 5 {
		t.Fatalf("new site model mismatch: %+v err=%v", newSiteModel, err)
	}
	var binding model.SiteChannelBinding
	if err := conn.Where("group_key = ?", "default::anthropic").First(&binding).Error; err != nil {
		t.Fatalf("load new binding failed: %v", err)
	}
	if binding.SiteID != 5 || binding.SiteAccountID != 5 || binding.ChannelID != 6 ||
		binding.SiteUserGroupID == nil || *binding.SiteUserGroupID != 5 {
		t.Fatalf("new binding remap mismatch: %+v", binding)
	}
	var siteHourlyCount int64
	if err := conn.Model(&model.StatsSiteModelHourly{}).Count(&siteHourlyCount).Error; err != nil || siteHourlyCount != 1 {
		t.Fatalf("site hourly count = %d err=%v, want 1 (orphan skipped)", siteHourlyCount, err)
	}
	var siteHourly model.StatsSiteModelHourly
	if err := conn.Where("site_account_id = ? AND model_name = ?", 5, "existing-model").First(&siteHourly).Error; err != nil || siteHourly.InputToken != 5 {
		t.Fatalf("site hourly remap mismatch: %+v err=%v", siteHourly, err)
	}
	var logs []model.RequestLog
	if err := conn.Order("id ASC").Find(&logs).Error; err != nil {
		t.Fatalf("load logs failed: %v", err)
	}
	if len(logs) != 2 || logs[0].Model != "target-log" || logs[1].Model != "imported-new" {
		t.Fatalf("request log conflict handling mismatch: %+v", logs)
	}
}
