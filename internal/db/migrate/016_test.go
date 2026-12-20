package migrate

import "testing"

func TestMigrateSiteAccountsAndTokensFieldsPartialLegacyUpgrade(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_accounts (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE site_tokens (id INTEGER PRIMARY KEY, token TEXT NOT NULL)`,
		`INSERT INTO site_accounts (id, name) VALUES (1, 'acct-1')`,
		`INSERT INTO site_tokens (id, token) VALUES
			(1, 'real-token-value'),
			(2, 'sk-ab***xyz'),
			(3, 'sk-••••abcd'),
			(4, '')`,
	)

	for range 2 {
		if err := migrateSiteAccountsAndTokensFields(db); err != nil {
			t.Fatalf("migrateSiteAccountsAndTokensFields failed: %v", err)
		}
	}

	for _, column := range []string{"refresh_token", "token_expires_at", "today_income"} {
		requireColumn(t, db, "site_accounts", column)
	}
	requireColumn(t, db, "site_tokens", "value_status")

	type accountRow struct {
		RefreshToken   string
		TokenExpiresAt int64
		TodayIncome    float64
	}
	var account accountRow
	if err := db.Table("site_accounts").
		Select("refresh_token, token_expires_at, today_income").
		Where("id = 1").
		Take(&account).Error; err != nil {
		t.Fatalf("query migrated site_account failed: %v", err)
	}
	if account.RefreshToken != "" || account.TokenExpiresAt != 0 || account.TodayIncome != 0 {
		t.Fatalf("site_account defaults = %#v, want empty/0/0", account)
	}
	mustExecStatements(t, db, `INSERT INTO site_accounts (id, name) VALUES (2, 'acct-2')`)
	if err := db.Table("site_accounts").
		Select("refresh_token, token_expires_at, today_income").
		Where("id = 2").
		Take(&account).Error; err != nil {
		t.Fatalf("query inserted site_account failed: %v", err)
	}
	if account.RefreshToken != "" || account.TokenExpiresAt != 0 || account.TodayIncome != 0 {
		t.Fatalf("inserted site_account defaults = %#v, want empty/0/0", account)
	}

	type tokenRow struct {
		ID          int
		ValueStatus string `gorm:"column:value_status"`
	}
	rows := make([]tokenRow, 0)
	if err := db.Table("site_tokens").Select("id, value_status").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("query migrated site_tokens failed: %v", err)
	}
	want := []string{"ready", "masked_pending", "masked_pending", "ready"}
	if len(rows) != len(want) {
		t.Fatalf("site_tokens rows = %d, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if row.ValueStatus != want[i] {
			t.Errorf("site_token %d value_status = %q, want %q", row.ID, row.ValueStatus, want[i])
		}
	}
}

func TestMigrateSiteAccountsAndTokensFieldsNormalizesPartialColumns(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_tokens (id INTEGER PRIMARY KEY, token TEXT NOT NULL, value_status TEXT)`,
		`INSERT INTO site_tokens (id, token, value_status) VALUES
			(1, 'plain', 'ready'),
			(2, 'masked**value', ''),
			(3, 'another-token', NULL),
			(4, 'unicode-•-mask', 'ready')`,
	)
	if err := migrateSiteAccountsAndTokensFields(db); err != nil {
		t.Fatalf("migrateSiteAccountsAndTokensFields failed: %v", err)
	}
	type tokenRow struct {
		ID          int
		ValueStatus string `gorm:"column:value_status"`
	}
	rows := make([]tokenRow, 0)
	if err := db.Table("site_tokens").Select("id, value_status").Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("query site_tokens failed: %v", err)
	}
	want := []string{"ready", "masked_pending", "ready", "masked_pending"}
	for i, row := range rows {
		if row.ValueStatus != want[i] {
			t.Errorf("site_token %d value_status = %q, want %q", row.ID, row.ValueStatus, want[i])
		}
	}
}

func TestMigrateSiteAccountsAndTokensFieldsFreshSchemaAndMissingTables(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateSiteAccountsAndTokensFields(empty); err != nil {
			t.Fatalf("missing tables should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_accounts (
			id INTEGER PRIMARY KEY,
			refresh_token VARCHAR(4096) NOT NULL DEFAULT '',
			token_expires_at BIGINT NOT NULL DEFAULT 0,
			today_income REAL NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE site_tokens (
			id INTEGER PRIMARY KEY,
			token TEXT NOT NULL,
			value_status VARCHAR(32) NOT NULL DEFAULT 'ready'
		)`,
		`INSERT INTO site_accounts (id, refresh_token, token_expires_at, today_income) VALUES (1, 'rt-value', 1700000000000, 12.5)`,
		`INSERT INTO site_tokens (id, token, value_status) VALUES (1, 'plain-token', 'ready')`,
	)
	for range 2 {
		if err := migrateSiteAccountsAndTokensFields(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	type accountRow struct {
		RefreshToken   string
		TokenExpiresAt int64
		TodayIncome    float64
	}
	var account accountRow
	if err := db.Table("site_accounts").
		Select("refresh_token, token_expires_at, today_income").
		Where("id = 1").
		Take(&account).Error; err != nil {
		t.Fatalf("query site_account failed: %v", err)
	}
	if account.RefreshToken != "rt-value" || account.TokenExpiresAt != 1700000000000 || account.TodayIncome != 12.5 {
		t.Fatalf("fresh site_account values changed: %#v", account)
	}
}
