package op

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func nestedTestGrant(t *testing.T, ctx context.Context, channelName, modelName string) int {
	t.Helper()
	channel := createChannelForAutoGroupTest(t, ctx, channelName, []string{modelName}, model.AutoGroupTypeNone)
	for _, grant := range channelGrantCache.GetAll() {
		channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
		if ok && channelModel.ChannelID == channel.ID && channelModel.Name == modelName {
			return grant.ID
		}
	}
	t.Fatalf("grant for channel %d model %q not found", channel.ID, modelName)
	return 0
}

func nestedGrantInput(grantID int) model.GroupItemInput {
	return model.GroupItemInput{ChannelGrantID: grantID}
}

func nestedChildInput(groupID int) model.GroupItemInput {
	return model.GroupItemInput{ChildGroupID: groupID}
}

func createNestedTestGroup(t *testing.T, ctx context.Context, name string, mode model.GroupMode, items ...model.GroupItemInput) model.Group {
	t.Helper()
	group, err := GroupCreate(&model.GroupCreateRequest{
		Name:        name,
		Mode:        mode,
		RelayConfig: model.DefaultGroupRelayConfig(),
		Items:       items,
	}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate(%s) failed: %v", name, err)
	}
	return *group
}

func updateNestedTestGroup(t *testing.T, ctx context.Context, id int, req *model.GroupUpdateRequest) model.Group {
	t.Helper()
	group, err := GroupUpdate(id, req, ctx)
	if err != nil {
		t.Fatalf("GroupUpdate(%d) failed: %v", id, err)
	}
	return *group
}

func findNestedItemByGrant(t *testing.T, group model.Group, grantID int) model.GroupItem {
	t.Helper()
	for _, item := range group.Items {
		if item.ChannelGrantID == grantID && item.ChildGroupID == nil {
			return item
		}
	}
	t.Fatalf("group %q missing direct grant item %d: %+v", group.Name, grantID, group.Items)
	return model.GroupItem{}
}

func findNestedItemByChild(t *testing.T, group model.Group, childID int) model.GroupItem {
	t.Helper()
	for _, item := range group.Items {
		if item.ChildGroupID != nil && *item.ChildGroupID == childID {
			return item
		}
	}
	t.Fatalf("group %q missing child item %d: %+v", group.Name, childID, group.Items)
	return model.GroupItem{}
}

func findNestedItemByID(t *testing.T, group model.Group, itemID int) model.GroupItem {
	t.Helper()
	for _, item := range group.Items {
		if item.ID == itemID {
			return item
		}
	}
	t.Fatalf("group %q missing item %d: %+v", group.Name, itemID, group.Items)
	return model.GroupItem{}
}

func changeGrantChannelEnabled(t *testing.T, ctx context.Context, grantID int, enabled bool) {
	t.Helper()
	grant, ok := channelGrantCache.Get(grantID)
	if !ok {
		t.Fatalf("grant %d not cached", grantID)
	}
	channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
	if !ok {
		t.Fatalf("channel model %d not cached", grant.ChannelModelID)
	}
	if err := ChannelEnabled(channelModel.ChannelID, enabled, ctx); err != nil {
		t.Fatalf("ChannelEnabled(%d,%v) failed: %v", channelModel.ChannelID, enabled, err)
	}
}

