package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// testGate 是一次性测试闸门: Release 可重复调用, 关闭后放行所有等待者。
type testGate struct {
	ch   chan struct{}
	once sync.Once
}

func newTestGate() *testGate {
	return &testGate{ch: make(chan struct{})}
}

func (g *testGate) Release() {
	g.once.Do(func() { close(g.ch) })
}

// testKeyChannel 是带多凭据测试渠道的授权与凭据主键集合。
type testKeyChannel struct {
	channelID int            // 渠道主键。
	grants    map[string]int // 凭据名称 -> 渠道授权 ID。
	keyIDs    map[string]int // 凭据名称 -> 渠道凭据 ID。
}

func testKeyConfig(name, key string, limit int) model.ChannelKeyConfig {
	return model.ChannelKeyConfig{Name: name, Key: key, Enabled: true, MaxConcurrency: limit}
}

// createKeyChannel 创建一个渠道, 让该渠道的多份凭据都授权同一模型, 返回授权与凭据主键。
func createKeyChannel(t *testing.T, server *httptest.Server, modelName string, protocols model.Protocol, keys []model.ChannelKeyConfig) testKeyChannel {
	t.Helper()
	detail := model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    uniqueTestName("channel-keys-" + modelName),
			Enabled: true,
			BaseURL: server.URL,
		},
		Keys:   keys,
		Models: []string{modelName},
	}
	for _, key := range keys {
		detail.Grants = append(detail.Grants, model.ChannelGrantConfig{
			ModelName: modelName,
			KeyName:   key.Name,
			Protocols: protocols,
		})
	}
	created, err := op.ChannelCreate(&detail, context.Background())
	if err != nil {
		t.Fatalf("create multi-key channel: %v", err)
	}
	info := testKeyChannel{
		channelID: created.ID,
		grants:    make(map[string]int, len(keys)),
		keyIDs:    make(map[string]int, len(keys)),
	}
	for _, candidate := range op.ChannelGrantCandidates() {
		if candidate.ChannelID == created.ID && candidate.ModelName == modelName {
			info.grants[candidate.KeyName] = candidate.ID
		}
	}
	for name, grantID := range info.grants {
		grant, err := op.ChannelGrantGet(grantID)
		if err != nil {
			t.Fatalf("load grant %d for key %q: %v", grantID, name, err)
		}
		info.keyIDs[name] = grant.ChannelKey.ID
	}
	for _, key := range keys {
		if info.grants[key.Name] == 0 || info.keyIDs[key.Name] == 0 {
			t.Fatalf("key %q missing grant/key id: %+v", key.Name, info)
		}
	}
	return info
}

// gatedJSONUpstream 是按 Authorization 区分凭据并可逐凭据阻塞的测试上游。
type gatedJSONUpstream struct {
	server  *httptest.Server // 上游测试服务。
	hits    atomic.Int32     // 收到的上游请求总数。
	started chan string      // 每个请求到达后发送的 Authorization 值。
}

func newGatedJSONUpstream(t *testing.T, body, contentType string, gates map[string]<-chan struct{}) *gatedJSONUpstream {
	t.Helper()
	upstream := &gatedJSONUpstream{started: make(chan string, 32)}
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.hits.Add(1)
		_, _ = io.ReadAll(r.Body)
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		upstream.started <- auth
		if gate := gates[auth]; gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(upstream.server.Close)
	return upstream
}

func (u *gatedJSONUpstream) waitStarted(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case got := <-u.started:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("upstream did not receive authorization %q within timeout", want)
		}
	}
}

// chatRequestResult 是一次客户端请求的结果快照。
type chatRequestResult struct {
	status int
	body   string
	err    error
}

// rawHTTPResult 是只取得响应头的客户端请求结果, 响应体由调用方继续读取。
type rawHTTPResult struct {
	resp *http.Response
	err  error
}

func startJSONPostRequest(ctx context.Context, url, body string) <-chan chatRequestResult {
	ch := make(chan chatRequestResult, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
		if err != nil {
			ch <- chatRequestResult{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- chatRequestResult{err: err}
			return
		}
		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		ch <- chatRequestResult{status: resp.StatusCode, body: string(raw), err: readErr}
	}()
	return ch
}

func startChatRequest(ctx context.Context, target, groupName string) <-chan chatRequestResult {
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)
	return startJSONPostRequest(ctx, target+"/v1/chat/completions", body)
}

