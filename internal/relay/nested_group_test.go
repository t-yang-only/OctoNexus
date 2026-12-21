package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

func createNestedRelayGroup(t *testing.T, name string, mode model.GroupMode, items []model.GroupItemInput, configure func(*model.GroupRelayConfig)) model.Group {
	t.Helper()
	cfg := model.DefaultGroupRelayConfig()
	cfg.MemberMaxAttempts = 1
	cfg.MemberRetryIntervalSeconds = 1
	cfg.MemberCooldownSeconds = 60
	if configure != nil {
		configure(&cfg)
	}
	group, err := op.GroupCreate(&model.GroupCreateRequest{
		Name:        name,
		Mode:        mode,
		RelayConfig: cfg,
		Items:       items,
	}, context.Background())
	if err != nil {
		t.Fatalf("create nested relay group: %v", err)
	}
	return *group
}

func TestNestedGroupFailoverRoutesIntoChildGrant(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("nested-failover")
	parentName := "group-parent-" + suffix
	childName := "group-child-" + suffix
	modelA := "model-a-" + suffix
	modelB := "model-b-" + suffix

	var hitsA, hitsB atomic.Int32
	var upstreamModelB atomic.Value
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"try child"}}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		body, _ := io.ReadAll(r.Body)
		upstreamModelB.Store(string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testOpenAIChatResponseBody))
	}))
	defer upstreamB.Close()

	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIChatCompletion, nil)
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIChatCompletion, nil)
	child := createTestGroup(t, childName, model.GroupModeFailover, []int{grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
	})
	parent := createNestedRelayGroup(t, parentName, model.GroupModeFailover, []model.GroupItemInput{
		{ChannelGrantID: grantA},
		{ChildGroupID: child.ID},
	}, nil)

	childSnapshot, err := op.GroupGet(child.ID)
	if err != nil {
		t.Fatalf("GroupGet(child) failed: %v", err)
	}
	if len(childSnapshot.Items) != 1 {
		t.Fatalf("child items len = %d, want 1", len(childSnapshot.Items))
	}
	childLeafItemID := childSnapshot.Items[0].ID

	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	clientBody := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, parentName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", clientBody, nil)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(respBody))
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("hitsA=%d hitsB=%d, want 1/1", hitsA.Load(), hitsB.Load())
	}
	if raw, _ := upstreamModelB.Load().(string); !strings.Contains(raw, modelB) {
		t.Fatalf("child upstream model not rewritten to %q: %s", modelB, raw)
	}

	finalState := findFinishedRequestState(t, parentName)
	if finalState.Status != StatusSuccess || finalState.GroupID != parent.ID {
		t.Fatalf("request state should belong to root group %d: %+v", parent.ID, finalState)
	}
	routeState := RouteStateOf(parent)
	if routeState.GroupID != parent.ID || routeState.CurrentItemID != childLeafItemID {
		t.Fatalf("route state = %+v, want root group %d with child leaf item %d", routeState, parent.ID, childLeafItemID)
	}
	childRouteState := RouteStateOf(child)
	if childRouteState.GroupID != child.ID || childRouteState.CurrentItemID != 0 {
		t.Fatalf("child group should not keep its own route state: %+v", childRouteState)
	}
}

func TestNestedGroupManualRoutesViaChildActiveLeaf(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("nested-manual")
	parentName := "group-manual-parent-" + suffix
	childName := "group-manual-child-" + suffix
	modelA := "model-a-" + suffix
	modelB := "model-b-" + suffix

	var hitsA, hitsB atomic.Int32
	okServer := func(counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(testOpenAIChatResponseBody))
		}))
	}
	upstreamA := okServer(&hitsA)
	defer upstreamA.Close()
	upstreamB := okServer(&hitsB)
	defer upstreamB.Close()

	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIChatCompletion, nil)
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIChatCompletion, nil)
	child := createNestedRelayGroup(t, childName, model.GroupModeManual, []model.GroupItemInput{
		{ChannelGrantID: grantA},
		{ChannelGrantID: grantB},
	}, nil)
	childActiveID := child.Items[1].ID
	if _, err := op.GroupUpdate(child.ID, &model.GroupUpdateRequest{ActiveItemID: &childActiveID}, context.Background()); err != nil {
		t.Fatalf("activate child leaf failed: %v", err)
	}
	parent := createNestedRelayGroup(t, parentName, model.GroupModeManual, []model.GroupItemInput{
		{ChildGroupID: child.ID},
	}, nil)
	parentActiveID := parent.Items[0].ID
	if _, err := op.GroupUpdate(parent.ID, &model.GroupUpdateRequest{ActiveItemID: &parentActiveID}, context.Background()); err != nil {
		t.Fatalf("activate parent child item failed: %v", err)
	}

	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	clientBody := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, parentName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", clientBody, nil)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(respBody))
	}
	if hitsA.Load() != 0 || hitsB.Load() != 1 {
		t.Fatalf("manual nested request hitsA=%d hitsB=%d, want 0/1", hitsA.Load(), hitsB.Load())
	}
	finalState := findFinishedRequestState(t, parentName)
	if finalState.Status != StatusSuccess || finalState.GroupID != parent.ID {
		t.Fatalf("manual nested request state mismatch: %+v", finalState)
	}
}
