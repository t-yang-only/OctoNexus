package op

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/utils/cache"
	"gorm.io/gorm"
)

var (
	groupCache     = cache.New[int, model.Group](16) // 按主键保存完整分组配置。
	groupNameIndex = cache.New[string, int](16)      // 客户端模型名对应的分组主键。
)

// GroupList 返回缓存中的全部分组, 成员已补齐界面展示所需的名称与可用性, 按名称定序。
// 不含实时路由状态: 路由状态由 Relay 持有, 而 Relay 依赖本包, 故由处理器在返回前补齐。
// 定序是为 API Key 面板的模型选择器: 那里没有排序开关, 而缓存遍历顺序随机;
// 分组页自带升降序开关, 会按开关重排, 不依赖此顺序。
func GroupList() []model.Group {
	groups := make([]model.Group, 0, groupCache.Len())
	for _, group := range groupCache.GetAll() {
		groups = append(groups, groupSnapshot(group))
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	return groups
}

// GroupGet 返回指定分组的读取副本, 成员已补齐界面展示所需的名称与可用性。
// 不含实时路由状态: 与 GroupList 同理, 由处理器在返回前补齐。
func GroupGet(id int) (model.Group, error) {
	group, ok := groupCache.Get(id)
	if !ok {
		return model.Group{}, fmt.Errorf("group not found")
	}
	return groupSnapshot(group), nil
}

// GroupListModel 返回缓存中的全部分组模型名, 按名称定序。
// 两个消费方都不提供排序开关: /v1/models 由第三方客户端直接展示, API Key 面板按返回顺序列出可用模型,
// 而缓存遍历顺序随机, 故顺序须由此处定稿。
func GroupListModel() []string {
	models := make([]string, 0, groupCache.Len())
	for _, group := range groupCache.GetAll() {
		models = append(models, group.Name)
	}
	sort.Strings(models)
	return models
}

// GroupGetByName 返回客户端模型名称对应的分组顶层配置, 保留子分组引用成员形态。
// 渠道或凭据被禁用及授权两侧缺失的成员不参与选路, 重新可用后会在下一轮读取时自动恢复;
// 转发选路使用 GroupGetByNameForRelay, 由它把子分组递归展开为可路由的叶子渠道授权成员。
func GroupGetByName(name string) (model.Group, error) {
	groupID, ok := groupNameIndex.Get(name)
	if !ok {
		return model.Group{}, fmt.Errorf("group not found")
	}
	group, ok := groupCache.Get(groupID)
	if !ok {
		return model.Group{}, fmt.Errorf("group not found")
	}
	group = groupSnapshot(group)
	group.Items = slices.DeleteFunc(group.Items, func(item model.GroupItem) bool { return !item.Available })
	return group, nil
}

// GroupCreate 创建分组及其成员并刷新缓存, 返回创建后的分组。
// 成员的提交顺序即优先级顺序; 成员可引用渠道授权或子分组, 子分组引用需通过存在性, 环路与深度校验。
func GroupCreate(req *model.GroupCreateRequest, ctx context.Context) (*model.Group, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, fmt.Errorf("group name is required")
	}
	conn := db.GetDB().WithContext(ctx)
	items, err := prepareGroupItems(conn, req.Items)
	if err != nil {
		return nil, err
	}
	if err := validateGroupNesting(conn, 0, items); err != nil {
		return nil, err
	}
	group := model.Group{
		Name:            name,
		Mode:            req.Mode,
		RelayConfig:     req.RelayConfig,
		RoutePolicyMode: model.NormalizeGroupRoutePolicyMode(req.RoutePolicyMode),
		Items:           items,
	}
	if req.MatchRegex != nil {
		group.MatchRegex = strings.TrimSpace(*req.MatchRegex)
	}
	if group.Mode == "" {
		group.Mode = model.GroupModeManual
	}
	if !group.Mode.Valid() {
		return nil, fmt.Errorf("invalid group relay mode")
	}
	if !model.ValidGroupRoutePolicyMode(group.RoutePolicyMode) {
		return nil, fmt.Errorf("invalid group route policy mode")
	}
	model.NormalizeGroupRelayConfig(&group.RelayConfig)
	if err := conn.Create(&group).Error; err != nil {
		return nil, err
	}
	groupCache.Set(group.ID, group)
	groupNameIndex.Set(group.Name, group.ID)
	snapshot := groupSnapshot(group)
	return &snapshot, nil
}

