package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 21,
		Up:      migrateChannelScheduleColumns,
	})
}

// migrateChannelScheduleColumns 为 channels 补齐定时可用窗口相关列, 可重复执行:
//   - schedule_enabled: 布尔列, 默认关闭;
//   - schedule_start, schedule_end: 文本列, 默认空串;
//   - schedule_days: 可空 TEXT, 存放星期的 JSON 数组;
//   - schedule_timezone: 文本列, 默认空串。
func migrateChannelScheduleColumns(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("channels") {
		return nil
	}
	enabledDefinition := "BOOLEAN NOT NULL DEFAULT FALSE"
	if db.Dialector.Name() == "mysql" {
		// MySQL 的 BOOLEAN 是 TINYINT(1) 的别名, 显式写出默认 0 以兼容未启用 FALSE 字面量的配置。
		enabledDefinition = "TINYINT(1) NOT NULL DEFAULT 0"
	}
	columns := []struct {
		name       string // 列名。
		definition string // 列定义。
	}{
		{"schedule_enabled", enabledDefinition},
		{"schedule_start", textColumnDefinition(db, 16, "")},
		{"schedule_end", textColumnDefinition(db, 16, "")},
		{"schedule_days", "TEXT NULL"},
		{"schedule_timezone", textColumnDefinition(db, 64, "")},
	}
	for _, column := range columns {
		if _, err := ensurePhysicalColumn(db, "channels", column.name, column.definition); err != nil {
			return err
		}
	}
	return nil
}
