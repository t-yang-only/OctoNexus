package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

func withFastConcurrencyProbeTimings(t *testing.T) {
	t.Helper()
	origReq := concurrencyProbeRequestTimeout
	origTotal := concurrencyProbeTotalTimeout
	origHold := concurrencyProbeHoldWindow
	origWave := concurrencyProbeWavePause
	origRL := concurrencyProbeRateLimitPause

	concurrencyProbeRequestTimeout = 3 * time.Second
	concurrencyProbeTotalTimeout = 15 * time.Second
	concurrencyProbeHoldWindow = 180 * time.Millisecond
	concurrencyProbeWavePause = 20 * time.Millisecond
	concurrencyProbeRateLimitPause = 35 * time.Millisecond

	t.Cleanup(func() {
		concurrencyProbeRequestTimeout = origReq
		concurrencyProbeTotalTimeout = origTotal
		concurrencyProbeHoldWindow = origHold
		concurrencyProbeWavePause = origWave
		concurrencyProbeRateLimitPause = origRL
	})
}

// newConcurrencyLimitedSSEServer 模拟真实流式上游: 严格限制同时在途连接数不超过 limit, 超出返回 429。
func newConcurrencyLimitedSSEServer(t *testing.T, limit int32, allowedPath string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var inFlight atomic.Int32
	var totalCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalCalls.Add(1)
		if allowedPath != "" && r.URL.Path != allowedPath {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported endpoint"}}`))
			return
		}
		current := inFlight.Add(1)
		defer inFlight.Add(-1)

		if current > limit {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"concurrency limit exceeded"}}`))
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"id\":\"probe\",\"choices\":[{\"delta\":{\"content\":\"1\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// 短时保持流式响应打开, 直到客户端主动断开或超时。
		select {
		case <-r.Context().Done():
		case <-time.After(400 * time.Millisecond):
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	return server, &totalCalls
}

func TestProbeChannelKeyConcurrencyDetectsExactLimit(t *testing.T) {
	withFastConcurrencyProbeTimings(t)

	cases := []struct {
		name            string
		upstreamLimit   int32
		maxProbe        int
		wantRecommended int
		wantCeiling     bool
	}{
		{name: "limit 1", upstreamLimit: 1, maxProbe: 8, wantRecommended: 1, wantCeiling: false},
		{name: "limit 3", upstreamLimit: 3, maxProbe: 8, wantRecommended: 3, wantCeiling: false},
		{name: "limit 5", upstreamLimit: 5, maxProbe: 12, wantRecommended: 5, wantCeiling: false},
		{name: "reaches ceiling", upstreamLimit: 20, maxProbe: 6, wantRecommended: 6, wantCeiling: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, _ := newConcurrencyLimitedSSEServer(t, tc.upstreamLimit, "/v1/chat/completions")
			defer upstream.Close()

			modelName := "model-" + uniqueTestName("conc-exact")
			channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

			result, err := ProbeChannelKeyConcurrency(context.Background(), ConcurrencyProbeInput{
				ChannelID: channelID,
				KeyName:   "default",
				MaxProbe:  tc.maxProbe,
			})
			if err != nil {
				t.Fatalf("ProbeChannelKeyConcurrency failed: %v", err)
			}
			if !result.OK {
				t.Fatalf("expected OK=true, got %+v", result)
			}
			if result.RecommendedConcurrency != tc.wantRecommended {
				t.Fatalf("RecommendedConcurrency=%d want %d; waves=%+v", result.RecommendedConcurrency, tc.wantRecommended, result.Waves)
			}
			if result.ReachedCeiling != tc.wantCeiling {
				t.Fatalf("ReachedCeiling=%v want %v; waves=%+v", result.ReachedCeiling, tc.wantCeiling, result.Waves)
			}
			if result.Model != modelName || result.KeyName != "default" || result.Protocol != model.ProtocolOpenAIChatCompletion {
				t.Fatalf("unexpected result metadata: %+v", result)
			}
			if len(result.Waves) == 0 || result.Waves[0].Concurrency != 1 || result.Waves[0].Succeeded != 1 {
				t.Fatalf("expected baseline wave 1 to pass: %+v", result.Waves)
			}
		})
	}
}

func TestProbeChannelKeyConcurrencyInlineDraftAndAutoProtocolFallback(t *testing.T) {
	withFastConcurrencyProbeTimings(t)

	// 上游仅接受 /v1/responses 且并发上限为 2。
	upstream, _ := newConcurrencyLimitedSSEServer(t, 2, "/v1/responses")
	defer upstream.Close()

	cfg := &model.ChannelConfig{
		Name:                      "draft-channel",
		Enabled:                   true,
		BaseURL:                   upstream.URL,
		OpenAIChatCompletionPath:  "/v1/chat/completions",
		OpenAIResponsePath:        "/v1/responses",
		AnthropicMessagePath:      "/v1/messages",
		OpenAIImageGenerationPath: "/v1/images/generations",
	}

	result, err := ProbeChannelKeyConcurrency(context.Background(), ConcurrencyProbeInput{
		Channel:  cfg,
		Key:      "sk-draft-secret",
		KeyName:  "key-draft",
		Model:    "gpt-test-conc",
		MaxProbe: 6,
	})
	if err != nil {
		t.Fatalf("inline ProbeChannelKeyConcurrency failed: %v", err)
	}
	if !result.OK || result.Protocol != model.ProtocolOpenAIResponse || result.RecommendedConcurrency != 2 || result.ReachedCeiling {
		t.Fatalf("unexpected inline fallback result: %+v", result)
	}
	if result.KeyName != "key-draft" || result.Model != "gpt-test-conc" {
		t.Fatalf("unexpected inline metadata: %+v", result)
	}
}

func TestProbeChannelKeyConcurrencyBaselineFailureStopsAndRedacts(t *testing.T) {
	withFastConcurrencyProbeTimings(t)

	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid key upstream-secret"}}`))
	}))
	defer upstream.Close()

	modelName := "model-" + uniqueTestName("conc-unauth")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

	result, err := ProbeChannelKeyConcurrency(context.Background(), ConcurrencyProbeInput{
		ChannelID: channelID,
		KeyName:   "default",
		MaxProbe:  8,
	})
	if err != nil {
		t.Fatalf("ProbeChannelKeyConcurrency returned error: %v", err)
	}
	if result.OK || result.RecommendedConcurrency != 0 || len(result.Waves) != 1 {
		t.Fatalf("expected immediate baseline stop: %+v", result)
	}
	if calls.Load() != 1 {
		t.Fatalf("baseline 401 should not trigger concurrent waves, calls=%d", calls.Load())
	}
	if strings.Contains(result.Message, "upstream-secret") || !strings.Contains(result.Message, "[redacted]") {
		t.Fatalf("expected secret redaction in message: %q", result.Message)
	}
}