func TestNestedGroupReadWriteReorderAndJSON(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-rw-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "nested-rw-chan-2", "model-2")
	grant3 := nestedTestGrant(t, ctx, "nested-rw-chan-3", "model-3")

	leaf := createNestedTestGroup(t, ctx, "nested-leaf", model.GroupModeFailover, nestedGrantInput(grant2))
	parent := createNestedTestGroup(t, ctx, "nested-parent", model.GroupModeFailover,
		nestedGrantInput(grant1), nestedChildInput(leaf.ID))

	direct := findNestedItemByGrant(t, parent, grant1)
	if !direct.Available || direct.ChannelID == 0 || direct.ModelName != "model-1" {
		t.Fatalf("direct item snapshot mismatch: %+v", direct)
	}
	childItem := findNestedItemByChild(t, parent, leaf.ID)
	if childItem.ChannelGrantID != 0 || childItem.ChildGroupName != "nested-leaf" || !childItem.Available {
		t.Fatalf("child item snapshot mismatch: %+v", childItem)
	}

	got, err := GroupGet(parent.ID)
	if err != nil {
		t.Fatalf("GroupGet failed: %v", err)
	}
	if len(got.Items) != 2 || got.Items[0].ChannelGrantID != grant1 ||
		got.Items[1].ChildGroupID == nil || *got.Items[1].ChildGroupID != leaf.ID {
		t.Fatalf("GroupGet should keep top-level nested items: %+v", got.Items)
	}

	list := GroupList()
	foundParent := false
	for _, group := range list {
		if group.ID != parent.ID {
			continue
		}
		foundParent = true
		if len(group.Items) != 2 || group.Items[1].ChildGroupName != "nested-leaf" || group.Items[1].ChildGroupID == nil {
			t.Fatalf("GroupList should keep top-level nested items: %+v", group.Items)
		}
	}
	if !foundParent {
		t.Fatalf("GroupList missing parent group")
	}

	byName, err := GroupGetByName("nested-parent")
	if err != nil {
		t.Fatalf("GroupGetByName failed: %v", err)
	}
	if len(byName.Items) != 2 || byName.Items[1].ChildGroupID == nil || *byName.Items[1].ChildGroupID != leaf.ID {
		t.Fatalf("GroupGetByName should keep top-level nested items: %+v", byName.Items)
	}

	// JSON 形状: 子分组项输出 child_group_id 与 child_group_name, 直接授权项省略这两个字段。
	childRaw, err := json.Marshal(childItem)
	if err != nil {
		t.Fatalf("marshal child item failed: %v", err)
	}
	var childJSON map[string]any
	if err := json.Unmarshal(childRaw, &childJSON); err != nil {
		t.Fatalf("unmarshal child item failed: %v", err)
	}
	if childJSON["child_group_id"] != float64(leaf.ID) || childJSON["child_group_name"] != "nested-leaf" ||
		childJSON["channel_grant_id"] != float64(0) || childJSON["available"] != true {
		t.Fatalf("child item JSON mismatch: %s", string(childRaw))
	}
	directRaw, err := json.Marshal(direct)
	if err != nil {
		t.Fatalf("marshal direct item failed: %v", err)
	}
	if strings.Contains(string(directRaw), "child_group_id") || strings.Contains(string(directRaw), "child_group_name") {
		t.Fatalf("direct item JSON should omit child fields: %s", string(directRaw))
	}

	// 重命名子分组后, 读取侧子分组名称即时同步。
	newName := "nested-leaf-renamed"
	updateNestedTestGroup(t, ctx, leaf.ID, &model.GroupUpdateRequest{Name: &newName})
	got, _ = GroupGet(parent.ID)
	if got.Items[1].ChildGroupName != newName {
		t.Fatalf("child group name not refreshed: %+v", got.Items[1])
	}

	// 重排成员并追加新成员: 既有成员按被引用主键保留主键。
	directID := direct.ID
	childItemID := childItem.ID
	reordered := updateNestedTestGroup(t, ctx, parent.ID, &model.GroupUpdateRequest{
		Items: &[]model.GroupItemInput{
			nestedChildInput(leaf.ID),
			nestedGrantInput(grant1),
			nestedGrantInput(grant3),
		},
	})
	if len(reordered.Items) != 3 {
		t.Fatalf("reorder items len = %d, want 3", len(reordered.Items))
	}
	if reordered.Items[0].ChildGroupID == nil || *reordered.Items[0].ChildGroupID != leaf.ID {
		t.Fatalf("reordered first item should reference child: %+v", reordered.Items[0])
	}
	if reordered.Items[0].ID != childItemID {
		t.Fatalf("child item id changed on reorder: got %d want %d", reordered.Items[0].ID, childItemID)
	}
	if reordered.Items[1].ChannelGrantID != grant1 || reordered.Items[1].ID != directID {
		t.Fatalf("direct item id changed on reorder: %+v want id %d", reordered.Items[1], directID)
	}
	if reordered.Items[2].ChannelGrantID != grant3 || reordered.Items[2].Priority != 3 {
		t.Fatalf("appended grant item mismatch: %+v", reordered.Items[2])
	}
}

