package migrate

import (
	"fmt"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 27,
		Up:      migrateChannelWSMode,
	})
}

// migrateChannelWSMode 为旧库的 channels 补充上游 WebSocket 传输模式列:
//   - ws_mode: auto 表示 WS 优先失败回退 HTTP, off 表示仅 HTTP, 默认 auto;
//   - 历史行的 NULL 与空串统一回填为 auto, 已有值保持不变。
//
// 列已存在时跳过新增, 可在 SQLite, MySQL 与 PostgreSQL 上重复执行。
func migrateChannelWSMode(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("channels") {
		return nil
	}
	if _, err := ensurePhysicalColumn(
		db, "channels", "ws_mode",
		"VARCHAR(16) NOT NULL DEFAULT 'auto'",
	); err != nil {
		return err
	}
	if !hasPhysicalColumn(db, "channels", "ws_mode") {
		return nil
	}
	statement := fmt.Sprintf(
		"UPDATE %s SET %s = ? WHERE %s IS NULL OR %s = ''",
		quoteIdent(db, "channels"),
		quoteIdent(db, "ws_mode"),
		quoteIdent(db, "ws_mode"),
		quoteIdent(db, "ws_mode"),
	)
	if err := db.Exec(statement, model.ChannelWSModeAuto).Error; err != nil {
		return fmt.Errorf("failed to backfill channels.ws_mode: %w", err)
	}
	return nil
}
