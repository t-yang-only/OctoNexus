package op

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ensureMonitorSettingKeys 确保监控相关设置行已写入数据库与设置缓存。
// 主设置默认列表由 model/setting.go 维护, 在合并前由本函数兜底补齐, 避免设置写入失败。
func ensureMonitorSettingKeys() error {
	dbConn := db.GetDB()
	if dbConn == nil {
		return nil
	}
	for _, setting := range model.DefaultMonitorSettings() {
		var stored model.Setting
		err := dbConn.Where(map[string]any{"key": setting.Key}).First(&stored).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			row := model.Setting{Key: setting.Key, Value: setting.Value}
			if createErr := dbConn.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; createErr != nil {
				return fmt.Errorf("failed to ensure monitor setting %s: %w", setting.Key, createErr)
			}
			stored = row
			if queryErr := dbConn.Where(map[string]any{"key": setting.Key}).First(&stored).Error; queryErr != nil {
				stored = row
			}
		} else if err != nil {
			return fmt.Errorf("failed to load monitor setting %s: %w", setting.Key, err)
		}
		settingCache.Set(setting.Key, stored.Value)
	}
	return nil
}

// statsMonitorBackfillRow 承接从 request_logs 扫描出的回填字段。
type statsMonitorBackfillRow struct {
	ID                uint64    `gorm:"column:id"`                  // 日志主键, 用于游标分页。
	StartedAt         time.Time `gorm:"column:started_at"`          // 请求开始时间。
	Status            string    `gorm:"column:status"`              // 终态: success / failed / canceled。
	Model             string    `gorm:"column:model"`               // 客户端模型名称, 即分组名称。
	GroupID           int       `gorm:"column:group_id"`            // 分组主键。
	ChannelID         int       `gorm:"column:channel_id"`          // 渠道主键。
	ChannelName       string    `gorm:"column:channel_name"`        // 渠道名称快照。
	KeyName           string    `gorm:"column:key_name"`            // 渠道凭据名称快照。
	PromptTokens      int64     `gorm:"column:prompt_tokens"`       // 输入 token。
	CompletionTokens  int64     `gorm:"column:completion_tokens"`   // 输出 token。
	CachedTokens      int64     `gorm:"column:cached_tokens"`       // 缓存命中 token。
	WriteCachedTokens int64     `gorm:"column:write_cached_tokens"` // 缓存写入 token。
	Cost              float64   `gorm:"column:cost"`                // 请求总费用。
	Duration          int64     `gorm:"column:duration"`            // 请求总耗时, 单位纳秒。
}

// statsMonitorChannelKeyLookup 是以渠道与凭据名映射凭据主键的复合键。
type statsMonitorChannelKeyLookup struct {
	ChannelID int
	KeyName   string
}

