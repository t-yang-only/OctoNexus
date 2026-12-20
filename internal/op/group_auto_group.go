package op

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func GroupAutoGroupConfigGet(ctx context.Context) (*model.GroupAutoGroupConfig, error) {
	allChannels := channelCache.GetAll()
	channelIDs := make([]int, 0, len(allChannels))
	for _, channel := range allChannels {
		channelIDs = append(channelIDs, channel.ID)
	}
	sort.Ints(channelIDs)
	bindingMap, err := SiteChannelBindingMapByChannelIDs(channelIDs, ctx)
	if err != nil {
		return nil, err
	}

	globalMode := ProjectedChannelGlobalAutoGroupMode()
	sources := make([]model.GroupAutoGroupSource, 0, len(channelIDs))
	for _, id := range channelIDs {
		channel, ok := allChannels[id]
		if !ok {
			continue
		}
		models := channelAutoGroupModelNames(channel.ID)
		binding, managed := bindingMap[channel.ID]
		effective := channel.AutoGroup
		globalOverride := managed && globalMode != model.AutoGroupTypeNone
		if globalOverride {
			effective = globalMode
		}

		source := model.GroupAutoGroupSource{
			ChannelID:          channel.ID,
			ChannelName:        channel.Name,
			Enabled:            channel.Enabled,
			Managed:            managed,
			AutoGroup:          channel.AutoGroup,
			EffectiveAutoGroup: effective,
			GlobalOverride:     globalOverride,
			ModelCount:         len(models),
			Models:             models,
			EndpointType:       channelEndpointType(channel),
		}
		if managed {
			fillManagedAutoGroupSourceMetadata(&source, binding, ctx)
		}
		sources = append(sources, source)
	}

	sort.Slice(sources, func(i, j int) bool {
		left, right := autoGroupSourceSortName(sources[i]), autoGroupSourceSortName(sources[j])
		if left == right {
			return sources[i].ChannelID < sources[j].ChannelID
		}
		return left < right
	})

	return &model.GroupAutoGroupConfig{
		ProjectedGlobalAutoGroup: globalMode,
		Sources:                  sources,
	}, nil
}

func GroupAutoGroupConfigUpdate(req *model.GroupAutoGroupConfigUpdateRequest, ctx context.Context) (*model.GroupAutoGroupConfig, error) {
	if req == nil {
		return nil, newGroupAutoGroupBadRequestError("auto group config request is nil")
	}

	if req.ProjectedGlobalAutoGroup != nil {
		if !req.ProjectedGlobalAutoGroup.Valid() {
			return nil, newGroupAutoGroupBadRequestError("invalid projected global auto group type")
		}
	}
	seen := make(map[int]struct{}, len(req.Items))
	for _, item := range req.Items {
		if item.ChannelID <= 0 {
			return nil, newGroupAutoGroupBadRequestError("channel id is required")
		}
		if _, ok := seen[item.ChannelID]; ok {
			return nil, newGroupAutoGroupBadRequestError(fmt.Sprintf("duplicate channel: %d", item.ChannelID))
		}
		seen[item.ChannelID] = struct{}{}
		if _, ok := channelCache.Get(item.ChannelID); !ok {
			return nil, newGroupAutoGroupNotFoundError(fmt.Sprintf("channel not found: %d", item.ChannelID))
		}
		if item.AutoGroup == nil {
			continue
		}
		if !item.AutoGroup.Valid() {
			return nil, newGroupAutoGroupBadRequestError("invalid auto group type")
		}
	}

	if req.ProjectedGlobalAutoGroup != nil {
		if err := ensureSiteSettingKeys(); err != nil {
			return nil, err
		}
		mode := *req.ProjectedGlobalAutoGroup
		if err := SettingSetString(model.SettingKeyProjectedChannelAutoGroupEnabled, strconv.Itoa(int(mode))); err != nil {
			return nil, err
		}
		// Preserve the old global-setting behavior: enabling a global projected-channel
		// mode immediately applies auto grouping to existing projected channels.
		if mode != model.AutoGroupTypeNone {
			if err := AutoGroupAllProjectedChannels(ctx); err != nil {
				return nil, err
			}
		}
	}
	for _, item := range req.Items {
		if item.AutoGroup == nil {
			continue
		}
		if err := ChannelAutoGroupUpdate(item.ChannelID, *item.AutoGroup, ctx); err != nil {
			return nil, err
		}
	}

	if req.RunNow {
		if err := RunGroupAutoGroup(nil, ctx); err != nil {
			return nil, err
		}
	}

	return GroupAutoGroupConfigGet(ctx)
}

// ensureSiteSettingKeys 确保站点相关设置行已写入数据库与设置缓存。
// 主设置默认列表由 model/setting.go 维护, 在合并前由本函数兜底补齐, 避免设置写入失败。
func ensureSiteSettingKeys() error {
	dbConn := db.GetDB()
	if dbConn == nil {
		return nil
	}
	for _, setting := range model.DefaultSiteSettings() {
		var stored model.Setting
		err := dbConn.Where(map[string]any{"key": setting.Key}).First(&stored).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			row := model.Setting{Key: setting.Key, Value: setting.Value}
			if createErr := dbConn.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; createErr != nil {
				return fmt.Errorf("failed to ensure site setting %s: %w", setting.Key, createErr)
			}
			stored = row
			if queryErr := dbConn.Where(map[string]any{"key": setting.Key}).First(&stored).Error; queryErr != nil {
				stored = row
			}
		} else if err != nil {
			return fmt.Errorf("failed to load site setting %s: %w", setting.Key, err)
		}
		settingCache.Set(setting.Key, stored.Value)
	}
	return nil
}