// GroupUpdate 更新分组配置, 成员和当前成员，并返回刷新后的分组。
func GroupUpdate(id int, req *model.GroupUpdateRequest, ctx context.Context) (*model.Group, error) {
	oldGroup, ok := groupCache.Get(id)
	if !ok {
		return nil, fmt.Errorf("group not found")
	}
	oldName := oldGroup.Name

	var selectFields []string
	updates := model.Group{ID: id}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return nil, fmt.Errorf("group name is required")
		}
		selectFields = append(selectFields, "name")
		updates.Name = name
	}
	if req.Mode != nil {
		mode := *req.Mode
		if mode == "" {
			mode = model.GroupModeManual
		}
		if !mode.Valid() {
			return nil, fmt.Errorf("invalid group relay mode")
		}
		selectFields = append(selectFields, "mode")
		updates.Mode = mode
	}
	if req.RoutePolicyMode != nil {
		mode := model.NormalizeGroupRoutePolicyMode(*req.RoutePolicyMode)
		if !model.ValidGroupRoutePolicyMode(mode) {
			return nil, fmt.Errorf("invalid group route policy mode")
		}
		selectFields = append(selectFields, "route_policy_mode")
		updates.RoutePolicyMode = mode
	}
	if req.MatchRegex != nil {
		selectFields = append(selectFields, "match_regex")
		updates.MatchRegex = strings.TrimSpace(*req.MatchRegex)
	}
	if req.RelayConfig != nil {
		config := *req.RelayConfig
		model.NormalizeGroupRelayConfig(&config)
		selectFields = append(selectFields, "relay_config")
		updates.RelayConfig = config
	}

	var requestedItems []model.GroupItem
	if req.Items != nil {
		var err error
		requestedItems, err = prepareGroupItems(db.GetDB().WithContext(ctx), *req.Items)
		if err != nil {
			return nil, err
		}
	}

	var group model.Group
	err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(selectFields) > 0 {
			if err := tx.Model(&model.Group{}).Where("id = ?", id).Select(selectFields).Updates(&updates).Error; err != nil {
				return fmt.Errorf("failed to update group: %w", err)
			}
		}
		if req.Items != nil {
			if err := validateGroupNesting(tx, id, requestedItems); err != nil {
				return err
			}
			if err := syncGroupItems(tx, id, requestedItems); err != nil {
				return err
			}
		}
		if err := tx.Preload("Items").First(&group, id).Error; err != nil {
			return fmt.Errorf("failed to load updated group: %w", err)
		}
		// 成员集合定稿后清理失效的当前成员: 指向已不存在成员的旧值置零, 避免分组悬空引用。
		if group.ActiveItemID != 0 && !slices.ContainsFunc(group.Items, func(item model.GroupItem) bool { return item.ID == group.ActiveItemID }) {
			if err := tx.Model(&model.Group{}).Where("id = ?", id).Update("active_item_id", 0).Error; err != nil {
				return fmt.Errorf("failed to clear active item: %w", err)
			}
			group.ActiveItemID = 0
		}
		// 当前成员在成员集合定稿后才写入: syncGroupItems 会清空指向已删除成员的当前成员,
		// 先写会被它覆盖; 归属校验同样只对最终集合成立。
		if req.ActiveItemID != nil {
			if *req.ActiveItemID != 0 && !slices.ContainsFunc(group.Items, func(item model.GroupItem) bool { return item.ID == *req.ActiveItemID }) {
				return fmt.Errorf("group item not found")
			}
			if err := tx.Model(&model.Group{}).Where("id = ?", id).Update("active_item_id", *req.ActiveItemID).Error; err != nil {
				return fmt.Errorf("failed to update active item: %w", err)
			}
			group.ActiveItemID = *req.ActiveItemID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sortGroupItems(group.Items)
	groupCache.Set(group.ID, group)
	groupNameIndex.Set(group.Name, group.ID)
	if oldName != group.Name {
		groupNameIndex.Del(oldName)
	}
	snapshot := groupSnapshot(group)
	return &snapshot, nil
}