func TestNestedGroupChildAvailabilityRecursive(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-avail-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "nested-avail-chan-2", "model-2")

	leaf := createNestedTestGroup(t, ctx, "avail-leaf", model.GroupModeFailover, nestedGrantInput(grant2))
	mid := createNestedTestGroup(t, ctx, "avail-mid", model.GroupModeFailover, nestedChildInput(leaf.ID))
	top := createNestedTestGroup(t, ctx, "avail-top", model.GroupModeFailover,
		nestedGrantInput(grant1), nestedChildInput(mid.ID))

	topGot, _ := GroupGet(top.ID)
	if !topGot.Items[1].Available || topGot.Items[1].ChildGroupName != "avail-mid" {
		t.Fatalf("nested child should be available: %+v", topGot.Items[1])
	}
	resolved, err := GroupGetByNameForRelay("avail-top")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay failed: %v", err)
	}
	if len(resolved.Items) != 2 || resolved.Items[0].ChannelGrantID != grant1 || resolved.Items[1].ChannelGrantID != grant2 {
		t.Fatalf("resolved leaves mismatch before disable: %+v", resolved.Items)
	}

	// 叶子授权所在渠道停用后, 逐层可用性变为假, 运行期展开跳过整条子分组链路。
	changeGrantChannelEnabled(t, ctx, grant2, false)
	topGot, _ = GroupGet(top.ID)
	if topGot.Items[1].Available {
		t.Fatalf("nested child should be unavailable when leaf grant disabled: %+v", topGot.Items[1])
	}
	midGot, _ := GroupGet(mid.ID)
	if midGot.Items[0].Available {
		t.Fatalf("mid child item should be unavailable when leaf grant disabled: %+v", midGot.Items[0])
	}
	resolved, _ = GroupGetByNameForRelay("avail-top")
	if len(resolved.Items) != 1 || resolved.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("resolved leaves should skip unavailable child: %+v", resolved.Items)
	}
	changeGrantChannelEnabled(t, ctx, grant2, true)
	resolved, _ = GroupGetByNameForRelay("avail-top")
	if len(resolved.Items) != 2 {
		t.Fatalf("resolved leaves should recover after re-enable: %+v", resolved.Items)
	}

	empty := createNestedTestGroup(t, ctx, "avail-empty", model.GroupModeFailover)
	topEmpty := createNestedTestGroup(t, ctx, "avail-top-empty", model.GroupModeFailover, nestedChildInput(empty.ID))
	topEmptyGot, _ := GroupGet(topEmpty.ID)
	if topEmptyGot.Items[0].Available || topEmptyGot.Items[0].ChildGroupName != "avail-empty" {
		t.Fatalf("empty child group should be unavailable: %+v", topEmptyGot.Items[0])
	}
	resolvedEmpty, _ := GroupGetByNameForRelay("avail-top-empty")
	if len(resolvedEmpty.Items) != 0 {
		t.Fatalf("empty child group should resolve to no leaves: %+v", resolvedEmpty.Items)
	}
}

func TestNestedGroupResolverOrderAndDedup(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-order-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "nested-order-chan-2", "model-2")
	grant3 := nestedTestGrant(t, ctx, "nested-order-chan-3", "model-3")
	grant4 := nestedTestGrant(t, ctx, "nested-order-chan-4", "model-4")

	groupC := createNestedTestGroup(t, ctx, "order-c", model.GroupModeFailover,
		nestedGrantInput(grant3), nestedGrantInput(grant2))
	groupB := createNestedTestGroup(t, ctx, "order-b", model.GroupModeFailover,
		nestedGrantInput(grant2), nestedChildInput(groupC.ID))
	groupA := createNestedTestGroup(t, ctx, "order-a", model.GroupModeFailover,
		nestedGrantInput(grant1), nestedChildInput(groupB.ID), nestedGrantInput(grant4))

	aItemByGrant := func(grantID int) model.GroupItem {
		return findNestedItemByGrant(t, groupA, grantID)
	}
	bItem := findNestedItemByGrant(t, groupB, grant2)
	cItem3 := findNestedItemByGrant(t, groupC, grant3)

	resolved, err := GroupGetByNameForRelay("order-a")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay failed: %v", err)
	}
	if resolved.ID != groupA.ID || resolved.Name != "order-a" || resolved.Mode != model.GroupModeFailover ||
		resolved.RelayConfig != groupA.RelayConfig {
		t.Fatalf("runtime resolver should preserve root group fields: %+v", resolved)
	}
	wantGrants := []int{grant1, grant2, grant3, grant4}
	wantItemIDs := []int{aItemByGrant(grant1).ID, bItem.ID, cItem3.ID, aItemByGrant(grant4).ID}
	if len(resolved.Items) != len(wantGrants) {
		t.Fatalf("resolved leaves len = %d, want %d: %+v", len(resolved.Items), len(wantGrants), resolved.Items)
	}
	for i := range wantGrants {
		item := resolved.Items[i]
		if item.ChannelGrantID != wantGrants[i] || item.ID != wantItemIDs[i] || item.Priority != i+1 {
			t.Fatalf("resolved leaf %d = %+v, want grant=%d id=%d priority=%d", i, item, wantGrants[i], wantItemIDs[i], i+1)
		}
		if item.ChildGroupID != nil || item.ChildGroupName != "" || !item.Available {
			t.Fatalf("resolved leaf %d should be normalized leaf item: %+v", i, item)
		}
	}

	// 同级子分组引用同一授权时, 保留先出现的叶子, 按授权主键去重。
	dedupB := createNestedTestGroup(t, ctx, "order-dedup-b", model.GroupModeFailover, nestedGrantInput(grant2))
	dedupC := createNestedTestGroup(t, ctx, "order-dedup-c", model.GroupModeFailover,
		nestedGrantInput(grant2), nestedGrantInput(grant3))
	dedupA := createNestedTestGroup(t, ctx, "order-dedup-a", model.GroupModeFailover,
		nestedChildInput(dedupB.ID), nestedChildInput(dedupC.ID))
	dedupBItem := findNestedItemByGrant(t, dedupB, grant2)
	dedupCItem3 := findNestedItemByGrant(t, dedupC, grant3)
	dedupResolved, err := GroupGetByNameForRelay("order-dedup-a")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay dedup failed: %v", err)
	}
	if len(dedupResolved.Items) != 2 {
		t.Fatalf("dedup resolved leaves len = %d, want 2: %+v", len(dedupResolved.Items), dedupResolved.Items)
	}
	if dedupResolved.Items[0].ChannelGrantID != grant2 || dedupResolved.Items[0].ID != dedupBItem.ID ||
		dedupResolved.Items[1].ChannelGrantID != grant3 || dedupResolved.Items[1].ID != dedupCItem3.ID {
		t.Fatalf("dedup resolved leaves order mismatch: %+v (root=%d)", dedupResolved.Items, dedupA.ID)
	}
}

