package op

import (
	"fmt"
	"slices"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

// maxGroupNestingDepth 限定分组引用的最大嵌套深度, 防止超深链路与异常数据拖垮递归展开。
const maxGroupNestingDepth = 8

// groupItemChildID 返回分组项引用的子分组主键, 直接引用渠道授权时返回 0。
func groupItemChildID(item model.GroupItem) int {
	if item.ChildGroupID != nil && *item.ChildGroupID > 0 {
		return *item.ChildGroupID
	}
	return 0
}

// cloneIntPtr 复制可选整数指针, 避免提交入参与缓存行共享同一地址。
func cloneIntPtr(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// prepareGroupItems 校验提交的分组成员并转换成待落库的成员行。
// 每个成员必须且只能引用一个渠道授权或一个子分组, 同一引用在分组内不允许重复;
// 渠道授权在此校验存在, 子分组存在性与嵌套环路交由 validateGroupNesting 检查。
func prepareGroupItems(conn *gorm.DB, requested []model.GroupItemInput) ([]model.GroupItem, error) {
	items := make([]model.GroupItem, 0, len(requested))
	seenGrants := make(map[int]struct{}, len(requested))
	seenChildren := make(map[int]struct{}, len(requested))
	for i, input := range requested {
		if input.ChannelGrantID < 0 || input.ChildGroupID < 0 {
			return nil, fmt.Errorf("group item %d has invalid reference id", i+1)
		}
		hasGrant := input.ChannelGrantID > 0
		hasChild := input.ChildGroupID > 0
		if hasGrant && hasChild {
			return nil, fmt.Errorf("group item %d must reference either channel_grant_id or child_group_id, not both", i+1)
		}
		if !hasGrant && !hasChild {
			return nil, fmt.Errorf("group item %d must reference a channel grant or a child group", i+1)
		}
		item := model.GroupItem{Priority: i + 1}
		if hasChild {
			childID := input.ChildGroupID
			if _, duplicate := seenChildren[childID]; duplicate {
				return nil, fmt.Errorf("duplicate child group %d in group items", childID)
			}
			seenChildren[childID] = struct{}{}
			item.ChildGroupID = &childID
			items = append(items, item)
			continue
		}
		if _, duplicate := seenGrants[input.ChannelGrantID]; duplicate {
			return nil, fmt.Errorf("duplicate channel grant %d in group items", input.ChannelGrantID)
		}
		seenGrants[input.ChannelGrantID] = struct{}{}
		if conn != nil {
			var count int64
			if err := conn.Model(&model.ChannelGrant{}).Where("id = ?", input.ChannelGrantID).Count(&count).Error; err != nil {
				return nil, fmt.Errorf("failed to inspect channel grant %d: %w", input.ChannelGrantID, err)
			}
			if count == 0 {
				return nil, fmt.Errorf("channel grant %d not found", input.ChannelGrantID)
			}
		}
		item.ChannelGrantID = input.ChannelGrantID
		items = append(items, item)
	}
	return items, nil
}

// validateGroupNesting 校验成员引用的子分组存在且嵌套无环、深度不超过上限。
// 更新分组时 groupID 为当前分组主键, proposed 是拟替换的成员集合: DFS 以拟替换结果覆盖该分组在缓存/库中的旧成员;
// 创建分组时 groupID 为 0, 仅校验引用链路本身。子分组优先读分组缓存, 缓存未命中时回退数据库。
func validateGroupNesting(conn *gorm.DB, groupID int, proposed []model.GroupItem) error {
	lookup := func(id int) ([]model.GroupItem, bool) {
		if groupID != 0 && id == groupID {
			return proposed, true
		}
		if cached, ok := groupCache.Get(id); ok {
			return cached.Items, true
		}
		if conn != nil {
			var child model.Group
			if err := conn.Preload("Items").First(&child, id).Error; err == nil {
				return child.Items, true
			}
		}
		return nil, false
	}

	visiting := make(map[int]bool)
	if groupID != 0 {
		visiting[groupID] = true
	}
	var walk func(ownerID int, items []model.GroupItem, depth int) error
	walk = func(ownerID int, items []model.GroupItem, depth int) error {
		if depth > maxGroupNestingDepth {
			return fmt.Errorf("group nesting depth exceeds limit %d", maxGroupNestingDepth)
		}
		for _, item := range items {
			childID := groupItemChildID(item)
			if childID == 0 {
				continue
			}
			if childID == ownerID && groupID != 0 && ownerID == groupID {
				return fmt.Errorf("group cannot reference itself")
			}
			if childID == ownerID || (groupID != 0 && childID == groupID) {
				return fmt.Errorf("group reference cycle detected on group %d", childID)
			}
			if visiting[childID] {
				return fmt.Errorf("group reference cycle detected on group %d", childID)
			}
			childItems, ok := lookup(childID)
			if !ok {
				return fmt.Errorf("child group %d not found", childID)
			}
			if depth+1 > maxGroupNestingDepth {
				return fmt.Errorf("group nesting depth exceeds limit %d", maxGroupNestingDepth)
			}
			visiting[childID] = true
			if err := walk(childID, childItems, depth+1); err != nil {
				return err
			}
			delete(visiting, childID)
		}
		return nil
	}
	return walk(groupID, proposed, 0)
}

// fillDirectGroupItem 为直接引用渠道授权的成员补齐展示字段与可用性。
// 可用性口径: 授权, 模型, 凭据, 渠道均存在且渠道与凭据均启用, 渠道处于定时窗口内时为真。
func fillDirectGroupItem(item *model.GroupItem) bool {
	if item.ChannelGrantID <= 0 {
		return false
	}
	grant, ok := channelGrantCache.Get(item.ChannelGrantID)
	if !ok {
		return false
	}
	item.Protocols = grant.Protocols
	channelModel, modelOK := channelModelCache.Get(grant.ChannelModelID)
	channelKey, keyOK := channelKeyCache.Get(grant.ChannelKeyID)
	if !modelOK || !keyOK {
		return false
	}
	item.ChannelID = channelModel.ChannelID
	item.ModelName = channelModel.Name
	item.MaxContextTokens = channelModel.MaxContextTokens
	item.MaxOutputTokens = channelModel.MaxOutputTokens
	item.Capabilities = slices.Clone(channelModel.Capabilities)
	item.KeyName = channelKey.Name
	channel, channelOK := channelCache.Get(channelModel.ChannelID)
	if !channelOK {
		return false
	}
	item.ChannelName = channel.Name
	item.Available = channel.IsAvailableAt(time.Now()) && channelKey.Enabled
	return item.Available
}

// groupHasAvailableLeaf 递归判断分组内是否存在至少一个可用叶子渠道授权成员。
// visiting 记录当前链路, 环路与超过深度上限的链路按不可用处理; depth 为该分组所在层级。
func groupHasAvailableLeaf(groupID int, visiting map[int]bool, depth int) bool {
	if depth > maxGroupNestingDepth || visiting[groupID] {
		return false
	}
	group, ok := groupCache.Get(groupID)
	if !ok {
		return false
	}
	visiting[groupID] = true
	defer delete(visiting, groupID)
	for _, item := range group.Items {
		if childID := groupItemChildID(item); childID > 0 {
			if groupHasAvailableLeaf(childID, visiting, depth+1) {
				return true
			}
			continue
		}
		leaf := item
		if fillDirectGroupItem(&leaf) {
			return true
		}
	}
	return false
}

// snapshotGroupItem 补齐单个成员的读取展示字段; 子分组引用补齐子分组名称与递归可用性。
func snapshotGroupItem(item *model.GroupItem, rootGroupID int) {
	if childID := groupItemChildID(*item); childID > 0 {
		item.ChannelGrantID = 0
		child, ok := groupCache.Get(childID)
		if !ok {
			item.Available = false
			return
		}
		item.ChildGroupName = child.Name
		visiting := make(map[int]bool)
		if rootGroupID != 0 {
			visiting[rootGroupID] = true
		}
		item.Available = groupHasAvailableLeaf(childID, visiting, 1)
		return
	}
	fillDirectGroupItem(item)
}

// GroupGetByNameForRelay 返回客户端模型名称对应分组的运行期视图, 供 Relay 选路使用。
// 与读取接口不同, 返回的 Items 展开为按深度优先优先级排列的可用叶子渠道授权成员:
// 直接引用的可用成员与子分组递归展开的可用成员, 按叶子成员主键与渠道授权主键去重;
// 分组自身的主键, 名称, 模式与 Relay 配置保持不变, 路由状态仍归属根分组。
// 手动模式下若当前成员指向子分组, 当前成员映射为该子分组当前/首个可用叶子; 直接指向叶子时保持不变。
// 环路与不可用子分组直接跳过, 深度上限与写入校验一致。
func GroupGetByNameForRelay(name string) (model.Group, error) {
	groupID, ok := groupNameIndex.Get(name)
	if !ok {
		return model.Group{}, fmt.Errorf("group not found")
	}
	group, ok := groupCache.Get(groupID)
	if !ok {
		return model.Group{}, fmt.Errorf("group not found")
	}
	return resolveGroupRuntime(group), nil
}

// resolveGroupRuntime 把分组配置展开为运行期叶子成员视图。
func resolveGroupRuntime(root model.Group) model.Group {
	items := append([]model.GroupItem(nil), root.Items...)
	sortGroupItems(items)

	flat := make([]model.GroupItem, 0, len(items))
	seenItemIDs := make(map[int]struct{}, len(items))
	seenGrantIDs := make(map[int]struct{}, len(items))
	candidateGrantByItemID := make(map[int]int, len(items))
	visiting := make(map[int]bool)
	if root.ID != 0 {
		visiting[root.ID] = true
	}
	for _, item := range items {
		if childID := groupItemChildID(item); childID > 0 {
			collectRuntimeLeaves(childID, 1, visiting, seenItemIDs, seenGrantIDs, candidateGrantByItemID, &flat)
			continue
		}
		appendRuntimeLeaf(item, seenItemIDs, seenGrantIDs, candidateGrantByItemID, &flat)
	}
	// 展开后按切片顺序重写优先级, 保持 Priority 与故障转移顺序一致。
	for i := range flat {
		flat[i].Priority = i + 1
	}

	if root.Mode == model.GroupModeManual && root.ActiveItemID != 0 {
		flatIDs := flatItemIDSet(flat)
		for _, item := range items {
			if item.ID != root.ActiveItemID {
				continue
			}
			if childID := groupItemChildID(item); childID > 0 {
				remapped := 0
				if leafID, ok := resolveChildActiveLeaf(childID, 1, visiting); ok {
					remapped = leafID
					if _, present := flatIDs[leafID]; !present {
						// 同一授权已在更靠前的成员出现时, 去重保留的是先出现的那一行; 改指向保留行。
						if grantID, ok := candidateGrantByItemID[leafID]; ok {
							for _, leaf := range flat {
								if leaf.ChannelGrantID == grantID {
									remapped = leaf.ID
									break
								}
							}
						}
					}
				}
				root.ActiveItemID = remapped
			}
			break
		}
	}
	root.Items = flat
	return root
}

// collectRuntimeLeaves 按深度优先顺序收集子分组内全部可用叶子成员。
func collectRuntimeLeaves(groupID, depth int, visiting map[int]bool, seenItemIDs, seenGrantIDs map[int]struct{}, candidateGrantByItemID map[int]int, out *[]model.GroupItem) {
	if depth > maxGroupNestingDepth || visiting[groupID] {
		return
	}
	group, ok := groupCache.Get(groupID)
	if !ok {
		return
	}
	visiting[groupID] = true
	defer delete(visiting, groupID)
	items := append([]model.GroupItem(nil), group.Items...)
	sortGroupItems(items)
	for _, item := range items {
		if childID := groupItemChildID(item); childID > 0 {
			collectRuntimeLeaves(childID, depth+1, visiting, seenItemIDs, seenGrantIDs, candidateGrantByItemID, out)
			continue
		}
		appendRuntimeLeaf(item, seenItemIDs, seenGrantIDs, candidateGrantByItemID, out)
	}
}

// appendRuntimeLeaf 规范化并追加一个可用叶子成员, 按成员主键与渠道授权主键去重。
func appendRuntimeLeaf(item model.GroupItem, seenItemIDs, seenGrantIDs map[int]struct{}, candidateGrantByItemID map[int]int, out *[]model.GroupItem) {
	if item.ChannelGrantID <= 0 {
		return
	}
	leaf := item
	leaf.ChildGroupID = nil
	leaf.ChildGroupName = ""
	if !fillDirectGroupItem(&leaf) {
		return
	}
	if leaf.ID != 0 {
		candidateGrantByItemID[leaf.ID] = leaf.ChannelGrantID
	}
	if leaf.ID != 0 {
		if _, duplicate := seenItemIDs[leaf.ID]; duplicate {
			return
		}
	}
	if _, duplicate := seenGrantIDs[leaf.ChannelGrantID]; duplicate {
		return
	}
	if leaf.ID != 0 {
		seenItemIDs[leaf.ID] = struct{}{}
	}
	seenGrantIDs[leaf.ChannelGrantID] = struct{}{}
	*out = append(*out, leaf)
}

// flatItemIDSet 返回展开后叶子成员主键集合。
func flatItemIDSet(flat []model.GroupItem) map[int]struct{} {
	ids := make(map[int]struct{}, len(flat))
	for _, item := range flat {
		if item.ID != 0 {
			ids[item.ID] = struct{}{}
		}
	}
	return ids
}

// resolveChildActiveLeaf 取出子分组当前成员对应的叶子成员:
// 手动子分组优先沿其 ActiveItemID 找到可用叶子, 找不到或非手动模式时回退到首个可用叶子。
func resolveChildActiveLeaf(groupID, depth int, visiting map[int]bool) (int, bool) {
	if depth > maxGroupNestingDepth || visiting[groupID] {
		return 0, false
	}
	group, ok := groupCache.Get(groupID)
	if !ok {
		return 0, false
	}
	visiting[groupID] = true
	defer delete(visiting, groupID)
	items := append([]model.GroupItem(nil), group.Items...)
	sortGroupItems(items)
	if group.Mode == model.GroupModeManual && group.ActiveItemID != 0 {
		for _, item := range items {
			if item.ID != group.ActiveItemID {
				continue
			}
			if childID := groupItemChildID(item); childID > 0 {
				if leafID, ok := resolveChildActiveLeaf(childID, depth+1, visiting); ok {
					return leafID, true
				}
			} else if item.ChannelGrantID > 0 {
				leaf := item
				if fillDirectGroupItem(&leaf) {
					return leaf.ID, true
				}
			}
			break
		}
	}
	return firstAvailableLeafInItems(items, depth, visiting)
}

// firstAvailableLeafInItems 按成员顺序找到首个可用叶子成员, 必要时递归进入子分组。
func firstAvailableLeafInItems(items []model.GroupItem, depth int, visiting map[int]bool) (int, bool) {
	for _, item := range items {
		if childID := groupItemChildID(item); childID > 0 {
			if leafID, ok := firstAvailableLeaf(childID, depth+1, visiting); ok {
				return leafID, true
			}
			continue
		}
		if item.ChannelGrantID <= 0 {
			continue
		}
		leaf := item
		if fillDirectGroupItem(&leaf) {
			return leaf.ID, true
		}
	}
	return 0, false
}

// firstAvailableLeaf 返回子分组内按优先级首个可用叶子成员主键。
func firstAvailableLeaf(groupID, depth int, visiting map[int]bool) (int, bool) {
	if depth > maxGroupNestingDepth || visiting[groupID] {
		return 0, false
	}
	group, ok := groupCache.Get(groupID)
	if !ok {
		return 0, false
	}
	visiting[groupID] = true
	defer delete(visiting, groupID)
	items := append([]model.GroupItem(nil), group.Items...)
	sortGroupItems(items)
	return firstAvailableLeafInItems(items, depth, visiting)
}
