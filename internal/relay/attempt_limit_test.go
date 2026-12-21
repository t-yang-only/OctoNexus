package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

func setTestRoutePolicyDefaults(t *testing.T, cfg model.GroupRelayConfig) {
	t.Helper()
	key := model.SettingKeyRoutePolicyDefaults
	old, err := op.SettingGetString(key)
	if err != nil || old == "" {
		old = model.DefaultRoutePolicyDefaultsJSON()
	}
	payload, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal route policy defaults: %v", err)
	}
	if err := op.SettingSetString(key, string(payload)); err != nil {
		t.Fatalf("set route policy defaults: %v", err)
	}
	t.Cleanup(func() {
		_ = op.SettingSetString(key, old)
	})
}

func failingTestServer(hits *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream boom"}}`))
	}))
}

func waitFinishedRequestState(t *testing.T, modelName string, timeouts ...time.Duration) RequestState {
	t.Helper()
	timeout := 3 * time.Second
	if len(timeouts) > 0 && timeouts[0] > 0 {
		timeout = timeouts[0]
	}
	deadline := time.Now().Add(timeout)
	for {
		snapshot, stream := OpenRequestStream()
		CloseRequestStream(stream)
		var found *RequestState
		for i := range snapshot {
			if snapshot[i].Model != modelName {
				continue
			}
			if found == nil || snapshot[i].ID > found.ID {
				state := snapshot[i]
				found = &state
			}
		}
		if found != nil && found.Status != StatusRunning && found.Status != StatusCommitted {
			return *found
		}
		if time.Now().After(deadline) {
			t.Fatalf("request state for %q not finished within %s: %+v", modelName, timeout, found)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestMaxTotalAttemptsManualModeStopsAtLimit(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("limit-manual")
	groupName := "group-" + suffix
	var hits atomic.Int32
	upstream := failingTestServer(&hits)
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 2 // 手动模式不会冷却成员, 必须由总尝试上限终止重试。
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 2
	})
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	started := time.Now()
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
		fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := httpBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, raw)
	}
	if elapsed := time.Since(started); elapsed < 900*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("elapsed=%s, want one retry interval and stop", elapsed)
	}
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.Error.Message == "" {
		t.Fatalf("protocol error body invalid: %s (err=%v)", raw, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("upstream hits=%d, want 2", hits.Load())
	}
	state := findFinishedRequestState(t, groupName)
	if state.Status != StatusFailed || state.Round != 2 || state.Error == "" {
		t.Fatalf("failed state=%+v", state)
	}
}

func TestMaxTotalAttemptsFailoverStopsBeforeNextMember(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("limit-failover")
	groupName := "group-" + suffix
	var hits [3]atomic.Int32
	grants := make([]int, 0, 3)
	for i := 0; i < 3; i++ {
		upstream := failingTestServer(&hits[i])
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, fmt.Sprintf("model-%s-%d", suffix, i), model.ProtocolOpenAIChatCompletion, nil)
		grants = append(grants, grantID)
	}
	group := createTestGroup(t, groupName, model.GroupModeFailover, grants, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 2
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
		fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := httpBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, raw)
	}
	if hits[0].Load() != 1 || hits[1].Load() != 1 || hits[2].Load() != 0 {
		t.Fatalf("hits=[%d %d %d], want [1 1 0]", hits[0].Load(), hits[1].Load(), hits[2].Load())
	}
	state := findFinishedRequestState(t, groupName)
	if state.Status != StatusFailed || state.Round != 2 {
		t.Fatalf("failed state=%+v", state)
	}
}

