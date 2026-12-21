package op

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 备份格式版本:
//   - 版本 5: 渠道拆分为渠道、凭据、模型与渠道授权, api_keys.supported_models 改为 JSON 数组;
//   - 版本 6: 新增站点相关表、站点模型小时统计与统一请求日志 request_logs,
//     DBDump 增加 include_logs/include_stats 元数据; 后续增量补齐 Token 监控日聚合表,
//     仍沿用版本 6, 旧备份缺少这些表字段时导入为空。
//
// 导入兼容版本 0(旧版)、5 与 6; 其余版本直接拒绝。
const (
	dbDumpVersion       = 6
	legacyDBDumpVersion = 5
	// 归档中请求日志按批读取写出, 避免一次性把全部日志与正文读入内存。
	dbExportLogBatchSize = 500
	// RequestLog 列数较多, 单批行数需低于数据库绑定参数上限。
	dbImportLogBatchSize = 200
)

// DBExportOptions 控制导出内容; 配置类表始终导出, 统计与请求日志按需附带。
type DBExportOptions struct {
	IncludeLogs  bool // 是否导出 request_logs。
	IncludeStats bool // 是否导出统计表(含站点模型小时统计)。
}

// DBExportAll 保留原有调用语义: 导出完整配置与全部统计, 不导出请求日志。
// 需要按开关控制统计或日志时使用 DBExportAllWithOptions。
func DBExportAll(ctx context.Context) (*model.DBDump, error) {
	return DBExportAllWithOptions(ctx, DBExportOptions{IncludeStats: true})
}

// DBExportAllWithOptions 按选项导出数据库内容。
// 关闭统计时不查询统计表; 关闭日志时不查询 request_logs, 避免为大表做无谓加载。
func DBExportAllWithOptions(ctx context.Context, opts DBExportOptions) (*model.DBDump, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn := db.GetDB().WithContext(ctx)

	d := &model.DBDump{
		Version:      dbDumpVersion,
		ExportedAt:   time.Now().UTC(),
		IncludeLogs:  opts.IncludeLogs,
		IncludeStats: opts.IncludeStats,
	}

	if err := conn.Find(&d.Channels).Error; err != nil {
		return nil, fmt.Errorf("export channels: %w", err)
	}
	if err := conn.Find(&d.ChannelKeys).Error; err != nil {
		return nil, fmt.Errorf("export channel_keys: %w", err)
	}
	if err := conn.Find(&d.ChannelModels).Error; err != nil {
		return nil, fmt.Errorf("export channel_models: %w", err)
	}
	if err := conn.Find(&d.ChannelGrants).Error; err != nil {
		return nil, fmt.Errorf("export channel_grants: %w", err)
	}
	if err := conn.Find(&d.Groups).Error; err != nil {
		return nil, fmt.Errorf("export groups: %w", err)
	}
	if err := conn.Find(&d.GroupItems).Error; err != nil {
		return nil, fmt.Errorf("export group_items: %w", err)
	}
	if err := conn.Find(&d.LLMInfos).Error; err != nil {
		return nil, fmt.Errorf("export llm_infos: %w", err)
	}
	if err := conn.Find(&d.APIKeys).Error; err != nil {
		return nil, fmt.Errorf("export api_keys: %w", err)
	}
	if err := conn.Find(&d.Settings).Error; err != nil {
		return nil, fmt.Errorf("export settings: %w", err)
	}

	if err := conn.Find(&d.Sites).Error; err != nil {
		return nil, fmt.Errorf("export sites: %w", err)
	}
	if err := conn.Find(&d.SiteAccounts).Error; err != nil {
		return nil, fmt.Errorf("export site_accounts: %w", err)
	}
	if err := conn.Find(&d.SiteTokens).Error; err != nil {
		return nil, fmt.Errorf("export site_tokens: %w", err)
	}
	if err := conn.Find(&d.SiteUserGroups).Error; err != nil {
		return nil, fmt.Errorf("export site_user_groups: %w", err)
	}
	if err := conn.Find(&d.SiteModels).Error; err != nil {
		return nil, fmt.Errorf("export site_models: %w", err)
	}
	if err := conn.Find(&d.SiteChannelBindings).Error; err != nil {
		return nil, fmt.Errorf("export site_channel_bindings: %w", err)
	}
	if err := conn.Find(&d.ProxySubscriptions).Error; err != nil {
		return nil, fmt.Errorf("export proxy_subscriptions: %w", err)
	}
	if err := conn.Find(&d.ProxyNodes).Error; err != nil {
		return nil, fmt.Errorf("export proxy_nodes: %w", err)
	}

	if opts.IncludeStats {
		if err := conn.Find(&d.StatsTotal).Error; err != nil {
			return nil, fmt.Errorf("export stats_total: %w", err)
		}
		if err := conn.Find(&d.StatsDaily).Error; err != nil {
			return nil, fmt.Errorf("export stats_daily: %w", err)
		}
		if err := conn.Find(&d.StatsHourly).Error; err != nil {
			return nil, fmt.Errorf("export stats_hourly: %w", err)
		}
		if err := conn.Find(&d.StatsAPIKey).Error; err != nil {
			return nil, fmt.Errorf("export stats_api_key: %w", err)
		}
		if err := conn.Find(&d.StatsSiteModelHourly).Error; err != nil {
			return nil, fmt.Errorf("export stats_site_model_hourly: %w", err)
		}
		if err := conn.Find(&d.StatsGroupDaily).Error; err != nil {
			return nil, fmt.Errorf("export stats_group_daily: %w", err)
		}
		if err := conn.Find(&d.StatsKeyDaily).Error; err != nil {
			return nil, fmt.Errorf("export stats_key_daily: %w", err)
		}
	}

	if opts.IncludeLogs {
		if err := exportRequestLogsPaged(ctx, conn, d); err != nil {
			return nil, err
		}
	}

	return d, nil
}

