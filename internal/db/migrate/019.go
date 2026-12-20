package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 19,
		Up:      migrateUnifyAPIPlatform,
	})
}

// migrateUnifyAPIPlatform 移植 Hureru 017:
//   - sites 增加 default_route_type；
//   - 将旧平台值 openai/claude/gemini 归一为 api，并补充对应的默认路由类型。
func migrateUnifyAPIPlatform(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("sites") {
		return nil
	}
	if _, err := ensurePhysicalColumn(
		db, "sites", "default_route_type",
		"VARCHAR(32) NOT NULL DEFAULT ''",
	); err != nil {
		return err
	}
	if !hasPhysicalColumn(db, "sites", "platform") ||
		!hasPhysicalColumn(db, "sites", "default_route_type") {
		return nil
	}

	statement := fmt.Sprintf(
		`UPDATE %s SET %s = ?, %s = CASE
			WHEN %s IS NULL OR %s = '' THEN ?
			ELSE %s
		END WHERE %s = ?`,
		quoteIdent(db, "sites"),
		quoteIdent(db, "platform"),
		quoteIdent(db, "default_route_type"),
		quoteIdent(db, "default_route_type"),
		quoteIdent(db, "default_route_type"),
		quoteIdent(db, "default_route_type"),
		quoteIdent(db, "platform"),
	)
	mappings := []struct {
		platform     string // 旧平台值。
		defaultRoute string // 对应的默认路由类型。
	}{
		{"openai", "openai_chat"},
		{"claude", "anthropic"},
		{"gemini", "gemini"},
	}
	for _, mapping := range mappings {
		if err := db.Exec(statement, "api", mapping.defaultRoute, mapping.platform).Error; err != nil {
			return fmt.Errorf("failed to normalize sites platform %s: %w", mapping.platform, err)
		}
	}
	return nil
}