func TestNestedGroupManualResolution(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-manual-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "nested-manual-chan-2", "model-2")
	grant3 := nestedTestGrant(t, ctx, "nested-manual-chan-3", "model-3")

	// 手动子分组, 当前成员指向 grant3。
	manualChild := createNestedTestGroup(t, ctx, "manual-child", model.GroupModeManual,
		nestedGrantInput(grant2), nestedGrantInput(grant3))
	childGrant3Item := findNestedItemByGrant(t, manualChild, grant3)
	childGrant2Item := findNestedItemByGrant(t, manualChild, grant2)
	updateNestedTestGroup(t, ctx, manualChild.ID, &model.GroupUpdateRequest{ActiveItemID: &childGrant3Item.ID})

	// 手动父分组, 当前成员指向子分组项, 运行期应映射到子分组的当前叶子 grant3。
	manualParent := createNestedTestGroup(t, ctx, "manual-parent", model.GroupModeManual,
		nestedGrantInput(grant1), nestedChildInput(manualChild.ID))
	parentChildItem := findNestedItemByChild(t, manualParent, manualChild.ID)
	parentDirectItem := findNestedItemByGrant(t, manualParent, grant1)
	updateNestedTestGroup(t, ctx, manualParent.ID, &model.GroupUpdateRequest{ActiveItemID: &parentChildItem.ID})

	resolved, err := GroupGetByNameForRelay("manual-parent")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay manual failed: %v", err)
	}
	if len(resolved.Items) != 3 {
		t.Fatalf("manual resolved leaves len = %d, want 3: %+v", len(resolved.Items), resolved.Items)
	}
	if resolved.ActiveItemID != childGrant3Item.ID {
		t.Fatalf("manual active item id = %d, want child active leaf %d", resolved.ActiveItemID, childGrant3Item.ID)
	}
	if item := findNestedItemByID(t, resolved, resolved.ActiveItemID); item.ChannelGrantID != grant3 {
		t.Fatalf("remapped active item grant = %d, want %d", item.ChannelGrantID, grant3)
	}

	// 当前成员直接指向叶子时保持不变。
	updateNestedTestGroup(t, ctx, manualParent.ID, &model.GroupUpdateRequest{ActiveItemID: &parentDirectItem.ID})
	resolved, _ = GroupGetByNameForRelay("manual-parent")
	if resolved.ActiveItemID != parentDirectItem.ID {
		t.Fatalf("manual direct active item id = %d, want %d", resolved.ActiveItemID, parentDirectItem.ID)
	}

	// 子分组当前成员不可用时回退到子分组首个可用叶子, 仍映射到子分组项。
	updateNestedTestGroup(t, ctx, manualParent.ID, &model.GroupUpdateRequest{ActiveItemID: &parentChildItem.ID})
	changeGrantChannelEnabled(t, ctx, grant3, false)
	resolved, _ = GroupGetByNameForRelay("manual-parent")
	if resolved.ActiveItemID != childGrant2Item.ID {
		t.Fatalf("manual active fallback id = %d, want %d", resolved.ActiveItemID, childGrant2Item.ID)
	}
	changeGrantChannelEnabled(t, ctx, grant3, true)

	// 多层手动子分组: 当前成员沿嵌套链路一路映射到最内层叶子。
	inner := createNestedTestGroup(t, ctx, "manual-inner", model.GroupModeManual, nestedGrantInput(grant3))
	innerItem := findNestedItemByGrant(t, inner, grant3)
	outer := createNestedTestGroup(t, ctx, "manual-outer", model.GroupModeManual,
		nestedGrantInput(grant1), nestedChildInput(inner.ID))
	outerChildItem := findNestedItemByChild(t, outer, inner.ID)
	updateNestedTestGroup(t, ctx, outer.ID, &model.GroupUpdateRequest{ActiveItemID: &outerChildItem.ID})
	top := createNestedTestGroup(t, ctx, "manual-top", model.GroupModeManual, nestedChildInput(outer.ID))
	topChildItem := findNestedItemByChild(t, top, outer.ID)
	updateNestedTestGroup(t, ctx, top.ID, &model.GroupUpdateRequest{ActiveItemID: &topChildItem.ID})
	resolved, _ = GroupGetByNameForRelay("manual-top")
	if resolved.ActiveItemID != innerItem.ID {
		t.Fatalf("nested manual active id = %d, want inner leaf %d", resolved.ActiveItemID, innerItem.ID)
	}

	// 故障转移子分组没有人工当前成员, 映射到其首个可用叶子。
	failoverChild := createNestedTestGroup(t, ctx, "manual-failover-child", model.GroupModeFailover,
		nestedGrantInput(grant2), nestedGrantInput(grant3))
	failoverChildItem := findNestedItemByGrant(t, failoverChild, grant2)
	manualTopFailover := createNestedTestGroup(t, ctx, "manual-top-failover", model.GroupModeManual,
		nestedChildInput(failoverChild.ID))
	topFailoverChildItem := findNestedItemByChild(t, manualTopFailover, failoverChild.ID)
	updateNestedTestGroup(t, ctx, manualTopFailover.ID, &model.GroupUpdateRequest{ActiveItemID: &topFailoverChildItem.ID})
	resolved, _ = GroupGetByNameForRelay("manual-top-failover")
	if resolved.ActiveItemID != failoverChildItem.ID {
		t.Fatalf("manual failover child active id = %d, want first leaf %d", resolved.ActiveItemID, failoverChildItem.ID)
	}

	// 子分组无可用叶子时当前成员归零, 不留下悬空主键。
	deadChild := createNestedTestGroup(t, ctx, "manual-dead-child", model.GroupModeManual, nestedGrantInput(grant2))
	changeGrantChannelEnabled(t, ctx, grant2, false)
	deadTop := createNestedTestGroup(t, ctx, "manual-dead-top", model.GroupModeManual, nestedChildInput(deadChild.ID))
	deadTopChildItem := findNestedItemByChild(t, deadTop, deadChild.ID)
	updateNestedTestGroup(t, ctx, deadTop.ID, &model.GroupUpdateRequest{ActiveItemID: &deadTopChildItem.ID})
	resolved, _ = GroupGetByNameForRelay("manual-dead-top")
	if resolved.ActiveItemID != 0 || len(resolved.Items) != 0 {
		t.Fatalf("unavailable child should resolve to no leaves and active 0: %+v", resolved)
	}
}