// exportRequestLogsPaged 按主键游标分批读取请求日志, 避免一次性加载全部历史。
func exportRequestLogsPaged(ctx context.Context, conn *gorm.DB, d *model.DBDump) error {
	var lastID uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var batch []model.RequestLog
		if err := conn.Where("id > ?", lastID).Order("id ASC").Limit(dbExportLogBatchSize).Find(&batch).Error; err != nil {
			return fmt.Errorf("export request_logs: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		d.RequestLogs = append(d.RequestLogs, batch...)
		lastID = batch[len(batch)-1].ID
		if len(batch) < dbExportLogBatchSize {
			break
		}
	}
	return nil
}

func isSupportedDBDumpVersion(version int) bool {
	return version == 0 || version == legacyDBDumpVersion || version == dbDumpVersion
}

func DBImportIncremental(ctx context.Context, dump *model.DBDump) (*model.DBImportResult, error) {
	if dump == nil {
		return nil, fmt.Errorf("empty dump")
	}

	if !isSupportedDBDumpVersion(dump.Version) {
		return nil, fmt.Errorf("unsupported dump version: %d", dump.Version)
	}

	// 导入也是写入边界, 渠道配置须与接口提交走同一套规范化: 手改过的备份文件同样可能带空白,
	// 空串或缺省字段, 不在此收敛则读侧要为每个字段各自兜底。
	for i := range dump.Channels {
		config, err := normalizeChannelConfig(dump.Channels[i].ChannelConfig)
		if err != nil {
			return nil, fmt.Errorf("import channel %d: %w", dump.Channels[i].ID, err)
		}
		dump.Channels[i].ChannelConfig = config
	}
	// 凭据并发上限与接口提交同一口径: 负数视为非法, 旧备份缺省字段为零值表示不限制。
	for i := range dump.ChannelKeys {
		if dump.ChannelKeys[i].MaxConcurrency < 0 {
			return nil, fmt.Errorf("import channel key %d: max_concurrency must be non-negative", dump.ChannelKeys[i].ID)
		}
	}

	// 分组与接口提交保持一致: 补齐 Relay 默认配置并校验模式, MatchRegex 去掉两端空白。
	for i := range dump.Groups {
		dump.Groups[i].MatchRegex = strings.TrimSpace(dump.Groups[i].MatchRegex)
		if dump.Groups[i].Mode == "" {
			dump.Groups[i].Mode = model.GroupModeManual
		}
		dump.Groups[i].RoutePolicyMode = model.NormalizeGroupRoutePolicyMode(dump.Groups[i].RoutePolicyMode)
		model.NormalizeGroupRelayConfig(&dump.Groups[i].RelayConfig)
		if !dump.Groups[i].Mode.Valid() {
			return nil, fmt.Errorf("import group %d: invalid group relay mode", dump.Groups[i].ID)
		}
		if !model.ValidGroupRoutePolicyMode(dump.Groups[i].RoutePolicyMode) {
			return nil, fmt.Errorf("import group %d: invalid group route policy mode", dump.Groups[i].ID)
		}
	}

	// 站点平台旧值统一归一为 api, 并清理空白与地址尾斜杠。
	for i := range dump.Sites {
		dump.Sites[i].Normalize()
	}
	for i := range dump.SiteAccounts {
		dump.SiteAccounts[i].Normalize()
	}
	for i := range dump.SiteTokens {
		dump.SiteTokens[i].ValueStatus = model.NormalizeSiteTokenValueStatus(dump.SiteTokens[i].ValueStatus, dump.SiteTokens[i].Token)
	}
	for i := range dump.SiteModels {
		dump.SiteModels[i].RouteType = model.NormalizeSiteModelRouteType(dump.SiteModels[i].RouteType)
		dump.SiteModels[i].RouteSource = model.NormalizeSiteModelRouteSource(dump.SiteModels[i].RouteSource, dump.SiteModels[i].ManualOverride)
		if strings.TrimSpace(dump.SiteModels[i].GroupKey) == "" {
			dump.SiteModels[i].GroupKey = model.SiteDefaultGroupKey
		}
	}

	conn := db.GetDB().WithContext(ctx)
	res := &model.DBImportResult{RowsAffected: map[string]int64{}}
	err := conn.Transaction(func(tx *gorm.DB) error {
		// 配置类表: 渠道与分组按唯一冲突跳过, 统计单独覆盖; 凭据、模型与授权按主键整行覆盖。
		channelIDMap, n, err := importChannels(tx, dump.Channels)
		if err != nil {
			return err
		}
		res.RowsAffected["channels"] = n
		for _, channel := range dump.Channels {
			if err := tx.Model(&model.Channel{}).
				Where("id = ?", channel.ID).
				Select("input_token", "output_token", "input_cost", "output_cost", "wait_time", "request_success", "request_failed").
				Updates(&channel).Error; err != nil {
				return fmt.Errorf("import channel stats: %w", err)
			}
		}

		groupIDMap, matchedExistingGroups, groupCount, err := importGroups(tx, dump.Groups)
		if err != nil {
			return err
		}
		res.RowsAffected["groups"] = groupCount
		if n, err := importChannelKeys(tx, dump.ChannelKeys); err != nil {
			return fmt.Errorf("import channel_keys: %w", err)
		} else {
			res.RowsAffected["channel_keys"] = n
		}
		if n, err := createUpsertAll(tx, append([]model.ChannelModel(nil), dump.ChannelModels...), []clause.Column{{Name: "id"}}); err != nil {
			return fmt.Errorf("import channel_models: %w", err)
		} else {
			res.RowsAffected["channel_models"] = n
		}
		if n, err := createUpsertAll(tx, append([]model.ChannelGrant(nil), dump.ChannelGrants...), []clause.Column{{Name: "id"}}); err != nil {
			return fmt.Errorf("import channel_grants: %w", err)
		} else {
			res.RowsAffected["channel_grants"] = n
		}
		if n, err := importGroupItems(tx, dump.GroupItems, groupIDMap, matchedExistingGroups, dump.Groups); err != nil {
			return fmt.Errorf("import group_items: %w", err)
		} else {
			res.RowsAffected["group_items"] = n
		}
		if n, err := createUpsertAll(tx, dump.LLMInfos, []clause.Column{{Name: "name"}}); err != nil {
			return fmt.Errorf("import llm_infos: %w", err)
		} else {
			res.RowsAffected["llm_infos"] = n
		}
		if n, err := importAPIKeys(tx, dump.APIKeys); err != nil {
			return fmt.Errorf("import api_keys: %w", err)
		} else {
			res.RowsAffected["api_keys"] = n
		}
		if n, err := createUpsertSettings(tx, dump.Settings); err != nil {
			return fmt.Errorf("import settings: %w", err)
		} else {
			res.RowsAffected["settings"] = n
		}

		// 站点相关表: 按自然键增量导入并重映射主键, 保证外键顺序且避免与已有数据主键冲突。
		siteIDMap, siteCount, err := importSites(tx, dump.Sites)
		if err != nil {
			return err
		}
		res.RowsAffected["sites"] = siteCount

		accountIDMap, accountCount, err := importSiteAccounts(tx, dump.SiteAccounts, siteIDMap)
		if err != nil {
			return err
		}
		res.RowsAffected["site_accounts"] = accountCount

		if n, err := importSiteTokens(tx, dump.SiteTokens, accountIDMap); err != nil {
			return fmt.Errorf("import site_tokens: %w", err)
		} else {
			res.RowsAffected["site_tokens"] = n
		}

		userGroupIDMap, userGroupCount, err := importSiteUserGroups(tx, dump.SiteUserGroups, accountIDMap)
		if err != nil {
			return err
		}
		res.RowsAffected["site_user_groups"] = userGroupCount

		if n, err := importSiteModels(tx, dump.SiteModels, accountIDMap); err != nil {
			return fmt.Errorf("import site_models: %w", err)
		} else {
			res.RowsAffected["site_models"] = n
		}

		if n, err := importSiteChannelBindings(tx, dump.SiteChannelBindings, siteIDMap, accountIDMap, userGroupIDMap, channelIDMap); err != nil {
			return fmt.Errorf("import site_channel_bindings: %w", err)
		} else {
			res.RowsAffected["site_channel_bindings"] = n
		}

		subIDMap, subCount, err := importProxySubscriptions(tx, dump.ProxySubscriptions)
		if err != nil {
			return err
		}
		res.RowsAffected["proxy_subscriptions"] = subCount
		if n, err := importProxyNodes(tx, dump.ProxyNodes, subIDMap); err != nil {
			return err
		} else {
			res.RowsAffected["proxy_nodes"] = n
		}

		if n, err := createUpsertAll(tx, dump.StatsTotal, []clause.Column{{Name: "id"}}); err != nil {
			return fmt.Errorf("import stats_total: %w", err)
		} else {
			res.RowsAffected["stats_total"] = n
		}
		if n, err := createUpsertAll(tx, dump.StatsDaily, []clause.Column{{Name: "date"}}); err != nil {
			return fmt.Errorf("import stats_daily: %w", err)
		} else {
			res.RowsAffected["stats_daily"] = n
		}
		if n, err := createUpsertAll(tx, dump.StatsHourly, []clause.Column{{Name: "hour"}}); err != nil {
			return fmt.Errorf("import stats_hourly: %w", err)
		} else {
			res.RowsAffected["stats_hourly"] = n
		}
		if n, err := createUpsertAll(tx, dump.StatsAPIKey, []clause.Column{{Name: "api_key_id"}}); err != nil {
			return fmt.Errorf("import stats_api_key: %w", err)
		} else {
			res.RowsAffected["stats_api_key"] = n
		}
		// Token 监控日聚合按日期 + 分组/凭据复合主键整行覆盖导入; 旧备份缺失这些字段时为空, 记为 0 行。
		if n, err := createUpsertAll(tx, dump.StatsGroupDaily, []clause.Column{{Name: "date"}, {Name: "group_key"}}); err != nil {
			return fmt.Errorf("import stats_group_daily: %w", err)
		} else {
			res.RowsAffected["stats_group_daily"] = n
		}
		if n, err := createUpsertAll(tx, dump.StatsKeyDaily, []clause.Column{{Name: "date"}, {Name: "key_key"}}); err != nil {
			return fmt.Errorf("import stats_key_daily: %w", err)
		} else {
			res.RowsAffected["stats_key_daily"] = n
		}

		// 站点模型小时统计按账号重映射; 找不到对应账号的孤儿行直接跳过, 避免外键失败中断整次导入。
		filteredSiteStats := make([]model.StatsSiteModelHourly, 0, len(dump.StatsSiteModelHourly))
		for _, row := range dump.StatsSiteModelHourly {
			newAccountID, ok := accountIDMap[row.SiteAccountID]
			if !ok {
				continue
			}
			row.SiteAccountID = newAccountID
			filteredSiteStats = append(filteredSiteStats, row)
		}
		if n, err := createUpsertAll(tx, filteredSiteStats, []clause.Column{
			{Name: "hour"}, {Name: "site_account_id"}, {Name: "group_key"}, {Name: "model_name"},
		}); err != nil {
			return fmt.Errorf("import stats_site_model_hourly: %w", err)
		} else {
			res.RowsAffected["stats_site_model_hourly"] = n
		}

		// request_logs: 保留主键并以 DoNothing 增量导入, 目标库已有同主键日志时跳过而不报错。
		if n, err := createRequestLogsDoNothing(tx, dump.RequestLogs); err != nil {
			return fmt.Errorf("import request_logs: %w", err)
		} else {
			res.RowsAffected["request_logs"] = n
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// importChannels 按主键或唯一名称冲突跳过导入渠道, 并返回导出主键到目标主键的映射。
// GORM 创建时会把带 default:true 的 Enabled 零值替换为 true, 故对本次实际插入的
// 禁用渠道补写 enabled=false, 保证导出/导入后启停状态一致。
func importChannels(tx *gorm.DB, rows []model.Channel) (map[int]int, int64, error) {
	channelIDMap := make(map[int]int, len(rows))
	if len(rows) == 0 {
		return channelIDMap, 0, nil
	}

	var existing []model.Channel
	if err := tx.Select("id", "name").Find(&existing).Error; err != nil {
		return nil, 0, fmt.Errorf("import channels: %w", err)
	}
	scheduledIDs := make(map[int]struct{}, len(existing)+len(rows))
	scheduledNames := make(map[string]struct{}, len(existing)+len(rows))
	for _, channel := range existing {
		scheduledIDs[channel.ID] = struct{}{}
		scheduledNames[channel.Name] = struct{}{}
	}

	toCreate := append([]model.Channel(nil), rows...)
	disabledNames := make([]string, 0)
	var inserted int64
	for i := range rows {
		conflict := false
		if rows[i].ID != 0 {
			_, conflict = scheduledIDs[rows[i].ID]
		}
		if !conflict {
			_, conflict = scheduledNames[rows[i].Name]
		}
		if conflict {
			continue
		}
		if rows[i].ID != 0 {
			scheduledIDs[rows[i].ID] = struct{}{}
		}
		scheduledNames[rows[i].Name] = struct{}{}
		inserted++
		if !rows[i].Enabled {
			disabledNames = append(disabledNames, rows[i].Name)
		}
	}

	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Omit(clause.Associations).CreateInBatches(&toCreate, batchSize)
	if result.Error != nil {
		return nil, 0, fmt.Errorf("import channels: %w", result.Error)
	}
	if len(disabledNames) > 0 {
		if err := tx.Model(&model.Channel{}).Where("name IN ?", disabledNames).UpdateColumn("enabled", false).Error; err != nil {
			return nil, 0, fmt.Errorf("import channels: %w", err)
		}
	}

	// 渠道主键在建立站点渠道绑定前重新按名称查回, 兼容名称冲突跳过或主键重排的情况。
	var targetChannels []model.Channel
	if err := tx.Select("id", "name").Find(&targetChannels).Error; err != nil {
		return nil, 0, fmt.Errorf("import channels: %w", err)
	}
	idByName := make(map[string]int, len(targetChannels))
	for _, channel := range targetChannels {
		idByName[channel.Name] = channel.ID
	}
	for _, channel := range rows {
		if newID, ok := idByName[channel.Name]; ok {
			channelIDMap[channel.ID] = newID
		} else {
			channelIDMap[channel.ID] = channel.ID
		}
	}
	// RowsAffected 在部分 SQLite 版本上对混合冲突的多行 INSERT 会返回偏大的值,
	// 这里使用按唯一约束预判出的实际插入行数, 保证跨方言一致。
	return channelIDMap, inserted, nil
}

// importGroups 导入分组并返回导出主键到目标主键的映射, 以及按名称命中已有分组、未重复插入的旧主键集合。
// 分组以名称为自然键: 目标库已有同名分组时跳过导入并映射到已有主键;
// 导出主键已被其他分组占用时由数据库重新分配主键, 使分组成员与子分组引用能按映射一并改写。
func importGroups(tx *gorm.DB, rows []model.Group) (map[int]int, map[int]bool, int64, error) {
	groupIDMap := make(map[int]int, len(rows))
	matchedExisting := make(map[int]bool, len(rows))
	if len(rows) == 0 {
		return groupIDMap, matchedExisting, 0, nil
	}

	var existing []model.Group
	if err := tx.Select("id", "name").Find(&existing).Error; err != nil {
		return nil, nil, 0, fmt.Errorf("import groups: %w", err)
	}
	nameToID := make(map[string]int, len(existing)+len(rows))
	occupiedIDs := make(map[int]struct{}, len(existing)+len(rows))
	for _, group := range existing {
		nameToID[group.Name] = group.ID
		occupiedIDs[group.ID] = struct{}{}
	}

	// 按旧主键升序处理, 多行同时冲突时映射与主键分配保持确定。
	sorted := append([]model.Group(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	var inserted int64
	for i := range sorted {
		group := sorted[i]
		oldID := group.ID
		if targetID, ok := nameToID[group.Name]; ok {
			groupIDMap[oldID] = targetID
			matchedExisting[oldID] = true
			continue
		}
		group.Items = nil
		if group.ID != 0 {
			if _, conflict := occupiedIDs[group.ID]; conflict {
				group.ID = 0
			}
		}
		if err := tx.Omit(clause.Associations).Create(&group).Error; err != nil {
			return nil, nil, 0, fmt.Errorf("import group %d: %w", oldID, err)
		}
		occupiedIDs[group.ID] = struct{}{}
		nameToID[group.Name] = group.ID
		groupIDMap[oldID] = group.ID
		inserted++
	}
	return groupIDMap, matchedExisting, inserted, nil
}

// importGroupItems 按分组主键映射改写分组成员的所属分组与子分组引用后导入。
// 名称命中的已有分组保留原成员, 导出中属于它的成员跳过;
// 引用其他分组的子分组项按分组映射改写, 找不到目标分组或悬空子分组引用的成员跳过以免留下坏引用。
// 成员主键被占用时重新分配, 并同步改写所属分组 ActiveItemID 对旧成员主键的引用。
func importGroupItems(tx *gorm.DB, rows []model.GroupItem, groupIDMap map[int]int, matchedExisting map[int]bool, groups []model.Group) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}

	var existingItemIDs []int
	if err := tx.Model(&model.GroupItem{}).Pluck("id", &existingItemIDs).Error; err != nil {
		return 0, fmt.Errorf("import group_items: %w", err)
	}
	occupiedItemIDs := make(map[int]struct{}, len(existingItemIDs))
	for _, id := range existingItemIDs {
		occupiedItemIDs[id] = struct{}{}
	}
	oldActiveByNewGroup := make(map[int]int, len(groups))
	for _, group := range groups {
		if matchedExisting[group.ID] {
			continue
		}
		newID, ok := groupIDMap[group.ID]
		if !ok {
			continue
		}
		oldActiveByNewGroup[newID] = group.ActiveItemID
	}

	sortedRows := append([]model.GroupItem(nil), rows...)
	sort.Slice(sortedRows, func(i, j int) bool { return sortedRows[i].ID < sortedRows[j].ID })
	itemIDMap := make(map[int]int, len(rows))
	var inserted int64
	for _, row := range sortedRows {
		if matchedExisting[row.GroupID] {
			continue
		}
		item := row
		newGroupID, ok := groupIDMap[item.GroupID]
		if !ok {
			// 导出中缺失所属分组时, 仅当目标库已存在同主键分组才保留该成员。
			var count int64
			if err := tx.Model(&model.Group{}).Where("id = ?", item.GroupID).Count(&count).Error; err != nil {
				return 0, fmt.Errorf("import group_items: %w", err)
			}
			if count == 0 {
				continue
			}
			newGroupID = item.GroupID
		}
		item.GroupID = newGroupID
		if item.ChildGroupID != nil && *item.ChildGroupID > 0 {
			oldChildID := *item.ChildGroupID
			if mapped, ok := groupIDMap[oldChildID]; ok {
				mappedChild := mapped
				item.ChildGroupID = &mappedChild
			} else {
				var count int64
				if err := tx.Model(&model.Group{}).Where("id = ?", oldChildID).Count(&count).Error; err != nil {
					return 0, fmt.Errorf("import group_items: %w", err)
				}
				if count == 0 {
					continue
				}
			}
		} else {
			item.ChildGroupID = nil
		}
		oldItemID := item.ID
		if item.ID != 0 {
			if _, conflict := occupiedItemIDs[item.ID]; conflict {
				item.ID = 0
			}
		}
		if err := tx.Omit(clause.Associations).Create(&item).Error; err != nil {
			return 0, fmt.Errorf("import group_items: %w", err)
		}
		occupiedItemIDs[item.ID] = struct{}{}
		if oldItemID != 0 {
			itemIDMap[oldItemID] = item.ID
		}
		inserted++
	}
	for newGroupID, oldActiveID := range oldActiveByNewGroup {
		if oldActiveID == 0 {
			continue
		}
		newActiveID := oldActiveID
		if mapped, ok := itemIDMap[oldActiveID]; ok {
			newActiveID = mapped
		}
		if newActiveID == oldActiveID {
			continue
		}
		if err := tx.Model(&model.Group{}).Where("id = ?", newGroupID).
			Update("active_item_id", newActiveID).Error; err != nil {
			return 0, fmt.Errorf("import group_items: %w", err)
		}
	}
	return inserted, nil
}

// importChannelKeys 按主键 upsert 渠道凭据; Enabled 带 default:true, 导入后补写禁用状态。
func importChannelKeys(tx *gorm.DB, rows []model.ChannelKey) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	disabledIDs := make([]int, 0)
	for _, row := range rows {
		if !row.Enabled && row.ID != 0 {
			disabledIDs = append(disabledIDs, row.ID)
		}
	}
	toUpsert := append([]model.ChannelKey(nil), rows...)
	result := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		UpdateAll: true,
	}).Omit(clause.Associations).CreateInBatches(&toUpsert, batchSize)
	if result.Error != nil {
		return 0, result.Error
	}
	if len(disabledIDs) > 0 {
		if err := tx.Model(&model.ChannelKey{}).Where("id IN ?", disabledIDs).UpdateColumn("enabled", false).Error; err != nil {
			return 0, err
		}
	}
	return result.RowsAffected, nil
}

// importAPIKeys 按主键跳过导入 API Key; 同渠道凭据, 补写本次实际插入的禁用状态。
func importAPIKeys(tx *gorm.DB, rows []model.APIKey) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	var existingIDs []int
	if err := tx.Model(&model.APIKey{}).Pluck("id", &existingIDs).Error; err != nil {
		return 0, err
	}
	scheduledIDs := make(map[int]struct{}, len(existingIDs)+len(rows))
	for _, id := range existingIDs {
		scheduledIDs[id] = struct{}{}
	}

	toCreate := append([]model.APIKey(nil), rows...)
	disabledIndexes := make([]int, 0)
	for i := range rows {
		if rows[i].ID != 0 {
			if _, exists := scheduledIDs[rows[i].ID]; exists {
				continue
			}
			scheduledIDs[rows[i].ID] = struct{}{}
		}
		if !rows[i].Enabled {
			disabledIndexes = append(disabledIndexes, i)
		}
	}
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Omit(clause.Associations).CreateInBatches(&toCreate, batchSize)
	if result.Error != nil {
		return 0, result.Error
	}
	for _, index := range disabledIndexes {
		id := toCreate[index].ID
		if id == 0 {
			continue
		}
		if err := tx.Model(&model.APIKey{}).Where("id = ?", id).UpdateColumn("enabled", false).Error; err != nil {
			return 0, err
		}
	}
	return result.RowsAffected, nil
}

// importSites 按名称或 (平台, 地址) 匹配已有站点, 缺失时插入并返回旧主键到新主键的映射。
// GORM 创建时会把带 default:true 的 Enabled 与 default:1 的 GlobalWeight 零值替换为默认值,
// 因此插入后补写原值以保持备份中的字段一致。
func importSites(tx *gorm.DB, rows []model.Site) (map[int]int, int64, error) {
	siteIDMap := make(map[int]int, len(rows))
	var inserted int64
	for i := range rows {
		site := rows[i]
		oldID := site.ID
		site.ID = 0
		site.Accounts = nil

		var existing model.Site
		err := tx.Where("name = ? OR (platform = ? AND base_url = ?)", site.Name, site.Platform, site.BaseURL).
			First(&existing).Error
		if err == nil {
			siteIDMap[oldID] = existing.ID
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, fmt.Errorf("import sites: %w", err)
		}

		enabled := site.Enabled
		globalWeight := site.GlobalWeight
		if err := tx.Omit(clause.Associations).Create(&site).Error; err != nil {
			return nil, 0, fmt.Errorf("import sites: %w", err)
		}
		if err := tx.Model(&model.Site{}).Where("id = ?", site.ID).UpdateColumns(map[string]any{
			"enabled":       enabled,
			"global_weight": globalWeight,
		}).Error; err != nil {
			return nil, 0, fmt.Errorf("import sites: %w", err)
		}
		siteIDMap[oldID] = site.ID
		inserted++
	}
	return siteIDMap, inserted, nil
}

// importSiteAccounts 重映射站点主键并按 (站点, 名称) 去重, 返回账号旧主键到新主键的映射。
func importSiteAccounts(tx *gorm.DB, rows []model.SiteAccount, siteIDMap map[int]int) (map[int]int, int64, error) {
	accountIDMap := make(map[int]int, len(rows))
	var inserted int64
	for i := range rows {
		account := rows[i]
		oldID := account.ID
		account.ID = 0
		account.Tokens = nil
		account.UserGroups = nil
		account.Models = nil
		account.ChannelBindings = nil
		if newSiteID, ok := siteIDMap[account.SiteID]; ok {
			account.SiteID = newSiteID
		}

		var existing model.SiteAccount
		err := tx.Where("site_id = ? AND name = ?", account.SiteID, strings.TrimSpace(account.Name)).First(&existing).Error
		if err == nil {
			accountIDMap[oldID] = existing.ID
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, fmt.Errorf("import site_accounts: %w", err)
		}

		// 先保存会被 default 标签改写的字段, 创建后按原值回写。
		snapshot := account
		if err := tx.Omit(clause.Associations).Create(&account).Error; err != nil {
			return nil, 0, fmt.Errorf("import site_accounts: %w", err)
		}
		if err := tx.Model(&model.SiteAccount{}).Where("id = ?", account.ID).UpdateColumns(map[string]any{
			"enabled":                       snapshot.Enabled,
			"auto_sync":                     snapshot.AutoSync,
			"auto_checkin":                  snapshot.AutoCheckin,
			"checkin_interval_hours":        snapshot.CheckinIntervalHours,
			"checkin_random_window_minutes": snapshot.CheckinRandomWindowMinutes,
			"token_expires_at":              snapshot.TokenExpiresAt,
			"last_sync_status":              snapshot.LastSyncStatus,
			"last_checkin_status":           snapshot.LastCheckinStatus,
		}).Error; err != nil {
			return nil, 0, fmt.Errorf("import site_accounts: %w", err)
		}
		accountIDMap[oldID] = account.ID
		inserted++
	}
	return accountIDMap, inserted, nil
}

// importSiteTokens 重映射账号主键并按 (账号, 凭据, 分组) 去重。
func importSiteTokens(tx *gorm.DB, rows []model.SiteToken, accountIDMap map[int]int) (int64, error) {
	var inserted int64
	for i := range rows {
		token := rows[i]
		token.ID = 0
		if newAccountID, ok := accountIDMap[token.SiteAccountID]; ok {
			token.SiteAccountID = newAccountID
		}
		var existing model.SiteToken
		err := tx.Where("site_account_id = ? AND token = ? AND group_key = ?", token.SiteAccountID, token.Token, token.GroupKey).
			First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		}
		enabled := token.Enabled
		if err := tx.Omit(clause.Associations).Create(&token).Error; err != nil {
			return 0, err
		}
		if err := tx.Model(&model.SiteToken{}).Where("id = ?", token.ID).UpdateColumn("enabled", enabled).Error; err != nil {
			return 0, err
		}
		inserted++
	}
	return inserted, nil
}

