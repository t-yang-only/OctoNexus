package migrate

import (
	"fmt"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 26,
		Up:      migrateStatsMonitorTables,
	})
}

// migrateStatsMonitorTables 幂等创建 Token 监控的两张日聚合表。
// 全新安装与旧库升级共用同一入口: 表不存在时创建, 表已存在时由 AutoMigrate 补齐缺失列与索引;
// 不删除也不重写已有数据, 可安全重复执行。
func migrateStatsMonitorTables(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if err := db.AutoMigrate(&model.StatsGroupDaily{}, &model.StatsKeyDaily{}); err != nil {
		return fmt.Errorf("failed to migrate stats monitor tables: %w", err)
	}
	return nil
}
