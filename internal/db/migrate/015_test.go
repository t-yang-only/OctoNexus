package migrate

import "testing"

type siteModelRowForTest struct {
	ID              int    // 主键。
	GroupKey        string // 分组键。
	ModelName       string // 模型名。
	RouteType       string // 路由类型。
	RouteSource     string // 路由来源。
	ManualOverride  bool   // 是否人工覆盖。
	RouteRawPayload string // 路由原始负载。
	Disabled        bool   // 是否禁用。
}

func TestMigrateSiteModelsAndGroupCompatibilityPartialLegacyUpgrade(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_accounts (id INTEGER PRIMARY KEY, site_id INTEGER NOT NULL)`,
		`CREATE TABLE site_models (
			id INTEGER PRIMARY KEY,
			site_account_id INTEGER NOT NULL,
			model_name TEXT NOT NULL,
			source TEXT
		)`,
		`CREATE UNIQUE INDEX idx_site_account_model ON site_models(site_account_id, model_name)`,
		`CREATE TABLE site_disabled_models (id INTEGER PRIMARY KEY, site_id INTEGER NOT NULL, model_name TEXT NOT NULL)`,
		`CREATE TABLE "groups" (id INTEGER PRIMARY KEY, name TEXT)`,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT)`,
		`INSERT INTO site_accounts (id, site_id) VALUES (1, 10), (2, 10), (3, 20)`,
		`INSERT INTO site_models (id, site_account_id, model_name, source) VALUES
			(1, 1, 'claude-3-5-sonnet', 'sync'),
			(2, 2, 'gemini-2.5-pro', 'sync'),
			(3, 1, 'text-embedding-3-small', 'sync'),
			(4, 3, 'gpt-4o', 'sync')`,
		`INSERT INTO site_disabled_models (id, site_id, model_name) VALUES
			(1, 10, 'claude-3-5-sonnet'),
			(2, 20, 'gpt-4o'),
			(3, 10, 'claude-3-5-sonnet')`,
		`INSERT INTO "groups" (id, name) VALUES (1, 'legacy-group')`,
		`INSERT INTO channels (id, name) VALUES (1, 'legacy-channel')`,
	)

	for range 2 {
		if err := migrateSiteModelsAndGroupCompatibility(db); err != nil {
			t.Fatalf("migrateSiteModelsAndGroupCompatibility failed: %v", err)
		}
	}

	for _, column := range []string{
		"group_key", "route_type", "route_source", "manual_override",
		"route_raw_payload", "route_updated_at", "disabled",
	} {
		requireColumn(t, db, "site_models", column)
	}
	requireColumn(t, db, "groups", "match_regex")
	requireColumn(t, db, "channels", "auto_group")
	if db.Migrator().HasTable("site_disabled_models") {
		t.Fatalf("expected legacy site_disabled_models to be dropped")
	}
	requireNoIndex(t, db, "site_models", "idx_site_account_model")
	requireSQLiteIndexColumns(t, db, "site_models", "idx_site_account_group_model",
		[]string{"site_account_id", "group_key", "model_name"})

	rows := make([]siteModelRowForTest, 0)
	if err := db.Table("site_models").
		Select("id, group_key, model_name, route_type, route_source, manual_override, route_raw_payload, disabled").
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("query migrated site_models failed: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("site_models rows = %d, want 4", len(rows))
	}
	want := []struct {
		routeType string
		disabled  bool
	}{
		{"anthropic", true},
		{"gemini", false},
		{"openai_embedding", false},
		{"openai_chat", true},
	}
	for i, row := range rows {
		if row.GroupKey != "default" {
			t.Errorf("row %d group_key = %q, want default", row.ID, row.GroupKey)
		}
		if row.RouteType != want[i].routeType {
			t.Errorf("row %d route_type = %q, want %q", row.ID, row.RouteType, want[i].routeType)
		}
		if row.RouteSource != "sync_inferred" {
			t.Errorf("row %d route_source = %q, want sync_inferred", row.ID, row.RouteSource)
		}
		if row.ManualOverride {
			t.Errorf("row %d manual_override = true, want false", row.ID)
		}
		if row.RouteRawPayload != "" {
			t.Errorf("row %d route_raw_payload = %q, want empty", row.ID, row.RouteRawPayload)
		}
		if row.Disabled != want[i].disabled {
			t.Errorf("row %d disabled = %v, want %v", row.ID, row.Disabled, want[i].disabled)
		}
	}
	type scalarCount struct {
		Count int64 `gorm:"column:count"` // 计数。
	}
	var nullUpdated scalarCount
	if err := db.Raw("SELECT COUNT(*) AS count FROM site_models WHERE route_updated_at IS NULL").Scan(&nullUpdated).Error; err != nil {
		t.Fatalf("count null route_updated_at failed: %v", err)
	}
	if nullUpdated.Count != 0 {
		t.Fatalf("rows with null route_updated_at = %d, want 0", nullUpdated.Count)
	}

	// 旧分组索引已删除，同一账号可在不同分组下保存同名模型；同分组仍受新唯一索引约束。
	mustExecStatements(t, db,
		`INSERT INTO site_models (id, site_account_id, group_key, model_name, source, route_type, route_source, manual_override, route_raw_payload, disabled)
		 VALUES (5, 1, 'team-a', 'claude-3-5-sonnet', 'sync', 'anthropic', 'sync_inferred', 0, '', 0)`,
	)
	if err := db.Exec(
		`INSERT INTO site_models (id, site_account_id, group_key, model_name, source, route_type, route_source, manual_override, route_raw_payload, disabled)
		 VALUES (6, 1, 'team-a', 'claude-3-5-sonnet', 'sync', 'anthropic', 'sync_inferred', 0, '', 0)`,
	).Error; err == nil {
		t.Fatalf("expected duplicate model in same account/group to violate unique index")
	}

	// 旧分组表数据保留，match_regex 默认值为空串；channels.auto_group 默认 0。
	type scalarString struct {
		Value string `gorm:"column:value"` // 字符串值。
	}
	type scalarInt struct {
		Value int64 `gorm:"column:value"` // 整数值。
	}
	var matchRegex scalarString
	if err := db.Raw(`SELECT COALESCE(match_regex, '') AS value FROM "groups" WHERE id = 1`).Scan(&matchRegex).Error; err != nil {
		t.Fatalf("query groups.match_regex failed: %v", err)
	}
	if matchRegex.Value != "" {
		t.Fatalf("groups.match_regex = %q, want empty string", matchRegex.Value)
	}
	mustExecStatements(t, db, `INSERT INTO "groups" (id, name) VALUES (2, 'new-group')`)
	if err := db.Raw(`SELECT COALESCE(match_regex, '') AS value FROM "groups" WHERE id = 2`).Scan(&matchRegex).Error; err != nil {
		t.Fatalf("query inserted groups.match_regex failed: %v", err)
	}
	if matchRegex.Value != "" {
		t.Fatalf("inserted group match_regex = %q, want empty default", matchRegex.Value)
	}
	var autoGroup scalarInt
	if err := db.Raw("SELECT auto_group AS value FROM channels WHERE id = 1").Scan(&autoGroup).Error; err != nil {
		t.Fatalf("query channels.auto_group failed: %v", err)
	}
	if autoGroup.Value != 0 {
		t.Fatalf("legacy channel auto_group = %d, want 0", autoGroup.Value)
	}
	mustExecStatements(t, db, `INSERT INTO channels (id, name) VALUES (2, 'new-channel')`)
	if err := db.Raw("SELECT auto_group AS value FROM channels WHERE id = 2").Scan(&autoGroup).Error; err != nil {
		t.Fatalf("query inserted channels.auto_group failed: %v", err)
	}
	if autoGroup.Value != 0 {
		t.Fatalf("inserted channel auto_group = %d, want 0", autoGroup.Value)
	}

	// 人工覆盖的路由在重复执行时保持不变。
	mustExecStatements(t, db,
		`UPDATE site_models SET group_key = 'team-x', route_type = 'openai_response',
			route_source = 'manual_override', manual_override = 1, route_raw_payload = '{"manual":true}'
		 WHERE id = 1`,
	)
	if err := migrateSiteModelsAndGroupCompatibility(db); err != nil {
		t.Fatalf("repeat migration failed: %v", err)
	}
	var protected siteModelRowForTest
	if err := db.Table("site_models").
		Select("id, group_key, model_name, route_type, route_source, manual_override, route_raw_payload, disabled").
		Where("id = 1").
		Take(&protected).Error; err != nil {
		t.Fatalf("query protected site_model failed: %v", err)
	}
	if protected.GroupKey != "team-x" || protected.RouteType != "openai_response" ||
		protected.RouteSource != "manual_override" || !protected.ManualOverride ||
		protected.RouteRawPayload != `{"manual":true}` || !protected.Disabled {
		t.Fatalf("manual site_model row changed after repeat migration: %#v", protected)
	}
}

