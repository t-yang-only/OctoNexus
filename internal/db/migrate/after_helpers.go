package migrate

import (
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// quoteIdent 使用当前方言为标识符加引号，兼容 MySQL 的 key/groups 等保留字。
func quoteIdent(db *gorm.DB, ident string) string {
	var builder strings.Builder
	db.Dialector.QuoteTo(&builder, ident)
	return builder.String()
}

// ensurePhysicalColumn 在表存在且列缺失时补列，返回本次是否真的新增了该列。
// 表不存在时直接跳过，保证全新安装与局部升级都能安全执行。
func ensurePhysicalColumn(db *gorm.DB, table, column, definition string) (bool, error) {
	if !db.Migrator().HasTable(table) {
		return false, nil
	}
	if hasPhysicalColumn(db, table, column) {
		return false, nil
	}
	statement := fmt.Sprintf(
		"ALTER TABLE %s ADD COLUMN %s %s",
		quoteIdent(db, table),
		quoteIdent(db, column),
		definition,
	)
	if err := db.Exec(statement).Error; err != nil {
		return false, fmt.Errorf("failed to add %s.%s: %w", table, column, err)
	}
	return true, nil
}

// textColumnDefinition 返回带默认值的文本列定义。
// MySQL 的 TEXT/LONGTEXT 不支持字面量 DEFAULT，故在 MySQL 上使用 VARCHAR，其余方言使用 TEXT。
func textColumnDefinition(db *gorm.DB, mysqlLength int, defaultValue string) string {
	escaped := strings.ReplaceAll(defaultValue, "'", "''")
	if db.Dialector.Name() == "mysql" {
		return fmt.Sprintf("VARCHAR(%d) NOT NULL DEFAULT '%s'", mysqlLength, escaped)
	}
	return fmt.Sprintf("TEXT NOT NULL DEFAULT '%s'", escaped)
}

// nullableTextColumnDefinition 返回可空但带默认值的文本列定义，供 groups.match_regex 等字段使用。
func nullableTextColumnDefinition(db *gorm.DB, mysqlLength int, defaultValue string) string {
	escaped := strings.ReplaceAll(defaultValue, "'", "''")
	if db.Dialector.Name() == "mysql" {
		return fmt.Sprintf("VARCHAR(%d) DEFAULT '%s'", mysqlLength, escaped)
	}
	return fmt.Sprintf("TEXT DEFAULT '%s'", escaped)
}

// timestampColumnDefinition 返回时间列类型，PostgreSQL 不识别 DATETIME。
func timestampColumnDefinition(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return "TIMESTAMP"
	}
	return "DATETIME"
}

// hasIndex 按方言查询指定索引是否存在，避免 SQLite 上 GORM HasIndex 的误判。
func hasIndex(db *gorm.DB, table, index string) (bool, error) {
	var count int64
	var err error
	switch db.Dialector.Name() {
	case "sqlite":
		err = db.Raw(
			"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name = ?",
			table, index,
		).Scan(&count).Error
	case "mysql":
		err = db.Raw(
			"SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = ? AND index_name = ?",
			table, index,
		).Scan(&count).Error
	case "postgres":
		err = db.Raw(
			"SELECT COUNT(*) FROM pg_indexes WHERE schemaname = current_schema() AND tablename = ? AND indexname = ?",
			table, index,
		).Scan(&count).Error
	default:
		return db.Migrator().HasIndex(table, index), nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to inspect index %s on %s: %w", index, table, err)
	}
	return count > 0, nil
}

// ensureIndex 在表与列都存在且索引缺失时创建索引，可重复执行。
func ensureIndex(db *gorm.DB, table, index string, unique bool, columns ...string) error {
	if !db.Migrator().HasTable(table) {
		return nil
	}
	for _, column := range columns {
		if !hasPhysicalColumn(db, table, column) {
			return nil
		}
	}
	exists, err := hasIndex(db, table, index)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	quotedColumns := make([]string, 0, len(columns))
	for _, column := range columns {
		quotedColumns = append(quotedColumns, quoteIdent(db, column))
	}
	kind := "INDEX"
	if unique {
		kind = "UNIQUE INDEX"
	}
	statement := fmt.Sprintf(
		"CREATE %s %s ON %s (%s)",
		kind,
		quoteIdent(db, index),
		quoteIdent(db, table),
		strings.Join(quotedColumns, ", "),
	)
	if err := db.Exec(statement).Error; err != nil {
		return fmt.Errorf("failed to create index %s on %s: %w", index, table, err)
	}
	return nil
}

// dropIndexIfExists 按方言删除存在且列匹配目标的索引。
func dropIndexIfExists(db *gorm.DB, table, index string) error {
	if !db.Migrator().HasTable(table) {
		return nil
	}
	exists, err := hasIndex(db, table, index)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	var statement string
	if db.Dialector.Name() == "mysql" {
		statement = fmt.Sprintf("DROP INDEX %s ON %s", quoteIdent(db, index), quoteIdent(db, table))
	} else {
		statement = fmt.Sprintf("DROP INDEX IF EXISTS %s", quoteIdent(db, index))
	}
	if err := db.Exec(statement).Error; err != nil {
		return fmt.Errorf("failed to drop index %s on %s: %w", index, table, err)
	}
	return nil
}

// ensureSettingDefault 确保 settings 中存在指定键且不覆盖已有值。
// settings.key 在 MySQL 等方言中是保留字，所有 SQL 均按方言加引号。
func ensureSettingDefault(db *gorm.DB, key, value string) error {
	if !db.Migrator().HasTable("settings") ||
		!hasPhysicalColumn(db, "settings", "key") ||
		!hasPhysicalColumn(db, "settings", "value") {
		return nil
	}
	quotedTable := quoteIdent(db, "settings")
	quotedKey := quoteIdent(db, "key")
	quotedValue := quoteIdent(db, "value")

	var count int64
	if err := db.Raw(
		fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s = ?", quotedTable, quotedKey),
		key,
	).Scan(&count).Error; err != nil {
		return fmt.Errorf("failed to inspect setting %s: %w", key, err)
	}
	if count > 0 {
		return nil
	}

	if db.Dialector.Name() == "mysql" {
		if err := db.Exec(
			fmt.Sprintf("INSERT IGNORE INTO %s (%s, %s) VALUES (?, ?)", quotedTable, quotedKey, quotedValue),
			key, value,
		).Error; err != nil {
			return fmt.Errorf("failed to insert default setting %s: %w", key, err)
		}
		return nil
	}
	if err := db.Exec(
		fmt.Sprintf(
			"INSERT INTO %s (%s, %s) VALUES (?, ?) ON CONFLICT (%s) DO NOTHING",
			quotedTable, quotedKey, quotedValue, quotedKey,
		),
		key, value,
	).Error; err != nil {
		return fmt.Errorf("failed to insert default setting %s: %w", key, err)
	}
	return nil
}

// inferLegacySiteModelRouteType 按模型名称推断站点模型路由类型，与 Hureru inferRouteTypeFromModelName 行为一致。
func inferLegacySiteModelRouteType(modelName string) string {
	lower := strings.ToLower(strings.TrimSpace(modelName))
	switch {
	case strings.HasPrefix(lower, "claude"):
		return "anthropic"
	case strings.HasPrefix(lower, "gemini"):
		return "gemini"
	case strings.Contains(lower, "embedding"):
		return "openai_embedding"
	default:
		return "openai_chat"
	}
}
