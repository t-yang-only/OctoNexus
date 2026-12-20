package op

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/utils/cache"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// channelSiteBinding 是 channelID → 站点账号绑定的简化形式。
type channelSiteBinding struct {
	ChannelID     int
	SiteAccountID int
	BaseGroupKey  string
	Found         bool
}

// SiteChannelBindingInfo 暴露给转发层/调用方的渠道→站点绑定映射信息。
type SiteChannelBindingInfo struct {
	ChannelID     int
	SiteAccountID int
	BaseGroupKey  string
}

// 站点渠道绑定缓存，懒加载，正向命中永久持有；负向命中也缓存，避免每次请求都查 DB。
// 由于 SiteChannelBinding 的 channel_id 是 uniqueIndex，迁移场景下绑定基本不会重映射，
// 在站点/账号变更或投影更新时会清理该缓存。
var siteBindingByChannelCache = cache.New[int, channelSiteBinding](16)

// 桶级缓存：以小时桶为粒度累加，由后台任务批量持久化。
type siteModelHourlyKey struct {
	Hour          int
	SiteAccountID int
	GroupKey      string
	ModelName     string
}

var siteModelHourlyCache = make(map[siteModelHourlyKey]*model.StatsSiteModelHourly)
var siteModelHourlyCacheLock sync.Mutex

// StatsSiteModelHourlyUpdate 记录一次站点渠道请求到对应小时桶。
// 非站点渠道（无绑定）会被静默忽略。
func StatsSiteModelHourlyUpdate(channelID int, actualModel string, metrics model.StatsMetrics) {
	actualModel = strings.TrimSpace(actualModel)
	if channelID == 0 || actualModel == "" {
		return
	}

	binding, err := lookupChannelSiteBinding(channelID)
	if err != nil || !binding.Found {
		return
	}

	now := time.Now()
	hour := int(now.Unix() / 3600)
	nowSec := now.Unix()
	date := now.Format("20060102")

	key := siteModelHourlyKey{
		Hour:          hour,
		SiteAccountID: binding.SiteAccountID,
		GroupKey:      binding.BaseGroupKey,
		ModelName:     actualModel,
	}

	siteModelHourlyCacheLock.Lock()
	defer siteModelHourlyCacheLock.Unlock()
	entry, ok := siteModelHourlyCache[key]
	if !ok {
		entry = &model.StatsSiteModelHourly{
			Hour:          hour,
			SiteAccountID: binding.SiteAccountID,
			GroupKey:      binding.BaseGroupKey,
			ModelName:     actualModel,
			Date:          date,
		}
		siteModelHourlyCache[key] = entry
	}
	entry.StatsMetrics.Add(metrics)
	if nowSec > entry.LastRequestAt {
		entry.LastRequestAt = nowSec
	}
}

// StatsSiteModelHourlyRecordOutcome 按成功/失败记一次站点模型请求, 供转发层直接调用。
func StatsSiteModelHourlyRecordOutcome(channelID int, actualModel string, success bool) {
	var metrics model.StatsMetrics
	if success {
		metrics.RequestSuccess = 1
	} else {
		metrics.RequestFailed = 1
	}
	StatsSiteModelHourlyUpdate(channelID, actualModel, metrics)
}

// SiteChannelBindingForChannel 返回渠道对应的站点绑定信息, 未绑定站点时第二个返回值为 false。
func SiteChannelBindingForChannel(channelID int) (SiteChannelBindingInfo, bool) {
	binding, err := lookupChannelSiteBinding(channelID)
	if err != nil || !binding.Found {
		return SiteChannelBindingInfo{}, false
	}
	return SiteChannelBindingInfo{
		ChannelID:     channelID,
		SiteAccountID: binding.SiteAccountID,
		BaseGroupKey:  binding.BaseGroupKey,
	}, true
}

// StatsSiteModelHourlySaveDB 把内存桶批量 upsert 入库。
// 由统计保存任务调用(与 StatsSaveDB 同级)。
func StatsSiteModelHourlySaveDB(ctx context.Context) error {
	siteModelHourlyCacheLock.Lock()
	if len(siteModelHourlyCache) == 0 {
		siteModelHourlyCacheLock.Unlock()
		return nil
	}
	rows := make([]model.StatsSiteModelHourly, 0, len(siteModelHourlyCache))
	for _, entry := range siteModelHourlyCache {
		rows = append(rows, *entry)
	}
	siteModelHourlyCache = make(map[siteModelHourlyKey]*model.StatsSiteModelHourly)
	siteModelHourlyCacheLock.Unlock()

	return StatsSiteModelHourlyUpsert(ctx, rows)
}

// StatsSiteModelHourlyUpsert 把小时桶按主键累加式 upsert 入库。
func StatsSiteModelHourlyUpsert(ctx context.Context, rows []model.StatsSiteModelHourly) error {
	if len(rows) == 0 {
		return nil
	}
	dbConn := db.GetDB().WithContext(ctx)
	return dbConn.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "hour"}, {Name: "site_account_id"}, {Name: "group_key"}, {Name: "model_name"},
		},
		DoUpdates: clause.Assignments(siteModelHourlyUpsertAssignments(dbConn.Dialector.Name())),
	}).Create(&rows).Error
}

