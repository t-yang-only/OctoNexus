package migrate

import (
	"fmt"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 23,
		Up:      migrateRoutePolicyColumns,
	})
}

// migrateRoutePolicyColumns 补齐路由策略相关列:
//   - channels.route_policy: 渠道级覆盖策略 JSON, 可空, 旧渠道为空表示不覆盖;
//   - groups.route_policy_mode: 分组策略来源, 默认 custom, 空值与 NULL 回填为 custom。
//
// 两个列都按物理列是否存在判断后再添加, 可在 SQLite, MySQL 与 PostgreSQL 上重复执行。
func migrateRoutePolicyColumns(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if _, err := ensurePhysicalColumn(db, "channels", "route_policy", "TEXT NULL"); err != nil {
		return err
	}
	if _, err := ensurePhysicalColumn(
		db, "groups", "route_policy_mode",
		"VARCHAR(32) NOT NULL DEFAULT 'custom'",
	); err != nil {
		return err
	}
	if !db.Migrator().HasTable("groups") || !hasPhysicalColumn(db, "groups", "route_policy_mode") {
		return nil
	}
	statement := fmt.Sprintf(
		"UPDATE %s SET %s = ? WHERE %s IS NULL OR %s = ''",
		quoteIdent(db, "groups"),
		quoteIdent(db, "route_policy_mode"),
		quoteIdent(db, "route_policy_mode"),
		quoteIdent(db, "route_policy_mode"),
	)
	if err := db.Exec(statement, model.GroupRoutePolicyModeCustom).Error; err != nil {
		return fmt.Errorf("failed to backfill groups.route_policy_mode: %w", err)
	}
	return nil
}
