package op

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func roundtripBackupDump(t *testing.T, dump *model.DBDump) *model.DBDump {
	t.Helper()
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal dump failed: %v", err)
	}
	if !strings.Contains(string(raw), `"child_group_id"`) {
		t.Fatalf("exported dump JSON missing child_group_id: %s", string(raw))
	}
	var payload model.DBDump
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal dump failed: %v", err)
	}
	return &payload
}

func TestDBExportImportV6NestedGroupRoundtrip(t *testing.T) {
	ctx := setupBackupTestDB(t)
	grant1 := nestedTestGrant(t, ctx, "backup-nested-chan-1", "model-1")
	grant2 := nestedTestGrant(t, ctx, "backup-nested-chan-2", "model-2")
	grant3 := nestedTestGrant(t, ctx, "backup-nested-chan-3", "model-3")

	groupC := createNestedTestGroup(t, ctx, "backup-child", model.GroupModeFailover, nestedGrantInput(grant3))
	groupB := createNestedTestGroup(t, ctx, "backup-mid", model.GroupModeFailover,
		nestedGrantInput(grant2), nestedChildInput(groupC.ID))
	groupA := createNestedTestGroup(t, ctx, "backup-parent", model.GroupModeFailover,
		nestedGrantInput(grant1), nestedChildInput(groupB.ID))
	groupM := createNestedTestGroup(t, ctx, "backup-manual", model.GroupModeManual, nestedChildInput(groupB.ID))
	manualChildItem := findNestedItemByChild(t, groupM, groupB.ID)
	updateNestedTestGroup(t, ctx, groupM.ID, &model.GroupUpdateRequest{ActiveItemID: &manualChildItem.ID})

	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
	if err != nil {
		t.Fatalf("DBExportAllWithOptions failed: %v", err)
	}
	if dump.Version != 6 {
		t.Fatalf("dump version = %d, want 6", dump.Version)
	}
	if len(dump.Groups) != 4 || len(dump.GroupItems) != 6 {
		t.Fatalf("nested export counts groups=%d items=%d, want 4/6", len(dump.Groups), len(dump.GroupItems))
	}
	var exportedParentChildItem, exportedMidChildItem *model.GroupItem
	for i := range dump.GroupItems {
		item := &dump.GroupItems[i]
		if item.GroupID == groupA.ID && item.ChildGroupID != nil && *item.ChildGroupID == groupB.ID {
			exportedParentChildItem = item
		}
		if item.GroupID == groupB.ID && item.ChildGroupID != nil && *item.ChildGroupID == groupC.ID {
			exportedMidChildItem = item
		}
	}
	if exportedParentChildItem == nil || exportedMidChildItem == nil {
		t.Fatalf("exported nested child items missing: parent=%+v mid=%+v", exportedParentChildItem, exportedMidChildItem)
	}
	if exportedParentChildItem.ChannelGrantID != 0 || exportedParentChildItem.Priority != 2 {
		t.Fatalf("exported child item fields mismatch: %+v", exportedParentChildItem)
	}
	parentChildItemID := exportedParentChildItem.ID

	payload := roundtripBackupDump(t, dump)

	// 切换到全新数据库, 验证嵌套结构与主键完整恢复。
	openFreshBackupTestDB(t)
	res, err := DBImportIncremental(ctx, payload)
	if err != nil {
		t.Fatalf("DBImportIncremental failed: %v", err)
	}
	if res.RowsAffected["groups"] != 4 || res.RowsAffected["group_items"] != 6 {
		t.Fatalf("import affected groups=%d items=%d, want 4/6", res.RowsAffected["groups"], res.RowsAffected["group_items"])
	}
	if err := channelRefreshCache(ctx); err != nil {
		t.Fatalf("channelRefreshCache failed: %v", err)
	}
	if err := groupRefreshCache(ctx); err != nil {
		t.Fatalf("groupRefreshCache failed: %v", err)
	}

	gotA, err := GroupGet(groupA.ID)
	if err != nil {
		t.Fatalf("GroupGet(parent) failed: %v", err)
	}
	if len(gotA.Items) != 2 || gotA.Items[0].ChannelGrantID != grant1 {
		t.Fatalf("restored parent direct item mismatch: %+v", gotA.Items)
	}
	restoredChildItem := gotA.Items[1]
	if restoredChildItem.ChildGroupID == nil || *restoredChildItem.ChildGroupID != groupB.ID ||
		restoredChildItem.ChildGroupName != "backup-mid" || !restoredChildItem.Available ||
		restoredChildItem.ChannelGrantID != 0 {
		t.Fatalf("restored parent child item mismatch: %+v", restoredChildItem)
	}
	gotB, err := GroupGet(groupB.ID)
	if err != nil {
		t.Fatalf("GroupGet(mid) failed: %v", err)
	}
	if len(gotB.Items) != 2 || gotB.Items[1].ChildGroupID == nil || *gotB.Items[1].ChildGroupID != groupC.ID ||
		gotB.Items[1].ChildGroupName != "backup-child" || !gotB.Items[1].Available {
		t.Fatalf("restored mid child item mismatch: %+v", gotB.Items)
	}

	resolved, err := GroupGetByNameForRelay("backup-parent")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay failed: %v", err)
	}
	if len(resolved.Items) != 3 || resolved.Items[0].ChannelGrantID != grant1 ||
		resolved.Items[1].ChannelGrantID != grant2 || resolved.Items[2].ChannelGrantID != grant3 {
		t.Fatalf("restored nested resolver order mismatch: %+v", resolved.Items)
	}

	// 手动分组当前成员指向子分组项; 恢复后仍指向该子分组项, 运行期映射到子分组首个叶子。
	var restoredManual model.Group
	if err := dbpkg.GetDB().First(&restoredManual, groupM.ID).Error; err != nil {
		t.Fatalf("load restored manual group failed: %v", err)
	}
	if restoredManual.ActiveItemID != manualChildItem.ID {
		t.Fatalf("restored manual active item id = %d, want %d", restoredManual.ActiveItemID, manualChildItem.ID)
	}
	resolvedManual, err := GroupGetByNameForRelay("backup-manual")
	if err != nil {
		t.Fatalf("GroupGetByNameForRelay manual failed: %v", err)
	}
	expectedActive := findNestedItemByGrant(t, gotB, grant2).ID
	if resolvedManual.ActiveItemID != expectedActive {
		t.Fatalf("restored manual runtime active id = %d, want %d", resolvedManual.ActiveItemID, expectedActive)
	}

	var storedChildItem model.GroupItem
	if err := dbpkg.GetDB().First(&storedChildItem, parentChildItemID).Error; err != nil {
		t.Fatalf("load restored child item failed: %v", err)
	}
	if storedChildItem.ChildGroupID == nil || *storedChildItem.ChildGroupID != groupB.ID || storedChildItem.ChannelGrantID != 0 {
		t.Fatalf("stored child_group_id mismatch: %+v", storedChildItem)
	}
}

