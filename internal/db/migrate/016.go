package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 16,
		Up:      migrateSiteAccountsAndTokensFields,
	})
}

// migrateSiteAccountsAndTokensFields 合并 Hureru 006+007+008:
//   - site_accounts 补齐 Sub2API 刷新与余额字段；
//   - site_tokens 补齐 value_status，并把含掩码字符的旧凭据标记为 masked_pending。
func migrateSiteAccountsAndTokensFields(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if db.Migrator().HasTable("site_accounts") {
		columns := []struct {
			name       string // 列名。
			definition string // 列定义。
		}{
			{"refresh_token", textColumnDefinition(db, 4096, "")},
			{"token_expires_at", "BIGINT NOT NULL DEFAULT 0"},
			{"today_income", "REAL NOT NULL DEFAULT 0"},
		}
		for _, column := range columns {
			if _, err := ensurePhysicalColumn(db, "site_accounts", column.name, column.definition); err != nil {
				return err
			}
		}
	}

	if db.Migrator().HasTable("site_tokens") {
		if _, err := ensurePhysicalColumn(
			db, "site_tokens", "value_status",
			"VARCHAR(32) NOT NULL DEFAULT 'ready'",
		); err != nil {
			return err
		}
		if hasPhysicalColumn(db, "site_tokens", "token") &&
			hasPhysicalColumn(db, "site_tokens", "value_status") {
			if err := db.Exec(
				"UPDATE site_tokens SET value_status = ? WHERE token LIKE ? OR token LIKE ?",
				"masked_pending", "%*%", "%\u2022%",
			).Error; err != nil {
				return fmt.Errorf("failed to backfill masked site_tokens.value_status: %w", err)
			}
			if err := db.Exec(
				"UPDATE site_tokens SET value_status = ? WHERE value_status IS NULL OR value_status = ''",
				"ready",
			).Error; err != nil {
				return fmt.Errorf("failed to backfill empty site_tokens.value_status: %w", err)
			}
		}
	}
	return nil
}
