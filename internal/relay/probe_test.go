package relay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/tidwall/gjson"
)

type recordedProbeRequest struct {
	Path    string      // 上游请求路径。
	Headers http.Header // 上游请求头。
	Body    []byte      // 上游请求正文。
}

func newProbeRecordingServer(t *testing.T, requests chan<- recordedProbeRequest, status int, responseBody string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream probe body: %v", err)
		}
		if requests != nil {
			requests <- recordedProbeRequest{Path: r.URL.Path, Headers: r.Header.Clone(), Body: body}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(responseBody))
	}))
}

func TestProbeChannelModelProtocols(t *testing.T) {
	cases := []struct {
		name         string
		protocol     model.Protocol
		wantPath     string
		checkHeaders func(t *testing.T, headers http.Header)
		checkBody    func(t *testing.T, body []byte, modelName string)
	}{
		{
			name:     "openai chat completion",
			protocol: model.ProtocolOpenAIChatCompletion,
			wantPath: "/v1/chat/completions",
			checkHeaders: func(t *testing.T, headers http.Header) {
				if headers.Get("Authorization") != "Bearer upstream-secret" {
					t.Fatalf("chat Authorization=%q", headers.Get("Authorization"))
				}
			},
			checkBody: func(t *testing.T, body []byte, modelName string) {
				if gjson.GetBytes(body, "model").String() != modelName {
					t.Fatalf("chat model=%s body=%s", gjson.GetBytes(body, "model").String(), body)
				}
				if gjson.GetBytes(body, "max_tokens").Int() != 1 {
					t.Fatalf("chat max_tokens=%s body=%s", gjson.GetBytes(body, "max_tokens").Raw, body)
				}
				if gjson.GetBytes(body, "messages.0.role").String() != "user" ||
					gjson.GetBytes(body, "messages.0.content").String() != "ping" {
					t.Fatalf("chat messages=%s", gjson.GetBytes(body, "messages").Raw)
				}
			},
		},
		{
			name:     "openai responses",
			protocol: model.ProtocolOpenAIResponse,
			wantPath: "/v1/responses",
			checkHeaders: func(t *testing.T, headers http.Header) {
				if headers.Get("Authorization") != "Bearer upstream-secret" {
					t.Fatalf("responses Authorization=%q", headers.Get("Authorization"))
				}
			},
			checkBody: func(t *testing.T, body []byte, modelName string) {
				if gjson.GetBytes(body, "model").String() != modelName {
					t.Fatalf("responses model=%s body=%s", gjson.GetBytes(body, "model").String(), body)
				}
				if gjson.GetBytes(body, "max_output_tokens").Int() != 1 {
					t.Fatalf("responses max_output_tokens=%s body=%s", gjson.GetBytes(body, "max_output_tokens").Raw, body)
				}
				if gjson.GetBytes(body, "input").String() != "ping" {
					t.Fatalf("responses input=%s body=%s", gjson.GetBytes(body, "input").Raw, body)
				}
			},
		},
		{
			name:     "anthropic messages",
			protocol: model.ProtocolAnthropicMessage,
			wantPath: "/v1/messages",
			checkHeaders: func(t *testing.T, headers http.Header) {
				if headers.Get("X-Api-Key") != "upstream-secret" {
					t.Fatalf("anthropic X-Api-Key=%q", headers.Get("X-Api-Key"))
				}
				if headers.Get("Anthropic-Version") != "2023-06-01" {
					t.Fatalf("anthropic Anthropic-Version=%q", headers.Get("Anthropic-Version"))
				}
				if headers.Get("Authorization") != "" {
					t.Fatalf("anthropic Authorization should be empty, got %q", headers.Get("Authorization"))
				}
			},
			checkBody: func(t *testing.T, body []byte, modelName string) {
				if gjson.GetBytes(body, "model").String() != modelName {
					t.Fatalf("anthropic model=%s body=%s", gjson.GetBytes(body, "model").String(), body)
				}
				if gjson.GetBytes(body, "max_tokens").Int() != 1 {
					t.Fatalf("anthropic max_tokens=%s body=%s", gjson.GetBytes(body, "max_tokens").Raw, body)
				}
				if gjson.GetBytes(body, "messages.0.role").String() != "user" ||
					gjson.GetBytes(body, "messages.0.content").String() != "ping" {
					t.Fatalf("anthropic messages=%s", gjson.GetBytes(body, "messages").Raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan recordedProbeRequest, 1)
			upstream := newProbeRecordingServer(t, requests, http.StatusOK, `{"ok":true}`)
			defer upstream.Close()
			modelName := "model-" + uniqueTestName("probe")
			channelID, _ := createTestChannelForServer(t, upstream, modelName, tc.protocol, nil)

			result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
			if err != nil {
				t.Fatalf("ProbeChannelModel failed: %v", err)
			}
			if !result.OK || result.ChannelID != channelID || result.Model != modelName ||
				result.KeyName != "default" || result.Protocol != tc.protocol ||
				result.StatusCode != http.StatusOK || result.Message != "" ||
				result.LatencyMS < 0 || result.CheckedAt.IsZero() {
				t.Fatalf("unexpected probe result: %+v", result)
			}
			var captured recordedProbeRequest
			select {
			case captured = <-requests:
			case <-time.After(time.Second):
				t.Fatalf("upstream probe request not received")
			}
			if captured.Path != tc.wantPath {
				t.Fatalf("upstream path=%q want %q", captured.Path, tc.wantPath)
			}
			tc.checkHeaders(t, captured.Headers)
			tc.checkBody(t, captured.Body, modelName)
		})
	}
}

func TestProbeChannelModelSelectionAndValidation(t *testing.T) {
	requests := make(chan recordedProbeRequest, 16)
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		requests <- recordedProbeRequest{Path: r.URL.Path, Headers: r.Header.Clone(), Body: body}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	suffix := uniqueTestName("probe-select")
	modelName := "model-" + suffix
	imageModel := "image-model-" + suffix
	noGrantModel := "no-grant-" + suffix
	disabledGrantModel := "disabled-grant-" + suffix
	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "channel-" + suffix, Enabled: true, BaseURL: upstream.URL},
		Keys: []model.ChannelKeyConfig{
			{Name: "a-enabled", Key: "secret-a", Enabled: true},
			{Name: "b-disabled", Key: "secret-b", Enabled: true},
			{Name: "c-enabled", Key: "secret-c", Enabled: true},
		},
		Models: []string{modelName, imageModel, noGrantModel, disabledGrantModel},
		Grants: []model.ChannelGrantConfig{
			{ModelName: modelName, KeyName: "a-enabled", Protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage | model.ProtocolOpenAIImage},
			{ModelName: modelName, KeyName: "b-disabled", Protocols: model.ProtocolAnthropicMessage},
			{ModelName: modelName, KeyName: "c-enabled", Protocols: model.ProtocolOpenAIResponse},
			{ModelName: imageModel, KeyName: "a-enabled", Protocols: model.ProtocolOpenAIImage},
			{ModelName: disabledGrantModel, KeyName: "b-disabled", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
	created, err := op.ChannelCreate(detail, context.Background())
	if err != nil {
		t.Fatalf("ChannelCreate failed: %v", err)
	}
	// GORM 的 default:true 会把新建凭据的 Enabled=false 写成 true, 故先建后更新为禁用。
	updateDetail := *detail
	updateDetail.ID = created.ID
	updateDetail.Keys[1].Enabled = false
	if _, err := op.ChannelUpdate(&updateDetail, context.Background()); err != nil {
		t.Fatalf("ChannelUpdate disabling key failed: %v", err)
	}
	channelID := created.ID

	assertProbe := func(t *testing.T, keyName string, protocol model.Protocol, wantKey string, wantProtocol model.Protocol, wantPath, wantAuth string) {
		t.Helper()
		result, err := ProbeChannelModel(context.Background(), channelID, modelName, keyName, protocol)
		if err != nil {
			t.Fatalf("ProbeChannelModel(key=%q protocol=%d) failed: %v", keyName, protocol, err)
		}
		if !result.OK || result.KeyName != wantKey || result.Protocol != wantProtocol || result.StatusCode != http.StatusOK {
			t.Fatalf("unexpected probe result for key=%q protocol=%d: %+v", keyName, protocol, result)
		}
		var captured recordedProbeRequest
		select {
		case captured = <-requests:
		case <-time.After(time.Second):
			t.Fatalf("upstream probe request not received")
		}
		if captured.Path != wantPath {
			t.Fatalf("upstream path=%q want %q", captured.Path, wantPath)
		}
		auth := captured.Headers.Get("Authorization")
		if wantProtocol == model.ProtocolAnthropicMessage {
			auth = captured.Headers.Get("X-Api-Key")
		}
		if auth != wantAuth {
			t.Fatalf("upstream auth=%q want %q", auth, wantAuth)
		}
	}

	// 未指定凭据与协议: 取首个启用凭据 a-enabled, 协议按 Chat -> Responses -> Anthropic -> Image 优先选 Chat。
	assertProbe(t, "", 0, "a-enabled", model.ProtocolOpenAIChatCompletion, "/v1/chat/completions", "Bearer secret-a")
	// 指定凭据 c-enabled: 自动协议取其授权的 Responses。
	assertProbe(t, "c-enabled", 0, "c-enabled", model.ProtocolOpenAIResponse, "/v1/responses", "Bearer secret-c")
	// 显式协议覆盖自动优先级。
	assertProbe(t, "a-enabled", model.ProtocolAnthropicMessage, "a-enabled", model.ProtocolAnthropicMessage, "/v1/messages", "secret-a")
	assertProbe(t, "a-enabled", model.ProtocolOpenAIResponse, "a-enabled", model.ProtocolOpenAIResponse, "/v1/responses", "Bearer secret-a")

	callsAfterSuccess := upstreamCalls.Load()
	errorCases := []struct {
		name         string
		channelID    int
		modelName    string
		keyName      string
		protocol     model.Protocol
		wantStatus   int
		wantContains string
	}{
		{name: "empty channel id", channelID: 0, modelName: modelName, wantStatus: http.StatusBadRequest, wantContains: "channel id is required"},
		{name: "empty model", channelID: channelID, modelName: "  ", wantStatus: http.StatusBadRequest, wantContains: "model is required"},
		{name: "unknown channel", channelID: 999999, modelName: modelName, wantStatus: http.StatusNotFound, wantContains: "channel not found"},
		{name: "unknown model", channelID: channelID, modelName: "missing-" + suffix, wantStatus: http.StatusNotFound, wantContains: "not found"},
		{name: "unknown key", channelID: channelID, modelName: modelName, keyName: "missing-key", wantStatus: http.StatusNotFound, wantContains: "channel key"},
		{name: "disabled key", channelID: channelID, modelName: modelName, keyName: "b-disabled", wantStatus: http.StatusBadRequest, wantContains: "disabled"},
		{name: "multi-bit protocol", channelID: channelID, modelName: modelName, protocol: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse, wantStatus: http.StatusBadRequest, wantContains: "invalid protocol"},
		{name: "undefined protocol", channelID: channelID, modelName: modelName, protocol: model.Protocol(1 << 7), wantStatus: http.StatusBadRequest, wantContains: "invalid protocol"},
		{name: "grant lacks protocol", channelID: channelID, modelName: modelName, keyName: "c-enabled", protocol: model.ProtocolOpenAIChatCompletion, wantStatus: http.StatusBadRequest, wantContains: "does not support protocol"},
		{name: "model without grant", channelID: channelID, modelName: noGrantModel, wantStatus: http.StatusBadRequest, wantContains: "has no grant"},
		{name: "model only disabled grant", channelID: channelID, modelName: disabledGrantModel, wantStatus: http.StatusBadRequest, wantContains: "no enabled grant"},
		{name: "explicit image protocol", channelID: channelID, modelName: modelName, protocol: model.ProtocolOpenAIImage, wantStatus: http.StatusBadRequest, wantContains: "image protocol probe is not supported"},
		{name: "auto image only grant", channelID: channelID, modelName: imageModel, wantStatus: http.StatusBadRequest, wantContains: "image protocol probe is not supported"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ProbeChannelModel(context.Background(), tc.channelID, tc.modelName, tc.keyName, tc.protocol)
			if err == nil {
				t.Fatalf("expected error, got result %+v", result)
			}
			var probeErr *ProbeError
			if !errors.As(err, &probeErr) {
				t.Fatalf("error type = %T, want *ProbeError: %v", err, err)
			}
			if probeErr.StatusCode != tc.wantStatus || !strings.Contains(probeErr.Message, tc.wantContains) {
				t.Fatalf("ProbeError = %+v, want status %d contains %q", probeErr, tc.wantStatus, tc.wantContains)
			}
		})
	}
	if got := upstreamCalls.Load(); got != callsAfterSuccess {
		t.Fatalf("validation errors should not call upstream: calls %d -> %d", callsAfterSuccess, got)
	}
}

func TestProbeChannelModelAppliesChannelConfig(t *testing.T) {
	requests := make(chan recordedProbeRequest, 1)
	upstream := newProbeRecordingServer(t, requests, http.StatusOK, `{"ok":true}`)
	defer upstream.Close()
	modelName := "model-" + uniqueTestName("probe-config")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"temperature":0.25,"max_tokens":9,"model":"should-not-override"}`
		detail.CustomHeader = []model.CustomHeader{
			{HeaderKey: "X-Probe-Header", HeaderValue: "probe-yes"},
			{HeaderKey: "Authorization", HeaderValue: "Bearer evil"},
		}
	})

	result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", model.ProtocolOpenAIChatCompletion)
	if err != nil || !result.OK {
		t.Fatalf("ProbeChannelModel failed: result=%+v err=%v", result, err)
	}
	var captured recordedProbeRequest
	select {
	case captured = <-requests:
	case <-time.After(time.Second):
		t.Fatalf("upstream probe request not received")
	}
	if gjson.GetBytes(captured.Body, "temperature").Float() != 0.25 {
		t.Fatalf("param override temperature not applied: %s", captured.Body)
	}
	if gjson.GetBytes(captured.Body, "max_tokens").Int() != 9 {
		t.Fatalf("param override max_tokens not applied: %s", captured.Body)
	}
	if gjson.GetBytes(captured.Body, "model").String() != modelName {
		t.Fatalf("param override must not rewrite model: %s", captured.Body)
	}
	if captured.Headers.Get("X-Probe-Header") != "probe-yes" {
		t.Fatalf("custom header not applied: %q", captured.Headers.Get("X-Probe-Header"))
	}
	if captured.Headers.Get("Authorization") != "Bearer upstream-secret" {
		t.Fatalf("custom header overrode auth header: %q", captured.Headers.Get("Authorization"))
	}
}

func TestProbeChannelModelUpstreamFailureAndSanitization(t *testing.T) {
	t.Run("4xx redacts key echo", func(t *testing.T) {
		requests := make(chan recordedProbeRequest, 1)
		upstream := newProbeRecordingServer(t, requests, http.StatusUnauthorized, `invalid api key upstream-secret`)
		defer upstream.Close()
		modelName := "model-" + uniqueTestName("probe-4xx")
		channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

		result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
		if err != nil {
			t.Fatalf("ProbeChannelModel should return probe result without error: %v", err)
		}
		if result.OK || result.StatusCode != http.StatusUnauthorized || result.CheckedAt.IsZero() ||
			result.LatencyMS < 0 || !strings.Contains(result.Message, "upstream responded 401") {
			t.Fatalf("unexpected 401 probe result: %+v", result)
		}
		if strings.Contains(result.Message, "upstream-secret") || !strings.Contains(result.Message, "[redacted]") {
			t.Fatalf("probe message leaked secret or missing redaction: %q", result.Message)
		}
	})

	t.Run("5xx bounded message", func(t *testing.T) {
		requests := make(chan recordedProbeRequest, 1)
		upstream := newProbeRecordingServer(t, requests, http.StatusServiceUnavailable, strings.Repeat("x", 2000))
		defer upstream.Close()
		modelName := "model-" + uniqueTestName("probe-5xx")
		channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

		result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
		if err != nil {
			t.Fatalf("ProbeChannelModel returned error for 5xx: %v", err)
		}
		if result.OK || result.StatusCode != http.StatusServiceUnavailable || !strings.Contains(result.Message, "upstream responded 503") {
			t.Fatalf("unexpected 503 probe result: %+v", result)
		}
		if utf8.RuneCountInString(result.Message) > probeMaxMessageLength+3 {
			t.Fatalf("probe message not bounded: %d runes", utf8.RuneCountInString(result.Message))
		}
	})
}

func TestProbeChannelModelTimeout(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	defer func() {
		close(release)
		upstream.Close()
	}()
	modelName := "model-" + uniqueTestName("probe-timeout")
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	result, err := ProbeChannelModel(ctx, channelID, modelName, "", 0)
	if err != nil {
		t.Fatalf("ProbeChannelModel timeout returned error: %v", err)
	}
	if result.OK || result.StatusCode != 0 || result.Message != "probe request timed out" ||
		result.CheckedAt.IsZero() || result.LatencyMS < 30 {
		t.Fatalf("unexpected timeout probe result: %+v", result)
	}
}

func TestProbeChannelModelDoesNotTouchStatsLogsOrState(t *testing.T) {
	Clear()
	defer Clear()

	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer upstream.Close()
	modelName := "model-" + uniqueTestName("probe-stats")
	channelID, grantID := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

	channelBefore, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatalf("ChannelGet before probe failed: %v", err)
	}
	grantBefore, err := op.ChannelGrantGet(grantID)
	if err != nil {
		t.Fatalf("ChannelGrantGet before probe failed: %v", err)
	}
	statsBefore, _ := findChannelStatsForTest(t, channelID)
	var logsBefore int64
	if err := db.GetDB().Model(&model.RequestLog{}).Count(&logsBefore).Error; err != nil {
		t.Fatalf("count request logs before probe failed: %v", err)
	}

	successResult, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
	if err != nil || !successResult.OK {
		t.Fatalf("success probe failed: result=%+v err=%v", successResult, err)
	}
	failureResult, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
	if err != nil || failureResult.OK || failureResult.StatusCode != http.StatusInternalServerError {
		t.Fatalf("failure probe unexpected: result=%+v err=%v", failureResult, err)
	}

	channelAfter, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatalf("ChannelGet after probe failed: %v", err)
	}
	if channelAfter.StatsMetrics != channelBefore.StatsMetrics {
		t.Fatalf("channel stats changed by probe: before=%+v after=%+v", channelBefore.StatsMetrics, channelAfter.StatsMetrics)
	}
	grantAfter, err := op.ChannelGrantGet(grantID)
	if err != nil {
		t.Fatalf("ChannelGrantGet after probe failed: %v", err)
	}
	if grantAfter.ChannelModel == nil || grantAfter.ChannelKey == nil ||
		grantAfter.ChannelModel.StatsMetrics != grantBefore.ChannelModel.StatsMetrics ||
		grantAfter.ChannelKey.StatsMetrics != grantBefore.ChannelKey.StatsMetrics {
		t.Fatalf("model/key stats changed by probe: before=%+v/%+v after=%+v/%+v",
			grantBefore.ChannelModel.StatsMetrics, grantBefore.ChannelKey.StatsMetrics,
			grantAfter.ChannelModel.StatsMetrics, grantAfter.ChannelKey.StatsMetrics)
	}
	statsAfter, _ := findChannelStatsForTest(t, channelID)
	if statsAfter.StatsMetrics != statsBefore.StatsMetrics ||
		len(statsAfter.Models) != len(statsBefore.Models) ||
		statsAfter.Models[0].StatsMetrics != statsBefore.Models[0].StatsMetrics {
		t.Fatalf("ChannelStatsList changed by probe: before=%+v after=%+v", statsBefore, statsAfter)
	}
	var logsAfter int64
	if err := db.GetDB().Model(&model.RequestLog{}).Count(&logsAfter).Error; err != nil {
		t.Fatalf("count request logs after probe failed: %v", err)
	}
	if logsAfter != logsBefore {
		t.Fatalf("probe emitted request logs: before=%d after=%d", logsBefore, logsAfter)
	}
	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	if len(snapshot) != 0 {
		t.Fatalf("probe registered request state: %+v", snapshot)
	}
}

func findChannelStatsForTest(t *testing.T, channelID int) (model.ChannelStats, bool) {
	t.Helper()
	for _, stats := range op.ChannelStatsList() {
		if stats.ChannelID == channelID {
			return stats, true
		}
	}
	t.Fatalf("channel stats for %d not found", channelID)
	return model.ChannelStats{}, false
}

func TestProbeChannelModelAutoDetectsAlternativeProtocol(t *testing.T) {
	cases := []struct {
		name         string
		explicit     model.Protocol
		wantPaths    []string
		wantProtocol model.Protocol
	}{
		{
			name:         "auto protocol detects responses",
			explicit:     0,
			wantPaths:    []string{"/v1/chat/completions", "/v1/responses"},
			wantProtocol: model.ProtocolOpenAIResponse,
		},
		{
			name:         "explicit chat falls back to responses",
			explicit:     model.ProtocolOpenAIChatCompletion,
			wantPaths:    []string{"/v1/chat/completions", "/v1/responses"},
			wantProtocol: model.ProtocolOpenAIResponse,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan recordedProbeRequest, 8)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read upstream probe body: %v", err)
				}
				requests <- recordedProbeRequest{Path: r.URL.Path, Headers: r.Header.Clone(), Body: body}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/v1/responses" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":{"message":"unsupported endpoint"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer upstream.Close()

			modelName := "model-" + uniqueTestName("probe-auto-detect")
			// 授权只声明 Chat, 上游只接受 Responses 路径; 探测应自动发现并返回 Responses。
			channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)
			result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", tc.explicit)
			if err != nil {
				t.Fatalf("ProbeChannelModel failed: %v", err)
			}
			if !result.OK || result.Protocol != tc.wantProtocol || result.StatusCode != http.StatusOK ||
				result.Message != "" || result.KeyName != "default" {
				t.Fatalf("unexpected auto-detect probe result: %+v", result)
			}
			captured := make([]recordedProbeRequest, 0, len(tc.wantPaths))
			for range tc.wantPaths {
				select {
				case req := <-requests:
					captured = append(captured, req)
				case <-time.After(time.Second):
					t.Fatalf("upstream probe request not received")
				}
			}
			for i, wantPath := range tc.wantPaths {
				if captured[i].Path != wantPath {
					t.Fatalf("probe request %d path=%q want %q", i, captured[i].Path, wantPath)
				}
			}
			if gjson.GetBytes(captured[len(captured)-1].Body, "max_output_tokens").Int() != 1 ||
				gjson.GetBytes(captured[len(captured)-1].Body, "input").String() != "ping" {
				t.Fatalf("responses probe body shape wrong: %s", captured[len(captured)-1].Body)
			}
		})
	}
}

func TestProbeChannelModelAutoDetectionFailureBehavior(t *testing.T) {
	t.Run("all protocols incompatible tries all three and returns last failure", func(t *testing.T) {
		requests := make(chan recordedProbeRequest, 8)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			requests <- recordedProbeRequest{Path: r.URL.Path, Headers: r.Header.Clone(), Body: body}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported endpoint"}}`))
		}))
		defer upstream.Close()
		modelName := "model-" + uniqueTestName("probe-all-fail")
		channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

		result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
		if err != nil {
			t.Fatalf("ProbeChannelModel returned error for all-fail: %v", err)
		}
		if result.OK || result.StatusCode != http.StatusNotFound ||
			!strings.Contains(result.Message, "upstream responded 404") ||
			result.Protocol != model.ProtocolAnthropicMessage {
			t.Fatalf("unexpected all-fail probe result: %+v", result)
		}
		wantPaths := []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"}
		for i, wantPath := range wantPaths {
			select {
			case req := <-requests:
				if req.Path != wantPath {
					t.Fatalf("probe request %d path=%q want %q", i, req.Path, wantPath)
				}
			case <-time.After(time.Second):
				t.Fatalf("probe request %d not received", i)
			}
		}
		select {
		case extra := <-requests:
			t.Fatalf("unexpected extra probe request path=%q", extra.Path)
		default:
		}
	})

	t.Run("non-protocol failure stops after first candidate", func(t *testing.T) {
		requests := make(chan recordedProbeRequest, 8)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			requests <- recordedProbeRequest{Path: r.URL.Path, Headers: r.Header.Clone(), Body: body}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream boom"}}`))
		}))
		defer upstream.Close()
		modelName := "model-" + uniqueTestName("probe-non-protocol")
		channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, nil)

		result, err := ProbeChannelModel(context.Background(), channelID, modelName, "", 0)
		if err != nil {
			t.Fatalf("ProbeChannelModel returned error for 500: %v", err)
		}
		if result.OK || result.StatusCode != http.StatusInternalServerError || result.Protocol != model.ProtocolOpenAIChatCompletion {
			t.Fatalf("unexpected 500 probe result: %+v", result)
		}
		select {
		case req := <-requests:
			if req.Path != "/v1/chat/completions" {
				t.Fatalf("first probe path=%q", req.Path)
			}
		case <-time.After(time.Second):
			t.Fatalf("probe request not received")
		}
		select {
		case extra := <-requests:
			t.Fatalf("non-protocol failure triggered extra probe path=%q", extra.Path)
		default:
		}
	})
}
