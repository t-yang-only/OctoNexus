package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 17,
		Up:      migrateSiteUserGroupProjectionFields,
	})
}

// migrateSiteUserGroupProjectionFields 合并 Hureru 015+016:
// 为 site_user_groups 补齐投影状态与模型同步状态字段，并为空状态行写入安全默认值。
func migrateSiteUserGroupProjectionFields(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("site_user_groups") {
		return nil
	}
	columns := []struct {
		name       string // 列名。
		definition string // 列定义。
	}{
		{"projection_disabled", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"projection_suspended", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"projection_suspend_reason", textColumnDefinition(db, 2048, "")},
		{"projection_suspended_at", timestampColumnDefinition(db)},
		{"model_sync_status", "VARCHAR(32) NOT NULL DEFAULT 'idle'"},
		{"model_sync_message", textColumnDefinition(db, 2048, "")},
		{"model_sync_authoritative", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"model_sync_model_count", "INTEGER NOT NULL DEFAULT 0"},
		{"last_model_sync_at", timestampColumnDefinition(db)},
		{"last_model_sync_success_at", timestampColumnDefinition(db)},
		{"model_sync_failure_count", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, column := range columns {
		if _, err := ensurePhysicalColumn(db, "site_user_groups", column.name, column.definition); err != nil {
			return err
		}
	}

	// 与 Hureru 016 一致: 空同步状态视为历史默认行，重置其投影状态与计数。
	if err := db.Exec(
		`UPDATE site_user_groups SET
			model_sync_status = 'idle',
			projection_suspended = FALSE,
			model_sync_authoritative = FALSE,
			model_sync_model_count = 0,
			model_sync_failure_count = 0
		WHERE model_sync_status IS NULL OR model_sync_status = ''`,
	).Error; err != nil {
		return fmt.Errorf("failed to backfill site_user_groups.model_sync_status: %w", err)
	}

	normalizations := []string{
		"UPDATE site_user_groups SET projection_disabled = FALSE WHERE projection_disabled IS NULL",
		"UPDATE site_user_groups SET projection_suspended = FALSE WHERE projection_suspended IS NULL",
		"UPDATE site_user_groups SET projection_suspend_reason = '' WHERE projection_suspend_reason IS NULL",
		"UPDATE site_user_groups SET model_sync_message = '' WHERE model_sync_message IS NULL",
		"UPDATE site_user_groups SET model_sync_authoritative = FALSE WHERE model_sync_authoritative IS NULL",
		"UPDATE site_user_groups SET model_sync_model_count = 0 WHERE model_sync_model_count IS NULL",
		"UPDATE site_user_groups SET model_sync_failure_count = 0 WHERE model_sync_failure_count IS NULL",
	}
	for _, statement := range normalizations {
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("failed to normalize site_user_groups columns: %w", err)
		}
	}
	return nil
}
