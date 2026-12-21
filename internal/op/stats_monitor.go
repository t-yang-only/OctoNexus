package op

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	statsMonitorDateLayout  = "20060102" // 监控日聚合的日期格式。
	statsMonitorUnknownName = "unknown"  // 名称缺失时的兜底展示名。
	statsMonitorUpsertBatch = 500        // 单批 upsert 行数, 避免超过数据库绑定参数上限。
)

// StatsMonitorDelta 是单次请求累加到 Token 监控日聚合的增量。
type StatsMonitorDelta struct {
	InputToken       int64   // 输入 token 总数, 含缓存命中与写入部分。
	OutputToken      int64   // 输出 token 总数。
	CachedToken      int64   // 输入中命中缓存的 token 数。
	WriteCachedToken int64   // 输入中写入缓存的 token 数。
	InputCost        float64 // 输入费用。
	OutputCost       float64 // 输出费用。
	WaitTime         int64   // 请求耗时, 单位毫秒。
	RequestSuccess   int64   // 成功次数。
	RequestFailed    int64   // 失败次数, 含取消。
}

// statsMonitorDayKey 是日聚合行在内存中的复合键。
type statsMonitorDayKey struct {
	Date string // 日期, 格式 20060102。
	Key  string // 分组键或凭据键。
}

var (
	statsMonitorCacheLock   sync.Mutex                                           // 保护内存缓存、待写集合与聚合累加。
	statsMonitorPersistLock sync.Mutex                                           // 串行化持久化, 避免旧快照后写覆盖新值。
	statsMonitorGroupCache  = make(map[statsMonitorDayKey]model.StatsGroupDaily) // 分组维度内存缓存: 已加载行 + 实时增量。
	statsMonitorGroupDirty  = make(map[statsMonitorDayKey]struct{})              // 分组维度待持久化的行。
	statsMonitorKeyCache    = make(map[statsMonitorDayKey]model.StatsKeyDaily)   // 凭据维度内存缓存: 已加载行 + 实时增量。
	statsMonitorKeyDirty    = make(map[statsMonitorDayKey]struct{})              // 凭据维度待持久化的行。
)

// StatsMonitorResetCache 清空 Token 监控内存缓存与待写标记, 供测试与缓存重建使用。
func StatsMonitorResetCache() {
	statsMonitorCacheLock.Lock()
	defer statsMonitorCacheLock.Unlock()
	resetStatsMonitorCacheLocked()
}

// resetStatsMonitorCacheLocked 就地重置缓存与待写集合; 调用方必须持有缓存锁。
func resetStatsMonitorCacheLocked() {
	statsMonitorGroupCache = make(map[statsMonitorDayKey]model.StatsGroupDaily)
	statsMonitorGroupDirty = make(map[statsMonitorDayKey]struct{})
	statsMonitorKeyCache = make(map[statsMonitorDayKey]model.StatsKeyDaily)
	statsMonitorKeyDirty = make(map[statsMonitorDayKey]struct{})
}

// statsMonitorRefreshCache 从数据库全量加载监控日聚合行到内存缓存, 丢弃旧待写标记。
func statsMonitorRefreshCache(ctx context.Context) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("database is not initialized")
	}
	var groupRows []model.StatsGroupDaily
	if err := conn.WithContext(ctx).Find(&groupRows).Error; err != nil {
		return fmt.Errorf("failed to get stats group daily: %v", err)
	}
	var keyRows []model.StatsKeyDaily
	if err := conn.WithContext(ctx).Find(&keyRows).Error; err != nil {
		return fmt.Errorf("failed to get stats key daily: %v", err)
	}

	statsMonitorCacheLock.Lock()
	defer statsMonitorCacheLock.Unlock()
	statsMonitorGroupCache = make(map[statsMonitorDayKey]model.StatsGroupDaily, len(groupRows))
	for _, row := range groupRows {
		statsMonitorGroupCache[statsMonitorDayKey{Date: row.Date, Key: row.GroupKey}] = row
	}
	statsMonitorGroupDirty = make(map[statsMonitorDayKey]struct{})
	statsMonitorKeyCache = make(map[statsMonitorDayKey]model.StatsKeyDaily, len(keyRows))
	for _, row := range keyRows {
		statsMonitorKeyCache[statsMonitorDayKey{Date: row.Date, Key: row.KeyKey}] = row
	}
	statsMonitorKeyDirty = make(map[statsMonitorDayKey]struct{})
	return nil
}

// statsMonitorDate 按请求开始时间的本地时区归日, 避免跨时区或跨日后记到错误日期。
func statsMonitorDate(startedAt time.Time) string {
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	return startedAt.In(time.Local).Format(statsMonitorDateLayout)
}

// statsMonitorGroupIdentity 返回分组维度的稳定键与展示名: 有主键按主键, 否则按名称。
func statsMonitorGroupIdentity(groupID int, groupName string) (key, name string) {
	name = strings.TrimSpace(groupName)
	if name == "" {
		name = statsMonitorUnknownName
	}
	if groupID > 0 {
		return fmt.Sprintf("group:%d", groupID), name
	}
	return "name:" + name, name
}

