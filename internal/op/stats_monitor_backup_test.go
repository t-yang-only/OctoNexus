package op

import (
	"bytes"
	"encoding/json"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func seedStatsMonitorBackupRows(t *testing.T) {
	t.Helper()
	groupRows := []model.StatsGroupDaily{
		{
			Date: "20261220", GroupKey: "group:1", GroupID: 1, GroupName: "deepseek",
			InputToken: 100, OutputToken: 50, CachedToken: 10, WriteCachedToken: 5,
			InputCost: 0.1, OutputCost: 0.2, WaitTime: 300, RequestSuccess: 2, RequestFailed: 1,
		},
		{
			Date: "20261221", GroupKey: "name:free", GroupID: 0, GroupName: "free",
			InputToken: 20, OutputToken: 10, RequestSuccess: 1,
		},
	}
	if err := dbpkg.GetDB().Create(&groupRows).Error; err != nil {
		t.Fatalf("seed stats_group_dailies failed: %v", err)
	}
	keyRows := []model.StatsKeyDaily{
		{
			Date: "20261220", KeyKey: "key:7", ChannelID: 9, ChannelName: "chan-a", KeyID: 7, KeyName: "key-a",
			InputToken: 100, OutputToken: 50, CachedToken: 10, WriteCachedToken: 5,
			InputCost: 0.1, OutputCost: 0.2, WaitTime: 300, RequestSuccess: 2, RequestFailed: 1,
		},
		{
			Date: "20261220", KeyKey: "keyname:9:legacy", ChannelID: 9, ChannelName: "", KeyID: 0, KeyName: "legacy",
			InputToken: 5, OutputToken: 2, RequestSuccess: 1,
		},
	}
	if err := dbpkg.GetDB().Create(&keyRows).Error; err != nil {
		t.Fatalf("seed stats_key_dailies failed: %v", err)
	}
}

func TestStatsMonitorBackupRoundtripAndOptions(t *testing.T) {
	ctx := setupBackupTestDB(t)
	seedStatsMonitorBackupRows(t)

	// 默认选项: 不导出监控统计。
	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
	if err != nil {
		t.Fatalf("export default options failed: %v", err)
	}
	if dump.Version != 6 || dump.IncludeStats || len(dump.StatsGroupDaily) != 0 || len(dump.StatsKeyDaily) != 0 {
		t.Fatalf("default export should omit monitor stats: version=%d stats=%v group=%d key=%d",
			dump.Version, dump.IncludeStats, len(dump.StatsGroupDaily), len(dump.StatsKeyDaily))
	}

	// 仅日志: 仍不导出监控统计。
	dump, err = DBExportAllWithOptions(ctx, DBExportOptions{IncludeLogs: true})
	if err != nil {
		t.Fatalf("export logs only failed: %v", err)
	}
	if len(dump.StatsGroupDaily) != 0 || len(dump.StatsKeyDaily) != 0 {
		t.Fatalf("logs-only export should omit monitor stats")
	}

	// 仅统计: 携带两张监控日聚合表, 版本保持 6。
	dump, err = DBExportAllWithOptions(ctx, DBExportOptions{IncludeStats: true})
	if err != nil {
		t.Fatalf("export stats only failed: %v", err)
	}
	if dump.Version != 6 || !dump.IncludeStats || dump.IncludeLogs {
		t.Fatalf("stats-only metadata mismatch: version=%d stats=%v logs=%v", dump.Version, dump.IncludeStats, dump.IncludeLogs)
	}
	if len(dump.StatsGroupDaily) != 2 || len(dump.StatsKeyDaily) != 2 {
		t.Fatalf("stats-only export monitor rows = %d/%d, want 2/2", len(dump.StatsGroupDaily), len(dump.StatsKeyDaily))
	}

	// DBExportAll 沿用导出统计的语义, 也包含监控表。
	legacyDump, err := DBExportAll(ctx)
	if err != nil {
		t.Fatalf("DBExportAll failed: %v", err)
	}
	if len(legacyDump.StatsGroupDaily) != 2 || len(legacyDump.StatsKeyDaily) != 2 {
		t.Fatalf("DBExportAll monitor rows = %d/%d, want 2/2", len(legacyDump.StatsGroupDaily), len(legacyDump.StatsKeyDaily))
	}

	// ZIP config.json 在 includeStats=true 时携带监控表, 关闭时不携带。
	var buf bytes.Buffer
	if err := DBExportZip(ctx, &buf, false, true); err != nil {
		t.Fatalf("DBExportZip with stats failed: %v", err)
	}
	entries := readZipEntries(t, buf.Bytes())
	var config model.DBDump
	if err := json.Unmarshal(entries["config.json"], &config); err != nil {
		t.Fatalf("decode zip config.json failed: %v", err)
	}
	if config.Version != 6 || !config.IncludeStats || len(config.StatsGroupDaily) != 2 || len(config.StatsKeyDaily) != 2 {
		t.Fatalf("zip config.json missing monitor stats: version=%d stats=%v group=%d key=%d",
			config.Version, config.IncludeStats, len(config.StatsGroupDaily), len(config.StatsKeyDaily))
	}
	buf.Reset()
	if err := DBExportZip(ctx, &buf, false, false); err != nil {
		t.Fatalf("DBExportZip without stats failed: %v", err)
	}
	entries = readZipEntries(t, buf.Bytes())
	config = model.DBDump{}
	if err := json.Unmarshal(entries["config.json"], &config); err != nil {
		t.Fatalf("decode zip config.json without stats failed: %v", err)
	}
	if len(config.StatsGroupDaily) != 0 || len(config.StatsKeyDaily) != 0 {
		t.Fatalf("zip config.json should omit monitor stats when includeStats=false")
	}

	// 走一遍 JSON 编解码, 模拟真实备份文件导入到全新数据库。
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal dump failed: %v", err)
	}
	var payload model.DBDump
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal dump failed: %v", err)
	}
	openFreshBackupTestDB(t)
	res, err := DBImportIncremental(ctx, &payload)
	if err != nil {
		t.Fatalf("DBImportIncremental failed: %v", err)
	}
	if got := res.RowsAffected["stats_group_daily"]; got != 2 {
		t.Fatalf("rows_affected[stats_group_daily] = %d, want 2", got)
	}
	if got := res.RowsAffected["stats_key_daily"]; got != 2 {
		t.Fatalf("rows_affected[stats_key_daily] = %d, want 2", got)
	}

	conn := dbpkg.GetDB()
	var restoredGroups []model.StatsGroupDaily
	if err := conn.Order("date ASC, group_key ASC").Find(&restoredGroups).Error; err != nil {
		t.Fatalf("load restored group rows failed: %v", err)
	}
	if len(restoredGroups) != 2 {
		t.Fatalf("restored group rows = %d, want 2", len(restoredGroups))
	}
	var deepseek model.StatsGroupDaily
	for _, row := range restoredGroups {
		if row.Date == "20261220" && row.GroupKey == "group:1" {
			deepseek = row
		}
	}
	if deepseek.GroupID != 1 || deepseek.GroupName != "deepseek" ||
		deepseek.InputToken != 100 || deepseek.OutputToken != 50 || deepseek.CachedToken != 10 || deepseek.WriteCachedToken != 5 ||
		!statsMonitorFloatEqual(deepseek.InputCost, 0.1) || !statsMonitorFloatEqual(deepseek.OutputCost, 0.2) ||
		deepseek.WaitTime != 300 || deepseek.RequestSuccess != 2 || deepseek.RequestFailed != 1 {
		t.Fatalf("restored group row mismatch: %+v", deepseek)
	}
	var restoredKeys []model.StatsKeyDaily
	if err := conn.Order("date ASC, key_key ASC").Find(&restoredKeys).Error; err != nil {
		t.Fatalf("load restored key rows failed: %v", err)
	}
	if len(restoredKeys) != 2 {
		t.Fatalf("restored key rows = %d, want 2", len(restoredKeys))
	}
	var keyRow model.StatsKeyDaily
	for _, row := range restoredKeys {
		if row.Date == "20261220" && row.KeyKey == "key:7" {
			keyRow = row
		}
	}
	if keyRow.ChannelID != 9 || keyRow.ChannelName != "chan-a" || keyRow.KeyID != 7 || keyRow.KeyName != "key-a" ||
		keyRow.InputToken != 100 || keyRow.OutputToken != 50 || keyRow.RequestSuccess != 2 || keyRow.RequestFailed != 1 {
		t.Fatalf("restored key row mismatch: %+v", keyRow)
	}

	// 导入后刷新缓存, 接口查询路径应能看到恢复的数据。
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after import failed: %v", err)
	}
	listed, err := StatsMonitorGroupDailyList(ctx, "20261220", "20261221")
	if err != nil || len(listed) != 2 {
		t.Fatalf("StatsMonitorGroupDailyList after import = (%d,%v), want 2", len(listed), err)
	}

	// 重复导入按复合主键整行覆盖而非累加。
	payload.StatsGroupDaily[0].InputToken = 999
	if _, err := DBImportIncremental(ctx, &payload); err != nil {
		t.Fatalf("second DBImportIncremental failed: %v", err)
	}
	var overwritten model.StatsGroupDaily
	if err := conn.Where("date = ? AND group_key = ?", "20261220", "group:1").First(&overwritten).Error; err != nil {
		t.Fatalf("load overwritten group row failed: %v", err)
	}
	if overwritten.InputToken != 999 || overwritten.RequestSuccess != 2 {
		t.Fatalf("re-import did not overwrite by composite key: %+v", overwritten)
	}
}