func TestProbeChannelKeyConcurrencyValidationAndZeroSideEffects(t *testing.T) {
	withFastConcurrencyProbeTimings(t)
	Clear()
	defer Clear()

	upstream, _ := newConcurrencyLimitedSSEServer(t, 2, "/v1/chat/completions")
	defer upstream.Close()
	modelName := "model-" + uniqueTestName("conc-sideeffect")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

	// 校验非法参数
	_, err := ProbeChannelKeyConcurrency(context.Background(), ConcurrencyProbeInput{ChannelID: 0})
	var probeErr *ProbeError
	if !errors.As(err, &probeErr) || probeErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 ProbeError for missing channel, got %v", err)
	}

	_, err = ProbeChannelKeyConcurrency(context.Background(), ConcurrencyProbeInput{
		ChannelID: channelID,
		KeyName:   "missing-key",
	})
	if !errors.As(err, &probeErr) || probeErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 ProbeError for missing key, got %v", err)
	}

	// 验证不会写日志或累加统计
	channelBefore, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatalf("ChannelGet before failed: %v", err)
	}
	var logsBefore int64
	if err := db.GetDB().Model(&model.RequestLog{}).Count(&logsBefore).Error; err != nil {
		t.Fatalf("count logs before failed: %v", err)
	}

	result, err := ProbeChannelKeyConcurrency(context.Background(), ConcurrencyProbeInput{
		ChannelID: channelID,
		KeyName:   "default",
		MaxProbe:  4,
	})
	if err != nil || !result.OK || result.RecommendedConcurrency != 2 {
		t.Fatalf("unexpected probe result: %+v err=%v", result, err)
	}

	channelAfter, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatalf("ChannelGet after failed: %v", err)
	}
	if channelAfter.StatsMetrics != channelBefore.StatsMetrics {
		t.Fatalf("channel stats changed by concurrency probe: before=%+v after=%+v", channelBefore.StatsMetrics, channelAfter.StatsMetrics)
	}
	var logsAfter int64
	if err := db.GetDB().Model(&model.RequestLog{}).Count(&logsAfter).Error; err != nil {
		t.Fatalf("count logs after failed: %v", err)
	}
	if logsAfter != logsBefore {
		t.Fatalf("concurrency probe wrote request logs: before=%d after=%d", logsBefore, logsAfter)
	}
}