// importSiteUserGroups 重映射账号主键并按 (账号, 分组键) 去重, 返回旧主键到新主键的映射。
func importSiteUserGroups(tx *gorm.DB, rows []model.SiteUserGroup, accountIDMap map[int]int) (map[int]int, int64, error) {
	userGroupIDMap := make(map[int]int, len(rows))
	var inserted int64
	for i := range rows {
		group := rows[i]
		oldID := group.ID
		group.ID = 0
		if newAccountID, ok := accountIDMap[group.SiteAccountID]; ok {
			group.SiteAccountID = newAccountID
		}
		var existing model.SiteUserGroup
		err := tx.Where("site_account_id = ? AND group_key = ?", group.SiteAccountID, group.GroupKey).First(&existing).Error
		if err == nil {
			userGroupIDMap[oldID] = existing.ID
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, err
		}
		modelSyncStatus := group.ModelSyncStatus
		if err := tx.Omit(clause.Associations).Create(&group).Error; err != nil {
			return nil, 0, err
		}
		if modelSyncStatus == "" {
			if err := tx.Model(&model.SiteUserGroup{}).Where("id = ?", group.ID).UpdateColumn("model_sync_status", "").Error; err != nil {
				return nil, 0, err
			}
		}
		userGroupIDMap[oldID] = group.ID
		inserted++
	}
	return userGroupIDMap, inserted, nil
}