// syncGroupItems 按提交的成员集合新增, 重排与删除分组成员。
// 成员在分组内按渠道授权或子分组唯一, 对应引用作为匹配依据, 由此已有成员保留其主键:
// 主键被分组的当前成员和 Relay 的路由状态引用, 换主键会让人工选择与冷却记录失效。
// 优先级一律按提交顺序重写, 前端只需提交当前排列, 无需自行算出哪些成员的顺序发生了变化。
func syncGroupItems(tx *gorm.DB, groupID int, requested []model.GroupItem) error {
	var existing []model.GroupItem
	if err := tx.Where("group_id = ?", groupID).Find(&existing).Error; err != nil {
		return fmt.Errorf("failed to load group items: %w", err)
	}
	existingByGrant := make(map[int]model.GroupItem, len(existing))
	existingByChild := make(map[int]model.GroupItem, len(existing))
	for _, item := range existing {
		if childID := groupItemChildID(item); childID > 0 {
			existingByChild[childID] = item
			continue
		}
		if item.ChannelGrantID > 0 {
			existingByGrant[item.ChannelGrantID] = item
		}
	}

	for priority, requestedItem := range requested {
		childID := groupItemChildID(requestedItem)
		var current model.GroupItem
		var ok bool
		if childID > 0 {
			current, ok = existingByChild[childID]
			delete(existingByChild, childID)
		} else {
			current, ok = existingByGrant[requestedItem.ChannelGrantID]
			delete(existingByGrant, requestedItem.ChannelGrantID)
		}
		if !ok {
			newItem := model.GroupItem{
				GroupID:        groupID,
				ChannelGrantID: requestedItem.ChannelGrantID,
				ChildGroupID:   cloneIntPtr(requestedItem.ChildGroupID),
				Priority:       priority + 1,
			}
			if err := tx.Create(&newItem).Error; err != nil {
				return fmt.Errorf("failed to create group item: %w", err)
			}
			continue
		}
		if current.Priority != priority+1 {
			if err := tx.Model(&model.GroupItem{}).Where("id = ?", current.ID).
				Update("priority", priority+1).Error; err != nil {
				return fmt.Errorf("failed to update group item: %w", err)
			}
		}
	}

	deletedIDs := make([]int, 0, len(existingByGrant)+len(existingByChild))
	for _, item := range existingByGrant {
		deletedIDs = append(deletedIDs, item.ID)
	}
	for _, item := range existingByChild {
		deletedIDs = append(deletedIDs, item.ID)
	}
	if len(deletedIDs) == 0 {
		return nil
	}
	// 被删掉的成员可能正是当前人工指定的成员, 需一并清空, 否则分组会指向一个已不存在的成员。
	if err := tx.Model(&model.Group{}).
		Where("id = ? AND active_item_id IN ?", groupID, deletedIDs).
		Update("active_item_id", 0).Error; err != nil {
		return fmt.Errorf("failed to clear active item: %w", err)
	}
	if err := tx.Delete(&model.GroupItem{}, deletedIDs).Error; err != nil {
		return fmt.Errorf("failed to delete group items: %w", err)
	}
	return nil
}

