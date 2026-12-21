package migrate

import (
	"fmt"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 29,
		Up:      migrateProxyPoolAndRouting,
	})
}

// migrateProxyPoolAndRouting 为旧库补齐代理订阅/节点表以及渠道与凭据级代理分流列:
//   - proxy_subscriptions / proxy_nodes 表（若旧库未通过 AutoMigrate 建立则自动创建）；
//   - channels: proxy_mode, proxy_target, proxy_fallback（默认 fail）；
//   - channel_keys: proxy_mode（默认 inherit）, proxy_url, proxy_target, proxy_fallback（默认 inherit）。
//
// 可在 SQLite、MySQL 与 PostgreSQL 上幂等重复执行。
func migrateProxyPoolAndRouting(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if err := db.AutoMigrate(&model.ProxySubscription{}, &model.ProxyNode{}); err != nil {
		return fmt.Errorf("failed to migrate proxy pool tables: %w", err)
	}

	if db.Migrator().HasTable("channels") {
		channelCols := []struct {
			name string
			def  string
		}{
			{name: "proxy_mode", def: "VARCHAR(16) NOT NULL DEFAULT ''"},
			{name: "proxy_target", def: "VARCHAR(64) NOT NULL DEFAULT ''"},
			{name: "proxy_fallback", def: "VARCHAR(16) NOT NULL DEFAULT 'fail'"},
		}
		for _, col := range channelCols {
			if _, err := ensurePhysicalColumn(db, "channels", col.name, col.def); err != nil {
				return err
			}
		}
		if hasPhysicalColumn(db, "channels", "proxy_fallback") {
			stmt := fmt.Sprintf(
				"UPDATE %s SET %s = ? WHERE %s IS NULL OR %s = ''",
				quoteIdent(db, "channels"),
				quoteIdent(db, "proxy_fallback"),
				quoteIdent(db, "proxy_fallback"),
				quoteIdent(db, "proxy_fallback"),
			)
			if err := db.Exec(stmt, model.ProxyFallbackFail).Error; err != nil {
				return fmt.Errorf("failed to backfill channels.proxy_fallback: %w", err)
			}
		}
	}

	if db.Migrator().HasTable("channel_keys") {
		keyCols := []struct {
			name string
			def  string
		}{
			{name: "proxy_mode", def: "VARCHAR(16) NOT NULL DEFAULT 'inherit'"},
			{name: "proxy_url", def: "VARCHAR(512) NOT NULL DEFAULT ''"},
			{name: "proxy_target", def: "VARCHAR(64) NOT NULL DEFAULT ''"},
			{name: "proxy_fallback", def: "VARCHAR(16) NOT NULL DEFAULT 'inherit'"},
		}
		for _, col := range keyCols {
			if _, err := ensurePhysicalColumn(db, "channel_keys", col.name, col.def); err != nil {
				return err
			}
		}
		for _, backfill := range []struct {
			col string
			val string
		}{
			{col: "proxy_mode", val: model.ProxyModeInherit},
			{col: "proxy_fallback", val: model.ProxyFallbackInherit},
		} {
			if !hasPhysicalColumn(db, "channel_keys", backfill.col) {
				continue
			}
			stmt := fmt.Sprintf(
				"UPDATE %s SET %s = ? WHERE %s IS NULL OR %s = ''",
				quoteIdent(db, "channel_keys"),
				quoteIdent(db, backfill.col),
				quoteIdent(db, backfill.col),
				quoteIdent(db, backfill.col),
			)
			if err := db.Exec(stmt, backfill.val).Error; err != nil {
				return fmt.Errorf("failed to backfill channel_keys.%s: %w", backfill.col, err)
			}
		}
	}

	return nil
}
