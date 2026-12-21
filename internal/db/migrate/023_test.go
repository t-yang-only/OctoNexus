package migrate

import "testing"

func TestMigrateRoutePolicyColumnsLegacyTables(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT NOT NULL, route_policy_mode VARCHAR(32))`,
		`INSERT INTO channels (id, name) VALUES (1, 'legacy-channel')`,
		`INSERT INTO groups (id, name, route_policy_mode) VALUES
			(1, 'legacy-null', NULL),
			(2, 'legacy-empty', ''),
			(3, 'legacy-inherit', 'inherit')`,
	)
	for range 2 {
		if err := migrateRoutePolicyColumns(db); err != nil {
			t.Fatalf("migrateRoutePolicyColumns failed: %v", err)
		}
	}
	requireColumn(t, db, "channels", "route_policy")
	requireColumn(t, db, "groups", "route_policy_mode")

	// 新增的 channels.route_policy 可为空, 旧渠道行保持 NULL。
	type channelRow struct {
		ID          int     `gorm:"column:id"`           // 主键。
		RoutePolicy *string `gorm:"column:route_policy"` // 路由策略覆盖 JSON。
	}
	channels := make([]channelRow, 0)
	if err := db.Table("channels").Select("id, route_policy").Find(&channels).Error; err != nil {
		t.Fatalf("query channels failed: %v", err)
	}
	if len(channels) != 1 || channels[0].RoutePolicy != nil {
		t.Fatalf("legacy channel route_policy = %+v, want NULL", channels)
	}

	type groupRow struct {
		ID              int    `gorm:"column:id"`                // 主键。
		RoutePolicyMode string `gorm:"column:route_policy_mode"` // 路由策略来源。
	}
	groups := make([]groupRow, 0)
	if err := db.Table("groups").Select("id, route_policy_mode").Order("id ASC").Find(&groups).Error; err != nil {
		t.Fatalf("query groups failed: %v", err)
	}
	want := []string{"custom", "custom", "inherit"}
	if len(groups) != len(want) {
		t.Fatalf("groups rows = %d, want %d", len(groups), len(want))
	}
	for i, row := range groups {
		if row.RoutePolicyMode != want[i] {
			t.Errorf("group %d route_policy_mode = %q, want %q", row.ID, row.RoutePolicyMode, want[i])
		}
	}
}

func TestMigrateRoutePolicyColumnsFreshSchemaAndMissingTables(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateRoutePolicyColumns(empty); err != nil {
			t.Fatalf("missing tables should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE channels (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			route_policy TEXT NULL
		)`,
		`CREATE TABLE groups (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			route_policy_mode VARCHAR(32) NOT NULL DEFAULT 'custom'
		)`,
		`INSERT INTO channels (id, name, route_policy) VALUES
			(1, 'plain-channel', NULL),
			(2, 'inherited-channel', '{"member_max_attempts":5}')`,
		`INSERT INTO groups (id, name, route_policy_mode) VALUES
			(1, 'custom-group', 'custom'),
			(2, 'inherit-group', 'inherit'),
			(3, 'blank-group', '')`,
	)
	for range 2 {
		if err := migrateRoutePolicyColumns(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	type channelRow struct {
		ID          int     `gorm:"column:id"`           // 主键。
		RoutePolicy *string `gorm:"column:route_policy"` // 路由策略覆盖 JSON。
	}
	channels := make([]channelRow, 0)
	if err := db.Table("channels").Select("id, route_policy").Order("id ASC").Find(&channels).Error; err != nil {
		t.Fatalf("query channels failed: %v", err)
	}
	if len(channels) != 2 || channels[0].RoutePolicy != nil ||
		channels[1].RoutePolicy == nil || *channels[1].RoutePolicy != `{"member_max_attempts":5}` {
		t.Fatalf("fresh channels route_policy changed: %+v", channels)
	}
	type groupRow struct {
		ID              int    `gorm:"column:id"`                // 主键。
		RoutePolicyMode string `gorm:"column:route_policy_mode"` // 路由策略来源。
	}
	groups := make([]groupRow, 0)
	if err := db.Table("groups").Select("id, route_policy_mode").Order("id ASC").Find(&groups).Error; err != nil {
		t.Fatalf("query groups failed: %v", err)
	}
	want := []string{"custom", "inherit", "custom"}
	if len(groups) != len(want) {
		t.Fatalf("groups rows = %d, want %d", len(groups), len(want))
	}
	for i, row := range groups {
		if row.RoutePolicyMode != want[i] {
			t.Errorf("group %d route_policy_mode = %q, want %q", row.ID, row.RoutePolicyMode, want[i])
		}
	}
}