// GroupDel 删除分组及其成员，成员删除不会影响被其他分组引用的渠道授权。
// 其他分组中引用该分组的子分组成员一并删除, 其当前成员指向这些成员时清空, 缓存同步清理。
func GroupDel(id int, ctx context.Context) error {
	group, ok := groupCache.Get(id)
	if !ok {
		return fmt.Errorf("group not found")
	}
	var referencingItems []model.GroupItem
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("child_group_id = ?", id).Find(&referencingItems).Error; err != nil {
			return fmt.Errorf("failed to load referencing group items: %w", err)
		}
		referencingIDs := make([]int, 0, len(referencingItems))
		for _, item := range referencingItems {
			referencingIDs = append(referencingIDs, item.ID)
		}
		if len(referencingIDs) > 0 {
			if err := tx.Model(&model.Group{}).Where("active_item_id IN ?", referencingIDs).
				Update("active_item_id", 0).Error; err != nil {
				return fmt.Errorf("failed to clear active items: %w", err)
			}
			if err := tx.Where("child_group_id = ?", id).Delete(&model.GroupItem{}).Error; err != nil {
				return fmt.Errorf("failed to delete referencing group items: %w", err)
			}
		}
		if err := tx.Where("group_id = ?", id).Delete(&model.GroupItem{}).Error; err != nil {
			return fmt.Errorf("failed to delete group items: %w", err)
		}
		if err := tx.Delete(&model.Group{}, id).Error; err != nil {
			return fmt.Errorf("failed to delete group: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	groupCache.Del(id)
	groupNameIndex.Del(group.Name)
	// 从缓存中的引用分组上移除被删除的子分组成员, 并清空指向这些成员的当前成员。
	removedByGroup := make(map[int]map[int]struct{})
	for _, item := range referencingItems {
		removed, ok := removedByGroup[item.GroupID]
		if !ok {
			removed = make(map[int]struct{})
			removedByGroup[item.GroupID] = removed
		}
		removed[item.ID] = struct{}{}
	}
	for groupID, removedIDs := range removedByGroup {
		if groupID == id {
			continue
		}
		cached, ok := groupCache.Get(groupID)
		if !ok {
			continue
		}
		kept := make([]model.GroupItem, 0, len(cached.Items))
		for _, item := range cached.Items {
			if _, removed := removedIDs[item.ID]; !removed {
				kept = append(kept, item)
			}
		}
		cached.Items = kept
		if _, removed := removedIDs[cached.ActiveItemID]; removed {
			cached.ActiveItemID = 0
		}
		groupCache.Set(groupID, cached)
	}
	return nil
}

// groupRefreshCache 从数据库刷新完整分组缓存和名称索引。
// 缓存只存库内行, 成员的名称与可用性在读取时由 groupSnapshot 现算: 它们随渠道与凭据变化,
// 存进缓存就得在每次渠道改动后跟着刷新一遍。
func groupRefreshCache(ctx context.Context) error {
	groups := []model.Group{}
	if err := db.GetDB().WithContext(ctx).
		Preload("Items").
		Find(&groups).Error; err != nil {
		return err
	}
	groupCache.Clear()
	groupNameIndex.Clear()
	for _, group := range groups {
		group.RoutePolicyMode = model.NormalizeGroupRoutePolicyMode(group.RoutePolicyMode)
		if !model.ValidGroupRoutePolicyMode(group.RoutePolicyMode) {
			group.RoutePolicyMode = model.GroupRoutePolicyModeCustom
		}
		sortGroupItems(group.Items)
		groupCache.Set(group.ID, group)
		groupNameIndex.Set(group.Name, group.ID)
	}
	return nil
}

// sortGroupItems 按优先级和主键生成稳定的成员顺序。
func sortGroupItems(items []model.GroupItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Priority != items[j].Priority {
			return items[i].Priority < items[j].Priority
		}
		return items[i].ID < items[j].ID
	})
}

// groupSnapshot 为成员补齐授权两侧的名称, 所属渠道与可用性; 子分组成员补齐子分组名称与递归可用性。
// 可用性在此一次定稿: 渠道与凭据均启用, 渠道当前处于定时可用窗口内且模型, 凭据均存在时可转发,
// 子分组存在且至少有一个可用叶子成员时可转发,
// 否则仍列出该成员但标记不可用, 由此界面无需再按渠道列表回查, 也不会出现前后端各判一套的分歧。
func groupSnapshot(group model.Group) model.Group {
	// 成员恒为数组: 读取侧承诺该字段不为 null, 空分组也要给出空数组。
	group.Items = append(make([]model.GroupItem, 0, len(group.Items)), group.Items...)
	for i := range group.Items {
		snapshotGroupItem(&group.Items[i], group.ID)
	}
	return group
}
