package relay

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

var routeTestGroupSeq atomic.Int64

func nextRouteTestGroupID() int {
	return 900000 + int(routeTestGroupSeq.Add(1))
}

func newRouteTestGroup(id int, mode model.GroupMode, itemIDs ...int) model.Group {
	items := make([]model.GroupItem, len(itemIDs))
	for i, itemID := range itemIDs {
		items[i] = model.GroupItem{ID: itemID, GroupID: id, ChannelGrantID: itemID, Priority: i + 1}
	}
	return model.Group{ID: id, Name: fmt.Sprintf("route-test-%d", id), Mode: mode, Items: items}
}

func relayIntPtr(value int) *int { return &value }

func TestPickGroupItemLoadBalanceRoundRobinDeterministic(t *testing.T) {
	id := nextRouteTestGroupID()
	t.Cleanup(func() { ResetRouteState(id) })
	group := newRouteTestGroup(id, model.GroupModeLoadBalance, 101, 102, 103)
	policy := model.DefaultGroupRelayConfig()

	want := []int{101, 102, 103, 101, 102, 103}
	for i, wantID := range want {
		item := pickGroupItem(group)
		if item.ID != wantID {
			t.Fatalf("pick %d = %d, want %d", i, item.ID, wantID)
		}
		// 成功不固定亲和: 每次成功后下一次仍按游标继续轮询。
		recordRouteSuccess(group, item.ID, policy)
		state := RouteStateOf(group)
		if state.CurrentItemID != item.ID || state.AffinityUntil != 0 {
			t.Fatalf("pick %d state = %+v, want current %d without affinity", i, state, item.ID)
		}
	}
}

func TestPickGroupItemLoadBalanceConcurrentRoundRobin(t *testing.T) {
	id := nextRouteTestGroupID()
	t.Cleanup(func() { ResetRouteState(id) })
	group := newRouteTestGroup(id, model.GroupModeLoadBalance, 201, 202, 203)
	policy := model.DefaultGroupRelayConfig()

	var counts [3]atomic.Int32
	var wg sync.WaitGroup
	for worker := 0; worker < 30; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				item := pickGroupItem(group)
				switch item.ID {
				case 201:
					counts[0].Add(1)
				case 202:
					counts[1].Add(1)
				case 203:
					counts[2].Add(1)
				default:
					t.Errorf("unexpected item %d", item.ID)
				}
				recordRouteSuccess(group, item.ID, policy)
			}
		}()
	}
	wg.Wait()
	for i := range counts {
		if counts[i].Load() != 100 {
			t.Fatalf("counts = [%d %d %d], want [100 100 100]", counts[0].Load(), counts[1].Load(), counts[2].Load())
		}
	}
}