func TestNestedGroupValidationAndCycleDetection(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-valid-chan-1", "model-1")
	leaf := createNestedTestGroup(t, ctx, "valid-leaf", model.GroupModeFailover, nestedGrantInput(grant1))

	errCases := []struct {
		name    string
		items   []model.GroupItemInput
		wantErr string
	}{
		{name: "empty_ref", items: []model.GroupItemInput{{}}, wantErr: "must reference a channel grant or a child group"},
		{name: "both_refs", items: []model.GroupItemInput{{ChannelGrantID: grant1, ChildGroupID: leaf.ID}}, wantErr: "not both"},
		{name: "negative_grant", items: []model.GroupItemInput{{ChannelGrantID: -1}}, wantErr: "invalid reference id"},
		{name: "missing_grant", items: []model.GroupItemInput{{ChannelGrantID: 999999}}, wantErr: "channel grant 999999 not found"},
		{name: "missing_child", items: []model.GroupItemInput{{ChildGroupID: 999999}}, wantErr: "child group 999999 not found"},
		{name: "duplicate_grant", items: []model.GroupItemInput{{ChannelGrantID: grant1}, {ChannelGrantID: grant1}}, wantErr: "duplicate channel grant"},
		{name: "duplicate_child", items: []model.GroupItemInput{{ChildGroupID: leaf.ID}, {ChildGroupID: leaf.ID}}, wantErr: "duplicate child group"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := GroupCreate(&model.GroupCreateRequest{
				Name:  "invalid-" + tc.name,
				Mode:  model.GroupModeFailover,
				Items: tc.items,
			}, ctx)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("GroupCreate error = %v, want contains %q", err, tc.wantErr)
			}
		})
	}

	groupA := createNestedTestGroup(t, ctx, "cycle-a", model.GroupModeFailover, nestedGrantInput(grant1))
	groupB := createNestedTestGroup(t, ctx, "cycle-b", model.GroupModeFailover, nestedGrantInput(grant1))
	groupC := createNestedTestGroup(t, ctx, "cycle-c", model.GroupModeFailover, nestedGrantInput(grant1))

	// 自引用拒绝, 原成员保持不变。
	selfItems := []model.GroupItemInput{nestedChildInput(groupA.ID)}
	if _, err := GroupUpdate(groupA.ID, &model.GroupUpdateRequest{Items: &selfItems}, ctx); err == nil || !strings.Contains(err.Error(), "cannot reference itself") {
		t.Fatalf("self reference update error = %v", err)
	}
	gotA, _ := GroupGet(groupA.ID)
	if len(gotA.Items) != 1 || gotA.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("self reference update should rollback: %+v", gotA.Items)
	}

	// A -> B -> C, 再让 C 引用 A 构成环, 拒绝且 C 保持不变。
	itemsA := []model.GroupItemInput{nestedChildInput(groupB.ID)}
	updateNestedTestGroup(t, ctx, groupA.ID, &model.GroupUpdateRequest{Items: &itemsA})
	itemsB := []model.GroupItemInput{nestedChildInput(groupC.ID)}
	updateNestedTestGroup(t, ctx, groupB.ID, &model.GroupUpdateRequest{Items: &itemsB})
	cycleItems := []model.GroupItemInput{nestedChildInput(groupA.ID)}
	if _, err := GroupUpdate(groupC.ID, &model.GroupUpdateRequest{Items: &cycleItems}, ctx); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle update error = %v", err)
	}
	gotC, _ := GroupGet(groupC.ID)
	if len(gotC.Items) != 1 || gotC.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("cycle update should rollback: %+v", gotC.Items)
	}

	// 更新为不存在的子分组同样拒绝。
	missingItems := []model.GroupItemInput{nestedChildInput(999999)}
	if _, err := GroupUpdate(groupC.ID, &model.GroupUpdateRequest{Items: &missingItems}, ctx); err == nil || !strings.Contains(err.Error(), "child group 999999 not found") {
		t.Fatalf("missing child update error = %v", err)
	}

	// 深度上限: 8 层子分组引用允许, 第 9 层拒绝。
	previous := leaf
	for depth := 1; depth <= 8; depth++ {
		name := "depth-group-" + string(rune('0'+depth))
		group := createNestedTestGroup(t, ctx, name, model.GroupModeFailover, nestedChildInput(previous.ID))
		previous = group
	}
	tooDeepItems := []model.GroupItemInput{nestedChildInput(previous.ID)}
	if _, err := GroupCreate(&model.GroupCreateRequest{
		Name:  "depth-group-9",
		Mode:  model.GroupModeFailover,
		Items: tooDeepItems,
	}, ctx); err == nil || !strings.Contains(err.Error(), "nesting depth exceeds limit") {
		t.Fatalf("depth limit create error = %v", err)
	}
}

