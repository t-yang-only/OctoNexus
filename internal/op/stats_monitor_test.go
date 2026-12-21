package op

import (
	"context"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// setupStatsMonitorTestDB 创建独立的 SQLite 测试库并初始化全部缓存(含监控缓存)。
func setupStatsMonitorTestDB(t *testing.T) context.Context {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "stats-monitor.db")
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() {
		StatsMonitorResetCache()
		if dbpkg.GetDB() != nil {
			_ = dbpkg.Close()
		}
	})
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
	return context.Background()
}

// statsMonitorFloatEqual 比较浮点累计值, 允许极小的浮点误差。
func statsMonitorFloatEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestStatsMonitorGroupAndKeyAddPersistReload(t *testing.T) {
	ctx := setupStatsMonitorTestDB(t)

	day1 := time.Date(2025, 3, 4, 23, 30, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)

	// 分组维度: 有主键按 group:<id>, 无主键按 name:<name>, 同一天多次累加并更新名称快照。
	StatsGroupDailyAdd(day1, 7, "deepseek", StatsMonitorDelta{
		InputToken: 100, OutputToken: 50, CachedToken: 20, WriteCachedToken: 5,
		InputCost: 0.1, OutputCost: 0.2, WaitTime: 150, RequestSuccess: 1,
	})
	StatsGroupDailyAdd(day1, 7, "deepseek", StatsMonitorDelta{
		InputToken: 10, WaitTime: 50, RequestFailed: 1,
	})
	StatsGroupDailyAdd(day1, 7, "deepseek-latest", StatsMonitorDelta{RequestFailed: 1})
	StatsGroupDailyAdd(day2, 7, "deepseek-v2", StatsMonitorDelta{
		OutputToken: 30, RequestSuccess: 1,
	})
	StatsGroupDailyAdd(day1, 0, "free", StatsMonitorDelta{InputToken: 10, OutputToken: 10, RequestSuccess: 1})
	StatsGroupDailyAdd(day1, 0, "", StatsMonitorDelta{RequestFailed: 1})

	// 凭据维度: 有主键按 key:<id>, 无主键按 keyname:<channel_id>:<name>, 名称快照取最新。
	StatsKeyDailyAdd(day1, 9, "chan-a", 3, "key-a", StatsMonitorDelta{
		InputToken: 100, OutputToken: 50, CachedToken: 20, WriteCachedToken: 5,
		InputCost: 0.1, OutputCost: 0.2, WaitTime: 150, RequestSuccess: 1,
	})
	StatsKeyDailyAdd(day1, 9, "chan-a", 3, "key-a", StatsMonitorDelta{
		InputToken: 10, WaitTime: 50, RequestFailed: 1,
	})
	StatsKeyDailyAdd(day2, 9, "chan-renamed", 3, "key-a2", StatsMonitorDelta{
		OutputToken: 30, RequestSuccess: 1,
	})
	StatsKeyDailyAdd(day1, 4, "", 0, "legacy", StatsMonitorDelta{InputToken: 5, RequestSuccess: 1})
	StatsKeyDailyAdd(day1, 0, "", 0, "", StatsMonitorDelta{RequestFailed: 1})

	// 保存前查询合并缓存与数据库: 应看到尚未落盘的实时聚合。
	groupRows, err := StatsMonitorGroupDailyList(ctx, "20250304", "20250305")
	if err != nil {
		t.Fatalf("StatsMonitorGroupDailyList failed: %v", err)
	}
	if len(groupRows) != 4 {
		t.Fatalf("group cache rows = %d, want 4: %+v", len(groupRows), groupRows)
	}
	keyRows, err := StatsMonitorKeyDailyList(ctx, "20250304", "20250305")
	if err != nil {
		t.Fatalf("StatsMonitorKeyDailyList failed: %v", err)
	}
	if len(keyRows) != 4 {
		t.Fatalf("key cache rows = %d, want 4: %+v", len(keyRows), keyRows)
	}

	// 首次持久化。
	if err := StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("StatsMonitorSaveDB failed: %v", err)
	}
	var storedGroups []model.StatsGroupDaily
	if err := dbpkg.GetDB().Order("date ASC, group_key ASC").Find(&storedGroups).Error; err != nil {
		t.Fatalf("load stats_group_dailies failed: %v", err)
	}
	if len(storedGroups) != 4 {
		t.Fatalf("stored group rows = %d, want 4: %+v", len(storedGroups), storedGroups)
	}
	var group7Day1, group7Day2 model.StatsGroupDaily
	var unknownGroupRow model.StatsGroupDaily
	for _, row := range storedGroups {
		switch {
		case row.Date == "20250304" && row.GroupKey == "group:7":
			group7Day1 = row
		case row.Date == "20250305" && row.GroupKey == "group:7":
			group7Day2 = row
		case row.Date == "20250304" && row.GroupKey == "name:unknown":
			unknownGroupRow = row
		}
	}
	if group7Day1.GroupID != 7 || group7Day1.GroupName != "deepseek-latest" ||
		group7Day1.InputToken != 110 || group7Day1.OutputToken != 50 ||
		group7Day1.CachedToken != 20 || group7Day1.WriteCachedToken != 5 ||
		!statsMonitorFloatEqual(group7Day1.InputCost, 0.1) || !statsMonitorFloatEqual(group7Day1.OutputCost, 0.2) ||
		group7Day1.WaitTime != 200 || group7Day1.RequestSuccess != 1 || group7Day1.RequestFailed != 2 {
		t.Fatalf("unexpected group:7 day1 row: %+v", group7Day1)
	}
	if group7Day2.GroupName != "deepseek-v2" || group7Day2.OutputToken != 30 || group7Day2.RequestSuccess != 1 {
		t.Fatalf("unexpected group:7 day2 row: %+v", group7Day2)
	}
	if unknownGroupRow.GroupName != "unknown" || unknownGroupRow.RequestFailed != 1 {
		t.Fatalf("unexpected unknown group row: %+v", unknownGroupRow)
	}
	var storedKeys []model.StatsKeyDaily
	if err := dbpkg.GetDB().Order("date ASC, key_key ASC").Find(&storedKeys).Error; err != nil {
		t.Fatalf("load stats_key_dailies failed: %v", err)
	}
	if len(storedKeys) != 4 {
		t.Fatalf("stored key rows = %d, want 4: %+v", len(storedKeys), storedKeys)
	}
	for _, row := range storedKeys {
		switch row.KeyKey {
		case "key:3":
			if row.Date == "20250304" {
				if row.ChannelID != 9 || row.KeyID != 3 || row.ChannelName != "chan-a" || row.KeyName != "key-a" ||
					row.InputToken != 110 || row.OutputToken != 50 || row.CachedToken != 20 || row.WriteCachedToken != 5 ||
					row.RequestSuccess != 1 || row.RequestFailed != 1 || row.WaitTime != 200 {
					t.Fatalf("unexpected key:3 day1 row: %+v", row)
				}
			} else if row.Date == "20250305" {
				if row.ChannelName != "chan-renamed" || row.KeyName != "key-a2" || row.OutputToken != 30 {
					t.Fatalf("unexpected key:3 day2 row: %+v", row)
				}
			}
		case "keyname:4:legacy":
			if row.ChannelID != 4 || row.KeyID != 0 || row.ChannelName != "" || row.KeyName != "legacy" || row.InputToken != 5 {
				t.Fatalf("unexpected fallback key row: %+v", row)
			}
		case "keyname:0:unknown":
			if row.KeyName != "unknown" || row.RequestFailed != 1 {
				t.Fatalf("unexpected unknown key row: %+v", row)
			}
		default:
			t.Fatalf("unexpected key row: %+v", row)
		}
	}

	// 保存后再累加并通过 SaveCache 落盘: 绝对值覆盖不重复计数。
	StatsGroupDailyAdd(day1, 7, "deepseek-latest", StatsMonitorDelta{InputToken: 5, RequestSuccess: 1})
	StatsKeyDailyAdd(day1, 9, "chan-a", 3, "key-a", StatsMonitorDelta{InputToken: 5, RequestSuccess: 1})
	if err := SaveCache(); err != nil {
		t.Fatalf("SaveCache failed: %v", err)
	}
	var reloadedGroup model.StatsGroupDaily
	if err := dbpkg.GetDB().Where("date = ? AND group_key = ?", "20250304", "group:7").First(&reloadedGroup).Error; err != nil {
		t.Fatalf("load group:7 after SaveCache failed: %v", err)
	}
	if reloadedGroup.InputToken != 115 || reloadedGroup.RequestSuccess != 2 || reloadedGroup.RequestFailed != 2 {
		t.Fatalf("group:7 double counted or lost increment: %+v", reloadedGroup)
	}
	var reloadedKey model.StatsKeyDaily
	if err := dbpkg.GetDB().Where("date = ? AND key_key = ?", "20250304", "key:3").First(&reloadedKey).Error; err != nil {
		t.Fatalf("load key:3 after SaveCache failed: %v", err)
	}
	if reloadedKey.InputToken != 115 || reloadedKey.RequestSuccess != 2 {
		t.Fatalf("key:3 double counted or lost increment: %+v", reloadedKey)
	}

	// 模拟重启: 清空缓存后重载, 持久化结果保持一致, 再次保存无变化。
	StatsMonitorResetCache()
	if err := statsMonitorRefreshCache(ctx); err != nil {
		t.Fatalf("statsMonitorRefreshCache failed: %v", err)
	}
	statsMonitorCacheLock.Lock()
	groupCacheLen := len(statsMonitorGroupCache)
	keyCacheLen := len(statsMonitorKeyCache)
	dirtyLen := len(statsMonitorGroupDirty) + len(statsMonitorKeyDirty)
	statsMonitorCacheLock.Unlock()
	if groupCacheLen != 4 || keyCacheLen != 4 || dirtyLen != 0 {
		t.Fatalf("reloaded cache sizes group=%d key=%d dirty=%d, want 4/4/0", groupCacheLen, keyCacheLen, dirtyLen)
	}
	if err := StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("StatsMonitorSaveDB after reload failed: %v", err)
	}
	var count int64
	if err := dbpkg.GetDB().Model(&model.StatsGroupDaily{}).Where("date = ? AND group_key = ?", "20250304", "group:7").
		First(&reloadedGroup).Error; err != nil {
		t.Fatalf("load group:7 after reload failed: %v", err)
	}
	if err := dbpkg.GetDB().Model(&model.StatsGroupDaily{}).Count(&count).Error; err != nil {
		t.Fatalf("count group rows failed: %v", err)
	}
	if count != 4 || reloadedGroup.InputToken != 115 || reloadedGroup.RequestSuccess != 2 {
		t.Fatalf("reload/save changed persisted data: count=%d row=%+v", count, reloadedGroup)
	}
}