// importSiteModels 重映射账号主键并按 (账号, 分组键, 模型名) 去重。
func importSiteModels(tx *gorm.DB, rows []model.SiteModel, accountIDMap map[int]int) (int64, error) {
	var inserted int64
	for i := range rows {
		siteModel := rows[i]
		siteModel.ID = 0
		if newAccountID, ok := accountIDMap[siteModel.SiteAccountID]; ok {
			siteModel.SiteAccountID = newAccountID
		}
		var existing model.SiteModel
		err := tx.Where("site_account_id = ? AND group_key = ? AND model_name = ?",
			siteModel.SiteAccountID, siteModel.GroupKey, siteModel.ModelName).
			First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		}
		if err := tx.Omit(clause.Associations).Create(&siteModel).Error; err != nil {
			return 0, err
		}
		inserted++
	}
	return inserted, nil
}

// importSiteChannelBindings 重映射站点、账号、分组与渠道主键, 按 (账号, 分组键) 与渠道唯一约束去重。
func importSiteChannelBindings(
	tx *gorm.DB,
	rows []model.SiteChannelBinding,
	siteIDMap, accountIDMap, userGroupIDMap, channelIDMap map[int]int,
) (int64, error) {
	var inserted int64
	for i := range rows {
		binding := rows[i]
		binding.ID = 0
		if newSiteID, ok := siteIDMap[binding.SiteID]; ok {
			binding.SiteID = newSiteID
		}
		if newAccountID, ok := accountIDMap[binding.SiteAccountID]; ok {
			binding.SiteAccountID = newAccountID
		}
		if binding.SiteUserGroupID != nil {
			if newGroupID, ok := userGroupIDMap[*binding.SiteUserGroupID]; ok {
				binding.SiteUserGroupID = &newGroupID
			}
		}
		if newChannelID, ok := channelIDMap[binding.ChannelID]; ok {
			binding.ChannelID = newChannelID
		}

		var existing model.SiteChannelBinding
		err := tx.Where("site_account_id = ? AND group_key = ?", binding.SiteAccountID, binding.GroupKey).First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		}
		err = tx.Where("channel_id = ?", binding.ChannelID).First(&existing).Error
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, err
		}
		if err := tx.Omit(clause.Associations).Create(&binding).Error; err != nil {
			return 0, err
		}
		inserted++
	}
	return inserted, nil
}