// statsMonitorKeyIdentity 返回凭据维度的稳定键与凭据名: 有主键按主键, 否则按渠道与凭据名。
func statsMonitorKeyIdentity(channelID, keyID int, keyName string) (key, name string) {
	name = strings.TrimSpace(keyName)
	if name == "" {
		name = statsMonitorUnknownName
	}
	if keyID > 0 {
		return fmt.Sprintf("key:%d", keyID), name
	}
	return fmt.Sprintf("keyname:%d:%s", channelID, name), name
}

// addStatsMonitorDeltaToGroup 把单次请求增量累加到分组日聚合行。
func addStatsMonitorDeltaToGroup(row *model.StatsGroupDaily, delta StatsMonitorDelta) {
	row.InputToken += delta.InputToken
	row.OutputToken += delta.OutputToken
	row.CachedToken += delta.CachedToken
	row.WriteCachedToken += delta.WriteCachedToken
	row.InputCost += delta.InputCost
	row.OutputCost += delta.OutputCost
	row.WaitTime += delta.WaitTime
	row.RequestSuccess += delta.RequestSuccess
	row.RequestFailed += delta.RequestFailed
}

// addStatsMonitorDeltaToKey 把单次请求增量累加到凭据日聚合行。
func addStatsMonitorDeltaToKey(row *model.StatsKeyDaily, delta StatsMonitorDelta) {
	row.InputToken += delta.InputToken
	row.OutputToken += delta.OutputToken
	row.CachedToken += delta.CachedToken
	row.WriteCachedToken += delta.WriteCachedToken
	row.InputCost += delta.InputCost
	row.OutputCost += delta.OutputCost
	row.WaitTime += delta.WaitTime
	row.RequestSuccess += delta.RequestSuccess
	row.RequestFailed += delta.RequestFailed
}

// StatsGroupDailyAdd 记录一次请求到分组维度的日聚合缓存, 并标记该行待持久化。
func StatsGroupDailyAdd(startedAt time.Time, groupID int, groupName string, delta StatsMonitorDelta) {
	date := statsMonitorDate(startedAt)
	groupKey, name := statsMonitorGroupIdentity(groupID, groupName)
	dayKey := statsMonitorDayKey{Date: date, Key: groupKey}

	statsMonitorCacheLock.Lock()
	defer statsMonitorCacheLock.Unlock()
	row, ok := statsMonitorGroupCache[dayKey]
	if !ok {
		row = model.StatsGroupDaily{
			Date:      date,
			GroupKey:  groupKey,
			GroupID:   groupID,
			GroupName: name,
		}
	} else {
		if groupID > 0 {
			row.GroupID = groupID
		}
		if strings.TrimSpace(groupName) != "" {
			row.GroupName = name
		}
		if strings.TrimSpace(row.GroupName) == "" {
			row.GroupName = statsMonitorUnknownName
		}
	}
	addStatsMonitorDeltaToGroup(&row, delta)
	statsMonitorGroupCache[dayKey] = row
	statsMonitorGroupDirty[dayKey] = struct{}{}
}

// StatsKeyDailyAdd 记录一次请求到渠道凭据维度的日聚合缓存, 并标记该行待持久化。
func StatsKeyDailyAdd(startedAt time.Time, channelID int, channelName string, keyID int, keyName string, delta StatsMonitorDelta) {
	date := statsMonitorDate(startedAt)
	keyKey, name := statsMonitorKeyIdentity(channelID, keyID, keyName)
	trimmedChannelName := strings.TrimSpace(channelName)
	dayKey := statsMonitorDayKey{Date: date, Key: keyKey}

	statsMonitorCacheLock.Lock()
	defer statsMonitorCacheLock.Unlock()
	row, ok := statsMonitorKeyCache[dayKey]
	if !ok {
		row = model.StatsKeyDaily{
			Date:        date,
			KeyKey:      keyKey,
			ChannelID:   channelID,
			ChannelName: trimmedChannelName,
			KeyID:       keyID,
			KeyName:     name,
		}
	} else {
		if channelID > 0 {
			row.ChannelID = channelID
		}
		if keyID > 0 {
			row.KeyID = keyID
		}
		if trimmedChannelName != "" {
			row.ChannelName = trimmedChannelName
		}
		row.KeyName = name
	}
	addStatsMonitorDeltaToKey(&row, delta)
	statsMonitorKeyCache[dayKey] = row
	statsMonitorKeyDirty[dayKey] = struct{}{}
}