func TestPickGroupItemLoadBalanceSkipsCooldownAndSingleProbe(t *testing.T) {
	id := nextRouteTestGroupID()
	t.Cleanup(func() { ResetRouteState(id) })
	group := newRouteTestGroup(id, model.GroupModeLoadBalance, 301, 302, 303)
	policy := model.DefaultGroupRelayConfig()
	policy.MemberMaxAttempts = 1
	policy.MemberCooldownSeconds = 60
	policy.MemberAffinitySeconds = 300

	if got := pickGroupItem(group); got.ID != 301 {
		t.Fatalf("first pick = %d, want 301", got.ID)
	}
	if !recordRouteFailure(group, 301, 1, policy) {
		t.Fatalf("301 should enter cooldown after reaching max attempts")
	}
	if got := pickGroupItem(group); got.ID != 302 {
		t.Fatalf("pick after 301 cooldown = %d, want 302", got.ID)
	}
	recordRouteSuccess(group, 302, policy)
	if state := RouteStateOf(group); state.AffinityUntil != 0 {
		t.Fatalf("load balance success should not establish affinity: %+v", state)
	}
	if got := pickGroupItem(group); got.ID != 303 {
		t.Fatalf("pick = %d, want 303", got.ID)
	}
	recordRouteSuccess(group, 303, policy)
	// 游标回到 301, 但 301 仍在冷却期, 应跳过它选择 302。
	if got := pickGroupItem(group); got.ID != 302 {
		t.Fatalf("pick with 301 cooling = %d, want 302", got.ID)
	}
	recordRouteSuccess(group, 302, policy)
	if got := pickGroupItem(group); got.ID != 303 {
		t.Fatalf("pick = %d, want 303", got.ID)
	}
	recordRouteSuccess(group, 303, policy)

	// 把 301 的冷却截止时间改为已到期: 轮询到它时应占用单探测名额。
	routeMu.Lock()
	routes[id].Cooldowns[301] = time.Now().Add(-time.Second).UnixMilli()
	routeMu.Unlock()
	probe := pickGroupItem(group)
	if probe.ID != 301 {
		t.Fatalf("expired cooldown pick = %d, want probe 301", probe.ID)
	}
	state := RouteStateOf(group)
	if state.ProbeItemID != 301 {
		t.Fatalf("probe item = %d, want 301", state.ProbeItemID)
	}
	// 探测占用期间, 其他请求跳过已到期的 301, 继续使用健康成员。
	if got := pickGroupItem(group); got.ID != 302 {
		t.Fatalf("pick while probing = %d, want 302", got.ID)
	}
	recordRouteSuccess(group, 302, policy)
	if got := pickGroupItem(group); got.ID != 303 {
		t.Fatalf("pick while probing = %d, want 303", got.ID)
	}
	recordRouteSuccess(group, 303, policy)
	if got := pickGroupItem(group); got.ID != 302 {
		t.Fatalf("pick should skip probing 301 = %d, want 302", got.ID)
	}
	recordRouteSuccess(group, 302, policy)
	if state := RouteStateOf(group); state.ProbeItemID != 301 {
		t.Fatalf("probe should still be occupied: %+v", state)
	}
	recordRouteSuccess(group, 301, policy)
	state = RouteStateOf(group)
	if state.ProbeItemID != 0 {
		t.Fatalf("probe should be released on success: %+v", state)
	}
	if _, cooling := state.Cooldowns[301]; cooling {
		t.Fatalf("301 cooldown should be cleared on probe success: %+v", state)
	}
	// 301 恢复后重新参与轮询。
	if got := pickGroupItem(group); got.ID != 303 {
		t.Fatalf("pick after recovery = %d, want 303", got.ID)
	}
	if got := pickGroupItem(group); got.ID != 301 {
		t.Fatalf("pick after recovery = %d, want 301", got.ID)
	}
}

func TestPickGroupItemLoadBalanceAllCoolingAndResetState(t *testing.T) {
	id := nextRouteTestGroupID()
	t.Cleanup(func() { ResetRouteState(id) })
	group := newRouteTestGroup(id, model.GroupModeLoadBalance, 401, 402)
	policy := model.DefaultGroupRelayConfig()
	policy.MemberMaxAttempts = 1
	policy.MemberCooldownSeconds = 60

	if got := pickGroupItem(group); got.ID != 401 {
		t.Fatalf("first pick = %d, want 401", got.ID)
	}
	recordRouteFailure(group, 401, 1, policy)
	if got := pickGroupItem(group); got.ID != 402 {
		t.Fatalf("second pick = %d, want 402", got.ID)
	}
	recordRouteFailure(group, 402, 1, policy)
	if got := pickGroupItem(group); got.ID != 0 {
		t.Fatalf("all cooling pick = %d, want zero", got.ID)
	}

	// 重置路由状态会同时清空轮询游标与冷却: 切回后从第一个成员重新开始。
	ResetRouteState(id)
	if got := pickGroupItem(group); got.ID != 401 {
		t.Fatalf("pick after ResetRouteState = %d, want 401", got.ID)
	}
	recordRouteFailure(group, 401, 1, policy)
	// 模拟模式切换 failover -> load_balance 时重置状态, 旧冷却不再影响新轮询。
	ResetRouteState(id)
	single := newRouteTestGroup(nextRouteTestGroupID(), model.GroupModeLoadBalance, 401, 402)
	t.Cleanup(func() { ResetRouteState(single.ID) })
	first := pickGroupItem(single)
	if first.ID != 401 {
		t.Fatalf("mode switch first pick = %d, want 401", first.ID)
	}
	second := pickGroupItem(single)
	if second.ID != 402 {
		t.Fatalf("mode switch second pick = %d, want 402", second.ID)
	}
}

func TestFailoverAffinityUsesEffectivePolicy(t *testing.T) {
	id := nextRouteTestGroupID()
	t.Cleanup(func() { ResetRouteState(id) })
	group := newRouteTestGroup(id, model.GroupModeFailover, 501, 502)
	group.RelayConfig = model.DefaultGroupRelayConfig()
	group.RelayConfig.MemberAffinitySeconds = 0
	policy := model.DefaultGroupRelayConfig()
	policy.MemberMaxAttempts = 1
	policy.MemberCooldownSeconds = 60
	policy.MemberAffinitySeconds = 300

	if got := pickGroupItem(group); got.ID != 501 {
		t.Fatalf("failover first pick = %d, want 501", got.ID)
	}
	if !recordRouteFailure(group, 501, 1, policy) {
		t.Fatalf("501 should cool down")
	}
	if got := pickGroupItem(group); got.ID != 502 {
		t.Fatalf("failover second pick = %d, want 502", got.ID)
	}
	recordRouteSuccess(group, 502, policy)
	state := RouteStateOf(group)
	if state.CurrentItemID != 502 || state.AffinityUntil <= time.Now().UnixMilli() {
		t.Fatalf("failover success should start affinity from passed policy: %+v", state)
	}
}

