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
	origBase := concurrencyProbeBaselinePause
	origConfirm := concurrencyProbeConfirmCooldown

	concurrencyProbeRequestTimeout = 3 * time.Second
	concurrencyProbeTotalTimeout = 15 * time.Second
	concurrencyProbeHoldWindow = 250 * time.Millisecond
	concurrencyProbeBaselinePause = 20 * time.Millisecond
	concurrencyProbeConfirmCooldown = 35 * time.Millisecond

	t.Cleanup(func() {
		concurrencyProbeRequestTimeout = origReq
		concurrencyProbeTotalTimeout = origTotal
		concurrencyProbeHoldWindow = origHold
		concurrencyProbeBaselinePause = origBase
		concurrencyProbeConfirmCooldown = origConfirm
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
		case <-time.After(500 * time.Millisecond):
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	return server, &totalCalls
}

func TestProbeChannelKeyConcurrencyBurstAndConfirm(t *testing.T) {
	withFastConcurrencyProbeTimings(t)

	cases := []struct {
		name            string
		upstreamLimit   int32
		maxProbe        int
		wantRecommended int
		wantCeiling     bool
		wantWaves       int
	}{
		{name: "limit 1 skips confirm wave", upstreamLimit: 1, maxProbe: 8, wantRecommended: 1, wantCeiling: false, wantWaves: 2},
		{name: "limit 3 burst then confirm", upstreamLimit: 3, maxProbe: 8, wantRecommended: 3, wantCeiling: false, wantWaves: 3},
		{name: "limit 5 burst then confirm", upstreamLimit: 5, maxProbe: 10, wantRecommended: 5, wantCeiling: false, wantWaves: 3},
		{name: "reaches ceiling in 2 waves", upstreamLimit: 20, maxProbe: 6, wantRecommended: 6, wantCeiling: true, wantWaves: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream, _ := newConcurrencyLimitedSSEServer(t, tc.upstreamLimit, "/v1/chat/completions")
			defer upstream.Close()

			modelName := "deepseek-chat-" + uniqueTestName("conc-burst")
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
			if len(result.Waves) != tc.wantWaves {
				t.Fatalf("len(Waves)=%d want %d; waves=%+v", len(result.Waves), tc.wantWaves, result.Waves)
			}
			if result.Waves[0].Concurrency != 1 || result.Waves[0].Succeeded != 1 {
				t.Fatalf("expected baseline wave 1 to pass: %+v", result.Waves)
			}
			if result.Waves[1].Concurrency != tc.maxProbe {
				t.Fatalf("expected burst wave concurrency=%d, got %+v", tc.maxProbe, result.Waves[1])
			}
			if tc.wantWaves == 3 {
				if result.Waves[2].Concurrency != tc.wantRecommended || result.Waves[2].Succeeded != tc.wantRecommended {
					t.Fatalf("expected confirm wave %d/%d, got %+v", tc.wantRecommended, tc.wantRecommended, result.Waves[2])
				}
			}
		})
	}
}

func TestSelectPreferredConcurrencyModelAvoidsNonChatAndPrefersCheap(t *testing.T) {
	t.Run("skips image/video/audio/embedding and prefers deepseek-chat", func(t *testing.T) {
		models := []string{
			"cogview-4",
			"dall-e-3",
			"flux-1.1-pro",
			"gemini-2.5-flash-image",
			"gpt-image-1",
			"claude-opus-4",
			"deepseek-reasoner",
			"deepseek-chat",
			"text-embedding-3-large",
			"whisper-1",
		}
		got := selectPreferredConcurrencyModel(models)
		if got != "deepseek-chat" {
			t.Fatalf("selectPreferredConcurrencyModel=%q want deepseek-chat", got)
		}
	})

	t.Run("prefers mini/flash over flagship when no deepseek", func(t *testing.T) {
		models := []string{
			"gpt-image-1",
			"claude-opus-4-1",
			"gpt-4o",
			"gpt-4o-mini",
			"sora-2",
		}
		got := selectPreferredConcurrencyModel(models)
		if got != "gpt-4o-mini" {
			t.Fatalf("selectPreferredConcurrencyModel=%q want gpt-4o-mini", got)
		}
	})

	t.Run("returns empty if only non-chat models exist", func(t *testing.T) {
		models := []string{"dall-e-3", "gpt-image-1", "flux-pro", "text-embedding-3-small", "tts-1", "whisper-1", "sora-2"}
		if got := selectPreferredConcurrencyModel(models); got != "" {
			t.Fatalf("expected empty for non-chat models only, got %q", got)
		}
	})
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
		Model:    "deepseek-chat",
		MaxProbe: 6,
	})
	if err != nil {
		t.Fatalf("inline ProbeChannelKeyConcurrency failed: %v", err)
	}
	if !result.OK || result.Protocol != model.ProtocolOpenAIResponse || result.RecommendedConcurrency != 2 || result.ReachedCeiling {
		t.Fatalf("unexpected inline fallback result: %+v", result)
	}
	if result.KeyName != "key-draft" || result.Model != "deepseek-chat" {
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

	modelName := "deepseek-chat-" + uniqueTestName("conc-unauth")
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
	modelName := "deepseek-chat-" + uniqueTestName("conc-sideeffect")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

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
		MaxProbe:  5,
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
