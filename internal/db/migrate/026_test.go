package migrate

import (
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func TestMigrateStatsMonitorTablesLegacyAndFresh(t *testing.T) {
	// 旧库场景: 只存在业务表, 没有监控聚合表。
	legacy := openMigrationSQLiteDB(t)
	mustExecStatements(t, legacy, `CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`)
	for range 2 {
		if err := migrateStatsMonitorTables(legacy); err != nil {
			t.Fatalf("legacy migrateStatsMonitorTables failed: %v", err)
		}
	}
	for _, table := range []string{"stats_group_dailies", "stats_key_dailies"} {
		if !legacy.Migrator().HasTable(table) {
			t.Fatalf("expected table %s to exist after migration", table)
		}
	}
	for _, column := range []string{
		"date", "group_key", "group_id", "group_name", "input_token", "output_token",
		"cached_token", "write_cached_token", "input_cost", "output_cost", "wait_time",
		"request_success", "request_failed",
	} {
		requireColumn(t, legacy, "stats_group_dailies", column)
	}
	for _, column := range []string{
		"date", "key_key", "channel_id", "channel_name", "key_id", "key_name",
		"input_token", "output_token", "cached_token", "write_cached_token",
		"input_cost", "output_cost", "wait_time", "request_success", "request_failed",
	} {
		requireColumn(t, legacy, "stats_key_dailies", column)
	}

	// 已存在表但缺少新增列时, 迁移应补齐列且保留已有数据。
	partial := openMigrationSQLiteDB(t)
	mustExecStatements(t, partial,
		`CREATE TABLE stats_group_dailies (date VARCHAR(8) NOT NULL, group_key VARCHAR(320) NOT NULL, input_token BIGINT, PRIMARY KEY (date, group_key))`,
		`INSERT INTO stats_group_dailies (date, group_key, input_token) VALUES ('20260101', 'group:1', 123)`,
	)
	for range 2 {
		if err := migrateStatsMonitorTables(partial); err != nil {
			t.Fatalf("partial migrateStatsMonitorTables failed: %v", err)
		}
	}
	requireColumn(t, partial, "stats_group_dailies", "output_token")
	requireColumn(t, partial, "stats_group_dailies", "group_name")
	var rows []model.StatsGroupDaily
	if err := partial.Find(&rows).Error; err != nil {
		t.Fatalf("load legacy monitor rows failed: %v", err)
	}
	if len(rows) != 1 || rows[0].Date != "20260101" || rows[0].GroupKey != "group:1" || rows[0].InputToken != 123 {
		t.Fatalf("legacy monitor row changed by migration: %+v", rows)
	}

	// 全新库场景: 重复执行保持幂等, 主键冲突约束生效。
	fresh := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateStatsMonitorTables(fresh); err != nil {
			t.Fatalf("fresh migrateStatsMonitorTables failed: %v", err)
		}
	}
	now := time.Now()
	groupRow := model.StatsGroupDaily{Date: "20260202", GroupKey: "group:9", GroupID: 9, GroupName: "deepseek", InputToken: 10}
	if err := fresh.Create(&groupRow).Error; err != nil {
		t.Fatalf("insert fresh group monitor row failed: %v", err)
	}
	keyRow := model.StatsKeyDaily{Date: "20260202", KeyKey: "key:3", ChannelID: 4, KeyID: 3, KeyName: "primary", OutputToken: 5}
	if err := fresh.Create(&keyRow).Error; err != nil {
		t.Fatalf("insert fresh key monitor row failed: %v", err)
	}
	duplicate := model.StatsGroupDaily{Date: "20260202", GroupKey: "group:9", InputToken: 20}
	if err := fresh.Create(&duplicate).Error; err == nil {
		t.Fatalf("duplicate composite primary key should fail at %s", now.Format(time.RFC3339))
	}
}