// batchSize 控制每次 INSERT 的最大行数。
// 单行字段数较多（如 stats_hourly 含 9 个字段），若一次插入过多行会超过数据库绑定参数上限（SQLite/PostgreSQL 为 65535），按行数分批写入可规避该限制。
const batchSize = 2000

func createDoNothing[T any](tx *gorm.DB, rows []T) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	toCreate := append([]T(nil), rows...)
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Omit(clause.Associations).CreateInBatches(&toCreate, batchSize)
	return result.RowsAffected, result.Error
}

func createUpsertAll[T any](tx *gorm.DB, rows []T, columns []clause.Column) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	toUpsert := append([]T(nil), rows...)
	result := tx.Clauses(clause.OnConflict{
		Columns:   columns,
		UpdateAll: true,
	}).Omit(clause.Associations).CreateInBatches(&toUpsert, batchSize)
	return result.RowsAffected, result.Error
}

func createUpsertSettings(tx *gorm.DB, rows []model.Setting) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	toUpsert := append([]model.Setting(nil), rows...)
	result := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Omit(clause.Associations).CreateInBatches(&toUpsert, batchSize)
	return result.RowsAffected, result.Error
}

// createRequestLogsDoNothing 使用较小的批大小写入请求日志, 避免列数过多触发绑定参数上限。
func createRequestLogsDoNothing(tx *gorm.DB, rows []model.RequestLog) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}

	// 先按主键查回目标库已有日志, 计算实际会插入的行数:
	// SQLite 对混合冲突的多行 ON CONFLICT DO NOTHING 返回的 RowsAffected 偏大, 不能直接用于统计。
	candidateIDs := make([]uint64, 0, len(rows))
	candidateSeen := make(map[uint64]struct{}, len(rows))
	for _, row := range rows {
		if row.ID == 0 {
			continue
		}
		if _, ok := candidateSeen[row.ID]; ok {
			continue
		}
		candidateSeen[row.ID] = struct{}{}
		candidateIDs = append(candidateIDs, row.ID)
	}
	existingIDs := make(map[uint64]struct{}, len(candidateIDs))
	const queryChunk = 500
	for start := 0; start < len(candidateIDs); start += queryChunk {
		end := start + queryChunk
		if end > len(candidateIDs) {
			end = len(candidateIDs)
		}
		var found []uint64
		if err := tx.Model(&model.RequestLog{}).Where("id IN ?", candidateIDs[start:end]).Pluck("id", &found).Error; err != nil {
			return 0, err
		}
		for _, id := range found {
			existingIDs[id] = struct{}{}
		}
	}
	var inserted int64
	seen := make(map[uint64]struct{}, len(rows))
	for _, row := range rows {
		if row.ID == 0 {
			inserted++
			continue
		}
		if _, exists := existingIDs[row.ID]; exists {
			continue
		}
		if _, dup := seen[row.ID]; dup {
			continue
		}
		seen[row.ID] = struct{}{}
		inserted++
	}

	toCreate := append([]model.RequestLog(nil), rows...)
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&toCreate, dbImportLogBatchSize)
	if result.Error != nil {
		return 0, result.Error
	}
	return inserted, nil
}

