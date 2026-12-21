package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 22,
		Up:      migrateChannelModelMetadata,
	})
}

// migrateChannelModelMetadata 为 channel_models 补充模型元数据列:
//   - max_context_tokens / max_output_tokens: 非负整数, 默认 0 表示未配置;
//   - capabilities: 可空文本, 存放 JSON 数组, 旧行保持 NULL。
//
// 三列均按物理列是否存在判断补列, 可重复执行, 兼容 SQLite, MySQL 与 PostgreSQL。
func migrateChannelModelMetadata(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("channel_models") {
		return nil
	}
	if _, err := ensurePhysicalColumn(
		db, "channel_models", "max_context_tokens",
		"INTEGER NOT NULL DEFAULT 0",
	); err != nil {
		return err
	}
	if _, err := ensurePhysicalColumn(
		db, "channel_models", "max_output_tokens",
		"INTEGER NOT NULL DEFAULT 0",
	); err != nil {
		return err
	}
	if _, err := ensurePhysicalColumn(
		db, "channel_models", "capabilities",
		"TEXT",
	); err != nil {
		return err
	}
	return nil
}
