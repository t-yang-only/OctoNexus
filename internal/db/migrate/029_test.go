package migrate

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMigrateProxyPoolAndRouting(t *testing.T) {
	conn, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Discard,
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	// 模拟升级前的旧表结构（不含代理分流新列，也没有 proxy_subscriptions / proxy_nodes）。
	if err := conn.Exec(`CREATE TABLE channels (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name VARCHAR(255) NOT NULL,
		proxy BOOLEAN DEFAULT 0,
		channel_proxy VARCHAR(512) DEFAULT ''
	)`).Error; err != nil {
		t.Fatalf("create legacy channels: %v", err)
	}
	if err := conn.Exec(`CREATE TABLE channel_keys (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		channel_id INTEGER NOT NULL,
		name VARCHAR(255) NOT NULL,
		key VARCHAR(255) NOT NULL
	)`).Error; err != nil {
		t.Fatalf("create legacy channel_keys: %v", err)
	}
	if err := conn.Exec(`INSERT INTO channels (name, proxy, channel_proxy) VALUES ('ch-legacy', 1, 'http://127.0.0.1:7890')`).Error; err != nil {
		t.Fatalf("insert legacy channel: %v", err)
	}
	if err := conn.Exec(`INSERT INTO channel_keys (channel_id, name, key) VALUES (1, 'k1', 'sk-test')`).Error; err != nil {
		t.Fatalf("insert legacy key: %v", err)
	}

	// 连续运行两次验证幂等性。
	if err := migrateProxyPoolAndRouting(conn); err != nil {
		t.Fatalf("migrateProxyPoolAndRouting first run: %v", err)
	}
	if err := migrateProxyPoolAndRouting(conn); err != nil {
		t.Fatalf("migrateProxyPoolAndRouting second run: %v", err)
	}

	for _, table := range []string{"proxy_subscriptions", "proxy_nodes"} {
		if !conn.Migrator().HasTable(table) {
			t.Fatalf("expected table %s", table)
		}
	}
	for _, col := range []string{"proxy_mode", "proxy_target", "proxy_fallback"} {
		if !hasPhysicalColumn(conn, "channels", col) {
			t.Fatalf("expected column channels.%s", col)
		}
	}
	for _, col := range []string{"proxy_mode", "proxy_url", "proxy_target", "proxy_fallback"} {
		if !hasPhysicalColumn(conn, "channel_keys", col) {
			t.Fatalf("expected column channel_keys.%s", col)
		}
	}

	var chFallback string
	if err := conn.Raw(`SELECT proxy_fallback FROM channels WHERE id = 1`).Scan(&chFallback).Error; err != nil {
		t.Fatalf("query channel proxy_fallback: %v", err)
	}
	if chFallback != model.ProxyFallbackFail {
		t.Fatalf("channels.proxy_fallback = %q, want %q", chFallback, model.ProxyFallbackFail)
	}

	var keyMode, keyFallback string
	if err := conn.Raw(`SELECT proxy_mode, proxy_fallback FROM channel_keys WHERE id = 1`).Row().Scan(&keyMode, &keyFallback); err != nil {
		t.Fatalf("query key proxy defaults: %v", err)
	}
	if keyMode != model.ProxyModeInherit || keyFallback != model.ProxyFallbackInherit {
		t.Fatalf("channel_keys defaults = (%q, %q), want (%q, %q)", keyMode, keyFallback, model.ProxyModeInherit, model.ProxyFallbackInherit)
	}
}