func TestGroupDelCleansChildReferences(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-del-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "nested-del-chan-2", "model-2")

	leaf := createNestedTestGroup(t, ctx, "del-leaf", model.GroupModeFailover, nestedGrantInput(grant2))
	parent := createNestedTestGroup(t, ctx, "del-parent", model.GroupModeFailover,
		nestedGrantInput(grant1), nestedChildInput(leaf.ID))
	childItem := findNestedItemByChild(t, parent, leaf.ID)

	if err := GroupDel(leaf.ID, ctx); err != nil {
		t.Fatalf("GroupDel(leaf) failed: %v", err)
	}
	gotParent, err := GroupGet(parent.ID)
	if err != nil {
		t.Fatalf("GroupGet(parent) failed: %v", err)
	}
	if len(gotParent.Items) != 1 || gotParent.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("parent should drop deleted child item: %+v", gotParent.Items)
	}
	var childRefCount int64
	if err := dbpkg.GetDB().Model(&model.GroupItem{}).Where("id = ?", childItem.ID).Count(&childRefCount).Error; err != nil {
		t.Fatalf("count child item failed: %v", err)
	}
	if childRefCount != 0 {
		t.Fatalf("deleted child reference row still present")
	}
	var leafItemCount int64
	if err := dbpkg.GetDB().Model(&model.GroupItem{}).Where("group_id = ?", leaf.ID).Count(&leafItemCount).Error; err != nil {
		t.Fatalf("count leaf items failed: %v", err)
	}
	if leafItemCount != 0 {
		t.Fatalf("deleted group items still present: %d", leafItemCount)
	}
	if _, err := GroupGetByName("del-leaf"); err == nil {
		t.Fatalf("deleted group name should be removed from index")
	}
	resolved, _ := GroupGetByNameForRelay("del-parent")
	if len(resolved.Items) != 1 || resolved.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("resolver should reflect deleted child cleanup: %+v", resolved.Items)
	}

	// 手动当前成员指向被删除子分组项时, 数据库与缓存都清空。
	manualLeaf := createNestedTestGroup(t, ctx, "del-manual-leaf", model.GroupModeManual, nestedGrantInput(grant2))
	manualParent := createNestedTestGroup(t, ctx, "del-manual-parent", model.GroupModeManual,
		nestedGrantInput(grant1), nestedChildInput(manualLeaf.ID))
	manualChildItem := findNestedItemByChild(t, manualParent, manualLeaf.ID)
	updateNestedTestGroup(t, ctx, manualParent.ID, &model.GroupUpdateRequest{ActiveItemID: &manualChildItem.ID})
	if err := GroupDel(manualLeaf.ID, ctx); err != nil {
		t.Fatalf("GroupDel(manualLeaf) failed: %v", err)
	}
	gotManual, _ := GroupGet(manualParent.ID)
	if gotManual.ActiveItemID != 0 || len(gotManual.Items) != 1 || gotManual.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("manual parent active/item not cleaned: %+v", gotManual)
	}
	var stored model.Group
	if err := dbpkg.GetDB().First(&stored, manualParent.ID).Error; err != nil {
		t.Fatalf("load manual parent failed: %v", err)
	}
	if stored.ActiveItemID != 0 {
		t.Fatalf("stored active_item_id = %d, want 0", stored.ActiveItemID)
	}

	// 多层引用: 删除中间子分组后, 上层仅移除指向它的成员, 其余成员保留。
	inner := createNestedTestGroup(t, ctx, "del-inner", model.GroupModeFailover, nestedGrantInput(grant1))
	middle := createNestedTestGroup(t, ctx, "del-middle", model.GroupModeFailover, nestedChildInput(inner.ID))
	outer := createNestedTestGroup(t, ctx, "del-outer", model.GroupModeFailover, nestedChildInput(middle.ID))
	if err := GroupDel(inner.ID, ctx); err != nil {
		t.Fatalf("GroupDel(inner) failed: %v", err)
	}
	gotMiddle, _ := GroupGet(middle.ID)
	if len(gotMiddle.Items) != 0 {
		t.Fatalf("middle should drop deleted inner item: %+v", gotMiddle.Items)
	}
	gotOuter, _ := GroupGet(outer.ID)
	if len(gotOuter.Items) != 1 || gotOuter.Items[0].ChildGroupID == nil || *gotOuter.Items[0].ChildGroupID != middle.ID {
		t.Fatalf("outer should keep reference to middle: %+v", gotOuter.Items)
	}
	if gotOuter.Items[0].Available {
		t.Fatalf("outer child should become unavailable when middle has no leaves: %+v", gotOuter.Items[0])
	}
}

