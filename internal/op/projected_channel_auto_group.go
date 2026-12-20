package op

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/charmbracelet/log"
	"github.com/dlclark/regexp2"
	"gorm.io/gorm"
)

func ProjectedChannelGlobalAutoGroupMode() model.AutoGroupType {
	value, err := SettingGetString(model.SettingKeyProjectedChannelAutoGroupEnabled)
	if err != nil {
		// 设置缓存尚未初始化或主设置默认列表尚未合并时, 回退读库以保持行为一致。
		dbConn := db.GetDB()
		if dbConn == nil {
			return model.AutoGroupTypeNone
		}
		var row model.Setting
		if queryErr := dbConn.Where("key = ?", model.SettingKeyProjectedChannelAutoGroupEnabled).First(&row).Error; queryErr != nil {
			return model.AutoGroupTypeNone
		}
		value = row.Value
	}
	mode, ok := model.ParseAutoGroupSettingValue(value)
	if !ok {
		return model.AutoGroupTypeNone
	}
	return mode
}

func ProjectedChannelGlobalAutoGroupEnabled() bool {
	return ProjectedChannelGlobalAutoGroupMode() != model.AutoGroupTypeNone
}

func EffectiveProjectedChannelAutoGroup(channel model.Channel) model.AutoGroupType {
	if mode := ProjectedChannelGlobalAutoGroupMode(); mode != model.AutoGroupTypeNone {
		return mode
	}
	return channel.AutoGroup
}

// channelRefreshCacheByID 把数据库中的渠道行重新载入渠道缓存, 并保留缓存中尚未落库的统计累加。
func channelRefreshCacheByID(channelID int, ctx context.Context) error {
	if channelID <= 0 {
		return newGroupAutoGroupBadRequestError("channel id is required")
	}
	var stored model.Channel
	if err := db.GetDB().WithContext(ctx).First(&stored, channelID).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return newGroupAutoGroupNotFoundError("channel not found")
		}
		return err
	}
	channelStatsNeedUpdateLock.Lock()
	if cached, ok := channelCache.Get(channelID); ok {
		stored.StatsMetrics = cached.StatsMetrics
	}
	channelCache.Set(channelID, stored)
	channelStatsNeedUpdateLock.Unlock()
	return nil
}

// ChannelAutoGroupWithMode 把渠道下匹配分组的模型授权追加到分组末尾。
// #105: 只要分组配置了非空 match_regex, 就优先用正则 (ECMAScript) 过滤模型名称,
// 不再按 autoGroup 模式回退到模糊/精确匹配, 避免 Fuzzy/Exact/旧版 "true" 模式忽略正则。
// 已有的分组成员(含人工添加)及其优先级保持不变, 仅追加缺失的授权。
func ChannelAutoGroupWithMode(channel *model.Channel, autoGroup model.AutoGroupType, ctx context.Context) {
	if channel == nil || autoGroup == model.AutoGroupTypeNone {
		return
	}
	grantsByModel := channelGrantIDsByModel(channel.ID)
	if len(grantsByModel) == 0 {
		return
	}
	modelNames := make([]string, 0, len(grantsByModel))
	for name := range grantsByModel {
		modelNames = append(modelNames, name)
	}
	sort.Strings(modelNames)

	groups := []model.Group{}
	if err := db.GetDB().WithContext(ctx).Order("id ASC").Find(&groups).Error; err != nil {
		log.Warnf("get group list failed: %v", err)
		return
	}

	changed := false
	for _, group := range groups {
		matchedModelNames := matchAutoGroupModelNames(channel, group, autoGroup, modelNames)
		if len(matchedModelNames) == 0 {
			continue
		}
		grantIDs := make([]int, 0, len(matchedModelNames))
		for _, modelName := range matchedModelNames {
			grantIDs = append(grantIDs, grantsByModel[modelName]...)
		}
		added, err := addGroupItemsForChannelGrants(ctx, group.ID, grantIDs)
		if err != nil {
			log.Warnf("group item batch add failed (channel=%d group=%d): %v", channel.ID, group.ID, err)
			continue
		}
		if added {
			changed = true
		}
	}
	if changed {
		if err := groupRefreshCache(ctx); err != nil {
			log.Warnf("group refresh cache failed: %v", err)
		}
	}
}

