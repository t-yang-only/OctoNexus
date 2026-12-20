package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

const (
	logRetentionSettingKey   = "log_retention_days" // 请求日志保留天数配置键。
	logRetentionDefaultValue = "7"                  // 默认保留天数。
	requestLogsTableName     = "request_logs"       // 请求日志表名。
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 13,
		Up:      migrateLogPersistence,
	})
}

// migrateLogPersistence 只负责 joysuff 日志持久化的清洁部分:
//   - 确保 settings.log_retention_days 存在且默认值为 7，不覆盖已有自定义值；
//   - 在 request_logs 表存在时创建日志分页与筛选所需的复合索引。
//
// 不包含 joysuff 013 的费用表清理逻辑，官方价格体系在本项目完整保留。
// 这里不引用 model.RequestLog，直接操作物理表，保证本分支可独立编译。
func migrateLogPersistence(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if err := ensureSettingDefault(db, logRetentionSettingKey, logRetentionDefaultValue); err != nil {
		return err
	}
	if !db.Migrator().HasTable(requestLogsTableName) {
		return nil
	}

	indexes := []struct {
		name    string   // 索引名。
		columns []string // 索引列，顺序与查询排序一致。
	}{
		{"idx_request_log_started_at_id", []string{"started_at", "id"}},
		{"idx_request_log_status_started_at_id", []string{"status", "started_at", "id"}},
		{"idx_request_log_channel_id_started_at_id", []string{"channel_id", "started_at", "id"}},
	}
	for _, index := range indexes {
		if err := ensureIndex(db, requestLogsTableName, index.name, false, index.columns...); err != nil {
			return err
		}
	}
	return nil
}