// siteModelHourlyUpsertAssignments 生成累加式 upsert 的 SET 子句。
// 三种数据库引用"待插入行"和取两值较大者的写法不同：
// 不带限定的列名在 PostgreSQL 里有歧义，MySQL 没有 EXCLUDED，PostgreSQL 的 MAX 只能作聚合。
func siteModelHourlyUpsertAssignments(dialect string) map[string]interface{} {
	const table = "stats_site_model_hourlies."
	incoming := func(column string) string { return "EXCLUDED." + column }
	greatest := "GREATEST"
	switch dialect {
	case "mysql":
		incoming = func(column string) string { return "VALUES(" + column + ")" }
	case "sqlite":
		greatest = "MAX"
	}
	assignments := map[string]interface{}{
		"date":            gorm.Expr(incoming("date")),
		"last_request_at": gorm.Expr(greatest + "(" + table + "last_request_at, " + incoming("last_request_at") + ")"),
	}
	for _, column := range []string{"input_token", "output_token", "input_cost", "output_cost", "wait_time", "request_success", "request_failed"} {
		assignments[column] = gorm.Expr(table + column + " + " + incoming(column))
	}
	return assignments
}

const siteChannelModelHistoryWindow = 90 * 24 * time.Hour

// SiteChannelModelHourlyForAccount 读取指定 site account 下最近一段时间的 (group, model) 小时聚合，
// 合并未刷盘的内存桶后，按自适应桶宽生成 SiteModelHistorySummary。
// key 与 site_channel.go 保持一致：baseGroupKey + "\x00" + modelName。
func SiteChannelModelHourlyForAccount(ctx context.Context, siteAccountID int) (map[string]*model.SiteModelHistorySummary, error) {
	result, err := SiteChannelModelHourlyForAccounts(ctx, []int{siteAccountID})
	if err != nil {
		return nil, err
	}
	if result[siteAccountID] == nil {
		return map[string]*model.SiteModelHistorySummary{}, nil
	}
	return result[siteAccountID], nil
}

func SiteChannelModelHourlyForAccounts(ctx context.Context, siteAccountIDs []int) (map[int]map[string]*model.SiteModelHistorySummary, error) {
	if len(siteAccountIDs) == 0 {
		return map[int]map[string]*model.SiteModelHistorySummary{}, nil
	}
	accountSet := make(map[int]struct{}, len(siteAccountIDs))
	ids := make([]int, 0, len(siteAccountIDs))
	for _, id := range siteAccountIDs {
		if id <= 0 {
			continue
		}
		if _, ok := accountSet[id]; ok {
			continue
		}
		accountSet[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return map[int]map[string]*model.SiteModelHistorySummary{}, nil
	}

	minHour := int(time.Now().Add(-siteChannelModelHistoryWindow).Unix() / 3600)
	var rows []model.StatsSiteModelHourly
	if err := db.GetDB().WithContext(ctx).
		Where("site_account_id IN ? AND hour >= ?", ids, minHour).
		Order("site_account_id ASC").
		Order("hour ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}

	// 合并尚未刷盘的内存桶。
	siteModelHourlyCacheLock.Lock()
	pending := make([]model.StatsSiteModelHourly, 0, len(siteModelHourlyCache))
	for k, entry := range siteModelHourlyCache {
		if _, ok := accountSet[k.SiteAccountID]; ok && k.Hour >= minHour {
			pending = append(pending, *entry)
		}
	}
	siteModelHourlyCacheLock.Unlock()

	type compositeKey struct {
		SiteAccountID int
		Hour          int
		GroupKey      string
		ModelName     string
	}
	merged := make(map[compositeKey]*model.StatsSiteModelHourly, len(rows)+len(pending))
	add := func(r model.StatsSiteModelHourly) {
		k := compositeKey{SiteAccountID: r.SiteAccountID, Hour: r.Hour, GroupKey: r.GroupKey, ModelName: r.ModelName}
		if existing, ok := merged[k]; ok {
			existing.StatsMetrics.Add(r.StatsMetrics)
			if r.LastRequestAt > existing.LastRequestAt {
				existing.LastRequestAt = r.LastRequestAt
			}
			return
		}
		copyRow := r
		merged[k] = &copyRow
	}
	for _, r := range rows {
		add(r)
	}
	for _, r := range pending {
		add(r)
	}

	type groupedSeries struct {
		GroupKey  string
		ModelName string
		Hours     []model.StatsSiteModelHourly
	}
	groupedByAccount := make(map[int]map[string]*groupedSeries)
	for _, entry := range merged {
		key := entry.GroupKey + "\x00" + entry.ModelName
		grouped := groupedByAccount[entry.SiteAccountID]
		if grouped == nil {
			grouped = make(map[string]*groupedSeries)
			groupedByAccount[entry.SiteAccountID] = grouped
		}
		series, ok := grouped[key]
		if !ok {
			series = &groupedSeries{GroupKey: entry.GroupKey, ModelName: entry.ModelName}
			grouped[key] = series
		}
		series.Hours = append(series.Hours, *entry)
	}

	result := make(map[int]map[string]*model.SiteModelHistorySummary, len(ids))
	for _, id := range ids {
		result[id] = make(map[string]*model.SiteModelHistorySummary)
	}
	for accountID, grouped := range groupedByAccount {
		accountResult := result[accountID]
		if accountResult == nil {
			accountResult = make(map[string]*model.SiteModelHistorySummary, len(grouped))
			result[accountID] = accountResult
		}
		for key, series := range grouped {
			sort.Slice(series.Hours, func(i, j int) bool {
				return series.Hours[i].Hour < series.Hours[j].Hour
			})
			accountResult[key] = buildSiteModelSummary(series.Hours)
		}
	}
	return result, nil
}

// buildSiteModelSummary 把按时间排序的小时记录聚合为 SiteModelHistorySummary，
// 自适应选择桶宽。
func buildSiteModelSummary(hours []model.StatsSiteModelHourly) *model.SiteModelHistorySummary {
	summary := &model.SiteModelHistorySummary{}
	if len(hours) == 0 {
		return summary
	}

	var maxLast int64
	for i := range hours {
		summary.SuccessCount += int(hours[i].RequestSuccess)
		summary.FailureCount += int(hours[i].RequestFailed)
		if hours[i].LastRequestAt > maxLast {
			maxLast = hours[i].LastRequestAt
		}
	}

	earliestHour := hours[0].Hour
	latestHour := hours[len(hours)-1].Hour
	if maxLast > 0 {
		summary.LastRequestAt = &maxLast
	} else {
		// 兼容老数据：fallback 到该 hour 最后一秒
		latestSec := int64(latestHour+1)*3600 - 1
		summary.LastRequestAt = &latestSec
	}
	spanSeconds := int64((latestHour - earliestHour + 1) * 3600)

	bucketSpan := chooseBucketSpan(spanSeconds)
	summary.BucketSpan = bucketSpan

	bucketMap := make(map[int64]*model.SiteModelHistoryBucket)
	for _, h := range hours {
		hourStart := int64(h.Hour) * 3600
		bucketStart := hourStart - hourStart%int64(bucketSpan)
		bucket, ok := bucketMap[bucketStart]
		if !ok {
			bucket = &model.SiteModelHistoryBucket{Time: bucketStart}
			bucketMap[bucketStart] = bucket
		}
		bucket.Success += int(h.RequestSuccess)
		bucket.Failure += int(h.RequestFailed)
	}

	buckets := make([]model.SiteModelHistoryBucket, 0, len(bucketMap))
	for _, b := range bucketMap {
		buckets = append(buckets, *b)
	}
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].Time < buckets[j].Time
	})
	summary.Buckets = buckets
	return summary
}

