package migrate

import "testing"

func TestMigrateUnifyAPIPlatformLegacySites(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE sites (id INTEGER PRIMARY KEY, name TEXT NOT NULL, platform VARCHAR(32) NOT NULL)`,
		`INSERT INTO sites (id, name, platform) VALUES
			(1, 'openai-site', 'openai'),
			(2, 'claude-site', 'claude'),
			(3, 'gemini-site', 'gemini'),
			(4, 'newapi-site', 'new-api'),
			(5, 'api-site', 'api')`,
	)
	for range 2 {
		if err := migrateUnifyAPIPlatform(db); err != nil {
			t.Fatalf("migrateUnifyAPIPlatform failed: %v", err)
		}
	}
	requireColumn(t, db, "sites", "default_route_type")

	type siteRow struct {
		ID               int    // 主键。
		Platform         string // 平台。
		DefaultRouteType string `gorm:"column:default_route_type"` // 默认路由类型。
	}
	rows := make([]siteRow, 0)
	if err := db.Table("sites").
		Select("id, platform, default_route_type").
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("query migrated sites failed: %v", err)
	}
	want := []struct {
		platform  string
		routeType string
	}{
		{"api", "openai_chat"},
		{"api", "anthropic"},
		{"api", "gemini"},
		{"new-api", ""},
		{"api", ""},
	}
	if len(rows) != len(want) {
		t.Fatalf("sites rows = %d, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if row.Platform != want[i].platform || row.DefaultRouteType != want[i].routeType {
			t.Errorf("site %d = platform %q default_route_type %q, want %q/%q",
				row.ID, row.Platform, row.DefaultRouteType, want[i].platform, want[i].routeType)
		}
	}
}

func TestMigrateUnifyAPIPlatformFreshSchemaAndMissingTables(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateUnifyAPIPlatform(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE sites (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			platform VARCHAR(32) NOT NULL,
			default_route_type VARCHAR(32) NOT NULL DEFAULT ''
		)`,
		`INSERT INTO sites (id, name, platform, default_route_type) VALUES
			(1, 'api-site', 'api', ''),
			(2, 'custom-claude', 'claude', 'custom_route')`,
	)
	for range 2 {
		if err := migrateUnifyAPIPlatform(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	type siteRow struct {
		ID               int    // 主键。
		Platform         string // 平台。
		DefaultRouteType string `gorm:"column:default_route_type"` // 默认路由类型。
	}
	rows := make([]siteRow, 0)
	if err := db.Table("sites").
		Select("id, platform, default_route_type").
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("query sites failed: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("sites rows = %d, want 2", len(rows))
	}
	if rows[0].Platform != "api" || rows[0].DefaultRouteType != "" {
		t.Fatalf("fresh api site changed: %#v", rows[0])
	}
	if rows[1].Platform != "api" || rows[1].DefaultRouteType != "custom_route" {
		t.Fatalf("legacy claude site should normalize platform while preserving route type: %#v", rows[1])
	}
}