func TestStatsMonitorSaveFailureKeepsDirtyAndRetry(t *testing.T) {
	ctx := setupStatsMonitorTestDB(t)
	started := time.Date(2025, 4, 1, 10, 0, 0, 0, time.Local)
	StatsGroupDailyAdd(started, 1, "deepseek", StatsMonitorDelta{InputToken: 10, RequestSuccess: 1})
	StatsKeyDailyAdd(started, 2, "chan", 3, "key", StatsMonitorDelta{InputToken: 10, RequestSuccess: 1})

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := StatsMonitorSaveDB(canceled); err == nil {
		t.Fatalf("StatsMonitorSaveDB with canceled ctx should fail")
	}
	statsMonitorCacheLock.Lock()
	groupDirty := len(statsMonitorGroupDirty)
	keyDirty := len(statsMonitorKeyDirty)
	statsMonitorCacheLock.Unlock()
	if groupDirty != 1 || keyDirty != 1 {
		t.Fatalf("dirty flags after failure = %d/%d, want 1/1", groupDirty, keyDirty)
	}
	var groupCount int64
	if err := dbpkg.GetDB().Model(&model.StatsGroupDaily{}).Count(&groupCount).Error; err != nil {
		t.Fatalf("count group rows failed: %v", err)
	}
	if groupCount != 0 {
		t.Fatalf("failed save should not persist rows, got %d", groupCount)
	}

	// 失败后继续累加并重试: 应一次性写入完整累计值且不重复。
	StatsGroupDailyAdd(started, 1, "deepseek", StatsMonitorDelta{InputToken: 5, RequestSuccess: 1})
	if err := StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("retry StatsMonitorSaveDB failed: %v", err)
	}
	statsMonitorCacheLock.Lock()
	remainingDirty := len(statsMonitorGroupDirty) + len(statsMonitorKeyDirty)
	statsMonitorCacheLock.Unlock()
	if remainingDirty != 0 {
		t.Fatalf("dirty flags after successful retry = %d, want 0", remainingDirty)
	}
	var groupRow model.StatsGroupDaily
	if err := dbpkg.GetDB().Where("date = ? AND group_key = ?", "20250401", "group:1").First(&groupRow).Error; err != nil {
		t.Fatalf("load retried group row failed: %v", err)
	}
	if groupRow.InputToken != 15 || groupRow.RequestSuccess != 2 {
		t.Fatalf("retried group row mismatch: %+v", groupRow)
	}
}

