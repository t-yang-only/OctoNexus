package migrate

import "testing"

func TestMigrateChannelWSModeLegacyTable(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`INSERT INTO channels (id, name) VALUES (1, 'legacy-channel')`,
	)
	for range 2 {
		if err := migrateChannelWSMode(db); err != nil {
			t.Fatalf("migrateChannelWSMode failed: %v", err)
		}
	}
	requireColumn(t, db, "channels", "ws_mode")

	type channelRow struct {
		ID     int    `gorm:"column:id"`      // 主键。
		WSMode string `gorm:"column:ws_mode"` // 上游 WebSocket 模式。
	}
	rows := make([]channelRow, 0)
	if err := db.Table("channels").Select("id, ws_mode").Find(&rows).Error; err != nil {
		t.Fatalf("query channels failed: %v", err)
	}
	if len(rows) != 1 || rows[0].WSMode != "auto" {
		t.Fatalf("legacy channel ws_mode = %+v, want auto", rows)
	}
}

func TestMigrateChannelWSModeBackfillsNullAndEmpty(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL, ws_mode VARCHAR(16))`,
		`INSERT INTO channels (id, name, ws_mode) VALUES
			(1, 'null-channel', NULL),
			(2, 'empty-channel', ''),
			(3, 'off-channel', 'off'),
			(4, 'auto-channel', 'auto')`,
	)
	for range 2 {
		if err := migrateChannelWSMode(db); err != nil {
			t.Fatalf("migrateChannelWSMode failed: %v", err)
		}
	}
	type channelRow struct {
		ID     int    `gorm:"column:id"`      // 主键。
		WSMode string `gorm:"column:ws_mode"` // 上游 WebSocket 模式。
	}
	rows := make([]channelRow, 0)
	if err := db.Table("channels").Select("id, ws_mode").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("query channels failed: %v", err)
	}
	want := []string{"auto", "auto", "off", "auto"}
	if len(rows) != len(want) {
		t.Fatalf("channels rows = %d, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if row.WSMode != want[i] {
			t.Errorf("channel %d ws_mode = %q, want %q", row.ID, row.WSMode, want[i])
		}
	}
}

func TestMigrateChannelWSModeMissingTableIsNoop(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateChannelWSMode(db); err != nil {
			t.Fatalf("missing channels table should be a no-op, got %v", err)
		}
	}
}
