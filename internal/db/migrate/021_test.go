package migrate

import "testing"

func TestMigrateChannelScheduleColumnsLegacyChannels(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`INSERT INTO channels (id, name) VALUES (1, 'legacy-channel')`,
	)
	for range 2 {
		if err := migrateChannelScheduleColumns(db); err != nil {
			t.Fatalf("migrateChannelScheduleColumns failed: %v", err)
		}
	}
	for _, column := range []string{
		"schedule_enabled", "schedule_start", "schedule_end", "schedule_days", "schedule_timezone",
	} {
		requireColumn(t, db, "channels", column)
	}

	type channelRow struct {
		ID               int     `gorm:"column:id"`                // 主键。
		ScheduleEnabled  bool    `gorm:"column:schedule_enabled"`  // 定时开关。
		ScheduleStart    string  `gorm:"column:schedule_start"`    // 开始时间。
		ScheduleEnd      string  `gorm:"column:schedule_end"`      // 结束时间。
		ScheduleDays     *string `gorm:"column:schedule_days"`     // 星期 JSON。
		ScheduleTimezone string  `gorm:"column:schedule_timezone"` // 时区。
	}
	rows := make([]channelRow, 0)
	if err := db.Table("channels").
		Select("id, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone").
		Find(&rows).Error; err != nil {
		t.Fatalf("query migrated channels failed: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("channels rows=%d want 1", len(rows))
	}
	row := rows[0]
	if row.ScheduleEnabled || row.ScheduleStart != "" || row.ScheduleEnd != "" ||
		row.ScheduleDays != nil || row.ScheduleTimezone != "" {
		t.Fatalf("legacy row defaults mismatch: %+v", row)
	}

	// 迁移后的列可正常写入新值。
	mustExecStatements(t, db,
		`UPDATE channels SET schedule_enabled = 1, schedule_start = '09:00', schedule_end = '17:00', schedule_days = '[1,5]', schedule_timezone = 'Asia/Shanghai' WHERE id = 1`,
	)
	rows = rows[:0]
	if err := db.Table("channels").
		Select("id, schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone").
		Find(&rows).Error; err != nil {
		t.Fatalf("query updated channel failed: %v", err)
	}
	if !rows[0].ScheduleEnabled || rows[0].ScheduleStart != "09:00" || rows[0].ScheduleEnd != "17:00" ||
		rows[0].ScheduleTimezone != "Asia/Shanghai" || rows[0].ScheduleDays == nil || *rows[0].ScheduleDays != "[1,5]" {
		t.Fatalf("updated row mismatch: %+v", rows[0])
	}
}

func TestMigrateChannelScheduleColumnsFreshSchemaAndMissingTable(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateChannelScheduleColumns(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			schedule_enabled BOOLEAN NOT NULL DEFAULT FALSE,
			schedule_start TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO channels (id, name, schedule_enabled, schedule_start) VALUES (1, 'partial-channel', 1, '08:30')`,
	)
	for range 2 {
		if err := migrateChannelScheduleColumns(db); err != nil {
			t.Fatalf("partial schema migration failed: %v", err)
		}
	}
	for _, column := range []string{
		"schedule_enabled", "schedule_start", "schedule_end", "schedule_days", "schedule_timezone",
	} {
		requireColumn(t, db, "channels", column)
	}
	type channelRow struct {
		ScheduleEnabled  bool    `gorm:"column:schedule_enabled"`  // 定时开关。
		ScheduleStart    string  `gorm:"column:schedule_start"`    // 开始时间。
		ScheduleEnd      string  `gorm:"column:schedule_end"`      // 结束时间。
		ScheduleDays     *string `gorm:"column:schedule_days"`     // 星期 JSON。
		ScheduleTimezone string  `gorm:"column:schedule_timezone"` // 时区。
	}
	rows := make([]channelRow, 0)
	if err := db.Table("channels").
		Select("schedule_enabled, schedule_start, schedule_end, schedule_days, schedule_timezone").
		Find(&rows).Error; err != nil {
		t.Fatalf("query partial channels failed: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("channels rows=%d want 1", len(rows))
	}
	if !rows[0].ScheduleEnabled || rows[0].ScheduleStart != "08:30" || rows[0].ScheduleEnd != "" ||
		rows[0].ScheduleDays != nil || rows[0].ScheduleTimezone != "" {
		t.Fatalf("partial schema existing values changed: %+v", rows[0])
	}
}

func TestMigrateChannelScheduleColumnsNilDB(t *testing.T) {
	if err := migrateChannelScheduleColumns(nil); err == nil {
		t.Fatalf("nil db should return error")
	}
}