// matchAutoGroupModelNames 计算渠道模型名称中命中分组规则的集合。
func matchAutoGroupModelNames(channel *model.Channel, group model.Group, autoGroup model.AutoGroupType, modelNames []string) []string {
	matchedModelNames := make([]string, 0, len(modelNames))
	if regex := strings.TrimSpace(group.MatchRegex); regex != "" {
		re, err := regexp2.Compile(regex, regexp2.ECMAScript)
		if err != nil {
			log.Warnf("compile regex failed (channel=%d group=%d regex=%q): %v", channel.ID, group.ID, group.MatchRegex, err)
			return nil
		}
		re.MatchTimeout = 200 * time.Millisecond
		for _, modelName := range modelNames {
			matched, err := re.MatchString(modelName)
			if err != nil {
				log.Warnf("match regex failed (channel=%d group=%d regex=%q model=%q): %v", channel.ID, group.ID, group.MatchRegex, modelName, err)
				continue
			}
			if matched {
				matchedModelNames = append(matchedModelNames, modelName)
			}
		}
		return matchedModelNames
	}

	switch autoGroup {
	case model.AutoGroupTypeExact:
		for _, modelName := range modelNames {
			if strings.EqualFold(modelName, group.Name) {
				matchedModelNames = append(matchedModelNames, modelName)
			}
		}
	case model.AutoGroupTypeFuzzy:
		groupNameLower := strings.ToLower(strings.TrimSpace(group.Name))
		if groupNameLower == "" {
			return nil
		}
		for _, modelName := range modelNames {
			if strings.Contains(strings.ToLower(modelName), groupNameLower) {
				matchedModelNames = append(matchedModelNames, modelName)
			}
		}
	case model.AutoGroupTypeRegex:
		for _, modelName := range modelNames {
			if strings.EqualFold(modelName, group.Name) {
				matchedModelNames = append(matchedModelNames, modelName)
			}
		}
	}
	return matchedModelNames
}

// channelGrantIDsByModel 返回渠道下 模型名 -> 渠道授权 ID 列表(按主键升序)。
func channelGrantIDsByModel(channelID int) map[string][]int {
	result := make(map[string][]int)
	if channelID <= 0 {
		return result
	}
	for _, grant := range channelGrantCache.GetAll() {
		channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
		if !ok || channelModel.ChannelID != channelID {
			continue
		}
		name := strings.TrimSpace(channelModel.Name)
		if name == "" {
			continue
		}
		result[name] = append(result[name], grant.ID)
	}
	for name := range result {
		sort.Ints(result[name])
	}
	return result
}

// addGroupItemsForChannelGrants 把缺失的渠道授权追加为分组成员, 返回是否发生变更。
func addGroupItemsForChannelGrants(ctx context.Context, groupID int, grantIDs []int) (bool, error) {
	if len(grantIDs) == 0 {
		return false, nil
	}
	added := false
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing []model.GroupItem
		if err := tx.Where("group_id = ?", groupID).Find(&existing).Error; err != nil {
			return fmt.Errorf("failed to load group items: %w", err)
		}
		seen := make(map[int]struct{}, len(existing)+len(grantIDs))
		maxPriority := 0
		for _, item := range existing {
			seen[item.ChannelGrantID] = struct{}{}
			if item.Priority > maxPriority {
				maxPriority = item.Priority
			}
		}
		for _, grantID := range grantIDs {
			if grantID <= 0 {
				continue
			}
			if _, ok := seen[grantID]; ok {
				continue
			}
			if _, ok := channelGrantCache.Get(grantID); !ok {
				continue
			}
			seen[grantID] = struct{}{}
			maxPriority++
			newItem := model.GroupItem{GroupID: groupID, ChannelGrantID: grantID, Priority: maxPriority}
			if err := tx.Create(&newItem).Error; err != nil {
				return fmt.Errorf("failed to create group item: %w", err)
			}
			added = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return added, nil
}

func ChannelAutoGroup(channel *model.Channel, ctx context.Context) {
	if channel == nil {
		return
	}
	ChannelAutoGroupWithMode(channel, channel.AutoGroup, ctx)
}

func AutoGroupAllProjectedChannels(ctx context.Context) error {
	mode := ProjectedChannelGlobalAutoGroupMode()
	if mode == model.AutoGroupTypeNone {
		return nil
	}
	channels := channelCache.GetAll()
	if len(channels) == 0 {
		return nil
	}
	channelIDs := make([]int, 0, len(channels))
	for id := range channels {
		channelIDs = append(channelIDs, id)
	}
	sort.Ints(channelIDs)
	bindingMap, err := SiteChannelBindingMapByChannelIDs(channelIDs, ctx)
	if err != nil {
		return err
	}
	for _, id := range channelIDs {
		channel := channels[id]
		if _, ok := bindingMap[id]; !ok {
			continue
		}
		ChannelAutoGroupWithMode(&channel, mode, ctx)
	}
	return nil
}

func ValidateJSONOverrideObject(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return err
	}
	if _, ok := decoded.(map[string]any); !ok {
		return fmt.Errorf("param_override must be a JSON object")
	}
	return nil
}
