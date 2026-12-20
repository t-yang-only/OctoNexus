package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 14,
		Up:      migrateShortenDefaultLogRetention,
	})
}

// migrateShortenDefaultLogRetention 把旧版默认的 30 天日志保留期改为 7 天。
// 只迁移仍为旧默认值 30 的记录，用户自行设置的其他天数保持不变。
// 不引用 model 包中的配置键常量，避免分支间编译依赖；key 为保留字，按方言加引号。
func migrateShortenDefaultLogRetention(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("settings") ||
		!hasPhysicalColumn(db, "settings", "key") ||
		!hasPhysicalColumn(db, "settings", "value") {
		return nil
	}
	statement := fmt.Sprintf(
		"UPDATE %s SET %s = ? WHERE %s = ? AND %s = ?",
		quoteIdent(db, "settings"),
		quoteIdent(db, "value"),
		quoteIdent(db, "key"),
		quoteIdent(db, "value"),
	)
	if err := db.Exec(statement, logRetentionDefaultValue, logRetentionSettingKey, "30").Error; err != nil {
		return fmt.Errorf("failed to shorten default log retention: %w", err)
	}
	return nil
}
