package migrate

import (
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// openMigrationSQLiteDB 创建临时文件 SQLite 测试库，避免内存库多连接各自独立导致测试不稳定。
func openMigrationSQLiteDB(t *testing.T) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "migration-test.db")
	conn, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatalf("get sql db failed: %v", err)
	}
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})
	return conn
}

func mustExecStatements(t *testing.T, db *gorm.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("exec failed: %v\nSQL: %s", err, statement)
		}
	}
}

func requireColumn(t *testing.T, db *gorm.DB, table, column string) {
	t.Helper()
	if !hasPhysicalColumn(db, table, column) {
		t.Fatalf("expected physical column %s.%s to exist", table, column)
	}
}

func requireNoColumn(t *testing.T, db *gorm.DB, table, column string) {
	t.Helper()
	if hasPhysicalColumn(db, table, column) {
		t.Fatalf("expected physical column %s.%s not to exist", table, column)
	}
}

func requireSQLiteIndexColumns(t *testing.T, db *gorm.DB, table, index string, want []string) {
	t.Helper()
	exists, err := hasIndex(db, table, index)
	if err != nil {
		t.Fatalf("inspect index %s failed: %v", index, err)
	}
	if !exists {
		t.Fatalf("expected index %s on %s to exist", index, table)
	}
	columns, err := sqliteIndexColumns(db, index)
	if err != nil {
		t.Fatalf("read index %s columns failed: %v", index, err)
	}
	if len(columns) != len(want) {
		t.Fatalf("index %s columns = %v, want %v", index, columns, want)
	}
	for i := range want {
		if columns[i] != want[i] {
			t.Fatalf("index %s columns = %v, want %v", index, columns, want)
		}
	}
}

func requireNoIndex(t *testing.T, db *gorm.DB, table, index string) {
	t.Helper()
	exists, err := hasIndex(db, table, index)
	if err != nil {
		t.Fatalf("inspect index %s failed: %v", index, err)
	}
	if exists {
		t.Fatalf("expected index %s on %s to be absent", index, table)
	}
}

type settingValueRow struct {
	Value string `gorm:"column:value"` // 配置值。
}

func requireSettingValue(t *testing.T, db *gorm.DB, key string) string {
	t.Helper()
	rows := make([]settingValueRow, 0)
	statement := "SELECT " + quoteIdent(db, "value") + " FROM " +
		quoteIdent(db, "settings") + " WHERE " + quoteIdent(db, "key") + " = ?"
	if err := db.Raw(statement, key).Scan(&rows).Error; err != nil {
		t.Fatalf("query setting %s failed: %v", key, err)
	}
	if len(rows) == 0 {
		t.Fatalf("setting %s not found", key)
	}
	return rows[0].Value
}
