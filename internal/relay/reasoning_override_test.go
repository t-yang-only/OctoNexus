package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/tidwall/gjson"
)

const testAnthropicResponseBody = `{"id":"msg_test","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
const testOpenAIChatResponseBody = `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`

func newForwardTestEngine(apiKeyID int) *gin.Engine {
	return newRelayTestEngine(apiKeyID, nil, func(engine *gin.Engine) {
		engine.POST("/v1/chat/completions", Forward(llm.APIFormatOpenAIChatCompletion))
		engine.POST("/v1/responses", Forward(llm.APIFormatOpenAIResponse))
		engine.POST("/v1/messages", Forward(llm.APIFormatAnthropicMessage))
	})
}

func TestExtractEffectiveReasoningEffort(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "anthropic output_config normalized", body: `{"output_config":{"effort":"  HIGH "}}`, want: "high"},
		{name: "responses reasoning effort", body: `{"reasoning":{"effort":"XHigh"}}`, want: "xhigh"},
		{name: "chat reasoning_effort", body: `{"reasoning_effort":"Low"}`, want: "low"},
		{name: "output_config precedence", body: `{"output_config":{"effort":"max"},"reasoning_effort":"low"}`, want: "max"},
		{name: "reasoning object precedence over thinking", body: `{"reasoning":{"effort":"medium"},"thinking":{"type":"disabled"}}`, want: "medium"},
		{name: "thinking adaptive", body: `{"thinking":{"type":"adaptive"}}`, want: "high"},
		{name: "thinking disabled", body: `{"thinking":{"type":"disabled"}}`, want: "none"},
		{name: "thinking between_tools", body: `{"thinking":{"type":"between_tools"}}`, want: "none"},
		{name: "thinking enabled low budget", body: `{"thinking":{"type":"enabled","budget_tokens":5000}}`, want: "low"},
		{name: "thinking enabled medium budget", body: `{"thinking":{"type":"enabled","budget_tokens":15000}}`, want: "medium"},
		{name: "thinking enabled high budget", body: `{"thinking":{"type":"enabled","budget_tokens":30000}}`, want: "high"},
		{name: "thinking enabled xhigh budget", body: `{"thinking":{"type":"enabled","budget_tokens":60000}}`, want: "xhigh"},
		{name: "thinking enabled no budget", body: `{"thinking":{"type":"ENABLED"}}`, want: "medium"},
		{name: "adaptive output effort overrides default", body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}}`, want: "low"},
		{name: "non-string effort ignored", body: `{"reasoning_effort":123}`, want: ""},
		{name: "no effort field", body: `{"model":"m","messages":[]}`, want: ""},
		{name: "invalid json", body: `{not-json`, want: ""},
		{name: "empty body", body: ``, want: ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractEffectiveReasoningEffort([]byte(tt.body)); got != tt.want {
				t.Fatalf("extractEffectiveReasoningEffort(%s)=%q want %q", tt.body, got, tt.want)
			}
		})
	}
}

func TestRequestStateReasoningEffortLifecycleAndPublish(t *testing.T) {
	Clear()
	defer Clear()
	request := newRequestState(context.Background(), "lifecycle-model", " HIGH ", 0, model.ProtocolOpenAIChatCompletion, "{}", 0)
	if request.ClientReasoningEffort != "high" || request.ReasoningEffort != "high" {
		t.Fatalf("initial baseline=%q effective=%q", request.ClientReasoningEffort, request.ReasoningEffort)
	}

	request.setReasoningEffort(" LOW ")
	request.startRound(func() {}, 1, "channel", "key", "upstream-model", model.ProtocolOpenAIChatCompletion)
	request.setReasoningEffort("low")

	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	var found *RequestState
	for i := range snapshot {
		if snapshot[i].ID == request.ID {
			state := snapshot[i]
			found = &state
		}
	}
	if found == nil {
		t.Fatalf("request state not published")
	}
	if found.ClientReasoningEffort != "high" || found.ReasoningEffort != "low" {
		t.Fatalf("published state baseline=%q effective=%q", found.ClientReasoningEffort, found.ReasoningEffort)
	}
	raw, err := json.Marshal(found)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if gjson.GetBytes(raw, "reasoning_effort").String() != "low" {
		t.Fatalf("reasoning_effort json=%s", string(raw))
	}
	if gjson.GetBytes(raw, "client_reasoning_effort").String() != "high" {
		t.Fatalf("client_reasoning_effort json=%s", string(raw))
	}

	// 新一轮开始必须先回到客户端基线, 再由本轮覆盖更新。
	request.startRound(func() {}, 2, "channel2", "key", "upstream-model-2", model.ProtocolAnthropicMessage)
	snapshot, stream = OpenRequestStream()
	CloseRequestStream(stream)
	for i := range snapshot {
		if snapshot[i].ID == request.ID && snapshot[i].ReasoningEffort != "high" {
			t.Fatalf("startRound did not reset effective effort: %q", snapshot[i].ReasoningEffort)
		}
	}
	request.markFailed(errors.New("done"), "", nil)
}