// requestLogExportRow 在请求日志行上补充被 JSON 标签隐藏的正文与清空标记,
// 供 ZIP 归档保留完整日志内容(正文在落库前已按上限截断)。
type requestLogExportRow struct {
	model.RequestLog
	Cleared                 bool           `json:"cleared"`
	RequestBody             model.TextBody `json:"request_body,omitempty"`
	ResponseBody            model.TextBody `json:"response_body,omitempty"`
	EffectiveRequestBody    model.TextBody `json:"effective_request_body,omitempty"`
	EffectiveRequestHeaders model.TextBody `json:"effective_request_headers,omitempty"`
	EffectiveRequestURL     string         `json:"effective_request_url,omitempty"`
	UpstreamResponseBody    model.TextBody `json:"upstream_response_body,omitempty"`
}

// DBExportZip 把数据库导出为流式 ZIP 归档:
//   - config.json: 完整配置与官方计价, 可选统计; 不包含 request_logs, 避免与独立日志文件重复;
//   - request_logs.ndjson: 仅在 includeLogs 为 true 时生成, 按主键游标分批读取并逐行编码。
//
// 写入器只消费一次, 中途失败无法再返回 JSON 错误, 调用方需在写响应头前完成参数校验。
func DBExportZip(ctx context.Context, w io.Writer, includeLogs, includeStats bool) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	defer func() {
		if closeErr := zw.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close zip: %w", closeErr)
		}
	}()

	// 配置与统计直接复用 JSON 导出逻辑; RequestLogs 留空, 日志本体走 request_logs.ndjson。
	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{IncludeLogs: false, IncludeStats: includeStats})
	if err != nil {
		return err
	}
	dump.IncludeLogs = includeLogs
	dump.IncludeStats = includeStats
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeZipJSON(zw, "config.json", dump); err != nil {
		return err
	}

	if includeLogs {
		if err := writeRequestLogsNDJSON(ctx, zw, db.GetDB().WithContext(ctx)); err != nil {
			return err
		}
	}
	return nil
}

