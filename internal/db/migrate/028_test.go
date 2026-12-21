package migrate

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMigrateRequestLogClientInfo(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	// 构造不含 client_ip / client_type / user_agent 的旧表结构。
	if err := conn.Exec(`CREATE TABLE request_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		request_id INTEGER,
		status VARCHAR(16) NOT NULL,
		model VARCHAR(255)
	)`).Error; err != nil {
		t.Fatalf("create legacy request_logs: %v", err)
	}
	if err := conn.Exec(`INSERT INTO request_logs (request_id, status, model) VALUES (1, 'success', 'gpt-4o')`).Error; err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	if err := migrateRequestLogClientInfo(conn); err != nil {
		t.Fatalf("migrateRequestLogClientInfo first run: %v", err)
	}
	// 幂等重复执行。
	if err := migrateRequestLogClientInfo(conn); err != nil {
		t.Fatalf("migrateRequestLogClientInfo second run: %v", err)
	}

	for _, col := range []string{"client_ip", "client_type", "user_agent"} {
		if !hasPhysicalColumn(conn, "request_logs", col) {
			t.Fatalf("expected column %s on request_logs", col)
		}
	}
	for _, idx := range []string{"idx_request_log_client_ip", "idx_request_log_client_type"} {
		if !conn.Migrator().HasIndex("request_logs", idx) {
			t.Fatalf("expected index %s on request_logs", idx)
		}
	}
}