func TestMaxTotalAttemptsNormalSuccessUnaffected(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("limit-success")
	groupName := "group-" + suffix
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testOpenAIChatResponseBody))
	}))
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MaxTotalAttempts = 1
	})
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
		fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := httpBody(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"chat.completion"`) {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d, want 1", hits.Load())
	}
	state := findFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess || state.Round != 1 {
		t.Fatalf("success state=%+v", state)
	}
}

func TestClientCancellationStopsRetriesEarly(t *testing.T) {
	Clear()
	defer Clear()

	t.Run("during upstream request", func(t *testing.T) {
		suffix := uniqueTestName("cancel-upstream")
		groupName := "group-" + suffix
		var hits atomic.Int32
		release := make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}))
		defer upstream.Close()
		defer close(release)
		_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 2
			cfg.MemberRetryIntervalSeconds = 1
			cfg.MaxTotalAttempts = 5
		})
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/completions",
			strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		done := make(chan error, 1)
		go func() {
			resp, doErr := http.DefaultClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			done <- doErr
		}()
		deadline := time.Now().Add(2 * time.Second)
		for hits.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream hits before cancel = %d, want 1", hits.Load())
		}
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("client request did not stop after cancellation")
		}
		state := waitFinishedRequestState(t, groupName, 2*time.Second)
		if state.Status != StatusCanceled {
			t.Fatalf("state status=%s error=%s, want canceled", state.Status, state.Error)
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream retried after cancellation: hits=%d", hits.Load())
		}
	})

	t.Run("during retry wait", func(t *testing.T) {
		suffix := uniqueTestName("cancel-wait")
		groupName := "group-" + suffix
		var hits atomic.Int32
		upstream := failingTestServer(&hits)
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 2
			cfg.MemberRetryIntervalSeconds = 1
			cfg.MaxTotalAttempts = 5
		})
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/completions",
			strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		done := make(chan error, 1)
		started := time.Now()
		go func() {
			resp, doErr := http.DefaultClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			done <- doErr
		}()
		deadline := time.Now().Add(2 * time.Second)
		for hits.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("client request did not stop after cancellation during wait")
		}
		if elapsed := time.Since(started); elapsed > 900*time.Millisecond {
			t.Fatalf("cancellation did not stop wait promptly: elapsed=%s", elapsed)
		}
		state := waitFinishedRequestState(t, groupName, 2*time.Second)
		if state.Status != StatusCanceled {
			t.Fatalf("state status=%s error=%s, want canceled", state.Status, state.Error)
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream retried after cancellation: hits=%d", hits.Load())
		}
	})
}

func TestAttemptLimitAnthropicProtocolError(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("limit-anthropic")
	groupName := "group-" + suffix
	var hits atomic.Int32
	upstream := failingTestServer(&hits)
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolAnthropicMessage, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 1
	})
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/messages",
		fmt.Sprintf(`{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := httpBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, raw)
	}
	var parsed struct {
		Type  string `json:"type"`
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.Type != "error" || parsed.Error.Message == "" {
		t.Fatalf("anthropic protocol error body invalid: %s (err=%v)", raw, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d, want 1", hits.Load())
	}
}

func TestImageMaxTotalAttemptsStopsFailover(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("limit-image")
	groupName := "group-" + suffix
	var hits [3]atomic.Int32
	grants := make([]int, 0, 3)
	for i := 0; i < 3; i++ {
		upstream := failingTestServer(&hits[i])
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, fmt.Sprintf("image-%s-%d", suffix, i), model.ProtocolOpenAIImage, nil)
		grants = append(grants, grantID)
	}
	group := createTestGroup(t, groupName, model.GroupModeFailover, grants, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberCooldownSeconds = 60
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 2
	})
	t.Cleanup(func() { ResetRouteState(group.ID) })
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/images/generations",
		fmt.Sprintf(`{"model":%q,"prompt":"x"}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := httpBody(t, resp)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, raw)
	}
	if hits[0].Load() != 1 || hits[1].Load() != 1 || hits[2].Load() != 0 {
		t.Fatalf("hits=[%d %d %d], want [1 1 0]", hits[0].Load(), hits[1].Load(), hits[2].Load())
	}
	state := findFinishedRequestState(t, groupName)
	if state.Status != StatusFailed {
		t.Fatalf("image failed state=%+v", state)
	}
}

func TestEffectiveRoutePolicyInheritOverridesBehavior(t *testing.T) {
	Clear()
	defer Clear()

	t.Run("channel max attempts cooldown and total attempts override global", func(t *testing.T) {
		global := model.DefaultGroupRelayConfig()
		global.MemberMaxAttempts = 5
		global.MemberRetryIntervalSeconds = 1
		global.MemberNonStreamResponseTimeoutSeconds = 5
		global.MemberCooldownSeconds = 120
		global.MaxTotalAttempts = 8
		setTestRoutePolicyDefaults(t, global)

		suffix := uniqueTestName("policy-inherit")
		groupName := "group-" + suffix
		var hits atomic.Int32
		upstream := failingTestServer(&hits)
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
			detail.RoutePolicy = model.RoutePolicy{
				MemberMaxAttempts:     relayIntPtr(1),
				MemberCooldownSeconds: relayIntPtr(2),
				MaxTotalAttempts:      relayIntPtr(1),
			}
		})
		group, err := op.GroupCreate(&model.GroupCreateRequest{
			Name:            groupName,
			Mode:            model.GroupModeFailover,
			RoutePolicyMode: model.GroupRoutePolicyModeInherit,
			RelayConfig:     model.DefaultGroupRelayConfig(), // inherit 模式应忽略分组自身配置。
			Items:           []model.GroupItemInput{{ChannelGrantID: grantID}},
		}, context.Background())
		if err != nil {
			t.Fatalf("create inherit group: %v", err)
		}
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		raw, _ := httpBody(t, resp)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, raw)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits=%d, want 1 from channel max_total_attempts override", hits.Load())
		}
		state := RouteStateOf(*group)
		if len(state.Cooldowns) != 1 {
			t.Fatalf("cooldowns=%+v, want one cooled member", state.Cooldowns)
		}
		now := time.Now().UnixMilli()
		for _, deadline := range state.Cooldowns {
			if delta := deadline - now; delta < 500 || delta > 5000 {
				t.Fatalf("cooldown deadline delta=%dms, want channel override ~2s (not global 120s)", delta)
			}
		}
	})

	t.Run("channel timeout override returns 504", func(t *testing.T) {
		global := model.DefaultGroupRelayConfig()
		global.MemberMaxAttempts = 3
		global.MemberRetryIntervalSeconds = 1
		global.MemberNonStreamResponseTimeoutSeconds = 5
		global.MaxTotalAttempts = 8
		setTestRoutePolicyDefaults(t, global)

		suffix := uniqueTestName("policy-timeout")
		groupName := "group-" + suffix
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.ReadAll(r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(4 * time.Second):
			}
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
			detail.RoutePolicy = model.RoutePolicy{
				MemberMaxAttempts:                     relayIntPtr(1),
				MemberNonStreamResponseTimeoutSeconds: relayIntPtr(1),
				MaxTotalAttempts:                      relayIntPtr(1),
			}
		})
		group, err := op.GroupCreate(&model.GroupCreateRequest{
			Name:            groupName,
			Mode:            model.GroupModeFailover,
			RoutePolicyMode: model.GroupRoutePolicyModeInherit,
			RelayConfig:     model.DefaultGroupRelayConfig(),
			Items:           []model.GroupItemInput{{ChannelGrantID: grantID}},
		}, context.Background())
		if err != nil {
			t.Fatalf("create inherit timeout group: %v", err)
		}
		t.Cleanup(func() { ResetRouteState(group.ID) })
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		started := time.Now()
		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		raw, _ := httpBody(t, resp)
		elapsed := time.Since(started)
		if resp.StatusCode != http.StatusGatewayTimeout {
			t.Fatalf("status=%d body=%s, want 504", resp.StatusCode, raw)
		}
		if elapsed < 900*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("elapsed=%s, want channel timeout override ~1s (not global 5s)", elapsed)
		}
		if hits.Load() != 1 {
			t.Fatalf("hits=%d, want 1", hits.Load())
		}
	})

	t.Run("custom mode ignores channel override", func(t *testing.T) {
		suffix := uniqueTestName("policy-custom")
		groupName := "group-" + suffix
		var hits atomic.Int32
		upstream := failingTestServer(&hits)
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, "model-"+suffix, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
			detail.RoutePolicy = model.RoutePolicy{MaxTotalAttempts: relayIntPtr(1)}
		})
		cfg := model.DefaultGroupRelayConfig()
		cfg.MemberMaxAttempts = 2
		cfg.MemberRetryIntervalSeconds = 1
		cfg.MaxTotalAttempts = 2
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(config *model.GroupRelayConfig) {
			*config = cfg
		})
		apiKeyID := createTestAPIKey(t)
		server := httptest.NewServer(newForwardTestEngine(apiKeyID))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		raw, _ := httpBody(t, resp)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status=%d body=%s, want 502", resp.StatusCode, raw)
		}
		if hits.Load() != 2 {
			t.Fatalf("hits=%d, want 2 from custom group config (channel max_total_attempts=1 ignored)", hits.Load())
		}
	})
}
