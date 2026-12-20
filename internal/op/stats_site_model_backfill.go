package op

import (
	"context"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// StatsSiteModelBackfillEntry 是回填站点模型小时聚合的一条通用请求记录。
type StatsSiteModelBackfillEntry struct {
	Timestamp int64
	ChannelID int
	ModelName string
	Success   bool
}

// StatsSiteModelHourlyUpsertRowsNoOverwrite 以 DoNothing 方式写入小时聚合行, 供一次性回填使用。
func StatsSiteModelHourlyUpsertRowsNoOverwrite(ctx context.Context, rows []model.StatsSiteModelHourly) error {
	if len(rows) == 0 {
		return nil
	}
	dbConn := db.GetDB().WithContext(ctx)
	return dbConn.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "hour"}, {Name: "site_account_id"}, {Name: "group_key"}, {Name: "model_name"},
		},
		DoNothing: true,
	}).Create(&rows).Error
}

// StatsSiteModelBackfillFromEntries 按渠道绑定把通用请求记录聚合为小时行并幂等写入。
// 返回写入的行数。
func StatsSiteModelBackfillFromEntries(ctx context.Context, entries []StatsSiteModelBackfillEntry) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	var bindings []model.SiteChannelBinding
	if err := db.GetDB().WithContext(ctx).Find(&bindings).Error; err != nil {
		return 0, err
	}
	if len(bindings) == 0 {
		return 0, nil
	}
	bindingByChannel := make(map[int]channelSiteBinding, len(bindings))
	for _, b := range bindings {
		baseGroupKey, _ := model.ParseSiteChannelBindingKey(b.GroupKey)
		bindingByChannel[b.ChannelID] = channelSiteBinding{
			ChannelID:     b.ChannelID,
			SiteAccountID: b.SiteAccountID,
			BaseGroupKey:  baseGroupKey,
			Found:         true,
		}
	}
	type aggKey struct {
		Hour          int
		SiteAccountID int
		GroupKey      string
		ModelName     string
	}
	aggregated := make(map[aggKey]*model.StatsSiteModelHourly)
	for _, entry := range entries {
		binding, ok := bindingByChannel[entry.ChannelID]
		if !ok {
			continue
		}
		modelName := strings.TrimSpace(entry.ModelName)
		if modelName == "" || entry.Timestamp <= 0 {
			continue
		}
		hour := int(entry.Timestamp / 3600)
		k := aggKey{Hour: hour, SiteAccountID: binding.SiteAccountID, GroupKey: binding.BaseGroupKey, ModelName: modelName}
		row, ok := aggregated[k]
		if !ok {
			row = &model.StatsSiteModelHourly{
				Hour:          hour,
				SiteAccountID: binding.SiteAccountID,
				GroupKey:      binding.BaseGroupKey,
				ModelName:     modelName,
				Date:          time.Unix(entry.Timestamp, 0).Format("20060102"),
			}
			aggregated[k] = row
		}
		if entry.Success {
			row.RequestSuccess++
		} else {
			row.RequestFailed++
		}
		if entry.Timestamp > row.LastRequestAt {
			row.LastRequestAt = entry.Timestamp
		}
	}
	if len(aggregated) == 0 {
		return 0, nil
	}
	rows := make([]model.StatsSiteModelHourly, 0, len(aggregated))
	for _, v := range aggregated {
		rows = append(rows, *v)
	}
	const upsertChunk = 500
	for i := 0; i < len(rows); i += upsertChunk {
		end := i + upsertChunk
		if end > len(rows) {
			end = len(rows)
		}
		if err := StatsSiteModelHourlyUpsertRowsNoOverwrite(ctx, rows[i:end]); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

// StatsSiteModelBackfill 一次性从 request_logs 回填 StatsSiteModelHourly 聚合表，
// 让首次启用此功能的实例也能立即看到历史折线图。已回填则跳过。回填窗口：默认 30 天。
// 若 request_logs 表尚未创建或缺少预期列则直接跳过且不标记完成，待日志表可用后再回填。
func StatsSiteModelBackfill(ctx context.Context) {
	done, err := SettingGetBool(model.SettingKeyStatsSiteModelBackfilled)
	if err == nil && done {
		return
	}

	startTime := time.Now()
	dbConn := db.GetDB().WithContext(ctx)
	if !dbConn.Migrator().HasTable("request_logs") {
		log.Debugf("stats site model backfill: request_logs table not present, skipping")
		return
	}
	columns := requestLogColumns(dbConn)
	if !columns["started_at"] || !columns["channel_id"] {
		log.Debugf("stats site model backfill: request_logs missing required columns, skipping")
		return
	}
	modelExpr := "''"
	switch {
	case columns["target_model"]:
		modelExpr = "target_model"
	case columns["model"]:
		modelExpr = "model"
	}
	fallbackModelExpr := "''"
	if columns["model"] {
		fallbackModelExpr = "model"
	}
	statusExpr := "''"
	if columns["status"] {
		statusExpr = "status"
	}

	var bindings []model.SiteChannelBinding
	if err := dbConn.Find(&bindings).Error; err != nil {
		log.Warnf("stats site model backfill: failed to load bindings: %v", err)
		return
	}
	if len(bindings) == 0 {
		_ = SettingSetString(model.SettingKeyStatsSiteModelBackfilled, "true")
		return
	}
	bindingByChannel := make(map[int]channelSiteBinding, len(bindings))
	for _, b := range bindings {
		baseGroupKey, _ := model.ParseSiteChannelBindingKey(b.GroupKey)
		bindingByChannel[b.ChannelID] = channelSiteBinding{
			ChannelID:     b.ChannelID,
			SiteAccountID: b.SiteAccountID,
			BaseGroupKey:  baseGroupKey,
			Found:         true,
		}
	}

	cutoff := startTime.Add(-30 * 24 * time.Hour)
	const pageSize = 500
	type backfillRow struct {
		ID          uint64    `gorm:"column:id"`
		StartedAt   time.Time `gorm:"column:started_at"`
		ChannelID   int       `gorm:"column:channel_id"`
		TargetModel string    `gorm:"column:target_model"`
		Model       string    `gorm:"column:model"`
		Status      string    `gorm:"column:status"`
	}
	type aggKey struct {
		Hour          int
		SiteAccountID int
		GroupKey      string
		ModelName     string
	}
	aggregated := make(map[aggKey]*model.StatsSiteModelHourly)
	processAttempt := func(ts int64, channelID int, modelName string, success bool) {
		binding, ok := bindingByChannel[channelID]
		if !ok {
			return
		}
		modelName = strings.TrimSpace(modelName)
		if modelName == "" {
			return
		}
		hour := int(ts / 3600)
		k := aggKey{Hour: hour, SiteAccountID: binding.SiteAccountID, GroupKey: binding.BaseGroupKey, ModelName: modelName}
		entry, ok := aggregated[k]
		if !ok {
			entry = &model.StatsSiteModelHourly{
				Hour:          hour,
				SiteAccountID: binding.SiteAccountID,
				GroupKey:      binding.BaseGroupKey,
				ModelName:     modelName,
				Date:          time.Unix(ts, 0).Format("20060102"),
			}
			aggregated[k] = entry
		}
		if success {
			entry.RequestSuccess++
		} else {
			entry.RequestFailed++
		}
		if ts > entry.LastRequestAt {
			entry.LastRequestAt = ts
		}
	}

	var lastID uint64
	for {
		selectExpr := "id, started_at, channel_id, " + modelExpr + " AS target_model, " + fallbackModelExpr + " AS model, " + statusExpr + " AS status"
		var batch []backfillRow
		if err := dbConn.Table("request_logs").
			Select(selectExpr).
			Where("started_at >= ? AND id > ?", cutoff, lastID).
			Order("id ASC").
			Limit(pageSize).
			Scan(&batch).Error; err != nil {
			log.Warnf("stats site model backfill: scan logs failed: %v", err)
			return
		}
		if len(batch) == 0 {
			break
		}
		for _, entry := range batch {
			lastID = entry.ID
			modelName := strings.TrimSpace(entry.TargetModel)
			if modelName == "" {
				modelName = strings.TrimSpace(entry.Model)
			}
			success := strings.EqualFold(strings.TrimSpace(entry.Status), "success")
			processAttempt(entry.StartedAt.Unix(), entry.ChannelID, modelName, success)
		}
		if len(batch) < pageSize {
			break
		}
	}

	if len(aggregated) == 0 {
		if err := ensureSiteSettingKeys(); err == nil {
			_ = SettingSetString(model.SettingKeyStatsSiteModelBackfilled, "true")
		}
		log.Infof("stats site model backfill: no data, marked complete (took %s)", time.Since(startTime))
		return
	}

	rows := make([]model.StatsSiteModelHourly, 0, len(aggregated))
	for _, v := range aggregated {
		rows = append(rows, *v)
	}
	const upsertChunk = 500
	for i := 0; i < len(rows); i += upsertChunk {
		end := i + upsertChunk
		if end > len(rows) {
			end = len(rows)
		}
		if err := StatsSiteModelHourlyUpsertRowsNoOverwrite(ctx, rows[i:end]); err != nil {
			log.Warnf("stats site model backfill: insert chunk failed: %v", err)
			return
		}
	}

	if err := ensureSiteSettingKeys(); err == nil {
		if err := SettingSetString(model.SettingKeyStatsSiteModelBackfilled, "true"); err != nil {
			log.Warnf("stats site model backfill: failed to mark complete: %v", err)
			return
		}
	}
	log.Infof("stats site model backfill done: %d aggregated rows from 30-day window in %s", len(rows), time.Since(startTime))
}

// requestLogColumns 返回 request_logs 表的列名集合(小写)。
func requestLogColumns(dbConn *gorm.DB) map[string]bool {
	result := make(map[string]bool)
	columns, err := dbConn.Migrator().ColumnTypes("request_logs")
	if err != nil {
		return result
	}
	for _, column := range columns {
		if column == nil {
			continue
		}
		result[strings.ToLower(column.Name())] = true
	}
	return result
}