func TestDBImportNestedGroupRemapOnConflicts(t *testing.T) {
	t.Run("occupied_ids_and_item_ids", func(t *testing.T) {
		ctx := setupBackupTestDB(t)
		sourceGrant := nestedTestGrant(t, ctx, "remap-source-chan", "remap-model")
		sourceChild := createNestedTestGroup(t, ctx, "remap-child", model.GroupModeManual, nestedGrantInput(sourceGrant))
		sourceDirectItem := findNestedItemByGrant(t, sourceChild, sourceGrant)
		updateNestedTestGroup(t, ctx, sourceChild.ID, &model.GroupUpdateRequest{ActiveItemID: &sourceDirectItem.ID})
		sourceParent := createNestedTestGroup(t, ctx, "remap-parent", model.GroupModeFailover, nestedChildInput(sourceChild.ID))
		_ = sourceParent
		dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
		if err != nil {
			t.Fatalf("export failed: %v", err)
		}
		payload := roundtripBackupDump(t, dump)

		openFreshBackupTestDB(t)
		conn := dbpkg.GetDB()
		// 目标库占用源分组主键与源成员主键, 验证分组, 子分组引用与成员主键全部重映射。
		mustCreateBackupRow(t, &model.Group{ID: sourceChild.ID, Name: "occupied-child-id", Mode: model.GroupModeManual})
		mustCreateBackupRow(t, &model.Group{ID: sourceParent.ID, Name: "occupied-parent-id", Mode: model.GroupModeManual})
		mustCreateBackupRow(t, &model.GroupItem{ID: sourceDirectItem.ID, GroupID: sourceChild.ID, ChannelGrantID: 777, Priority: 1})

		res, err := DBImportIncremental(ctx, payload)
		if err != nil {
			t.Fatalf("import failed: %v", err)
		}
		if res.RowsAffected["groups"] != 2 || res.RowsAffected["group_items"] != 2 {
			t.Fatalf("import affected groups=%d items=%d, want 2/2", res.RowsAffected["groups"], res.RowsAffected["group_items"])
		}

		var importedChild, importedParent model.Group
		if err := conn.Where("name = ?", "remap-child").First(&importedChild).Error; err != nil {
			t.Fatalf("load imported child failed: %v", err)
		}
		if err := conn.Where("name = ?", "remap-parent").First(&importedParent).Error; err != nil {
			t.Fatalf("load imported parent failed: %v", err)
		}
		if importedChild.ID == sourceChild.ID || importedParent.ID == sourceParent.ID {
			t.Fatalf("conflicting group ids should be remapped: child=%d parent=%d", importedChild.ID, importedParent.ID)
		}

		var childItems []model.GroupItem
		if err := conn.Where("group_id = ?", importedChild.ID).Find(&childItems).Error; err != nil {
			t.Fatalf("load imported child items failed: %v", err)
		}
		if len(childItems) != 1 || childItems[0].ChannelGrantID != sourceGrant || childItems[0].ChildGroupID != nil {
			t.Fatalf("imported child direct item mismatch: %+v", childItems)
		}
		if importedChild.ActiveItemID != childItems[0].ID {
			t.Fatalf("imported child active_item_id = %d, want remapped item %d", importedChild.ActiveItemID, childItems[0].ID)
		}

		var parentItems []model.GroupItem
		if err := conn.Where("group_id = ?", importedParent.ID).Find(&parentItems).Error; err != nil {
			t.Fatalf("load imported parent items failed: %v", err)
		}
		if len(parentItems) != 1 || parentItems[0].ChildGroupID == nil ||
			*parentItems[0].ChildGroupID != importedChild.ID || parentItems[0].ChannelGrantID != 0 {
			t.Fatalf("imported parent child ref mismatch: %+v (child=%d)", parentItems, importedChild.ID)
		}

		if err := channelRefreshCache(ctx); err != nil {
			t.Fatalf("channelRefreshCache failed: %v", err)
		}
		if err := groupRefreshCache(ctx); err != nil {
			t.Fatalf("groupRefreshCache failed: %v", err)
		}
		resolved, err := GroupGetByNameForRelay("remap-parent")
		if err != nil {
			t.Fatalf("GroupGetByNameForRelay failed: %v", err)
		}
		if len(resolved.Items) != 1 || resolved.Items[0].ChannelGrantID != sourceGrant {
			t.Fatalf("remapped nested resolver mismatch: %+v", resolved.Items)
		}
	})

	t.Run("name_conflict_reuses_existing_group", func(t *testing.T) {
		ctx := setupBackupTestDB(t)
		sourceGrant := nestedTestGrant(t, ctx, "conflict-src-chan", "src-model")
		sourceChild := createNestedTestGroup(t, ctx, "conflict-child", model.GroupModeFailover, nestedGrantInput(sourceGrant))
		sourceParent := createNestedTestGroup(t, ctx, "conflict-parent", model.GroupModeFailover, nestedChildInput(sourceChild.ID))
		dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
		if err != nil {
			t.Fatalf("export failed: %v", err)
		}
		payload := roundtripBackupDump(t, dump)

		openFreshBackupTestDB(t)
		targetCtx := context.Background()
		targetGrant := nestedTestGrant(t, targetCtx, "conflict-target-chan", "target-model")
		// 先建一个占位分组, 使目标库中同名子分组的主键与源库不同。
		createNestedTestGroup(t, targetCtx, "conflict-dummy", model.GroupModeFailover)
		existingChild := createNestedTestGroup(t, targetCtx, "conflict-child", model.GroupModeFailover, nestedGrantInput(targetGrant))
		if existingChild.ID == sourceChild.ID {
			t.Fatalf("test setup expected existing child id %d to differ from source child id %d", existingChild.ID, sourceChild.ID)
		}

		res, err := DBImportIncremental(targetCtx, payload)
		if err != nil {
			t.Fatalf("import failed: %v", err)
		}
		// 同名子分组跳过导入(连同其成员), 仅导入新父分组与父分组下的子分组引用成员。
		if res.RowsAffected["groups"] != 1 || res.RowsAffected["group_items"] != 1 {
			t.Fatalf("import affected groups=%d items=%d, want 1/1", res.RowsAffected["groups"], res.RowsAffected["group_items"])
		}

		conn := dbpkg.GetDB()
		var existingChildRows []model.GroupItem
		if err := conn.Where("group_id = ?", existingChild.ID).Find(&existingChildRows).Error; err != nil {
			t.Fatalf("load existing child items failed: %v", err)
		}
		if len(existingChildRows) != 1 || existingChildRows[0].ChannelGrantID != targetGrant {
			t.Fatalf("existing child items should be preserved untouched: %+v", existingChildRows)
		}

		var importedParent model.Group
		if err := conn.Where("name = ?", "conflict-parent").First(&importedParent).Error; err != nil {
			t.Fatalf("load imported parent failed: %v", err)
		}
		if importedParent.ID == sourceParent.ID {
			t.Fatalf("parent id conflict should allocate a new id, got %d", importedParent.ID)
		}
		var parentItems []model.GroupItem
		if err := conn.Where("group_id = ?", importedParent.ID).Find(&parentItems).Error; err != nil {
			t.Fatalf("load imported parent items failed: %v", err)
		}
		if len(parentItems) != 1 || parentItems[0].ChildGroupID == nil || *parentItems[0].ChildGroupID != existingChild.ID {
			t.Fatalf("parent child ref should map old %d to existing %d: %+v", sourceChild.ID, existingChild.ID, parentItems)
		}

		if err := channelRefreshCache(targetCtx); err != nil {
			t.Fatalf("channelRefreshCache failed: %v", err)
		}
		if err := groupRefreshCache(targetCtx); err != nil {
			t.Fatalf("groupRefreshCache failed: %v", err)
		}
		resolved, err := GroupGetByNameForRelay("conflict-parent")
		if err != nil {
			t.Fatalf("GroupGetByNameForRelay failed: %v", err)
		}
		if len(resolved.Items) != 1 || resolved.Items[0].ChannelGrantID != targetGrant {
			t.Fatalf("resolver should use existing child group's leaves: %+v", resolved.Items)
		}
		gotParent, err := GroupGet(importedParent.ID)
		if err != nil {
			t.Fatalf("GroupGet imported parent failed: %v", err)
		}
		if len(gotParent.Items) != 1 || gotParent.Items[0].ChildGroupName != "conflict-child" || !gotParent.Items[0].Available {
			t.Fatalf("imported parent snapshot mismatch: %+v", gotParent.Items)
		}
	})
}