// StatsMonitorBackfill 一次性从 request_logs 回填分组与凭据维度的监控日聚合表。
// 仅在设置 stats_monitor_backfilled 不为 true 时执行; 已存在的复合主键行跳过, 重复执行幂等。
// 回填成功后把设置标记为 true; 缺少日志表或必要列时直接跳过且不标记, 待日志表可用后再回填。
func StatsMonitorBackfill(ctx context.Context) {
	done, err := SettingGetBool(model.SettingKeyStatsMonitorBackfilled)
	if err == nil && done {
		return
	}
	if err := ensureMonitorSettingKeys(); err != nil {
		log.Warnf("stats monitor backfill: failed to ensure settings: %v", err)
		return
	}
	done, err = SettingGetBool(model.SettingKeyStatsMonitorBackfilled)
	if err == nil && done {
		return
	}

	startTime := time.Now()
	conn := db.GetDB()
	if conn == nil {
		return
	}
	dbConn := conn.WithContext(ctx)
	if !dbConn.Migrator().HasTable("request_logs") {
		log.Debugf("stats monitor backfill: request_logs table not present, skipping")
		return
	}
	columns := requestLogColumns(dbConn)
	if !columns["id"] || !columns["started_at"] {
		log.Debugf("stats monitor backfill: request_logs missing required columns, skipping")
		return
	}
	textExpr := func(column string) string {
		if columns[column] {
			return column
		}
		return "''"
	}
	intExpr := func(column string) string {
		if columns[column] {
			return column
		}
		return "0"
	}
	selectExpr := strings.Join([]string{
		"id",
		"started_at",
		textExpr("status") + " AS status",
		textExpr("model") + " AS model",
		intExpr("group_id") + " AS group_id",
		intExpr("channel_id") + " AS channel_id",
		textExpr("channel_name") + " AS channel_name",
		textExpr("key_name") + " AS key_name",
		intExpr("prompt_tokens") + " AS prompt_tokens",
		intExpr("completion_tokens") + " AS completion_tokens",
		intExpr("cached_tokens") + " AS cached_tokens",
		intExpr("write_cached_tokens") + " AS write_cached_tokens",
		intExpr("cost") + " AS cost",
		intExpr("duration") + " AS duration",
	}, ", ")

	// 用当前渠道凭据把日志里的 (渠道主键, 凭据名) 映射回凭据主键; 映射不到时保留 0 走名称键。
	channelKeyIDs := make(map[statsMonitorChannelKeyLookup]int)
	if dbConn.Migrator().HasTable("channel_keys") {
		var keys []model.ChannelKey
		if err := dbConn.Select("id", "channel_id", "name").Find(&keys).Error; err != nil {
			log.Debugf("stats monitor backfill: load channel keys failed: %v", err)
		} else {
			for _, key := range keys {
				if key.ID > 0 && key.ChannelID > 0 {
					channelKeyIDs[statsMonitorChannelKeyLookup{ChannelID: key.ChannelID, KeyName: strings.TrimSpace(key.Name)}] = key.ID
				}
			}
		}
	}

	groupAgg := make(map[statsMonitorDayKey]*model.StatsGroupDaily)
	keyAgg := make(map[statsMonitorDayKey]*model.StatsKeyDaily)

	processRow := func(row statsMonitorBackfillRow) {
		if row.StartedAt.IsZero() {
			return
		}
		date := statsMonitorDate(row.StartedAt)
		waitTime := row.Duration / int64(time.Millisecond)
		if waitTime < 0 {
			waitTime = 0
		}
		success := strings.EqualFold(strings.TrimSpace(row.Status), "success")
		delta := StatsMonitorDelta{
			InputToken:       row.PromptTokens,
			OutputToken:      row.CompletionTokens,
			CachedToken:      row.CachedTokens,
			WriteCachedToken: row.WriteCachedTokens,
			InputCost:        row.Cost,
			WaitTime:         waitTime,
		}
		if success {
			delta.RequestSuccess = 1
		} else {
			delta.RequestFailed = 1
		}

		rawGroupName := strings.TrimSpace(row.Model)
		groupName := rawGroupName
		if groupName == "" {
			groupName = statsMonitorUnknownName
		}
		groupKey, _ := statsMonitorGroupIdentity(row.GroupID, groupName)
		groupDayKey := statsMonitorDayKey{Date: date, Key: groupKey}
		groupRow, ok := groupAgg[groupDayKey]
		if !ok {
			groupRow = &model.StatsGroupDaily{
				Date:      date,
				GroupKey:  groupKey,
				GroupID:   row.GroupID,
				GroupName: groupName,
			}
			groupAgg[groupDayKey] = groupRow
		} else {
			if row.GroupID > 0 {
				groupRow.GroupID = row.GroupID
			}
			if rawGroupName != "" {
				groupRow.GroupName = rawGroupName
			}
		}
		addStatsMonitorDeltaToGroup(groupRow, delta)

		rawKeyName := strings.TrimSpace(row.KeyName)
		keyName := rawKeyName
		if keyName == "" {
			keyName = statsMonitorUnknownName
		}
		keyID := 0
		if row.ChannelID > 0 && rawKeyName != "" {
			keyID = channelKeyIDs[statsMonitorChannelKeyLookup{ChannelID: row.ChannelID, KeyName: rawKeyName}]
		}
		channelName := strings.TrimSpace(row.ChannelName)
		keyKey, _ := statsMonitorKeyIdentity(row.ChannelID, keyID, keyName)
		keyDayKey := statsMonitorDayKey{Date: date, Key: keyKey}
		keyRow, ok := keyAgg[keyDayKey]
		if !ok {
			keyRow = &model.StatsKeyDaily{
				Date:        date,
				KeyKey:      keyKey,
				ChannelID:   row.ChannelID,
				ChannelName: channelName,
				KeyID:       keyID,
				KeyName:     keyName,
			}
			keyAgg[keyDayKey] = keyRow
		} else {
			if row.ChannelID > 0 {
				keyRow.ChannelID = row.ChannelID
			}
			if keyID > 0 {
				keyRow.KeyID = keyID
			}
			if channelName != "" {
				keyRow.ChannelName = channelName
			}
			if rawKeyName != "" {
				keyRow.KeyName = rawKeyName
			}
		}
		addStatsMonitorDeltaToKey(keyRow, delta)
	}

	const pageSize = 500
	var lastID uint64
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		var batch []statsMonitorBackfillRow
		if err := dbConn.Table("request_logs").
			Select(selectExpr).
			Where("id > ?", lastID).
			Order("id ASC").
			Limit(pageSize).
			Scan(&batch).Error; err != nil {
			log.Warnf("stats monitor backfill: scan logs failed: %v", err)
			return
		}
		if len(batch) == 0 {
			break
		}
		for _, row := range batch {
			lastID = row.ID
			processRow(row)
		}
		if len(batch) < pageSize {
			break
		}
	}

	groupRows := make([]model.StatsGroupDaily, 0, len(groupAgg))
	for _, row := range groupAgg {
		groupRows = append(groupRows, *row)
	}
	sort.Slice(groupRows, func(i, j int) bool {
		if groupRows[i].Date != groupRows[j].Date {
			return groupRows[i].Date < groupRows[j].Date
		}
		return groupRows[i].GroupKey < groupRows[j].GroupKey
	})
	keyRows := make([]model.StatsKeyDaily, 0, len(keyAgg))
	for _, row := range keyAgg {
		keyRows = append(keyRows, *row)
	}
	sort.Slice(keyRows, func(i, j int) bool {
		if keyRows[i].Date != keyRows[j].Date {
			return keyRows[i].Date < keyRows[j].Date
		}
		return keyRows[i].KeyKey < keyRows[j].KeyKey
	})

	// 只写入数据库尚不存在的复合主键行, 已存在行保持原值, 反复执行不会累加。
	existingGroupKeys, err := existingStatsMonitorGroupKeys(dbConn, groupRows)
	if err != nil {
		log.Warnf("stats monitor backfill: load existing group rows failed: %v", err)
		return
	}
	insertGroups := make([]model.StatsGroupDaily, 0, len(groupRows))
	for _, row := range groupRows {
		if _, exists := existingGroupKeys[statsMonitorDayKey{Date: row.Date, Key: row.GroupKey}]; exists {
			continue
		}
		insertGroups = append(insertGroups, row)
	}
	existingKeyKeys, err := existingStatsMonitorKeyKeys(dbConn, keyRows)
	if err != nil {
		log.Warnf("stats monitor backfill: load existing key rows failed: %v", err)
		return
	}
	insertKeys := make([]model.StatsKeyDaily, 0, len(keyRows))
	for _, row := range keyRows {
		if _, exists := existingKeyKeys[statsMonitorDayKey{Date: row.Date, Key: row.KeyKey}]; exists {
			continue
		}
		insertKeys = append(insertKeys, row)
	}

	if len(insertGroups) > 0 || len(insertKeys) > 0 {
		if err := insertStatsMonitorBackfillRows(ctx, insertGroups, insertKeys); err != nil {
			log.Warnf("stats monitor backfill: insert rows failed: %v", err)
			return
		}
		mergeStatsMonitorBackfillRows(insertGroups, insertKeys)
	}

	if err := ensureMonitorSettingKeys(); err != nil {
		log.Warnf("stats monitor backfill: failed to ensure settings before mark: %v", err)
		return
	}
	if err := SettingSetString(model.SettingKeyStatsMonitorBackfilled, "true"); err != nil {
		log.Warnf("stats monitor backfill: failed to mark complete: %v", err)
		return
	}
	log.Infof("stats monitor backfill done: %d group rows, %d key rows from request_logs in %s",
		len(insertGroups), len(insertKeys), time.Since(startTime))
}