func TestMigrateSiteModelsAndGroupCompatibilityFreshSchemaNoop(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_accounts (id INTEGER PRIMARY KEY, site_id INTEGER NOT NULL)`,
		`CREATE TABLE site_models (
			id INTEGER PRIMARY KEY,
			site_account_id INTEGER NOT NULL,
			group_key TEXT NOT NULL DEFAULT 'default',
			model_name TEXT NOT NULL,
			source TEXT,
			route_type VARCHAR(32) NOT NULL DEFAULT 'openai_chat',
			route_source VARCHAR(32) NOT NULL DEFAULT 'sync_inferred',
			manual_override BOOLEAN NOT NULL DEFAULT FALSE,
			route_raw_payload TEXT NOT NULL DEFAULT '',
			route_updated_at DATETIME,
			disabled BOOLEAN NOT NULL DEFAULT FALSE
		)`,
		`CREATE UNIQUE INDEX idx_site_account_group_model ON site_models(site_account_id, group_key, model_name)`,
		`CREATE TABLE "groups" (id INTEGER PRIMARY KEY, name TEXT, match_regex TEXT DEFAULT '^gpt-5')`,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT, auto_group INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO site_accounts (id, site_id) VALUES (1, 10)`,
		`INSERT INTO site_models (id, site_account_id, group_key, model_name, source, route_type, route_source, manual_override, route_raw_payload, route_updated_at, disabled)
		 VALUES (1, 1, 'default', 'gpt-4o', 'sync', 'openai_response', 'manual_override', 1, '{"keep":true}', '2026-01-02 03:04:05', 1)`,
		`INSERT INTO "groups" (id, name) VALUES (1, 'g1')`,
		`INSERT INTO channels (id, name) VALUES (1, 'c1')`,
	)

	for range 2 {
		if err := migrateSiteModelsAndGroupCompatibility(db); err != nil {
			t.Fatalf("migrateSiteModelsAndGroupCompatibility on fresh schema failed: %v", err)
		}
	}

	type freshRow struct {
		ID               int
		GroupKey         string `gorm:"column:group_key"`
		RouteType        string `gorm:"column:route_type"`
		RouteSource      string `gorm:"column:route_source"`
		ManualOverride   bool
		RouteRawPayload  string `gorm:"column:route_raw_payload"`
		RouteUpdatedText string `gorm:"column:route_updated_text"`
		Disabled         bool
	}
	var row freshRow
	if err := db.Raw(`SELECT id, group_key, route_type, route_source, manual_override, route_raw_payload,
		CAST(route_updated_at AS TEXT) AS route_updated_text, disabled
		FROM site_models WHERE id = 1`).Scan(&row).Error; err != nil {
		t.Fatalf("query fresh site_model failed: %v", err)
	}
	if row.GroupKey != "default" || row.RouteType != "openai_response" ||
		row.RouteSource != "manual_override" || !row.ManualOverride ||
		row.RouteRawPayload != `{"keep":true}` ||
		row.RouteUpdatedText != "2026-01-02 03:04:05" || !row.Disabled {
		t.Fatalf("fresh schema site_model changed unexpectedly: %#v", row)
	}
	type scalarString struct {
		Value string `gorm:"column:value"` // 字符串值。
	}
	var matchRegex scalarString
	if err := db.Raw(`SELECT match_regex AS value FROM "groups" WHERE id = 1`).Scan(&matchRegex).Error; err != nil {
		t.Fatalf("query groups.match_regex failed: %v", err)
	}
	if matchRegex.Value != "^gpt-5" {
		t.Fatalf("fresh schema groups.match_regex changed to %q", matchRegex.Value)
	}
	requireSQLiteIndexColumns(t, db, "site_models", "idx_site_account_group_model",
		[]string{"site_account_id", "group_key", "model_name"})
}

func TestMigrateSiteModelsAndGroupCompatibilityMissingTablesNoop(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateSiteModelsAndGroupCompatibility(db); err != nil {
			t.Fatalf("missing tables should be a no-op, got %v", err)
		}
	}
}
