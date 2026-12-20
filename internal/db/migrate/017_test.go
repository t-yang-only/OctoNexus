package migrate

import "testing"

type siteUserGroupRowForTest struct {
	ID                      int     // 主键。
	ProjectionDisabled      bool    // 是否禁用投影。
	ProjectionSuspended     bool    // 是否暂停投影。
	ProjectionSuspendReason string  // 暂停原因。
	ProjectionSuspendedAt   *string // 暂停时间。
	ModelSyncStatus         string  // 同步状态。
	ModelSyncMessage        string  // 同步消息。
	ModelSyncAuthoritative  bool    // 是否权威同步。
	ModelSyncModelCount     int     // 同步模型数。
	LastModelSyncAt         *string // 最近同步时间。
	LastModelSyncSuccessAt  *string // 最近成功同步时间。
	ModelSyncFailureCount   int     // 同步失败次数。
}

func TestMigrateSiteUserGroupProjectionFieldsPartialLegacyUpgrade(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_user_groups (id INTEGER PRIMARY KEY, site_account_id INTEGER NOT NULL, group_key TEXT NOT NULL)`,
		`INSERT INTO site_user_groups (id, site_account_id, group_key) VALUES (1, 1, 'default'), (2, 1, 'team')`,
	)
	for range 2 {
		if err := migrateSiteUserGroupProjectionFields(db); err != nil {
			t.Fatalf("migrateSiteUserGroupProjectionFields failed: %v", err)
		}
	}
	for _, column := range []string{
		"projection_disabled", "projection_suspended", "projection_suspend_reason",
		"projection_suspended_at", "model_sync_status", "model_sync_message",
		"model_sync_authoritative", "model_sync_model_count", "last_model_sync_at",
		"last_model_sync_success_at", "model_sync_failure_count",
	} {
		requireColumn(t, db, "site_user_groups", column)
	}

	mustExecStatements(t, db, `INSERT INTO site_user_groups (id, site_account_id, group_key) VALUES (3, 2, 'default')`)
	rows := make([]siteUserGroupRowForTest, 0)
	if err := db.Table("site_user_groups").
		Select(`id, projection_disabled, projection_suspended, projection_suspend_reason,
			projection_suspended_at, model_sync_status, model_sync_message,
			model_sync_authoritative, model_sync_model_count, last_model_sync_at,
			last_model_sync_success_at, model_sync_failure_count`).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("query migrated site_user_groups failed: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("site_user_groups rows = %d, want 3", len(rows))
	}
	for _, row := range rows {
		if row.ProjectionDisabled || row.ProjectionSuspended || row.ProjectionSuspendReason != "" ||
			row.ProjectionSuspendedAt != nil || row.ModelSyncStatus != "idle" ||
			row.ModelSyncMessage != "" || row.ModelSyncAuthoritative ||
			row.ModelSyncModelCount != 0 || row.LastModelSyncAt != nil ||
			row.LastModelSyncSuccessAt != nil || row.ModelSyncFailureCount != 0 {
			t.Errorf("row %d default values unexpected: %#v", row.ID, row)
		}
	}

	// 已有自定义状态在重复迁移时保持不变。
	mustExecStatements(t, db,
		`UPDATE site_user_groups SET
			projection_disabled = 1,
			projection_suspended = 1,
			projection_suspend_reason = 'quota',
			model_sync_status = 'synced',
			model_sync_message = 'ok',
			model_sync_authoritative = 1,
			model_sync_model_count = 7,
			model_sync_failure_count = 2,
			last_model_sync_at = '2026-01-02 03:04:05'
		 WHERE id = 2`,
	)
	if err := migrateSiteUserGroupProjectionFields(db); err != nil {
		t.Fatalf("repeat migration failed: %v", err)
	}
	var customized siteUserGroupRowForTest
	if err := db.Table("site_user_groups").
		Select(`id, projection_disabled, projection_suspended, projection_suspend_reason,
			projection_suspended_at, model_sync_status, model_sync_message,
			model_sync_authoritative, model_sync_model_count, last_model_sync_at,
			last_model_sync_success_at, model_sync_failure_count`).
		Where("id = 2").
		Take(&customized).Error; err != nil {
		t.Fatalf("query customized site_user_group failed: %v", err)
	}
	if !customized.ProjectionDisabled || !customized.ProjectionSuspended ||
		customized.ProjectionSuspendReason != "quota" || customized.ModelSyncStatus != "synced" ||
		customized.ModelSyncMessage != "ok" || !customized.ModelSyncAuthoritative ||
		customized.ModelSyncModelCount != 7 || customized.ModelSyncFailureCount != 2 ||
		customized.LastModelSyncAt == nil {
		t.Fatalf("customized site_user_group changed after repeat migration: %#v", customized)
	}
}

func TestMigrateSiteUserGroupProjectionFieldsResetsBlankStatusRows(t *testing.T) {
	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_user_groups (
			id INTEGER PRIMARY KEY,
			site_account_id INTEGER NOT NULL,
			group_key TEXT NOT NULL,
			projection_disabled BOOLEAN,
			projection_suspended BOOLEAN,
			projection_suspend_reason TEXT,
			projection_suspended_at DATETIME,
			model_sync_status VARCHAR(32),
			model_sync_message TEXT,
			model_sync_authoritative BOOLEAN,
			model_sync_model_count INTEGER,
			last_model_sync_at DATETIME,
			last_model_sync_success_at DATETIME,
			model_sync_failure_count INTEGER
		)`,
		`INSERT INTO site_user_groups (id, site_account_id, group_key, projection_suspended, model_sync_status, model_sync_authoritative, model_sync_model_count, model_sync_failure_count)
		 VALUES (1, 1, 'default', 1, '', 1, 9, 3)`,
	)
	if err := migrateSiteUserGroupProjectionFields(db); err != nil {
		t.Fatalf("migrateSiteUserGroupProjectionFields failed: %v", err)
	}
	var row siteUserGroupRowForTest
	if err := db.Table("site_user_groups").
		Select(`id, projection_disabled, projection_suspended, projection_suspend_reason,
			projection_suspended_at, model_sync_status, model_sync_message,
			model_sync_authoritative, model_sync_model_count, last_model_sync_at,
			last_model_sync_success_at, model_sync_failure_count`).
		Where("id = 1").
		Take(&row).Error; err != nil {
		t.Fatalf("query site_user_group failed: %v", err)
	}
	if row.ModelSyncStatus != "idle" || row.ProjectionSuspended || row.ModelSyncAuthoritative ||
		row.ModelSyncModelCount != 0 || row.ModelSyncFailureCount != 0 ||
		row.ProjectionSuspendReason != "" || row.ModelSyncMessage != "" || row.ProjectionDisabled {
		t.Fatalf("blank status row was not normalized: %#v", row)
	}
}

