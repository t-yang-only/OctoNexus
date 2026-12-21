package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 28,
		Up:      migrateRequestLogClientInfo,
	})
}

// migrateRequestLogClientInfo 为旧库的 request_logs 补充客户端来源与类型列:
//   - client_ip: 请求来源 IP(含反代透传解析);
//   - client_type: 归类后的客户端类型(如 Claude Code, Codex CLI, Cursor, cURL 等);
//   - user_agent: 原始 User-Agent(截断保留)。
//
// 列或索引已存在时跳过新增, 可在 SQLite, MySQL 与 PostgreSQL 上安全重复执行。
func migrateRequestLogClientInfo(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("request_logs") {
		return nil
	}
	columns := []struct {
		name string
		def  string
	}{
		{name: "client_ip", def: "VARCHAR(64) NOT NULL DEFAULT ''"},
		{name: "client_type", def: "VARCHAR(64) NOT NULL DEFAULT ''"},
		{name: "user_agent", def: "VARCHAR(512) NOT NULL DEFAULT ''"},
	}
	for _, col := range columns {
		if _, err := ensurePhysicalColumn(db, "request_logs", col.name, col.def); err != nil {
			return err
		}
	}
	// 为常用筛选/统计维度补齐索引; 若已存在则静默忽略。
	indexes := []struct {
		name   string
		column string
	}{
		{name: "idx_request_log_client_ip", column: "client_ip"},
		{name: "idx_request_log_client_type", column: "client_type"},
	}
	for _, idx := range indexes {
		if db.Migrator().HasIndex("request_logs", idx.name) {
			continue
		}
		stmt := fmt.Sprintf(
			"CREATE INDEX %s ON %s (%s)",
			quoteIdent(db, idx.name),
			quoteIdent(db, "request_logs"),
			quoteIdent(db, idx.column),
		)
		if err := db.Exec(stmt).Error; err != nil && !db.Migrator().HasIndex("request_logs", idx.name) {
			return fmt.Errorf("failed to create index %s on request_logs: %w", idx.name, err)
		}
	}
	return nil
}