func TestLoadBalanceIntegrationRotatesAcrossRequests(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("lb-rotate")
	groupName := "group-" + suffix
	var hits [3]atomic.Int32
	var grants []int
	for i := 0; i < 3; i++ {
		index := i
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits[index].Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, fmt.Sprintf("model-%s-%d", suffix, i), model.ProtocolOpenAIChatCompletion, nil)
		grants = append(grants, grantID)
	}
	group := createTestGroup(t, groupName, model.GroupModeLoadBalance, grants, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberAffinitySeconds = 300
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)
	for i := 0; i < 6; i++ {
		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		raw, _ := httpBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, raw)
		}
	}
	for i := range hits {
		if hits[i].Load() != 2 {
			t.Fatalf("hits = [%d %d %d], want [2 2 2]", hits[0].Load(), hits[1].Load(), hits[2].Load())
		}
	}
}

func TestLoadBalanceIntegrationFailoverToNextAndSkipsDisabled(t *testing.T) {
	Clear()
	defer Clear()
	t.Run("failover to next on error", func(t *testing.T) {
		suffix := uniqueTestName("lb-failover")
		groupName := "group-" + suffix
		var hitsA, hitsB atomic.Int32
		upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitsA.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
		}))
		defer upstreamA.Close()
		upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitsB.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		}))
		defer upstreamB.Close()
		_, grantA := createTestChannelForServer(t, upstreamA, "model-a-"+suffix, model.ProtocolOpenAIChatCompletion, nil)
		_, grantB := createTestChannelForServer(t, upstreamB, "model-b-"+suffix, model.ProtocolOpenAIChatCompletion, nil)
		group := createTestGroup(t, groupName, model.GroupModeLoadBalance, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 1
			cfg.MemberCooldownSeconds = 60
			cfg.MaxTotalAttempts = 4
		})
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)
		for i := 0; i < 2; i++ {
			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
			if err != nil {
				t.Fatalf("request %d: %v", i, err)
			}
			raw, _ := httpBody(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, raw)
			}
		}
		if hitsA.Load() != 1 || hitsB.Load() != 2 {
			t.Fatalf("hitsA=%d hitsB=%d, want 1/2 (A cooled after first failure)", hitsA.Load(), hitsB.Load())
		}
		state := RouteStateOf(group)
		if len(state.Cooldowns) != 1 || state.Cooldowns[group.Items[0].ID] == 0 {
			t.Fatalf("expected first member in cooldown, state=%+v", state)
		}
	})

	t.Run("skip disabled member", func(t *testing.T) {
		suffix := uniqueTestName("lb-disabled")
		groupName := "group-" + suffix
		var hits [3]atomic.Int32
		var grants []int
		for i := 0; i < 3; i++ {
			index := i
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits[index].Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(testOpenAIChatResponseBody))
			}))
			defer upstream.Close()
			channelID, grantID := createTestChannelForServer(t, upstream, fmt.Sprintf("model-%s-%d", suffix, i), model.ProtocolOpenAIChatCompletion, nil)
			if i == 1 {
				if err := op.ChannelEnabled(channelID, false, t.Context()); err != nil {
					t.Fatalf("disable channel: %v", err)
				}
			}
			grants = append(grants, grantID)
		}
		group := createTestGroup(t, groupName, model.GroupModeLoadBalance, grants, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 1
		})
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)
		for i := 0; i < 4; i++ {
			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
			if err != nil {
				t.Fatalf("request %d: %v", i, err)
			}
			raw, _ := httpBody(t, resp)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("request %d status=%d body=%s", i, resp.StatusCode, raw)
			}
		}
		if hits[0].Load() != 2 || hits[1].Load() != 0 || hits[2].Load() != 2 {
			t.Fatalf("hits = [%d %d %d], want [2 0 2]", hits[0].Load(), hits[1].Load(), hits[2].Load())
		}
	})
}

// httpBody 读取并返回响应正文, 供本文件内的端到端断言复用。
func httpBody(t *testing.T, resp *http.Response) (string, []byte) {
	t.Helper()
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return buf.String(), buf.Bytes()
}