func writeZipJSON(zw *zip.Writer, name string, value any) error {
	f, err := zw.Create(name)
	if err != nil {
		return fmt.Errorf("zip create %s: %w", name, err)
	}
	if err := json.NewEncoder(f).Encode(value); err != nil {
		return fmt.Errorf("zip encode %s: %w", name, err)
	}
	return nil
}

// writeRequestLogsNDJSON 以 NDJSON 格式流式写出 request_logs, 每行编码一条记录。
func writeRequestLogsNDJSON(ctx context.Context, zw *zip.Writer, conn *gorm.DB) error {
	f, err := zw.Create("request_logs.ndjson")
	if err != nil {
		return fmt.Errorf("zip create request_logs.ndjson: %w", err)
	}
	enc := json.NewEncoder(f)

	var lastID uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var batch []model.RequestLog
		if err := conn.Where("id > ?", lastID).Order("id ASC").Limit(dbExportLogBatchSize).Find(&batch).Error; err != nil {
			return fmt.Errorf("zip read request_logs: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		for i := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			row := requestLogExportRow{
				RequestLog:              batch[i],
				Cleared:                 batch[i].Cleared,
				RequestBody:             batch[i].RequestBody,
				ResponseBody:            batch[i].ResponseBody,
				EffectiveRequestBody:    batch[i].EffectiveRequestBody,
				EffectiveRequestHeaders: batch[i].EffectiveRequestHeaders,
				EffectiveRequestURL:     batch[i].EffectiveRequestURL,
				UpstreamResponseBody:    batch[i].UpstreamResponseBody,
			}
			if err := enc.Encode(&row); err != nil {
				return fmt.Errorf("zip encode request_log: %w", err)
			}
		}
		lastID = batch[len(batch)-1].ID
		if len(batch) < dbExportLogBatchSize {
			break
		}
	}
	return nil
}