func TestReasoningEffortOverridePassthroughAndConverted(t *testing.T) {
	Clear()
	defer Clear()

	cases := []struct {
		name               string
		clientPath         string
		clientBody         func(groupName string) string
		protocols          model.Protocol
		paramOverride      string
		upstreamPath       string
		upstreamResponse   string
		upstreamEffortPath string
		wantEffort         string
	}{
		{
			name:       "anthropic passthrough output_config high to low",
			clientPath: "/v1/messages",
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"high"}}`, groupName)
			},
			protocols:          model.ProtocolAnthropicMessage,
			paramOverride:      `{"output_config":{"effort":"low"}}`,
			upstreamPath:       "/v1/messages",
			upstreamResponse:   testAnthropicResponseBody,
			upstreamEffortPath: "output_config.effort",
			wantEffort:         "low",
		},
		{
			name:       "openai chat passthrough reasoning_effort override",
			clientPath: "/v1/chat/completions",
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`, groupName)
			},
			protocols:          model.ProtocolOpenAIChatCompletion,
			paramOverride:      `{"reasoning_effort":"low"}`,
			upstreamPath:       "/v1/chat/completions",
			upstreamResponse:   testOpenAIChatResponseBody,
			upstreamEffortPath: "reasoning_effort",
			wantEffort:         "low",
		},
		{
			name:       "converted openai chat to anthropic output_config override",
			clientPath: "/v1/chat/completions",
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`, groupName)
			},
			protocols:          model.ProtocolAnthropicMessage,
			paramOverride:      `{"output_config":{"effort":"low"}}`,
			upstreamPath:       "/v1/messages",
			upstreamResponse:   testAnthropicResponseBody,
			upstreamEffortPath: "output_config.effort",
			wantEffort:         "low",
		},
		{
			name:       "converted anthropic to openai chat reasoning_effort override",
			clientPath: "/v1/messages",
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"max_tokens":32,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"high"}}`, groupName)
			},
			protocols:          model.ProtocolOpenAIChatCompletion,
			paramOverride:      `{"reasoning_effort":"low"}`,
			upstreamPath:       "/v1/chat/completions",
			upstreamResponse:   testOpenAIChatResponseBody,
			upstreamEffortPath: "reasoning_effort",
			wantEffort:         "low",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suffix := uniqueTestName("reasoning")
			groupName := "group-" + suffix
			channelModelName := "model-" + suffix
			upstreamBodies := make(chan []byte, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read upstream body: %v", err)
				}
				if r.URL.Path != tc.upstreamPath {
					t.Errorf("upstream path=%q want %q", r.URL.Path, tc.upstreamPath)
				}
				// OpenAI 出站使用 Bearer, Anthropic 出站使用 x-api-key, 两者都证明渠道凭据已写入。
				if r.Header.Get("Authorization") != "Bearer upstream-secret" && r.Header.Get("X-Api-Key") != "upstream-secret" {
					t.Errorf("upstream auth=%q x-api-key=%q", r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"))
				}
				upstreamBodies <- body
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.upstreamResponse))
			}))
			defer upstream.Close()

			_, grantID := createTestChannelForServer(t, upstream, channelModelName, tc.protocols, func(detail *model.ChannelDetail) {
				detail.ParamOverride = tc.paramOverride
			})
			createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
			apiKeyID := createTestAPIKey(t)
			server := httptest.NewServer(newForwardTestEngine(apiKeyID))
			defer server.Close()

			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+tc.clientPath, tc.clientBody(groupName), nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, string(respBody))
			}

			var upstreamBody []byte
			select {
			case upstreamBody = <-upstreamBodies:
			case <-time.After(time.Second):
				t.Fatalf("upstream request not received")
			}
			gotUpstreamEffort := gjson.GetBytes(upstreamBody, tc.upstreamEffortPath).String()
			if gotUpstreamEffort != tc.wantEffort {
				t.Fatalf("upstream %s=%q want %q; body=%s", tc.upstreamEffortPath, gotUpstreamEffort, tc.wantEffort, string(upstreamBody))
			}

			state := findFinishedRequestState(t, groupName)
			if state.Status != StatusSuccess {
				t.Fatalf("state status=%s error=%s", state.Status, state.Error)
			}
			if state.ClientReasoningEffort != "high" {
				t.Fatalf("client baseline effort=%q want high", state.ClientReasoningEffort)
			}
			if state.ReasoningEffort != tc.wantEffort {
				t.Fatalf("effective reasoning effort=%q want %q", state.ReasoningEffort, tc.wantEffort)
			}
		})
	}
}

