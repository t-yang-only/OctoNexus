package relay

import (
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func testCapacityGroup(id int, mode model.GroupMode, itemIDs ...int) model.Group {
	items := make([]model.GroupItem, len(itemIDs))
	for i, itemID := range itemIDs {
		items[i] = model.GroupItem{ID: itemID, GroupID: id, ChannelGrantID: itemID, Priority: i + 1}
	}
	return model.Group{ID: id, Name: "capacity-route-test", Mode: mode, Items: items}
}

func TestPickGroupItemWithCapacityModes(t *testing.T) {
	t.Run("failover overflow and priority restore", func(t *testing.T) {
		group := testCapacityGroup(nextRouteTestGroupID(), model.GroupModeFailover, 1101, 1102)
		t.Cleanup(func() { ResetRouteState(group.ID) })
		targets := map[int]keyCapacityTarget{
			1101: {keyID: 21001, limit: 1},
			1102: {keyID: 21002, limit: 1},
		}
		item1, slot1, blocked := pickGroupItemWithCapacity(group, targets, nil)
		if item1.ID != 1101 || slot1 == nil || blocked {
			t.Fatalf("first pick = (%d,%v,%v), want item 1101 acquired", item1.ID, slot1, blocked)
		}
		item2, slot2, blocked := pickGroupItemWithCapacity(group, targets, nil)
		if item2.ID != 1102 || slot2 == nil || blocked {
			t.Fatalf("overflow pick = (%d,%v,%v), want item 1102 acquired", item2.ID, slot2, blocked)
		}
		if state := RouteStateOf(group); len(state.Cooldowns) != 0 {
			t.Fatalf("busy skip created cooldowns: %+v", state.Cooldowns)
		}
		if item, slot, blocked := pickGroupItemWithCapacity(group, targets, nil); item.ID != 0 || slot != nil || !blocked {
			t.Fatalf("all saturated pick = (%d,%v,%v), want zero nil true", item.ID, slot, blocked)
		}
		slot1.Release()
		item3, slot3, blocked := pickGroupItemWithCapacity(group, targets, nil)
		if item3.ID != 1101 || slot3 == nil || blocked {
			t.Fatalf("priority restore pick = (%d,%v,%v), want item 1101 acquired", item3.ID, slot3, blocked)
		}
		slot2.Release()
		slot3.Release()
		if keyConcurrency.Active(21001) != 0 || keyConcurrency.Active(21002) != 0 {
			t.Fatalf("failover slots leaked: %d/%d", keyConcurrency.Active(21001), keyConcurrency.Active(21002))
		}
	})

	t.Run("load balance skips saturated and advances cursor", func(t *testing.T) {
		group := testCapacityGroup(nextRouteTestGroupID(), model.GroupModeLoadBalance, 1201, 1202)
		t.Cleanup(func() { ResetRouteState(group.ID) })
		targets := map[int]keyCapacityTarget{
			1201: {keyID: 21011, limit: 1},
			1202: {keyID: 21012, limit: 1},
		}
		item1, slot1, _ := pickGroupItemWithCapacity(group, targets, nil)
		if item1.ID != 1201 || slot1 == nil {
			t.Fatalf("first load balance pick = %d", item1.ID)
		}
		item2, slot2, _ := pickGroupItemWithCapacity(group, targets, nil)
		if item2.ID != 1202 || slot2 == nil {
			t.Fatalf("overflow load balance pick = %d, want 1202", item2.ID)
		}
		if item, slot, blocked := pickGroupItemWithCapacity(group, targets, nil); item.ID != 0 || slot != nil || !blocked {
			t.Fatalf("all saturated load balance pick = (%d,%v,%v), want zero nil true", item.ID, slot, blocked)
		}
		slot1.Release()
		item3, slot3, _ := pickGroupItemWithCapacity(group, targets, nil)
		if item3.ID != 1201 || slot3 == nil {
			t.Fatalf("load balance pick after release = %d, want 1201", item3.ID)
		}
		slot2.Release()
		slot3.Release()
		if state := RouteStateOf(group); len(state.Cooldowns) != 0 {
			t.Fatalf("load balance busy skip created cooldowns: %+v", state.Cooldowns)
		}
	})

	t.Run("manual active overflow and wait", func(t *testing.T) {
		group := testCapacityGroup(nextRouteTestGroupID(), model.GroupModeManual, 1301, 1302)
		group.ActiveItemID = 1301
		t.Cleanup(func() { ResetRouteState(group.ID) })
		targets := map[int]keyCapacityTarget{
			1301: {keyID: 21021, limit: 1},
			1302: {keyID: 21022, limit: 1},
		}
		item1, slot1, _ := pickGroupItemWithCapacity(group, targets, nil)
		if item1.ID != 1301 || slot1 == nil {
			t.Fatalf("manual active pick = %d, want 1301", item1.ID)
		}
		item2, slot2, _ := pickGroupItemWithCapacity(group, targets, nil)
		if item2.ID != 1302 || slot2 == nil {
			t.Fatalf("manual overflow pick = %d, want 1302", item2.ID)
		}
		if item, slot, blocked := pickGroupItemWithCapacity(group, targets, nil); item.ID != 0 || slot != nil || !blocked {
			t.Fatalf("manual all saturated pick = (%d,%v,%v), want zero nil true", item.ID, slot, blocked)
		}
		if state := RouteStateOf(group); state.CurrentItemID != 1301 || len(state.Cooldowns) != 0 {
			t.Fatalf("manual route state = %+v, want active 1301 without cooldowns", state)
		}
		slot1.Release()
		item3, slot3, _ := pickGroupItemWithCapacity(group, targets, nil)
		if item3.ID != 1301 || slot3 == nil {
			t.Fatalf("manual pick after release = %d, want active 1301", item3.ID)
		}
		slot2.Release()
		slot3.Release()
	})
}

func TestPickGroupItemWithCapacityRespectsCooldownProbeAndAffinity(t *testing.T) {
	t.Run("cooldown and affinity preserved when current saturated", func(t *testing.T) {
		group := testCapacityGroup(nextRouteTestGroupID(), model.GroupModeFailover, 1401, 1402)
		t.Cleanup(func() { ResetRouteState(group.ID) })
		targets := map[int]keyCapacityTarget{
			1401: {keyID: 21031, limit: 1},
			1402: {keyID: 21032, limit: 1},
		}
		policy := model.DefaultGroupRelayConfig()
		policy.MemberMaxAttempts = 1
		policy.MemberCooldownSeconds = 60
		policy.MemberAffinitySeconds = 300

		// 先选路一次建立路由状态, 再模拟 1401 达到尝试上限进入冷却。
		if _, initSlot, _ := pickGroupItemWithCapacity(group, targets, nil); initSlot == nil {
			t.Fatalf("initial pick should acquire slot")
		} else {
			initSlot.Release()
		}
		if !recordRouteFailure(group, 1401, 1, policy) {
			t.Fatalf("1401 should enter cooldown")
		}
		item, slot, blocked := pickGroupItemWithCapacity(group, targets, nil)
		if item.ID != 1402 || slot == nil || blocked {
			t.Fatalf("pick with 1401 cooling = (%d,%v,%v), want 1402", item.ID, slot, blocked)
		}
		recordRouteSuccess(group, 1402, policy)
		state := RouteStateOf(group)
		if state.CurrentItemID != 1402 || state.AffinityUntil <= time.Now().UnixMilli() {
			t.Fatalf("affinity not established on 1402: %+v", state)
		}
		// 当前亲和成员 1402 仍持有唯一槽: 另一个请求应被阻塞而非冷却或解除亲和。
		if next, nextSlot, blocked := pickGroupItemWithCapacity(group, targets, nil); next.ID != 0 || nextSlot != nil || !blocked {
			t.Fatalf("saturated affinity pick = (%d,%v,%v), want zero nil true", next.ID, nextSlot, blocked)
		}
		after := RouteStateOf(group)
		if after.CurrentItemID != 1402 || after.AffinityUntil == 0 {
			t.Fatalf("busy skip changed affinity state: %+v", after)
		}
		if _, cooling := after.Cooldowns[1401]; !cooling {
			t.Fatalf("1401 cooldown should be preserved: %+v", after.Cooldowns)
		}
		if _, cooling := after.Cooldowns[1402]; cooling {
			t.Fatalf("busy skip must not cool 1402: %+v", after.Cooldowns)
		}
		slot.Release()
	})

	t.Run("saturated probe candidate does not occupy probe", func(t *testing.T) {
		group := testCapacityGroup(nextRouteTestGroupID(), model.GroupModeFailover, 1501, 1502)
		t.Cleanup(func() { ResetRouteState(group.ID) })
		targets := map[int]keyCapacityTarget{
			1501: {keyID: 21041, limit: 1},
			1502: {keyID: 21042, limit: 1},
		}
		policy := model.DefaultGroupRelayConfig()
		policy.MemberMaxAttempts = 1
		policy.MemberCooldownSeconds = 60

		if _, initSlot, _ := pickGroupItemWithCapacity(group, targets, nil); initSlot == nil {
			t.Fatalf("initial pick should acquire slot")
		} else {
			initSlot.Release()
		}
		if !recordRouteFailure(group, 1501, 1, policy) {
			t.Fatalf("1501 should enter cooldown")
		}
		// 把 1501 的冷却改为已到期, 并让它处于并发饱和状态。
		routeMu.Lock()
		routes[group.ID].Cooldowns[1501] = time.Now().Add(-time.Second).UnixMilli()
		routeMu.Unlock()
		held := acquireKeyConcurrencySlot(21041, 1)
		if held == nil {
			t.Fatalf("hold 1501 slot failed")
		}
		item, slot, blocked := pickGroupItemWithCapacity(group, targets, nil)
		if item.ID != 1502 || slot == nil || blocked {
			t.Fatalf("pick with saturated probe candidate = (%d,%v,%v), want 1502", item.ID, slot, blocked)
		}
		state := RouteStateOf(group)
		if state.ProbeItemID != 0 {
			t.Fatalf("saturated probe candidate claimed probe: %+v", state)
		}
		if _, cooling := state.Cooldowns[1501]; !cooling {
			t.Fatalf("1501 cooldown should remain until a probe succeeds: %+v", state.Cooldowns)
		}
		held.Release()
		slot.Release()
	})
}