func TestNestedGroupUpdateClearsInvalidActiveItem(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-active-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "nested-active-chan-2", "model-2")
	leaf := createNestedTestGroup(t, ctx, "active-leaf", model.GroupModeManual, nestedGrantInput(grant2))
	parent := createNestedTestGroup(t, ctx, "active-parent", model.GroupModeManual,
		nestedGrantInput(grant1), nestedChildInput(leaf.ID))
	childItem := findNestedItemByChild(t, parent, leaf.ID)
	updateNestedTestGroup(t, ctx, parent.ID, &model.GroupUpdateRequest{ActiveItemID: &childItem.ID})

	// 删除子分组成员后, 当前成员自动清空。
	onlyGrant := []model.GroupItemInput{nestedGrantInput(grant1)}
	updated := updateNestedTestGroup(t, ctx, parent.ID, &model.GroupUpdateRequest{Items: &onlyGrant})
	if updated.ActiveItemID != 0 || len(updated.Items) != 1 {
		t.Fatalf("active item should be cleared after child item removed: %+v", updated)
	}
	var stored model.Group
	if err := dbpkg.GetDB().First(&stored, parent.ID).Error; err != nil {
		t.Fatalf("load parent failed: %v", err)
	}
	if stored.ActiveItemID != 0 {
		t.Fatalf("stored active_item_id = %d, want 0", stored.ActiveItemID)
	}

	// 显式提交不存在的当前成员主键仍报错。
	invalidActive := 999999
	if _, err := GroupUpdate(parent.ID, &model.GroupUpdateRequest{ActiveItemID: &invalidActive}, ctx); err == nil || !strings.Contains(err.Error(), "group item not found") {
		t.Fatalf("invalid active item update error = %v", err)
	}
}

func TestNestedGroupAutoGroupSkipsChildItems(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "nested-auto-chan-1", "model-1")
	child := createNestedTestGroup(t, ctx, "nested-auto-child", model.GroupModeFailover, nestedGrantInput(grant1))
	parent := createNestedTestGroup(t, ctx, "nested-auto-parent", model.GroupModeFailover, nestedChildInput(child.ID))

	channel := createChannelForAutoGroupTest(t, ctx, "nested-auto-append", []string{"nested-auto-parent"}, model.AutoGroupTypeNone)
	ChannelAutoGroupWithMode(channel, model.AutoGroupTypeExact, ctx)

	gotParent, err := GroupGet(parent.ID)
	if err != nil {
		t.Fatalf("GroupGet failed: %v", err)
	}
	if len(gotParent.Items) != 2 {
		t.Fatalf("auto group should append one grant after child item: %+v", gotParent.Items)
	}
	if gotParent.Items[0].ChildGroupID == nil || *gotParent.Items[0].ChildGroupID != child.ID || gotParent.Items[0].Priority != 1 {
		t.Fatalf("child item changed by auto group: %+v", gotParent.Items[0])
	}
	if gotParent.Items[1].ChildGroupID != nil || gotParent.Items[1].ChannelGrantID == 0 || gotParent.Items[1].Priority != 2 {
		t.Fatalf("auto group appended item mismatch: %+v", gotParent.Items[1])
	}
}

