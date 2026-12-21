package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

const (
	requestLogEffectiveBodyColumn        = "effective_request_body"    // 实际出站请求体。
	requestLogEffectiveHeadersColumn     = "effective_request_headers" // 实际出站请求头(已脱敏)。
	requestLogEffectiveURLColumn         = "effective_request_url"     // 实际出站请求地址(已脱敏)。
	requestLogUpstreamResponseBodyColumn = "upstream_response_body"    // 上游原始响应体或错误正文。
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 24,
		Up:      migrateRequestLogFidelity,
	})
}

// requestLogFidelityColumnDefinitions 按方言返回新增日志列的列类型:
// MySQL 的长正文使用 LONGTEXT 以容纳 512KB 截断长度, 地址使用 VARCHAR(2048);
// 其余方言的 TEXT 没有 64KB 字面量默认值限制, 统一使用 TEXT。
func requestLogFidelityColumnDefinitions(dialect string) (bodyDefinition, urlDefinition string) {
	if dialect == "mysql" {
		return "LONGTEXT", "VARCHAR(2048)"
	}
	return "TEXT", "TEXT"
}

// migrateRequestLogFidelity 为旧库的 request_logs 补齐 #409/#417 所需的出站请求与原始响应列:
//   - effective_request_body: 实际发往上游的最终请求体;
//   - effective_request_headers: 实际发往上游的请求头(敏感头已脱敏);
//   - effective_request_url: 实际发往上游的请求地址;
//   - upstream_response_body: 上游返回的原始响应体。
//
// 列已存在时跳过新增, 并把历史行的 NULL 归一为空串, 避免详情查询扫描失败。
func migrateRequestLogFidelity(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable(requestLogsTableName) {
		return nil
	}
	bodyDefinition, urlDefinition := requestLogFidelityColumnDefinitions(db.Dialector.Name())
	columns := []struct {
		name       string // 列名。
		definition string // 方言相关的列定义。
	}{
		{requestLogEffectiveBodyColumn, bodyDefinition},
		{requestLogEffectiveHeadersColumn, bodyDefinition},
		{requestLogEffectiveURLColumn, urlDefinition},
		{requestLogUpstreamResponseBodyColumn, bodyDefinition},
	}
	for _, column := range columns {
		if _, err := ensurePhysicalColumn(db, requestLogsTableName, column.name, column.definition); err != nil {
			return err
		}
		statement := fmt.Sprintf(
			"UPDATE %s SET %s = '' WHERE %s IS NULL",
			quoteIdent(db, requestLogsTableName),
			quoteIdent(db, column.name),
			quoteIdent(db, column.name),
		)
		if err := db.Exec(statement).Error; err != nil {
			return fmt.Errorf("failed to normalize %s.%s: %w", requestLogsTableName, column.name, err)
		}
	}
	return nil
}