func TestReasoningEffortResetsOnRetryWithoutOverride(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("retry-reset")
	groupName := "group-" + suffix
	modelA := "model-a-" + suffix
	modelB := "model-b-" + suffix

	var hitsA, hitsB atomic.Int32
	bodiesA := make(chan []byte, 1)
	bodiesB := make(chan []byte, 1)
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		body, _ := io.ReadAll(r.Body)
		bodiesA <- body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		body, _ := io.ReadAll(r.Body)
		bodiesB <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testOpenAIChatResponseBody))
	}))
	defer upstreamB.Close()

	// 第一轮渠道带 reasoning_effort=low 覆盖并失败; 第二轮渠道无覆盖, 必须回到客户端基线 high。
	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"reasoning_effort":"low"}`
	})
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIChatCompletion, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
	})
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newForwardTestEngine(apiKeyID))
	defer server.Close()

	// 订阅请求状态流, 验证第一轮覆盖值发布与第二轮恢复基线都通过状态流可见。
	_, stream := OpenRequestStream()
	var updatesMu sync.Mutex
	var updates []RequestState
	collectorDone := make(chan struct{})
	go func() {
		defer close(collectorDone)
		for state := range stream {
			if state.Model != groupName {
				continue
			}
			updatesMu.Lock()
			updates = append(updates, state)
			updatesMu.Unlock()
		}
	}()

	clientBody := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`, groupName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", clientBody, nil)
	if err != nil {
		fail := err
		CloseRequestStream(stream)
		<-collectorDone
		t.Fatalf("request: %v", fail)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	CloseRequestStream(stream)
	<-collectorDone
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(respBody))
	}

	var bodyA, bodyB []byte
	select {
	case bodyA = <-bodiesA:
	case <-time.After(time.Second):
		t.Fatalf("upstream A not called")
	}
	select {
	case bodyB = <-bodiesB:
	case <-time.After(time.Second):
		t.Fatalf("upstream B not called")
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("hitsA=%d hitsB=%d", hitsA.Load(), hitsB.Load())
	}
	if got := gjson.GetBytes(bodyA, "reasoning_effort").String(); got != "low" {
		t.Fatalf("round 1 upstream reasoning_effort=%q want low body=%s", got, string(bodyA))
	}
	if got := gjson.GetBytes(bodyB, "reasoning_effort").String(); got != "high" {
		t.Fatalf("round 2 upstream reasoning_effort=%q want high body=%s", got, string(bodyB))
	}

	finalState := findFinishedRequestState(t, groupName)
	if finalState.Status != StatusSuccess {
		t.Fatalf("final status=%s error=%s", finalState.Status, finalState.Error)
	}
	if finalState.ClientReasoningEffort != "high" || finalState.ReasoningEffort != "high" {
		t.Fatalf("final state baseline=%q effective=%q want high/high", finalState.ClientReasoningEffort, finalState.ReasoningEffort)
	}

	updatesMu.Lock()
	defer updatesMu.Unlock()
	sawRound1Low := false
	for _, state := range updates {
		if state.Round == 1 && state.ReasoningEffort == "low" {
			sawRound1Low = true
		}
		if state.Round == 2 && state.ReasoningEffort == "low" {
			t.Fatalf("round 2 retained round 1 override: %+v", state)
		}
	}
	if !sawRound1Low {
		t.Fatalf("status stream did not publish round 1 effective effort low; updates=%+v", updates)
	}
	if len(updates) == 0 || updates[len(updates)-1].Status != StatusSuccess || updates[len(updates)-1].ReasoningEffort != "high" {
		t.Fatalf("status stream final update=%+v", updates)
	}
}
