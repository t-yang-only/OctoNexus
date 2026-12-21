package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

const (
	channelKeysTableName           = "channel_keys"    // 渠道凭据表名。
	channelKeyMaxConcurrencyColumn = "max_concurrency" // 单凭据并发上限列。
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 25,
		Up:      migrateChannelKeyConcurrency,
	})
}

// channelKeyMaxConcurrencyColumnDefinition 按方言返回凭据并发上限列定义:
// SQLite 使用 INTEGER, MySQL 与 PostgreSQL 使用 BIGINT, 与 GORM 的 int 列类型保持一致。
func channelKeyMaxConcurrencyColumnDefinition(dialect string) string {
	if dialect == "sqlite" {
		return "INTEGER NOT NULL DEFAULT 0"
	}
	return "BIGINT NOT NULL DEFAULT 0"
}

// migrateChannelKeyConcurrency 为旧库的 channel_keys 补齐 max_concurrency 列, 0 表示不限制并发。
// 列已存在时跳过新增, 并兼容可能存在的 NULL 值; 表不存在时直接跳过, 保证全新安装与局部升级安全。
func migrateChannelKeyConcurrency(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable(channelKeysTableName) {
		return nil
	}
	if _, err := ensurePhysicalColumn(
		db,
		channelKeysTableName,
		channelKeyMaxConcurrencyColumn,
		channelKeyMaxConcurrencyColumnDefinition(db.Dialector.Name()),
	); err != nil {
		return err
	}
	statement := fmt.Sprintf(
		"UPDATE %s SET %s = 0 WHERE %s IS NULL",
		quoteIdent(db, channelKeysTableName),
		quoteIdent(db, channelKeyMaxConcurrencyColumn),
		quoteIdent(db, channelKeyMaxConcurrencyColumn),
	)
	if err := db.Exec(statement).Error; err != nil {
		return fmt.Errorf("failed to normalize %s.%s: %w", channelKeysTableName, channelKeyMaxConcurrencyColumn, err)
	}
	return nil
}
