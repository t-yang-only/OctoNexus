package migrate

import "testing"

func TestMigrateLogPersistenceFreshDBNoop(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateLogPersistence(db); err != nil {
			t.Fatalf("migrateLogPersistence on empty db failed: %v", err)
		}
	}
	if db.Migrator().HasTable("settings") || db.Migrator().HasTable("request_logs") {
		t.Fatalf("migration should not create unrelated tables on empty db")
	}
}

func TestMigrateLogPersistenceCreatesSettingAndCompositeIndexes(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE settings ("key" TEXT PRIMARY KEY, "value" TEXT NOT NULL)`,
		`CREATE TABLE request_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			started_at DATETIME,
			status TEXT,
			channel_id INTEGER
		)`,
	)

	for range 2 {
		if err := migrateLogPersistence(db); err != nil {
			t.Fatalf("migrateLogPersistence failed: %v", err)
		}
	}

	if got := requireSettingValue(t, db, "log_retention_days"); got != "7" {
		t.Fatalf("log_retention_days = %q, want 7", got)
	}
	requireSQLiteIndexColumns(t, db, "request_logs", "idx_request_log_started_at_id", []string{"started_at", "id"})
	requireSQLiteIndexColumns(t, db, "request_logs", "idx_request_log_status_started_at_id", []string{"status", "started_at", "id"})
	requireSQLiteIndexColumns(t, db, "request_logs", "idx_request_log_channel_id_started_at_id", []string{"channel_id", "started_at", "id"})
}

func TestMigrateLogPersistenceKeepsExistingSetting(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE settings ("key" TEXT PRIMARY KEY, "value" TEXT NOT NULL)`,
		`INSERT INTO settings ("key", "value") VALUES ('log_retention_days', '30')`,
	)
	for range 2 {
		if err := migrateLogPersistence(db); err != nil {
			t.Fatalf("migrateLogPersistence failed: %v", err)
		}
	}
	// 013 只负责补默认行，不覆盖已有值（30 -> 7 由 014 负责）。
	if got := requireSettingValue(t, db, "log_retention_days"); got != "30" {
		t.Fatalf("existing log_retention_days = %q, want 30 preserved by 013", got)
	}
	mustExecStatements(t, db, `UPDATE settings SET "value" = '14' WHERE "key" = 'log_retention_days'`)
	if err := migrateLogPersistence(db); err != nil {
		t.Fatalf("migrateLogPersistence failed: %v", err)
	}
	if got := requireSettingValue(t, db, "log_retention_days"); got != "14" {
		t.Fatalf("custom log_retention_days = %q, want 14 preserved", got)
	}
}

func TestMigrateLogPersistenceSkipsMissingRequestLogColumns(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE settings ("key" TEXT PRIMARY KEY, "value" TEXT NOT NULL)`,
		`CREATE TABLE request_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			started_at DATETIME,
			status TEXT
		)`,
	)
	if err := migrateLogPersistence(db); err != nil {
		t.Fatalf("migrateLogPersistence with partial request_logs failed: %v", err)
	}
	requireSQLiteIndexColumns(t, db, "request_logs", "idx_request_log_started_at_id", []string{"started_at", "id"})
	requireSQLiteIndexColumns(t, db, "request_logs", "idx_request_log_status_started_at_id", []string{"status", "started_at", "id"})
	requireNoIndex(t, db, "request_logs", "idx_request_log_channel_id_started_at_id")
}