func startImageRequest(ctx context.Context, target, groupName string) <-chan chatRequestResult {
	body := fmt.Sprintf(`{"model":%q,"prompt":"a cat"}`, groupName)
	return startJSONPostRequest(ctx, target+"/v1/images/generations", body)
}

func startRawHTTPRequest(ctx context.Context, url, body string) <-chan rawHTTPResult {
	ch := make(chan rawHTTPResult, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
		if err != nil {
			ch <- rawHTTPResult{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		ch <- rawHTTPResult{resp: resp, err: err}
	}()
	return ch
}

func waitChatResult(t *testing.T, ch <-chan chatRequestResult, timeout time.Duration) chatRequestResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(timeout):
		t.Fatalf("request did not finish within %s", timeout)
		return chatRequestResult{}
	}
}

func waitRawHTTPResult(t *testing.T, ch <-chan rawHTTPResult, timeout time.Duration) rawHTTPResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(timeout):
		t.Fatalf("request did not receive response headers within %s", timeout)
		return rawHTTPResult{}
	}
}

func requireSuccessResult(t *testing.T, res chatRequestResult, label string) {
	t.Helper()
	if res.err != nil {
		t.Fatalf("%s request error: %v", label, res.err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("%s status=%d body=%s, want 200", label, res.status, res.body)
	}
}

func requestStatesForModel(modelName string) []RequestState {
	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	states := make([]RequestState, 0)
	for i := range snapshot {
		if snapshot[i].Model == modelName {
			states = append(states, snapshot[i])
		}
	}
	sort.Slice(states, func(i, j int) bool { return states[i].ID < states[j].ID })
	return states
}

func waitRequestCount(t *testing.T, modelName string, want int, timeout time.Duration) []RequestState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		states := requestStatesForModel(modelName)
		if len(states) >= want {
			return states
		}
		if time.Now().After(deadline) {
			t.Fatalf("request states for %q = %d, want >= %d", modelName, len(states), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitFinishedRequestStates(t *testing.T, modelName string, want int, timeout time.Duration) []RequestState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		states := requestStatesForModel(modelName)
		finished := make([]RequestState, 0, len(states))
		for _, state := range states {
			if state.Status != StatusRunning && state.Status != StatusCommitted {
				finished = append(finished, state)
			}
		}
		if len(finished) >= want {
			return finished
		}
		if time.Now().After(deadline) {
			t.Fatalf("finished request states for %q = %d, want >= %d: %+v", modelName, len(finished), want, states)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitActiveZero(t *testing.T, keyIDs ...int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		allZero := true
		for _, keyID := range keyIDs {
			if keyConcurrency.Active(keyID) != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			return
		}
		if time.Now().After(deadline) {
			counts := make(map[int]int, len(keyIDs))
			for _, keyID := range keyIDs {
				counts[keyID] = keyConcurrency.Active(keyID)
			}
			t.Fatalf("key concurrency active counts did not return to zero: %+v", counts)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestKeyConcurrencyFailoverOverflowsToBackup(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-failover")
	groupName := "group-" + suffix
	primaryGate := newTestGate()
	backupGate := newTestGate()
	t.Cleanup(primaryGate.Release)
	t.Cleanup(backupGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-primary": primaryGate.ch,
		"Bearer sk-backup":  backupGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
		testKeyConfig("backup", "sk-backup", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeFailover, []int{info.grants["primary"], info.grants["backup"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1 // 忙跳过不得消耗尝试次数, 否则溢出请求会直接失败。
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	req1 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-primary")
	if got := keyConcurrency.Active(info.keyIDs["primary"]); got != 1 {
		t.Fatalf("primary active = %d, want 1 while upstream blocked", got)
	}

	req2 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-backup")
	if got := keyConcurrency.Active(info.keyIDs["backup"]); got != 1 {
		t.Fatalf("backup active = %d, want 1 while overflow request blocked", got)
	}

	primaryGate.Release()
	backupGate.Release()
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "primary request")
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "overflow request")
	waitActiveZero(t, info.keyIDs["primary"], info.keyIDs["backup"])

	state := RouteStateOf(group)
	if len(state.Cooldowns) != 0 {
		t.Fatalf("busy skip must not create cooldown entries: %+v", state.Cooldowns)
	}
	finished := waitFinishedRequestStates(t, groupName, 2, 2*time.Second)
	for _, requestState := range finished {
		if requestState.Status != StatusSuccess || requestState.Round != 1 {
			t.Fatalf("finished state = %+v, want success on first attempt", requestState)
		}
	}
	if upstream.hits.Load() != 2 {
		t.Fatalf("upstream hits = %d, want 2", upstream.hits.Load())
	}
}

func TestKeyConcurrencyLoadBalanceOverflowRotates(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-lb")
	groupName := "group-" + suffix
	firstGate := newTestGate()
	secondGate := newTestGate()
	t.Cleanup(firstGate.Release)
	t.Cleanup(secondGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-first":  firstGate.ch,
		"Bearer sk-second": secondGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("first", "sk-first", 1),
		testKeyConfig("second", "sk-second", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeLoadBalance, []int{info.grants["first"], info.grants["second"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	// 请求一占用第一份凭据, 请求二应按轮询顺序跳过饱和条目落到第二份凭据并推进游标。
	req1 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-first")
	req2 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-second")
	if keyConcurrency.Active(info.keyIDs["first"]) != 1 || keyConcurrency.Active(info.keyIDs["second"]) != 1 {
		t.Fatalf("active counts = %d/%d, want 1/1", keyConcurrency.Active(info.keyIDs["first"]), keyConcurrency.Active(info.keyIDs["second"]))
	}
	firstGate.Release()
	secondGate.Release()
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "load balance first")
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "load balance overflow")
	waitActiveZero(t, info.keyIDs["first"], info.keyIDs["second"])

	// 游标回到第一份凭据: 后续两个顺序请求继续按第一, 第二轮转。
	req3 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-first")
	requireSuccessResult(t, waitChatResult(t, req3, 3*time.Second), "load balance after overflow first")
	req4 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-second")
	requireSuccessResult(t, waitChatResult(t, req4, 3*time.Second), "load balance after overflow second")
	waitActiveZero(t, info.keyIDs["first"], info.keyIDs["second"])

	if upstream.hits.Load() != 4 {
		t.Fatalf("upstream hits = %d, want 4", upstream.hits.Load())
	}
	if state := RouteStateOf(group); len(state.Cooldowns) != 0 {
		t.Fatalf("load balance busy skip must not create cooldown entries: %+v", state.Cooldowns)
	}
	finished := waitFinishedRequestStates(t, groupName, 4, 2*time.Second)
	for _, requestState := range finished {
		if requestState.Status != StatusSuccess || requestState.Round != 1 {
			t.Fatalf("finished state = %+v, want success on first attempt", requestState)
		}
	}
}

func TestKeyConcurrencyLoadBalanceAllSaturatedWaits(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-lb-wait")
	groupName := "group-" + suffix
	firstGate := newTestGate()
	secondGate := newTestGate()
	t.Cleanup(firstGate.Release)
	t.Cleanup(secondGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-first":  firstGate.ch,
		"Bearer sk-second": secondGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("first", "sk-first", 1),
		testKeyConfig("second", "sk-second", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeLoadBalance, []int{info.grants["first"], info.grants["second"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	req1 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-first")
	req2 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-second")
	req3 := startChatRequest(context.Background(), server.URL, groupName)
	waitRequestCount(t, groupName, 3, 2*time.Second)
	if upstream.hits.Load() != 2 {
		t.Fatalf("upstream hits before release = %d, want 2 (third request must wait)", upstream.hits.Load())
	}

	firstGate.Release()
	secondGate.Release()
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "load balance wait req1")
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "load balance wait req2")
	requireSuccessResult(t, waitChatResult(t, req3, 3*time.Second), "load balance wait req3")
	waitActiveZero(t, info.keyIDs["first"], info.keyIDs["second"])
	if upstream.hits.Load() != 3 {
		t.Fatalf("upstream hits = %d, want 3", upstream.hits.Load())
	}
	if state := RouteStateOf(group); len(state.Cooldowns) != 0 {
		t.Fatalf("capacity wait must not create cooldown entries: %+v", state.Cooldowns)
	}
}

func TestKeyConcurrencyManualOverflowAndWait(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-manual")
	groupName := "group-" + suffix
	primaryGate := newTestGate()
	backupGate := newTestGate()
	t.Cleanup(primaryGate.Release)
	t.Cleanup(backupGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-primary": primaryGate.ch,
		"Bearer sk-backup":  backupGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
		testKeyConfig("backup", "sk-backup", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeManual, []int{info.grants["primary"], info.grants["backup"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	activeItemID := group.ActiveItemID
	if activeItemID != group.Items[0].ID {
		t.Fatalf("manual group active item = %d, want first item %d", activeItemID, group.Items[0].ID)
	}
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	req1 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-primary")
	// 人工指定的当前成员已满: 溢出到其余成员, 不改写人工选择。
	req2 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-backup")
	// 两份凭据都已满: 第三个请求等待槽释放, 不提前失败。
	req3 := startChatRequest(context.Background(), server.URL, groupName)
	waitRequestCount(t, groupName, 3, 2*time.Second)
	if upstream.hits.Load() != 2 {
		t.Fatalf("upstream hits before release = %d, want 2 (third request must wait)", upstream.hits.Load())
	}

	// 只释放当前成员: 等待中的请求按手动优先级重新选中当前成员并完成。
	primaryGate.Release()
	upstream.waitStarted(t, "Bearer sk-primary")
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "manual primary")
	requireSuccessResult(t, waitChatResult(t, req3, 3*time.Second), "manual wait overflow")
	backupGate.Release()
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "manual backup overflow")
	waitActiveZero(t, info.keyIDs["primary"], info.keyIDs["backup"])

	refreshed, err := op.GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet after manual overflow: %v", err)
	}
	if refreshed.ActiveItemID != activeItemID {
		t.Fatalf("manual overflow changed active item: got %d want %d", refreshed.ActiveItemID, activeItemID)
	}
	routeState := RouteStateOf(group)
	if routeState.CurrentItemID != activeItemID || len(routeState.Cooldowns) != 0 {
		t.Fatalf("manual route state = %+v, want active item %d without cooldowns", routeState, activeItemID)
	}
	if upstream.hits.Load() != 3 {
		t.Fatalf("upstream hits = %d, want 3", upstream.hits.Load())
	}
	finished := waitFinishedRequestStates(t, groupName, 3, 2*time.Second)
	for _, requestState := range finished {
		if requestState.Status != StatusSuccess || requestState.Round != 1 {
			t.Fatalf("finished state = %+v, want success on first attempt", requestState)
		}
	}
}

func TestKeyConcurrencyFailoverAllSaturatedWaitsAndReevaluatesPriority(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-failover-wait")
	groupName := "group-" + suffix
	primaryGate := newTestGate()
	backupGate := newTestGate()
	t.Cleanup(primaryGate.Release)
	t.Cleanup(backupGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-primary": primaryGate.ch,
		"Bearer sk-backup":  backupGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
		testKeyConfig("backup", "sk-backup", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeFailover, []int{info.grants["primary"], info.grants["backup"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1 // 等待槽释放不得消耗尝试预算。
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	req1 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-primary")
	req2 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-backup")
	req3 := startChatRequest(context.Background(), server.URL, groupName)
	waitRequestCount(t, groupName, 3, 2*time.Second)
	if upstream.hits.Load() != 2 {
		t.Fatalf("upstream hits before release = %d, want 2 (third request must wait)", upstream.hits.Load())
	}

	// 只释放高优先级成员: 等待中的请求应按优先级重新评估并选择它, 同时备份成员仍保持占用。
	primaryGate.Release()
	upstream.waitStarted(t, "Bearer sk-primary")
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "failover wait primary holder")
	requireSuccessResult(t, waitChatResult(t, req3, 3*time.Second), "failover wait priority request")
	if got := keyConcurrency.Active(info.keyIDs["backup"]); got != 1 {
		t.Fatalf("backup active while still blocked = %d, want 1", got)
	}
	backupGate.Release()
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "failover wait backup holder")
	waitActiveZero(t, info.keyIDs["primary"], info.keyIDs["backup"])

	if upstream.hits.Load() != 3 {
		t.Fatalf("upstream hits = %d, want 3", upstream.hits.Load())
	}
	if state := RouteStateOf(group); len(state.Cooldowns) != 0 {
		t.Fatalf("capacity wait must not cool members: %+v", state.Cooldowns)
	}
	finished := waitFinishedRequestStates(t, groupName, 3, 2*time.Second)
	for _, requestState := range finished {
		if requestState.Status != StatusSuccess || requestState.Round != 1 {
			t.Fatalf("finished state = %+v, want success on first attempt", requestState)
		}
	}
}

func TestKeyConcurrencyCancellationWhileWaiting(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-cancel")
	groupName := "group-" + suffix
	primaryGate := newTestGate()
	t.Cleanup(primaryGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-primary": primaryGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeFailover, []int{info.grants["primary"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	req1 := startChatRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-primary")

	ctx2, cancel2 := context.WithCancel(context.Background())
	req2 := startChatRequest(ctx2, server.URL, groupName)
	waitRequestCount(t, groupName, 2, 2*time.Second)
	canceledAt := time.Now()
	cancel2()
	res2 := waitChatResult(t, req2, 2*time.Second)
	if time.Since(canceledAt) > time.Second {
		t.Fatalf("waiting request cancellation took %s, want prompt return", time.Since(canceledAt))
	}
	if res2.err == nil {
		t.Fatalf("canceled waiting request returned response status=%d body=%s, want client error", res2.status, res2.body)
	}
	if got := keyConcurrency.Active(info.keyIDs["primary"]); got != 1 {
		t.Fatalf("active while holder still running = %d, want 1", got)
	}
	// 等待者必须标记为取消终态, 且没有占用或泄漏槽。
	deadline := time.Now().Add(2 * time.Second)
	canceledStateFound := false
	for time.Now().Before(deadline) {
		for _, state := range requestStatesForModel(groupName) {
			if state.Status == StatusCanceled && state.Round == 0 {
				canceledStateFound = true
				break
			}
		}
		if canceledStateFound {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !canceledStateFound {
		t.Fatalf("canceled waiting request state not marked canceled: %+v", requestStatesForModel(groupName))
	}

	primaryGate.Release()
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "holder after cancellation")
	waitActiveZero(t, info.keyIDs["primary"])
	if upstream.hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1 (canceled waiter never reached upstream)", upstream.hits.Load())
	}
	finished := waitFinishedRequestStates(t, groupName, 2, 2*time.Second)
	statuses := make(map[Status]int, len(finished))
	for _, state := range finished {
		statuses[state.Status]++
	}
	if statuses[StatusSuccess] != 1 || statuses[StatusCanceled] != 1 {
		t.Fatalf("finished statuses = %+v, want one success and one canceled", statuses)
	}
}

func TestKeyConcurrencySlotReleasedOnFailureTimeoutAndStreaming(t *testing.T) {
	t.Run("failure releases slot", func(t *testing.T) {
		Clear()
		defer Clear()

		suffix := uniqueTestName("kc-failure")
		groupName := "group-" + suffix
		var fail atomic.Bool
		fail.Store(true)
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			if fail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"message":"upstream boom"}}`))
				return
			}
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		}))
		defer upstream.Close()
		info := createKeyChannel(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
			testKeyConfig("primary", "sk-primary", 1),
		})
		group := createTestGroup(t, groupName, model.GroupModeManual, []int{info.grants["primary"]}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 1
			cfg.MemberCooldownSeconds = 60
			cfg.MemberRetryIntervalSeconds = 1
			cfg.MaxTotalAttempts = 1
		})
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		res := waitChatResult(t, startChatRequest(context.Background(), server.URL, groupName), 3*time.Second)
		if res.err != nil || res.status != http.StatusBadGateway {
			t.Fatalf("failed request status=%d err=%v body=%s, want 502", res.status, res.err, res.body)
		}
		if got := keyConcurrency.Active(info.keyIDs["primary"]); got != 0 {
			t.Fatalf("active after failure = %d, want 0", got)
		}
		fail.Store(false)
		requireSuccessResult(t, waitChatResult(t, startChatRequest(context.Background(), server.URL, groupName), 3*time.Second), "request after failure")
		waitActiveZero(t, info.keyIDs["primary"])
		if hits.Load() != 2 {
			t.Fatalf("upstream hits = %d, want 2", hits.Load())
		}
	})

	t.Run("timeout releases slot", func(t *testing.T) {
		Clear()
		defer Clear()

		suffix := uniqueTestName("kc-timeout")
		groupName := "group-" + suffix
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempt := hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			if attempt == 1 {
				<-r.Context().Done()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		}))
		defer upstream.Close()
		info := createKeyChannel(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
			testKeyConfig("primary", "sk-primary", 1),
		})
		group := createTestGroup(t, groupName, model.GroupModeManual, []int{info.grants["primary"]}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 1
			cfg.MemberNonStreamResponseTimeoutSeconds = 1
			cfg.MemberCooldownSeconds = 60
			cfg.MemberRetryIntervalSeconds = 1
			cfg.MaxTotalAttempts = 1
		})
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		startedAt := time.Now()
		res := waitChatResult(t, startChatRequest(context.Background(), server.URL, groupName), 4*time.Second)
		elapsed := time.Since(startedAt)
		if res.err != nil || res.status != http.StatusGatewayTimeout {
			t.Fatalf("timeout request status=%d err=%v body=%s, want 504", res.status, res.err, res.body)
		}
		if elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("timeout elapsed = %s, want ~1s", elapsed)
		}
		if got := keyConcurrency.Active(info.keyIDs["primary"]); got != 0 {
			t.Fatalf("active after timeout = %d, want 0", got)
		}
		requireSuccessResult(t, waitChatResult(t, startChatRequest(context.Background(), server.URL, groupName), 3*time.Second), "request after timeout")
		waitActiveZero(t, info.keyIDs["primary"])
	})

	t.Run("streaming holds slot until stream ends", func(t *testing.T) {
		Clear()
		defer Clear()

		const streamFirstChunk = "data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n"
		const streamFinalChunks = "data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\ndata: [DONE]\n\n"

		suffix := uniqueTestName("kc-stream")
		groupName := "group-" + suffix
		streamGate := newTestGate()
		t.Cleanup(streamGate.Release)
		firstWritten := make(chan struct{}, 1)
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, streamFirstChunk)
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case firstWritten <- struct{}{}:
			default:
			}
			select {
			case <-streamGate.ch:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, streamFinalChunks)
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer upstream.Close()
		info := createKeyChannel(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
			testKeyConfig("primary", "sk-primary", 1),
		})
		group := createTestGroup(t, groupName, model.GroupModeManual, []int{info.grants["primary"]}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 1
			cfg.MemberStreamFirstEventTimeoutSeconds = 5
			cfg.MemberCooldownSeconds = 60
			cfg.MemberRetryIntervalSeconds = 1
			cfg.MaxTotalAttempts = 1
		})
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		streamBody := fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, groupName)
		rawCh := startRawHTTPRequest(context.Background(), server.URL+"/v1/chat/completions", streamBody)
		select {
		case <-firstWritten:
		case <-time.After(3 * time.Second):
			t.Fatalf("upstream did not write first stream chunk")
		}
		raw := waitRawHTTPResult(t, rawCh, 3*time.Second)
		if raw.err != nil || raw.resp == nil {
			t.Fatalf("stream request error: %v", raw.err)
		}
		if raw.resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(raw.resp.Body)
			_ = raw.resp.Body.Close()
			t.Fatalf("stream status=%d body=%s, want 200", raw.resp.StatusCode, body)
		}
		// 首个事件已提交, 上游流仍被闸门阻塞: 槽必须保持占用直到流结束。
		if got := keyConcurrency.Active(info.keyIDs["primary"]); got != 1 {
			_ = raw.resp.Body.Close()
			t.Fatalf("active during streaming = %d, want 1", got)
		}

		streamGate.Release()
		bodyCh := make(chan string, 1)
		go func() {
			rawBody, _ := io.ReadAll(raw.resp.Body)
			_ = raw.resp.Body.Close()
			bodyCh <- string(rawBody)
		}()
		var streamed string
		select {
		case streamed = <-bodyCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("streaming response did not finish after upstream released")
		}
		if !strings.Contains(streamed, `"content":"ok"`) || !strings.Contains(streamed, "[DONE]") {
			t.Fatalf("streaming response body incomplete: %s", streamed)
		}
		waitActiveZero(t, info.keyIDs["primary"])
		if hits.Load() != 1 {
			t.Fatalf("upstream hits = %d, want 1", hits.Load())
		}

		// 流结束后槽可复用: 再发一个流式请求应正常完成。
		rawCh2 := startRawHTTPRequest(context.Background(), server.URL+"/v1/chat/completions", streamBody)
		raw2 := waitRawHTTPResult(t, rawCh2, 3*time.Second)
		if raw2.err != nil || raw2.resp == nil || raw2.resp.StatusCode != http.StatusOK {
			t.Fatalf("second streaming request failed: resp=%+v err=%v", raw2.resp, raw2.err)
		}
		_, _ = io.ReadAll(raw2.resp.Body)
		_ = raw2.resp.Body.Close()
		waitActiveZero(t, info.keyIDs["primary"])
		if hits.Load() != 2 {
			t.Fatalf("upstream hits after reuse = %d, want 2", hits.Load())
		}
	})
}

func TestKeyConcurrencyImageOverflow(t *testing.T) {
	Clear()
	defer Clear()

	const imageResponseBody = `{"created":1,"data":[{"b64_json":"QQ=="}]}`
	suffix := uniqueTestName("kc-image-overflow")
	groupName := "group-" + suffix
	primaryGate := newTestGate()
	backupGate := newTestGate()
	t.Cleanup(primaryGate.Release)
	t.Cleanup(backupGate.Release)
	upstream := newGatedJSONUpstream(t, imageResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-primary": primaryGate.ch,
		"Bearer sk-backup":  backupGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "image-model-"+suffix, model.ProtocolOpenAIImage, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
		testKeyConfig("backup", "sk-backup", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeFailover, []int{info.grants["primary"], info.grants["backup"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	req1 := startImageRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-primary")
	req2 := startImageRequest(context.Background(), server.URL, groupName)
	upstream.waitStarted(t, "Bearer sk-backup")
	if keyConcurrency.Active(info.keyIDs["primary"]) != 1 || keyConcurrency.Active(info.keyIDs["backup"]) != 1 {
		t.Fatalf("image active counts = %d/%d, want 1/1", keyConcurrency.Active(info.keyIDs["primary"]), keyConcurrency.Active(info.keyIDs["backup"]))
	}

	primaryGate.Release()
	backupGate.Release()
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "image primary")
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "image overflow")
	waitFinishedRequestStates(t, groupName, 2, 2*time.Second)
	waitActiveZero(t, info.keyIDs["primary"], info.keyIDs["backup"])
	if state := RouteStateOf(group); len(state.Cooldowns) != 0 {
		t.Fatalf("image busy skip must not create cooldown entries: %+v", state.Cooldowns)
	}
	if upstream.hits.Load() != 2 {
		t.Fatalf("image upstream hits = %d, want 2", upstream.hits.Load())
	}
}

func TestKeyConcurrencyImageResponseCopyHoldsSlot(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-image-copy")
	groupName := "group-" + suffix
	copyGate := newTestGate()
	t.Cleanup(copyGate.Release)
	firstWritten := make(chan struct{}, 1)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"created\":1,\"data\":[{\"b64_json\":\"QQ==\"}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case firstWritten <- struct{}{}:
		default:
		}
		select {
		case <-copyGate.ch:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()
	info := createKeyChannel(t, upstream, "image-model-"+suffix, model.ProtocolOpenAIImage, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
	})
	group := createTestGroup(t, groupName, model.GroupModeManual, []int{info.grants["primary"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	imageBody := fmt.Sprintf(`{"model":%q,"prompt":"a cat"}`, groupName)
	rawCh := startRawHTTPRequest(context.Background(), server.URL+"/v1/images/generations", imageBody)
	select {
	case <-firstWritten:
	case <-time.After(3 * time.Second):
		t.Fatalf("image upstream did not write first chunk")
	}
	raw := waitRawHTTPResult(t, rawCh, 3*time.Second)
	if raw.err != nil || raw.resp == nil {
		t.Fatalf("image streaming request error: %v", raw.err)
	}
	if raw.resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(raw.resp.Body)
		_ = raw.resp.Body.Close()
		t.Fatalf("image streaming status=%d body=%s, want 200", raw.resp.StatusCode, body)
	}
	// 响应复制尚未结束: 槽必须保持占用。
	if got := keyConcurrency.Active(info.keyIDs["primary"]); got != 1 {
		_ = raw.resp.Body.Close()
		t.Fatalf("active during image response copy = %d, want 1", got)
	}
	// 响应复制进行期间, 新的图片请求应等待而不是复用仍在进行的槽。
	waitingReq := startImageRequest(context.Background(), server.URL, groupName)
	waitRequestCount(t, groupName, 2, 2*time.Second)
	if hits.Load() != 1 {
		t.Fatalf("second image request reached upstream while first copy in progress: hits=%d", hits.Load())
	}

	copyGate.Release()
	bodyCh := make(chan string, 1)
	go func() {
		rawBody, _ := io.ReadAll(raw.resp.Body)
		_ = raw.resp.Body.Close()
		bodyCh <- string(rawBody)
	}()
	var copied string
	select {
	case copied = <-bodyCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("image response copy did not finish after upstream released")
	}
	if !strings.Contains(copied, "b64_json") {
		t.Fatalf("image response body incomplete: %s", copied)
	}
	requireSuccessResult(t, waitChatResult(t, waitingReq, 3*time.Second), "image request after copy")
	waitFinishedRequestStates(t, groupName, 2, 2*time.Second)
	waitActiveZero(t, info.keyIDs["primary"])
	if hits.Load() != 2 {
		t.Fatalf("image upstream hits = %d, want 2", hits.Load())
	}
}

func TestKeyConcurrencyNestedGroupOverflow(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("kc-nested")
	parentName := "group-parent-" + suffix
	childName := "group-child-" + suffix
	primaryGate := newTestGate()
	backupGate := newTestGate()
	t.Cleanup(primaryGate.Release)
	t.Cleanup(backupGate.Release)
	upstream := newGatedJSONUpstream(t, testOpenAIChatResponseBody, "application/json", map[string]<-chan struct{}{
		"Bearer sk-primary": primaryGate.ch,
		"Bearer sk-backup":  backupGate.ch,
	})
	info := createKeyChannel(t, upstream.server, "model-"+suffix, model.ProtocolOpenAIChatCompletion, []model.ChannelKeyConfig{
		testKeyConfig("primary", "sk-primary", 1),
		testKeyConfig("backup", "sk-backup", 1),
	})
	child := createTestGroup(t, childName, model.GroupModeFailover, []int{info.grants["primary"]}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MaxTotalAttempts = 1
	})
	parent := createNestedRelayGroup(t, parentName, model.GroupModeFailover, []model.GroupItemInput{
		{ChildGroupID: child.ID},
		{ChannelGrantID: info.grants["backup"]},
	}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	t.Cleanup(func() {
		ResetRouteState(parent.ID)
		ResetRouteState(child.ID)
	})
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	req1 := startChatRequest(context.Background(), server.URL, parentName)
	upstream.waitStarted(t, "Bearer sk-primary")
	req2 := startChatRequest(context.Background(), server.URL, parentName)
	upstream.waitStarted(t, "Bearer sk-backup")
	primaryGate.Release()
	backupGate.Release()
	requireSuccessResult(t, waitChatResult(t, req1, 3*time.Second), "nested primary")
	requireSuccessResult(t, waitChatResult(t, req2, 3*time.Second), "nested overflow")
	waitActiveZero(t, info.keyIDs["primary"], info.keyIDs["backup"])

	if state := RouteStateOf(parent); len(state.Cooldowns) != 0 {
		t.Fatalf("nested parent busy skip must not cool members: %+v", state.Cooldowns)
	}
	if childState := RouteStateOf(child); childState.CurrentItemID != 0 || len(childState.Cooldowns) != 0 {
		t.Fatalf("nested child route state should stay untouched: %+v", childState)
	}
	finished := waitFinishedRequestStates(t, parentName, 2, 2*time.Second)
	for _, requestState := range finished {
		if requestState.Status != StatusSuccess || requestState.GroupID != parent.ID || requestState.Round != 1 {
			t.Fatalf("nested finished state = %+v, want success under parent group on first attempt", requestState)
		}
	}
}