// StatsMonitorSaveDB 把待持久化的监控日聚合行按复合主键整行 upsert 入库。
// 缓存保存的是已加载行 + 实时增量, 因此按绝对值覆盖即可避免重复计数;
// 写入失败时保留待写标记供下次重试, 成功后才清除。
func StatsMonitorSaveDB(ctx context.Context) error {
	statsMonitorPersistLock.Lock()
	defer statsMonitorPersistLock.Unlock()

	statsMonitorCacheLock.Lock()
	groupRows := make([]model.StatsGroupDaily, 0, len(statsMonitorGroupDirty))
	for dayKey := range statsMonitorGroupDirty {
		if row, ok := statsMonitorGroupCache[dayKey]; ok {
			groupRows = append(groupRows, row)
		}
	}
	keyRows := make([]model.StatsKeyDaily, 0, len(statsMonitorKeyDirty))
	for dayKey := range statsMonitorKeyDirty {
		if row, ok := statsMonitorKeyCache[dayKey]; ok {
			keyRows = append(keyRows, row)
		}
	}
	clear(statsMonitorGroupDirty)
	clear(statsMonitorKeyDirty)
	statsMonitorCacheLock.Unlock()

	if len(groupRows) == 0 && len(keyRows) == 0 {
		return nil
	}
	if err := upsertStatsMonitorDailyRows(ctx, groupRows, keyRows); err != nil {
		statsMonitorCacheLock.Lock()
		for _, row := range groupRows {
			statsMonitorGroupDirty[statsMonitorDayKey{Date: row.Date, Key: row.GroupKey}] = struct{}{}
		}
		for _, row := range keyRows {
			statsMonitorKeyDirty[statsMonitorDayKey{Date: row.Date, Key: row.KeyKey}] = struct{}{}
		}
		statsMonitorCacheLock.Unlock()
		return err
	}
	return nil
}

// upsertStatsMonitorDailyRows 在一个事务内按复合主键 upsert 分组与凭据日聚合行。
func upsertStatsMonitorDailyRows(ctx context.Context, groupRows []model.StatsGroupDaily, keyRows []model.StatsKeyDaily) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("database is not initialized")
	}
	return conn.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := upsertStatsMonitorChunks(tx, groupRows, []clause.Column{{Name: "date"}, {Name: "group_key"}}); err != nil {
			return fmt.Errorf("upsert stats_group_dailies: %w", err)
		}
		if err := upsertStatsMonitorChunks(tx, keyRows, []clause.Column{{Name: "date"}, {Name: "key_key"}}); err != nil {
			return fmt.Errorf("upsert stats_key_dailies: %w", err)
		}
		return nil
	})
}

// upsertStatsMonitorChunks 按批执行整行覆盖式 upsert。
func upsertStatsMonitorChunks[T any](tx *gorm.DB, rows []T, columns []clause.Column) error {
	if len(rows) == 0 {
		return nil
	}
	toUpsert := append([]T(nil), rows...)
	result := tx.Clauses(clause.OnConflict{
		Columns:   columns,
		UpdateAll: true,
	}).Omit(clause.Associations).CreateInBatches(&toUpsert, statsMonitorUpsertBatch)
	return result.Error
}

// StatsMonitorGroupDailyList 返回日期区间内的分组日聚合行, 合并数据库行与内存缓存。
// 内存缓存包含已加载行与尚未落盘的实时增量, 同一复合键命中时以缓存为准。
func StatsMonitorGroupDailyList(ctx context.Context, startDate, endDate string) ([]model.StatsGroupDaily, error) {
	conn := db.GetDB()
	if conn == nil {
		return nil, fmt.Errorf("database is not initialized")
	}
	var rows []model.StatsGroupDaily
	if err := conn.WithContext(ctx).
		Where("date >= ? AND date <= ?", startDate, endDate).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list stats_group_dailies: %w", err)
	}
	merged := make(map[statsMonitorDayKey]model.StatsGroupDaily, len(rows))
	for _, row := range rows {
		merged[statsMonitorDayKey{Date: row.Date, Key: row.GroupKey}] = row
	}
	statsMonitorCacheLock.Lock()
	for dayKey, row := range statsMonitorGroupCache {
		if dayKey.Date >= startDate && dayKey.Date <= endDate {
			merged[dayKey] = row
		}
	}
	statsMonitorCacheLock.Unlock()
	result := make([]model.StatsGroupDaily, 0, len(merged))
	for _, row := range merged {
		result = append(result, row)
	}
	return result, nil
}

// StatsMonitorKeyDailyList 返回日期区间内的凭据日聚合行, 合并数据库行与内存缓存。
// 内存缓存包含已加载行与尚未落盘的实时增量, 同一复合键命中时以缓存为准。
func StatsMonitorKeyDailyList(ctx context.Context, startDate, endDate string) ([]model.StatsKeyDaily, error) {
	conn := db.GetDB()
	if conn == nil {
		return nil, fmt.Errorf("database is not initialized")
	}
	var rows []model.StatsKeyDaily
	if err := conn.WithContext(ctx).
		Where("date >= ? AND date <= ?", startDate, endDate).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list stats_key_dailies: %w", err)
	}
	merged := make(map[statsMonitorDayKey]model.StatsKeyDaily, len(rows))
	for _, row := range rows {
		merged[statsMonitorDayKey{Date: row.Date, Key: row.KeyKey}] = row
	}
	statsMonitorCacheLock.Lock()
	for dayKey, row := range statsMonitorKeyCache {
		if dayKey.Date >= startDate && dayKey.Date <= endDate {
			merged[dayKey] = row
		}
	}
	statsMonitorCacheLock.Unlock()
	result := make([]model.StatsKeyDaily, 0, len(merged))
	for _, row := range merged {
		result = append(result, row)
	}
	return result, nil
}