func TestStatsMonitorConcurrentAdds(t *testing.T) {
	ctx := setupStatsMonitorTestDB(t)
	started := time.Date(2025, 5, 1, 12, 0, 0, 0, time.Local)

	const workers = 16
	const perWorker = 50
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				delta := StatsMonitorDelta{InputToken: 2, OutputToken: 3, RequestSuccess: 1}
				StatsGroupDailyAdd(started, 1, "deepseek", delta)
				StatsKeyDailyAdd(started, 2, "chan", 3, "key", delta)
			}
		}()
	}
	wg.Wait()

	wantRequests := int64(workers * perWorker)
	statsMonitorCacheLock.Lock()
	groupRow := statsMonitorGroupCache[statsMonitorDayKey{Date: "20250501", Key: "group:1"}]
	keyRow := statsMonitorKeyCache[statsMonitorDayKey{Date: "20250501", Key: "key:3"}]
	statsMonitorCacheLock.Unlock()
	if groupRow.InputToken != wantRequests*2 || groupRow.OutputToken != wantRequests*3 || groupRow.RequestSuccess != wantRequests {
		t.Fatalf("concurrent group row mismatch: %+v", groupRow)
	}
	if keyRow.InputToken != wantRequests*2 || keyRow.OutputToken != wantRequests*3 || keyRow.RequestSuccess != wantRequests {
		t.Fatalf("concurrent key row mismatch: %+v", keyRow)
	}

	if err := StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("StatsMonitorSaveDB after concurrent adds failed: %v", err)
	}
	var persistedGroup model.StatsGroupDaily
	if err := dbpkg.GetDB().Where("date = ? AND group_key = ?", "20250501", "group:1").First(&persistedGroup).Error; err != nil {
		t.Fatalf("load persisted group row failed: %v", err)
	}
	if persistedGroup.InputToken != wantRequests*2 || persistedGroup.OutputToken != wantRequests*3 || persistedGroup.RequestSuccess != wantRequests {
		t.Fatalf("persisted group row mismatch: %+v", persistedGroup)
	}
}

