package migrate

import "testing"

func TestMigrateShortenDefaultLogRetention(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE settings ("key" TEXT PRIMARY KEY, "value" TEXT NOT NULL)`,
		`INSERT INTO settings ("key", "value") VALUES
			('log_retention_days', '30'),
			('model_filter', '30'),
			('other_setting', '30')`,
	)

	run := func() {
		t.Helper()
		if err := migrateShortenDefaultLogRetention(db); err != nil {
			t.Fatalf("migrateShortenDefaultLogRetention failed: %v", err)
		}
	}

	run()
	if got := requireSettingValue(t, db, "log_retention_days"); got != "7" {
		t.Fatalf("log_retention_days = %q, want 7", got)
	}
	// 只有 key=log_retention_days 且 value=30 的记录被迁移，其它值为 30 的配置不受影响。
	if got := requireSettingValue(t, db, "model_filter"); got != "30" {
		t.Fatalf("model_filter = %q, want 30", got)
	}
	if got := requireSettingValue(t, db, "other_setting"); got != "30" {
		t.Fatalf("other_setting = %q, want 30", got)
	}

	// 再执行一次仍保持 7，验证幂等。
	run()
	if got := requireSettingValue(t, db, "log_retention_days"); got != "7" {
		t.Fatalf("log_retention_days after rerun = %q, want 7", got)
	}

	// 用户自定义 14 天保持不变。
	mustExecStatements(t, db, `UPDATE settings SET "value" = '14' WHERE "key" = 'log_retention_days'`)
	run()
	if got := requireSettingValue(t, db, "log_retention_days"); got != "14" {
		t.Fatalf("custom log_retention_days = %q, want 14", got)
	}

	// 缺少 settings 表时直接跳过。
	empty := openMigrationSQLiteDB(t)
	if err := migrateShortenDefaultLogRetention(empty); err != nil {
		t.Fatalf("missing settings table should be a no-op, got %v", err)
	}
}
