package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
)

type channelProbeTestEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func callChannelProbeHandler(t *testing.T, body string) (int, channelProbeTestEnvelope) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, rec := newSettingTestContext(http.MethodPost, "/api/v1/channel/test", bytes.NewBufferString(body), "application/json")
	testChannelModel(c)
	var envelope channelProbeTestEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode probe response %q failed: %v", rec.Body.String(), err)
	}
	return rec.Code, envelope
}

func createHandlerProbeChannel(t *testing.T, baseURL, channelName, modelName string, protocols model.Protocol) (int, *model.ChannelDetail) {
	t.Helper()
	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: channelName, Enabled: true, BaseURL: baseURL},
		Keys:          []model.ChannelKeyConfig{{Name: "default", Key: "upstream-secret", Enabled: true}},
		Models:        []string{modelName},
		Grants: []model.ChannelGrantConfig{{
			ModelName: modelName,
			KeyName:   "default",
			Protocols: protocols,
		}},
	}
	created, err := op.ChannelCreate(detail, t.Context())
	if err != nil {
		t.Fatalf("ChannelCreate failed: %v", err)
	}
	return created.ID, detail
}

func TestChannelProbeHandler(t *testing.T) {
	setupSettingBackupHandlerDB(t)

	okUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okUpstream.Close()
	failUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"upstream boom"}`))
	}))
	defer failUpstream.Close()

	const okModel = "gpt-probe-handler-ok"
	okChannelID, _ := createHandlerProbeChannel(t, okUpstream.URL, "probe-handler-ok", okModel, model.ProtocolOpenAIChatCompletion)
	const failModel = "gpt-probe-handler-fail"
	failChannelID, _ := createHandlerProbeChannel(t, failUpstream.URL, "probe-handler-fail", failModel, model.ProtocolOpenAIChatCompletion)
	const imageModel = "gpt-probe-handler-image"
	imageChannelID, _ := createHandlerProbeChannel(t, okUpstream.URL, "probe-handler-image", imageModel, model.ProtocolOpenAIImage)
	const disabledModel = "gpt-probe-handler-disabled"
	disabledChannelID, disabledDetail := createHandlerProbeChannel(t, okUpstream.URL, "probe-handler-disabled", disabledModel, model.ProtocolOpenAIChatCompletion)
	disabledDetail.ID = disabledChannelID
	disabledDetail.Keys[0].Enabled = false
	if _, err := op.ChannelUpdate(disabledDetail, t.Context()); err != nil {
		t.Fatalf("ChannelUpdate disabling key failed: %v", err)
	}

	t.Run("success response shape", func(t *testing.T) {
		status, envelope := callChannelProbeHandler(t, fmt.Sprintf(`{"channel_id":%d,"model":%q}`, okChannelID, okModel))
		if status != http.StatusOK || envelope.Code != http.StatusOK || envelope.Message != "success" {
			t.Fatalf("probe handler status=%d envelope=%+v", status, envelope)
		}
		var raw map[string]any
		if err := json.Unmarshal(envelope.Data, &raw); err != nil {
			t.Fatalf("decode probe data failed: %v", err)
		}
		for _, key := range []string{"ok", "channel_id", "model", "key_name", "protocol", "status_code", "latency_ms", "message", "checked_at"} {
			if _, ok := raw[key]; !ok {
				t.Fatalf("probe data missing key %q: %s", key, envelope.Data)
			}
		}
		if len(raw) != 9 {
			t.Fatalf("probe data has %d keys, want 9: %s", len(raw), envelope.Data)
		}
		var result model.ChannelProbeResult
		if err := json.Unmarshal(envelope.Data, &result); err != nil {
			t.Fatalf("decode probe result failed: %v", err)
		}
		if !result.OK || result.ChannelID != okChannelID || result.Model != okModel ||
			result.KeyName != "default" || result.Protocol != model.ProtocolOpenAIChatCompletion ||
			result.StatusCode != http.StatusOK || result.Message != "" || result.LatencyMS < 0 ||
			result.CheckedAt.IsZero() || time.Since(result.CheckedAt) > time.Minute {
			t.Fatalf("unexpected probe result: %+v", result)
		}
	})

	t.Run("explicit key and protocol", func(t *testing.T) {
		status, envelope := callChannelProbeHandler(t, fmt.Sprintf(
			`{"channel_id":%d,"model":%q,"key_name":"default","protocol":%d}`,
			okChannelID, okModel, model.ProtocolOpenAIChatCompletion,
		))
		if status != http.StatusOK || envelope.Code != http.StatusOK {
			t.Fatalf("probe handler status=%d envelope=%+v", status, envelope)
		}
		var result model.ChannelProbeResult
		if err := json.Unmarshal(envelope.Data, &result); err != nil || !result.OK || result.Protocol != model.ProtocolOpenAIChatCompletion {
			t.Fatalf("unexpected explicit probe result: %+v err=%v", result, err)
		}
	})

	t.Run("upstream failure returns 200 with ok false", func(t *testing.T) {
		status, envelope := callChannelProbeHandler(t, fmt.Sprintf(`{"channel_id":%d,"model":%q}`, failChannelID, failModel))
		if status != http.StatusOK || envelope.Code != http.StatusOK {
			t.Fatalf("probe failure should return 200 envelope, got status=%d envelope=%+v", status, envelope)
		}
		var result model.ChannelProbeResult
		if err := json.Unmarshal(envelope.Data, &result); err != nil {
			t.Fatalf("decode failure probe result failed: %v", err)
		}
		if result.OK || result.StatusCode != http.StatusInternalServerError ||
			!strings.Contains(result.Message, "upstream responded 500") ||
			!strings.Contains(result.Message, "upstream boom") {
			t.Fatalf("unexpected failure probe result: %+v", result)
		}
	})

	errorCases := []struct {
		name         string
		body         string
		wantStatus   int
		wantContains string
	}{
		{name: "invalid json", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "missing model", body: fmt.Sprintf(`{"channel_id":%d}`, okChannelID), wantStatus: http.StatusBadRequest},
		{name: "missing channel id", body: fmt.Sprintf(`{"model":%q}`, okModel), wantStatus: http.StatusBadRequest},
		{name: "unknown channel", body: fmt.Sprintf(`{"channel_id":999999,"model":%q}`, okModel), wantStatus: http.StatusNotFound, wantContains: "channel not found"},
		{name: "unknown model", body: fmt.Sprintf(`{"channel_id":%d,"model":"missing-model"}`, okChannelID), wantStatus: http.StatusNotFound, wantContains: "not found"},
		{name: "image protocol unsupported", body: fmt.Sprintf(`{"channel_id":%d,"model":%q,"protocol":%d}`, imageChannelID, imageModel, model.ProtocolOpenAIImage), wantStatus: http.StatusBadRequest, wantContains: "image protocol probe is not supported"},
		{name: "auto image only unsupported", body: fmt.Sprintf(`{"channel_id":%d,"model":%q}`, imageChannelID, imageModel), wantStatus: http.StatusBadRequest, wantContains: "image protocol probe is not supported"},
		{name: "no enabled grant due disabled key", body: fmt.Sprintf(`{"channel_id":%d,"model":%q}`, disabledChannelID, disabledModel), wantStatus: http.StatusBadRequest, wantContains: "no enabled grant"},
		{name: "explicit disabled key", body: fmt.Sprintf(`{"channel_id":%d,"model":%q,"key_name":"default"}`, disabledChannelID, disabledModel), wantStatus: http.StatusBadRequest, wantContains: "disabled"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			status, envelope := callChannelProbeHandler(t, tc.body)
			if status != tc.wantStatus || envelope.Code != tc.wantStatus {
				t.Fatalf("status=%d envelope code=%d want %d; envelope=%+v", status, envelope.Code, tc.wantStatus, envelope)
			}
			if tc.wantContains != "" && !strings.Contains(envelope.Message, tc.wantContains) {
				t.Fatalf("error message = %q, want contains %q", envelope.Message, tc.wantContains)
			}
			if len(envelope.Data) != 0 {
				t.Fatalf("error response should not include data: %s", envelope.Data)
			}
		})
	}
}

func callChannelConcurrencyProbeHandler(t *testing.T, body string) (int, channelProbeTestEnvelope) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, rec := newSettingTestContext(http.MethodPost, "/api/v1/channel/probe-concurrency", bytes.NewBufferString(body), "application/json")
	probeChannelKeyConcurrency(c)
	var envelope channelProbeTestEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode concurrency probe response %q failed: %v", rec.Body.String(), err)
	}
	return rec.Code, envelope
}

func TestChannelConcurrencyProbeHandler(t *testing.T) {
	setupSettingBackupHandlerDB(t)

	okUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okUpstream.Close()

	const modelName = "gpt-conc-handler"
	channelID, _ := createHandlerProbeChannel(t, okUpstream.URL, "conc-handler-channel", modelName, model.ProtocolOpenAIChatCompletion)

	t.Run("saved channel mode", func(t *testing.T) {
		status, envelope := callChannelConcurrencyProbeHandler(t, fmt.Sprintf(`{"channel_id":%d,"key_name":"default","max_probe":2}`, channelID))
		if status != http.StatusOK || envelope.Code != http.StatusOK {
			t.Fatalf("handler status=%d envelope=%+v", status, envelope)
		}
		var result model.ChannelConcurrencyProbeResult
		if err := json.Unmarshal(envelope.Data, &result); err != nil {
			t.Fatalf("decode result failed: %v", err)
		}
		if !result.OK || result.RecommendedConcurrency != 2 || !result.ReachedCeiling || result.Model != modelName {
			t.Fatalf("unexpected concurrency result: %+v", result)
		}
	})

	t.Run("inline draft mode", func(t *testing.T) {
		body := fmt.Sprintf(`{"channel":{"base_url":%q,"openai_chat_completion_path":"/v1/chat/completions"},"key":"sk-inline","key_name":"k1","model":%q,"max_probe":2}`, okUpstream.URL, modelName)
		status, envelope := callChannelConcurrencyProbeHandler(t, body)
		if status != http.StatusOK || envelope.Code != http.StatusOK {
			t.Fatalf("inline handler status=%d envelope=%+v", status, envelope)
		}
		var result model.ChannelConcurrencyProbeResult
		if err := json.Unmarshal(envelope.Data, &result); err != nil {
			t.Fatalf("decode inline result failed: %v", err)
		}
		if !result.OK || result.RecommendedConcurrency != 2 || result.KeyName != "k1" {
			t.Fatalf("unexpected inline concurrency result: %+v", result)
		}
	})

	t.Run("invalid payload", func(t *testing.T) {
		status, _ := callChannelConcurrencyProbeHandler(t, `{}`)
		if status != http.StatusBadRequest {
			t.Fatalf("expected 400 for empty payload, got %d", status)
		}
	})
}