func TestMigrateSiteUserGroupProjectionFieldsFreshSchemaAndMissingTables(t *testing.T) {
	empty := openMigrationSQLiteDB(t)
	for range 2 {
		if err := migrateSiteUserGroupProjectionFields(empty); err != nil {
			t.Fatalf("missing table should be a no-op, got %v", err)
		}
	}

	db := openMigrationSQLiteDB(t)
	mustExecStatements(t, db,
		`CREATE TABLE site_user_groups (
			id INTEGER PRIMARY KEY,
			site_account_id INTEGER NOT NULL,
			group_key TEXT NOT NULL,
			projection_disabled BOOLEAN NOT NULL DEFAULT FALSE,
			projection_suspended BOOLEAN NOT NULL DEFAULT FALSE,
			projection_suspend_reason TEXT NOT NULL DEFAULT '',
			projection_suspended_at DATETIME,
			model_sync_status VARCHAR(32) NOT NULL DEFAULT 'idle',
			model_sync_message TEXT NOT NULL DEFAULT '',
			model_sync_authoritative BOOLEAN NOT NULL DEFAULT FALSE,
			model_sync_model_count INTEGER NOT NULL DEFAULT 0,
			last_model_sync_at DATETIME,
			last_model_sync_success_at DATETIME,
			model_sync_failure_count INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO site_user_groups (id, site_account_id, group_key, model_sync_status, model_sync_message, model_sync_model_count)
		 VALUES (1, 1, 'default', 'synced', 'done', 4)`,
	)
	for range 2 {
		if err := migrateSiteUserGroupProjectionFields(db); err != nil {
			t.Fatalf("fresh schema migration failed: %v", err)
		}
	}
	var row siteUserGroupRowForTest
	if err := db.Table("site_user_groups").
		Select(`id, projection_disabled, projection_suspended, projection_suspend_reason,
			projection_suspended_at, model_sync_status, model_sync_message,
			model_sync_authoritative, model_sync_model_count, last_model_sync_at,
			last_model_sync_success_at, model_sync_failure_count`).
		Where("id = 1").
		Take(&row).Error; err != nil {
		t.Fatalf("query site_user_group failed: %v", err)
	}
	if row.ModelSyncStatus != "synced" || row.ModelSyncMessage != "done" || row.ModelSyncModelCount != 4 {
		t.Fatalf("fresh schema row changed: %#v", row)
	}
}