func ChannelAutoGroupUpdate(channelID int, mode model.AutoGroupType, ctx context.Context) error {
	if channelID <= 0 {
		return newGroupAutoGroupBadRequestError("channel id is required")
	}
	if !mode.Valid() {
		return newGroupAutoGroupBadRequestError("invalid auto group type")
	}
	if _, ok := channelCache.Get(channelID); !ok {
		return newGroupAutoGroupNotFoundError("channel not found")
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", channelID).Update("auto_group", mode).Error; err != nil {
		return err
	}
	return channelRefreshCacheByID(channelID, ctx)
}

func RunGroupAutoGroup(channelIDs []int, ctx context.Context) error {
	allChannels := channelCache.GetAll()
	if len(allChannels) == 0 {
		return nil
	}

	targets := make(map[int]model.Channel)
	if len(channelIDs) == 0 {
		for id, channel := range allChannels {
			targets[id] = channel
		}
	} else {
		for _, id := range channelIDs {
			if _, ok := targets[id]; ok {
				continue
			}
			channel, ok := allChannels[id]
			if !ok {
				return newGroupAutoGroupNotFoundError(fmt.Sprintf("channel not found: %d", id))
			}
			targets[id] = channel
		}
	}

	targetIDs := make([]int, 0, len(targets))
	for id := range targets {
		targetIDs = append(targetIDs, id)
	}
	sort.Ints(targetIDs)
	bindingMap, err := SiteChannelBindingMapByChannelIDs(targetIDs, ctx)
	if err != nil {
		return err
	}
	globalMode := ProjectedChannelGlobalAutoGroupMode()

	for _, id := range targetIDs {
		channel := targets[id]
		_, managed := bindingMap[id]
		mode := channel.AutoGroup
		if managed && globalMode != model.AutoGroupTypeNone {
			mode = globalMode
		}
		if mode == model.AutoGroupTypeNone {
			continue
		}
		ChannelAutoGroupWithMode(&channel, mode, ctx)
	}
	return nil
}

func channelAutoGroupModelNames(channelID int) []string {
	names := make([]string, 0)
	for _, channelModel := range channelModelCache.GetAll() {
		if channelModel.ChannelID != channelID {
			continue
		}
		name := strings.TrimSpace(channelModel.Name)
		if name == "" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func fillManagedAutoGroupSourceMetadata(source *model.GroupAutoGroupSource, binding model.SiteChannelBinding, ctx context.Context) {
	if source == nil {
		return
	}
	siteID := binding.SiteID
	accountID := binding.SiteAccountID
	source.SiteID = &siteID
	source.SiteAccountID = &accountID
	baseGroupKey, routeType := model.ParseSiteChannelBindingKey(binding.GroupKey)
	source.SiteGroupKey = baseGroupKey
	if routeType != "" {
		source.EndpointType = string(routeType)
	}
	source.SiteGroupName = model.NormalizeSiteGroupName(baseGroupKey, "")

	site, err := SiteGet(binding.SiteID, ctx)
	if err != nil || site == nil {
		return
	}
	source.SiteName = site.Name
	for i := range site.Accounts {
		account := &site.Accounts[i]
		if account.ID != binding.SiteAccountID {
			continue
		}
		source.SiteAccountName = account.Name
		for _, group := range account.UserGroups {
			groupKey := model.NormalizeSiteGroupKey(group.GroupKey)
			if binding.SiteUserGroupID != nil && group.ID == *binding.SiteUserGroupID {
				source.SiteGroupKey = groupKey
				source.SiteGroupName = model.NormalizeSiteGroupName(groupKey, group.Name)
				return
			}
			if groupKey == baseGroupKey {
				source.SiteGroupName = model.NormalizeSiteGroupName(groupKey, group.Name)
			}
		}
		return
	}
}

func autoGroupSourceSortName(source model.GroupAutoGroupSource) string {
	parts := []string{source.ChannelName}
	if source.Managed {
		parts = []string{source.SiteName, source.SiteAccountName, source.SiteGroupName, source.EndpointType, source.ChannelName}
	}
	return strings.ToLower(strings.Join(parts, "/"))
}

// channelEndpointType 从渠道授权的协议位推断端点类型, 用于未绑定站点的普通渠道展示。
func channelEndpointType(channel model.Channel) string {
	protocols := model.Protocol(0)
	for _, grant := range channelGrantCache.GetAll() {
		channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
		if !ok || channelModel.ChannelID != channel.ID {
			continue
		}
		protocols |= grant.Protocols
	}
	switch {
	case protocols&model.ProtocolAnthropicMessage != 0:
		return string(model.SiteModelRouteTypeAnthropic)
	case protocols&model.ProtocolOpenAIResponse != 0:
		return string(model.SiteModelRouteTypeOpenAIResponse)
	case protocols&model.ProtocolOpenAIChatCompletion != 0:
		return string(model.SiteModelRouteTypeOpenAIChat)
	default:
		return ""
	}
}