// existingStatsMonitorGroupKeys 查询待回填日期范围内已存在的分组日聚合复合键。
func existingStatsMonitorGroupKeys(conn *gorm.DB, rows []model.StatsGroupDaily) (map[statsMonitorDayKey]struct{}, error) {
	result := make(map[statsMonitorDayKey]struct{})
	if len(rows) == 0 {
		return result, nil
	}
	minDate, maxDate := rows[0].Date, rows[0].Date
	for _, row := range rows {
		if row.Date < minDate {
			minDate = row.Date
		}
		if row.Date > maxDate {
			maxDate = row.Date
		}
	}
	var existing []model.StatsGroupDaily
	if err := conn.Select("date", "group_key").
		Where("date >= ? AND date <= ?", minDate, maxDate).
		Find(&existing).Error; err != nil {
		return nil, err
	}
	for _, row := range existing {
		result[statsMonitorDayKey{Date: row.Date, Key: row.GroupKey}] = struct{}{}
	}
	return result, nil
}

// existingStatsMonitorKeyKeys 查询待回填日期范围内已存在的凭据日聚合复合键。
func existingStatsMonitorKeyKeys(conn *gorm.DB, rows []model.StatsKeyDaily) (map[statsMonitorDayKey]struct{}, error) {
	result := make(map[statsMonitorDayKey]struct{})
	if len(rows) == 0 {
		return result, nil
	}
	minDate, maxDate := rows[0].Date, rows[0].Date
	for _, row := range rows {
		if row.Date < minDate {
			minDate = row.Date
		}
		if row.Date > maxDate {
			maxDate = row.Date
		}
	}
	var existing []model.StatsKeyDaily
	if err := conn.Select("date", "key_key").
		Where("date >= ? AND date <= ?", minDate, maxDate).
		Find(&existing).Error; err != nil {
		return nil, err
	}
	for _, row := range existing {
		result[statsMonitorDayKey{Date: row.Date, Key: row.KeyKey}] = struct{}{}
	}
	return result, nil
}

