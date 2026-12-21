package migrate

import "testing"

func TestChannelKeyMaxConcurrencyColumnDefinitions(t *testing.T) {
	if got := channelKeyMaxConcurrencyColumnDefinition("sqlite"); got != "INTEGER NOT NULL DEFAULT 0" {
		t.Fatalf("sqlite definition = %q, want INTEGER NOT NULL DEFAULT 0", got)
	}
	for _, dialect := range []string{"mysql", "postgres"} {
		if got := channelKeyMaxConcurrencyColumnDefinition(dialect); got != "BIGINT NOT NULL DEFAULT 0" {
			t.Fatalf("%s definition = %q, want BIGINT NOT NULL DEFAULT 0", dialect, got)
		}
	}
}

func TestMigrateChannelKeyConcurrencyLegacyTable(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channel_keys (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			"key" TEXT NOT NULL,
			enabled NUMERIC DEFAULT 1
		)`,
		`INSERT INTO channel_keys (channel_id, name, "key", enabled) VALUES (1, 'legacy-key', 'secret', 1)`,
	)

	for range 2 {
		if err := migrateChannelKeyConcurrency(db); err != nil {
			t.Fatalf("migrateChannelKeyConcurrency failed: %v", err)
		}
	}
	requireColumn(t, db, "channel_keys", "max_concurrency")

	var row struct {
		MaxConcurrency int `gorm:"column:max_concurrency"` // 单凭据并发上限。
	}
	if err := db.Table("channel_keys").Where("name = ?", "legacy-key").Take(&row).Error; err != nil {
		t.Fatalf("read migrated legacy key failed: %v", err)
	}
	if row.MaxConcurrency != 0 {
		t.Fatalf("legacy key max_concurrency = %d, want 0", row.MaxConcurrency)
	}
}

func TestMigrateChannelKeyConcurrencyFreshSchemaAndMissingTable(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateChannelKeyConcurrency(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channel_keys (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			channel_id INTEGER NOT NULL,
			name TEXT NOT NULL,
			"key" TEXT NOT NULL,
			enabled NUMERIC DEFAULT 1,
			max_concurrency INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO channel_keys (channel_id, name, "key", enabled, max_concurrency) VALUES (1, 'fresh-key', 'secret', 1, 3)`,
	)
	for range 2 {
		if err := migrateChannelKeyConcurrency(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	requireColumn(t, db, "channel_keys", "max_concurrency")

	var row struct {
		MaxConcurrency int `gorm:"column:max_concurrency"` // 单凭据并发上限。
	}
	if err := db.Table("channel_keys").Where("name = ?", "fresh-key").Take(&row).Error; err != nil {
		t.Fatalf("read fresh key failed: %v", err)
	}
	if row.MaxConcurrency != 3 {
		t.Fatalf("fresh key max_concurrency = %d, want 3", row.MaxConcurrency)
	}
}