func chooseBucketSpan(spanSeconds int64) int {
	const (
		hour = int64(3600)
		day  = 24 * hour
		week = 7 * day
	)
	switch {
	case spanSeconds <= 24*hour:
		return int(hour)
	case spanSeconds <= 7*day:
		return int(6 * hour)
	case spanSeconds <= 30*day:
		return int(day)
	default:
		return int(week)
	}
}

// lookupChannelSiteBinding 查询并缓存 channelID → 站点绑定信息。
func lookupChannelSiteBinding(channelID int) (channelSiteBinding, error) {
	if cached, ok := siteBindingByChannelCache.Get(channelID); ok {
		return cached, nil
	}
	var binding model.SiteChannelBinding
	err := db.GetDB().Where("channel_id = ?", channelID).First(&binding).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			result := channelSiteBinding{Found: false}
			siteBindingByChannelCache.Set(channelID, result)
			return result, nil
		}
		return channelSiteBinding{}, err
	}
	baseGroupKey, _ := model.ParseSiteChannelBindingKey(binding.GroupKey)
	result := channelSiteBinding{
		ChannelID:     binding.ChannelID,
		SiteAccountID: binding.SiteAccountID,
		BaseGroupKey:  baseGroupKey,
		Found:         true,
	}
	siteBindingByChannelCache.Set(channelID, result)
	return result, nil
}

func deleteSiteModelHourlyCacheForAccounts(accountIDs []int) {
	if len(accountIDs) == 0 {
		return
	}
	accountSet := make(map[int]struct{}, len(accountIDs))
	for _, id := range accountIDs {
		accountSet[id] = struct{}{}
	}

	siteModelHourlyCacheLock.Lock()
	defer siteModelHourlyCacheLock.Unlock()
	for key := range siteModelHourlyCache {
		if _, ok := accountSet[key.SiteAccountID]; ok {
			delete(siteModelHourlyCache, key)
		}
	}
}

// invalidateSiteBindingCache 在站点账号或投影变更时清理映射缓存。
func invalidateSiteBindingCache() {
	siteBindingByChannelCache.Clear()
}

// InvalidateSiteBindingCache 供投影层在新增/删除绑定时清理渠道→站点绑定缓存。
func InvalidateSiteBindingCache() {
	invalidateSiteBindingCache()
}