// insertStatsMonitorBackfillRows 在一个事务内按复合主键 DoNothing 写入回填行, 并发场景下已存在的行跳过。
func insertStatsMonitorBackfillRows(ctx context.Context, groupRows []model.StatsGroupDaily, keyRows []model.StatsKeyDaily) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("database is not initialized")
	}
	return conn.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(groupRows) > 0 {
			rows := append([]model.StatsGroupDaily(nil), groupRows...)
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "date"}, {Name: "group_key"}},
				DoNothing: true,
			}).CreateInBatches(&rows, statsMonitorUpsertBatch).Error; err != nil {
				return fmt.Errorf("insert stats_group_dailies: %w", err)
			}
		}
		if len(keyRows) > 0 {
			rows := append([]model.StatsKeyDaily(nil), keyRows...)
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "date"}, {Name: "key_key"}},
				DoNothing: true,
			}).CreateInBatches(&rows, statsMonitorUpsertBatch).Error; err != nil {
				return fmt.Errorf("insert stats_key_dailies: %w", err)
			}
		}
		return nil
	})
}

// mergeStatsMonitorBackfillRows 把新写入数据库的回填行合入内存缓存。
// 若同一复合键在缓存中已有实时累加行, 则叠加回填值并标记待写, 由下次保存覆盖写入合计值。
func mergeStatsMonitorBackfillRows(groupRows []model.StatsGroupDaily, keyRows []model.StatsKeyDaily) {
	if len(groupRows) == 0 && len(keyRows) == 0 {
		return
	}
	statsMonitorCacheLock.Lock()
	defer statsMonitorCacheLock.Unlock()
	for _, row := range groupRows {
		dayKey := statsMonitorDayKey{Date: row.Date, Key: row.GroupKey}
		if existing, ok := statsMonitorGroupCache[dayKey]; ok {
			if existing.GroupID == 0 {
				existing.GroupID = row.GroupID
			}
			if strings.TrimSpace(existing.GroupName) == "" || existing.GroupName == statsMonitorUnknownName {
				existing.GroupName = row.GroupName
			}
			addGroupDailyRow(&existing, row)
			statsMonitorGroupCache[dayKey] = existing
			statsMonitorGroupDirty[dayKey] = struct{}{}
			continue
		}
		statsMonitorGroupCache[dayKey] = row
	}
	for _, row := range keyRows {
		dayKey := statsMonitorDayKey{Date: row.Date, Key: row.KeyKey}
		if existing, ok := statsMonitorKeyCache[dayKey]; ok {
			if existing.ChannelID == 0 {
				existing.ChannelID = row.ChannelID
			}
			if existing.KeyID == 0 {
				existing.KeyID = row.KeyID
			}
			if strings.TrimSpace(existing.ChannelName) == "" {
				existing.ChannelName = row.ChannelName
			}
			if strings.TrimSpace(existing.KeyName) == "" || existing.KeyName == statsMonitorUnknownName {
				existing.KeyName = row.KeyName
			}
			addKeyDailyRow(&existing, row)
			statsMonitorKeyCache[dayKey] = existing
			statsMonitorKeyDirty[dayKey] = struct{}{}
			continue
		}
		statsMonitorKeyCache[dayKey] = row
	}
}

// addGroupDailyRow 把 src 的计数字段累加到 dst, 不覆盖名称等元数据。
func addGroupDailyRow(dst *model.StatsGroupDaily, src model.StatsGroupDaily) {
	addStatsMonitorDeltaToGroup(dst, StatsMonitorDelta{
		InputToken:       src.InputToken,
		OutputToken:      src.OutputToken,
		CachedToken:      src.CachedToken,
		WriteCachedToken: src.WriteCachedToken,
		InputCost:        src.InputCost,
		OutputCost:       src.OutputCost,
		WaitTime:         src.WaitTime,
		RequestSuccess:   src.RequestSuccess,
		RequestFailed:    src.RequestFailed,
	})
}

// addKeyDailyRow 把 src 的计数字段累加到 dst, 不覆盖名称等元数据。
func addKeyDailyRow(dst *model.StatsKeyDaily, src model.StatsKeyDaily) {
	addStatsMonitorDeltaToKey(dst, StatsMonitorDelta{
		InputToken:       src.InputToken,
		OutputToken:      src.OutputToken,
		CachedToken:      src.CachedToken,
		WriteCachedToken: src.WriteCachedToken,
		InputCost:        src.InputCost,
		OutputCost:       src.OutputCost,
		WaitTime:         src.WaitTime,
		RequestSuccess:   src.RequestSuccess,
		RequestFailed:    src.RequestFailed,
	})
}