func TestStatsMonitorBackupV5V6Compatibility(t *testing.T) {
	ctx := setupBackupTestDB(t)
	conn := dbpkg.GetDB()

	// v5 旧备份没有监控字段: 导入成功, 两张表行数记为 0。
	var v5 model.DBDump
	v5JSON := `{"version":5,"channels":[],"settings":[{"key":"log_retention_days","value":"9"}]}`
	if err := json.Unmarshal([]byte(v5JSON), &v5); err != nil {
		t.Fatalf("unmarshal v5 dump failed: %v", err)
	}
	res, err := DBImportIncremental(ctx, &v5)
	if err != nil {
		t.Fatalf("import v5 dump failed: %v", err)
	}
	if len(v5.StatsGroupDaily) != 0 || len(v5.StatsKeyDaily) != 0 {
		t.Fatalf("v5 dump should default monitor tables to empty")
	}
	for _, table := range []string{"stats_group_daily", "stats_key_daily"} {
		if got, ok := res.RowsAffected[table]; !ok || got != 0 {
			t.Fatalf("rows_affected[%s] = %d (ok=%v), want 0", table, got, ok)
		}
	}

	// v6 备份缺失新增字段同样兼容, 导入为空且不报错。
	var v6 model.DBDump
	v6JSON := `{"version":6,"settings":[{"key":"log_retention_days","value":"10"}]}`
	if err := json.Unmarshal([]byte(v6JSON), &v6); err != nil {
		t.Fatalf("unmarshal v6 dump failed: %v", err)
	}
	res, err = DBImportIncremental(ctx, &v6)
	if err != nil {
		t.Fatalf("import v6 dump without monitor fields failed: %v", err)
	}
	if got := res.RowsAffected["stats_group_daily"]; got != 0 {
		t.Fatalf("v6 missing monitor fields rows_affected = %d, want 0", got)
	}
	if got := res.RowsAffected["stats_key_daily"]; got != 0 {
		t.Fatalf("v6 missing monitor fields rows_affected = %d, want 0", got)
	}
	var groupCount, keyCount int64
	if err := conn.Model(&model.StatsGroupDaily{}).Count(&groupCount).Error; err != nil {
		t.Fatalf("count group rows failed: %v", err)
	}
	if err := conn.Model(&model.StatsKeyDaily{}).Count(&keyCount).Error; err != nil {
		t.Fatalf("count key rows failed: %v", err)
	}
	if groupCount != 0 || keyCount != 0 {
		t.Fatalf("missing monitor fields imported unexpected rows: %d/%d", groupCount, keyCount)
	}

	// 仅携带监控字段的 v6 备份也能正常导入(验证版本兼容与复合主键 upsert)。
	onlyMonitor := &model.DBDump{
		Version: 6,
		StatsGroupDaily: []model.StatsGroupDaily{{
			Date: "20261222", GroupKey: "group:2", GroupID: 2, GroupName: "qwen", InputToken: 8, RequestSuccess: 1,
		}},
		StatsKeyDaily: []model.StatsKeyDaily{{
			Date: "20261222", KeyKey: "key:11", ChannelID: 3, ChannelName: "chan", KeyID: 11, KeyName: "key", OutputToken: 4, RequestFailed: 1,
		}},
	}
	res, err = DBImportIncremental(ctx, onlyMonitor)
	if err != nil {
		t.Fatalf("import monitor-only v6 dump failed: %v", err)
	}
	if res.RowsAffected["stats_group_daily"] != 1 || res.RowsAffected["stats_key_daily"] != 1 {
		t.Fatalf("monitor-only rows_affected = %+v", res.RowsAffected)
	}
}