func TestRequestLogClearAndCleanupRetainMonitorStats(t *testing.T) {
	ctx := setupStatsMonitorTestDB(t)
	started := time.Date(2025, 6, 1, 9, 0, 0, 0, time.Local)
	StatsGroupDailyAdd(started, 1, "deepseek", StatsMonitorDelta{InputToken: 100, OutputToken: 20, RequestSuccess: 1, RequestFailed: 1})
	StatsKeyDailyAdd(started, 2, "chan", 3, "key", StatsMonitorDelta{InputToken: 100, OutputToken: 20, RequestSuccess: 1, RequestFailed: 1})
	if err := StatsMonitorSaveDB(ctx); err != nil {
		t.Fatalf("StatsMonitorSaveDB failed: %v", err)
	}

	logs := []*model.RequestLog{
		{RequestID: 1, Status: "success", StartedAt: time.Now().AddDate(0, 0, -3), Model: "deepseek", PromptTokens: 100, CompletionTokens: 20, ChannelID: 2, KeyName: "key"},
		{RequestID: 2, Status: "failed", StartedAt: time.Now(), Model: "deepseek", PromptTokens: 5, ChannelID: 2, KeyName: "key"},
	}
	if err := dbpkg.GetDB().Create(&logs).Error; err != nil {
		t.Fatalf("seed request logs failed: %v", err)
	}
	if err := SettingSetString(model.SettingKeyLogRetentionDays, "1"); err != nil {
		t.Fatalf("set retention days failed: %v", err)
	}
	deleted, days, err := RequestLogCleanup(ctx)
	if err != nil || days != 1 || deleted != 1 {
		t.Fatalf("RequestLogCleanup = (%d,%d,%v), want (1,1,nil)", deleted, days, err)
	}
	cleared, err := RequestLogClear(ctx)
	if err != nil || cleared != 1 {
		t.Fatalf("RequestLogClear = (%d,%v), want (1,nil)", cleared, err)
	}

	var groupRows, keyRows int64
	if err := dbpkg.GetDB().Model(&model.StatsGroupDaily{}).Count(&groupRows).Error; err != nil {
		t.Fatalf("count group rows failed: %v", err)
	}
	if err := dbpkg.GetDB().Model(&model.StatsKeyDaily{}).Count(&keyRows).Error; err != nil {
		t.Fatalf("count key rows failed: %v", err)
	}
	if groupRows != 1 || keyRows != 1 {
		t.Fatalf("request log cleanup/clear removed monitor rows: group=%d key=%d", groupRows, keyRows)
	}
	var groupRow model.StatsGroupDaily
	if err := dbpkg.GetDB().Where("date = ? AND group_key = ?", "20250601", "group:1").First(&groupRow).Error; err != nil {
		t.Fatalf("load group monitor row failed: %v", err)
	}
	if groupRow.InputToken != 100 || groupRow.OutputToken != 20 || groupRow.RequestSuccess != 1 || groupRow.RequestFailed != 1 {
		t.Fatalf("monitor row metrics changed after log cleanup: %+v", groupRow)
	}
}