func TestNestedGroupReadGuardsLegacyCycle(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	groupX := createNestedTestGroup(t, ctx, "legacy-cycle-x", model.GroupModeFailover)
	groupY := createNestedTestGroup(t, ctx, "legacy-cycle-y", model.GroupModeFailover, nestedChildInput(groupX.ID))

	// 绕过写入校验直接构造 X -> Y -> X 的历史脏数据, 读取与运行期展开仍须正常返回。
	childYID := groupY.ID
	if err := dbpkg.GetDB().Create(&model.GroupItem{
		GroupID:      groupX.ID,
		ChildGroupID: &childYID,
		Priority:     1,
	}).Error; err != nil {
		t.Fatalf("create legacy cyclic item failed: %v", err)
	}
	if err := groupRefreshCache(ctx); err != nil {
		t.Fatalf("groupRefreshCache failed: %v", err)
	}

	gotX, err := GroupGet(groupX.ID)
	if err != nil {
		t.Fatalf("GroupGet(X) failed: %v", err)
	}
	if len(gotX.Items) != 1 || gotX.Items[0].Available || gotX.Items[0].ChildGroupName != "legacy-cycle-y" {
		t.Fatalf("cyclic child should be listed unavailable: %+v", gotX.Items)
	}
	gotY, err := GroupGet(groupY.ID)
	if err != nil {
		t.Fatalf("GroupGet(Y) failed: %v", err)
	}
	if len(gotY.Items) != 1 || gotY.Items[0].Available {
		t.Fatalf("cyclic child Y should be unavailable: %+v", gotY.Items)
	}
	resolved, err := GroupGetByNameForRelay("legacy-cycle-x")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay failed: %v", err)
	}
	if len(resolved.Items) != 0 {
		t.Fatalf("cyclic legacy data should resolve to no leaves: %+v", resolved.Items)
	}
}

func TestChannelGrantRemovalCleansGroupItems(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	channel := createChannelForAutoGroupTest(t, ctx, "nested-cleanup-chan", []string{"m1", "m2"}, model.AutoGroupTypeNone)
	grants := make(map[string]int)
	for _, grant := range channelGrantCache.GetAll() {
		channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
		if ok && channelModel.ChannelID == channel.ID {
			grants[channelModel.Name] = grant.ID
		}
	}
	if grants["m1"] == 0 || grants["m2"] == 0 {
		t.Fatalf("expected grants for both models: %+v", grants)
	}

	group := createNestedTestGroup(t, ctx, "nested-cleanup-group", model.GroupModeManual,
		nestedGrantInput(grants["m1"]), nestedGrantInput(grants["m2"]))
	activeItem := findNestedItemByGrant(t, group, grants["m1"])
	updateNestedTestGroup(t, ctx, group.ID, &model.GroupUpdateRequest{ActiveItemID: &activeItem.ID})

	detail, err := ChannelDetailGet(channel.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet failed: %v", err)
	}
	keptModels := make([]string, 0, 1)
	for _, name := range detail.Models {
		if name != "m1" {
			keptModels = append(keptModels, name)
		}
	}
	detail.Models = keptModels
	keptGrants := make([]model.ChannelGrantConfig, 0, len(detail.Grants))
	for _, grant := range detail.Grants {
		if grant.ModelName != "m1" {
			keptGrants = append(keptGrants, grant)
		}
	}
	detail.Grants = keptGrants
	if _, err := ChannelUpdate(&detail, ctx); err != nil {
		t.Fatalf("ChannelUpdate removing model failed: %v", err)
	}

	got, err := GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet failed: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].ChannelGrantID != grants["m2"] || got.ActiveItemID != 0 {
		t.Fatalf("removed grant item/active not cleaned: %+v", got)
	}

	// 直接删除授权(保留模型)同样清理分组成员。
	detail, err = ChannelDetailGet(channel.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet second failed: %v", err)
	}
	detail.Grants = nil
	detail.Models = []string{"m2"}
	if _, err := ChannelUpdate(&detail, ctx); err != nil {
		t.Fatalf("ChannelUpdate removing grant failed: %v", err)
	}
	got, err = GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet second failed: %v", err)
	}
	if len(got.Items) != 0 {
		t.Fatalf("removed grant item not cleaned: %+v", got.Items)
	}
}
