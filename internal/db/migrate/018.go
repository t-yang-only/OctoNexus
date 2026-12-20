package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 18,
		Up:      migrateSiteModelHourlyStats,
	})
}

// migrateSiteModelHourlyStats 合并 Hureru 009+014:
// 为 stats_site_model_hourlies 增加 last_request_at 及按账号与小时查询的索引。
func migrateSiteModelHourlyStats(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("stats_site_model_hourlies") {
		return nil
	}
	if _, err := ensurePhysicalColumn(
		db, "stats_site_model_hourlies", "last_request_at",
		"BIGINT NOT NULL DEFAULT 0",
	); err != nil {
		return err
	}
	if err := ensureIndex(
		db, "stats_site_model_hourlies", "idx_stats_site_model_account_hour", false,
		"site_account_id", "hour",
	); err != nil {
		return err
	}
	return nil
}