func TestStatsMonitorBackfillFromRequestLogs(t *testing.T) {
	ctx := setupStatsMonitorTestDB(t)
	conn := dbpkg.GetDB()

	// 当前渠道凭据用于把日志中的 (channel_id, key_name) 映射回 key_id。
	if err := conn.Create(&model.Channel{
		ID: 10,
		ChannelConfig: model.ChannelConfig{
			Name: "chan-main", Dialect: model.DialectGeneric, BaseURL: "https://example.com",
		},
	}).Error; err != nil {
		t.Fatalf("seed channel failed: %v", err)
	}
	keys := []model.ChannelKey{
		{ID: 5, ChannelID: 10, ChannelKeyConfig: model.ChannelKeyConfig{Name: "key-a", Key: "placeholder-1", Enabled: true}},
		{ID: 6, ChannelID: 10, ChannelKeyConfig: model.ChannelKeyConfig{Name: "key-b", Key: "placeholder-2", Enabled: true}},
	}
	if err := conn.Create(&keys).Error; err != nil {
		t.Fatalf("seed channel keys failed: %v", err)
	}

	day1 := time.Date(2025, 5, 1, 10, 0, 0, 0, time.Local)
	day2 := time.Date(2025, 5, 2, 1, 0, 0, 0, time.Local)
	logs := []model.RequestLog{
		{
			ID: 1, RequestID: 1, Status: "success", StartedAt: day1,
			Duration: int64(150 * time.Millisecond), Model: "deepseek", GroupID: 7,
			ChannelID: 10, ChannelName: "chan-main", KeyName: "key-a",
			PromptTokens: 100, CompletionTokens: 50, CachedTokens: 20, WriteCachedTokens: 5, Cost: 0.3,
		},
		{
			ID: 2, RequestID: 2, Status: "failed", StartedAt: day1.Add(time.Hour),
			Duration: int64(50 * time.Millisecond), Model: "deepseek", GroupID: 7,
			ChannelID: 10, ChannelName: "chan-main", KeyName: "key-a",
			PromptTokens: 10, Cost: 0.02,
		},
		{
			ID: 3, RequestID: 3, Status: "success", StartedAt: day1.Add(2 * time.Hour),
			Duration: int64(10 * time.Millisecond), Model: "deepseek", GroupID: 7,
			ChannelID: 10, ChannelName: "chan-main", KeyName: "key-a",
			PromptTokens: 1, CompletionTokens: 1, Cost: 0.05, Cleared: true,
		},
		{
			ID: 4, RequestID: 4, Status: "canceled", StartedAt: day2,
			Duration: int64(10 * time.Millisecond), Model: "", GroupID: 0,
			ChannelID: 10, ChannelName: "chan-main", KeyName: "missing-key",
			PromptTokens: 5, CompletionTokens: 2, Cost: 0.02,
		},
		{
			ID: 5, RequestID: 5, Status: "success", StartedAt: day2.Add(time.Hour),
			Duration: int64(5 * time.Millisecond), Model: "qwen", GroupID: 9,
			ChannelID: 20, ChannelName: "", KeyName: "",
			PromptTokens: 7, CompletionTokens: 3, Cost: 0.04,
		},
	}
	if err := conn.Create(&logs).Error; err != nil {
		t.Fatalf("seed request logs failed: %v", err)
	}

	StatsMonitorBackfill(ctx)

	value, err := SettingGetString(model.SettingKeyStatsMonitorBackfilled)
	if err != nil || value != "true" {
		t.Fatalf("stats_monitor_backfilled = (%q,%v), want true", value, err)
	}

	var groupRows []model.StatsGroupDaily
	if err := conn.Order("date ASC, group_key ASC").Find(&groupRows).Error; err != nil {
		t.Fatalf("load group rows failed: %v", err)
	}
	if len(groupRows) != 3 {
		t.Fatalf("backfilled group rows = %d, want 3: %+v", len(groupRows), groupRows)
	}
	groupByKey := make(map[string]model.StatsGroupDaily, len(groupRows))
	for _, row := range groupRows {
		groupByKey[row.Date+"|"+row.GroupKey] = row
	}
	deepseek := groupByKey["20250501|group:7"]
	if deepseek.GroupID != 7 || deepseek.GroupName != "deepseek" ||
		deepseek.InputToken != 111 || deepseek.OutputToken != 51 || deepseek.CachedToken != 20 || deepseek.WriteCachedToken != 5 ||
		!statsMonitorFloatEqual(deepseek.InputCost, 0.37) || deepseek.OutputCost != 0 ||
		deepseek.WaitTime != 210 || deepseek.RequestSuccess != 2 || deepseek.RequestFailed != 1 {
		t.Fatalf("unexpected backfilled deepseek row: %+v", deepseek)
	}
	unknown := groupByKey["20250502|name:unknown"]
	if unknown.GroupName != "unknown" || unknown.InputToken != 5 || unknown.OutputToken != 2 ||
		unknown.RequestFailed != 1 || unknown.RequestSuccess != 0 {
		t.Fatalf("unexpected backfilled unknown group row: %+v", unknown)
	}
	qwen := groupByKey["20250502|group:9"]
	if qwen.GroupName != "qwen" || qwen.InputToken != 7 || qwen.OutputToken != 3 || qwen.RequestSuccess != 1 {
		t.Fatalf("unexpected backfilled qwen row: %+v", qwen)
	}

	var keyRows []model.StatsKeyDaily
	if err := conn.Order("date ASC, key_key ASC").Find(&keyRows).Error; err != nil {
		t.Fatalf("load key rows failed: %v", err)
	}
	if len(keyRows) != 3 {
		t.Fatalf("backfilled key rows = %d, want 3: %+v", len(keyRows), keyRows)
	}
	keyByKey := make(map[string]model.StatsKeyDaily, len(keyRows))
	for _, row := range keyRows {
		keyByKey[row.Date+"|"+row.KeyKey] = row
	}
	mapped := keyByKey["20250501|key:5"]
	if mapped.ChannelID != 10 || mapped.KeyID != 5 || mapped.ChannelName != "chan-main" || mapped.KeyName != "key-a" ||
		mapped.InputToken != 111 || mapped.OutputToken != 51 || mapped.RequestSuccess != 2 || mapped.RequestFailed != 1 {
		t.Fatalf("unexpected mapped key row: %+v", mapped)
	}
	missing := keyByKey["20250502|keyname:10:missing-key"]
	if missing.ChannelID != 10 || missing.KeyID != 0 || missing.ChannelName != "chan-main" || missing.KeyName != "missing-key" ||
		missing.InputToken != 5 || missing.RequestFailed != 1 {
		t.Fatalf("unexpected unmapped key row: %+v", missing)
	}
	fallback := keyByKey["20250502|keyname:20:unknown"]
	if fallback.ChannelID != 20 || fallback.KeyID != 0 || fallback.ChannelName != "" || fallback.KeyName != "unknown" ||
		fallback.InputToken != 7 || fallback.RequestSuccess != 1 {
		t.Fatalf("unexpected fallback key row: %+v", fallback)
	}

	// 回填结果应合入内存缓存, 供接口立即可见。
	statsMonitorCacheLock.Lock()
	cachedGroups := len(statsMonitorGroupCache)
	cachedKeys := len(statsMonitorKeyCache)
	statsMonitorCacheLock.Unlock()
	if cachedGroups != 3 || cachedKeys != 3 {
		t.Fatalf("backfill cache merge sizes group=%d key=%d, want 3/3", cachedGroups, cachedKeys)
	}
	listed, err := StatsMonitorGroupDailyList(ctx, "20250501", "20250502")
	if err != nil || len(listed) != 3 {
		t.Fatalf("StatsMonitorGroupDailyList after backfill = (%d,%v), want 3", len(listed), err)
	}

	// 幂等: 把设置改回 false 再执行回填, 已有行保持不变且不会重复累加。
	if err := SettingSetString(model.SettingKeyStatsMonitorBackfilled, "false"); err != nil {
		t.Fatalf("reset backfill setting failed: %v", err)
	}
	StatsMonitorBackfill(ctx)
	if err := conn.Order("date ASC, group_key ASC").Find(&groupRows).Error; err != nil {
		t.Fatalf("reload group rows failed: %v", err)
	}
	if len(groupRows) != 3 {
		t.Fatalf("idempotent backfill changed group row count: %d", len(groupRows))
	}
	for _, row := range groupRows {
		if row.Date == "20250501" && row.GroupKey == "group:7" {
			if row.InputToken != 111 || row.OutputToken != 51 || row.RequestSuccess != 2 || row.RequestFailed != 1 {
				t.Fatalf("idempotent backfill double counted deepseek row: %+v", row)
			}
		}
	}
	if value, err := SettingGetString(model.SettingKeyStatsMonitorBackfilled); err != nil || value != "true" {
		t.Fatalf("backfill setting after rerun = (%q,%v), want true", value, err)
	}

	// 已存在的复合主键行不覆盖, 其它缺失行继续补齐。
	if err := conn.Model(&model.StatsGroupDaily{}).Where("date = ? AND group_key = ?", "20250501", "group:7").
		UpdateColumn("input_token", 999).Error; err != nil {
		t.Fatalf("tamper existing group row failed: %v", err)
	}
	if err := SettingSetString(model.SettingKeyStatsMonitorBackfilled, "false"); err != nil {
		t.Fatalf("reset backfill setting failed: %v", err)
	}
	StatsMonitorBackfill(ctx)
	var kept model.StatsGroupDaily
	if err := conn.Where("date = ? AND group_key = ?", "20250501", "group:7").First(&kept).Error; err != nil {
		t.Fatalf("load kept group row failed: %v", err)
	}
	if kept.InputToken != 999 {
		t.Fatalf("backfill overwrote existing composite key row: %+v", kept)
	}
}

func TestStatsMonitorBackfillSkipsMissingRequestLogs(t *testing.T) {
	ctx := setupStatsMonitorTestDB(t)
	conn := dbpkg.GetDB()
	if err := conn.Migrator().DropTable(&model.RequestLog{}); err != nil {
		t.Fatalf("drop request_logs failed: %v", err)
	}
	if err := SettingSetString(model.SettingKeyStatsMonitorBackfilled, "false"); err != nil {
		t.Fatalf("reset backfill setting failed: %v", err)
	}
	StatsMonitorBackfill(ctx)
	value, err := SettingGetString(model.SettingKeyStatsMonitorBackfilled)
	if err != nil || value != "false" {
		t.Fatalf("backfill without request_logs setting = (%q,%v), want false", value, err)
	}
}
