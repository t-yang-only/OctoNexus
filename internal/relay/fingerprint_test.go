package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/accounttest"
	"github.com/bestruirui/octopus/internal/accounttest/dubias"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/tidwall/gjson"
)

func stringPtr(value string) *string { return &value }

func TestFingerprintHelpers(t *testing.T) {
	channel := model.Channel{
		ChannelConfig: model.ChannelConfig{
			BaseURL:                  "https://upstream.example/",
			OpenAIChatCompletionPath: "",
			OpenAIResponsePath:       "/custom/responses",
			AnthropicMessagePath:     "https://messages.example/v1/messages",
			CustomHeader: []model.CustomHeader{
				{HeaderKey: "X-Trace", HeaderValue: "abc-{client_header:x-client-id}"},
				{HeaderKey: "Content-Type", HeaderValue: "text/plain"},
				{HeaderKey: "", HeaderValue: "ignored"},
			},
			ParamOverride: `{"temperature":0.2,"model":"evil","stream":false,"user":"override"}`,
		},
	}
	if got := fingerprintEndpoint(channel, model.ProtocolOpenAIChatCompletion); got != "https://upstream.example/v1/chat/completions" {
		t.Fatalf("chat endpoint=%q", got)
	}
	if got := fingerprintEndpoint(channel, model.ProtocolOpenAIResponse); got != "https://upstream.example/custom/responses" {
		t.Fatalf("responses endpoint=%q", got)
	}
	if got := fingerprintEndpoint(channel, model.ProtocolAnthropicMessage); got != "https://messages.example/v1/messages" {
		t.Fatalf("anthropic endpoint=%q", got)
	}
	headers := fingerprintHeaders(channel)
	if headers["X-Trace"] != "abc-" {
		t.Fatalf("custom header=%q", headers["X-Trace"])
	}
	if _, ok := headers["Content-Type"]; ok {
		t.Fatalf("content-type should not be forwarded as a custom header")
	}
	overrides, err := fingerprintParamOverride(channel)
	if err != nil {
		t.Fatalf("param override: %v", err)
	}
	if overrides["temperature"] != 0.2 || overrides["user"] != "override" {
		t.Fatalf("overrides=%v", overrides)
	}
	if _, ok := overrides["model"]; ok {
		t.Fatalf("model override must be protected")
	}
	if _, ok := overrides["stream"]; ok {
		t.Fatalf("stream override must be protected")
	}
	if got := normalizeFingerprintEffort(" default "); got != "" {
		t.Fatalf("default effort=%q", got)
	}
	if got := normalizeFingerprintEffort(" high "); got != "high" {
		t.Fatalf("high effort=%q", got)
	}
	longEffort := normalizeFingerprintEffort(strings.Repeat("高", 40))
	if !utf8.ValidString(longEffort) || utf8.RuneCountInString(longEffort) != 32 {
		t.Fatalf("unicode effort must be truncated by runes, got %q (%d bytes)", longEffort, len(longEffort))
	}

	incompatible := &dubias.DetectResult{Samples: []dubias.Sample{
		{State: "failed", Error: stringPtr("HTTP 404: not found")},
	}}
	if !fingerprintShouldFallback(incompatible, model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIResponse, 0) {
		t.Fatalf("404 should fall back to next protocol")
	}
	authFailure := &dubias.DetectResult{Samples: []dubias.Sample{
		{State: "failed", Error: stringPtr("HTTP 401: invalid key")},
	}}
	if fingerprintShouldFallback(authFailure, model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIResponse, 0) {
		t.Fatalf("401 on OpenAI must not fall back to another OpenAI protocol")
	}
	if !fingerprintShouldFallback(authFailure, model.ProtocolAnthropicMessage, model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIChatCompletion) {
		t.Fatalf("401 across Anthropic/OpenAI auth should fall back")
	}
	if fingerprintHTTPStatus("HTTP 429: slow down") != 429 || fingerprintHTTPStatus("request failed") != 0 {
		t.Fatalf("http status parsing failed")
	}
}

func TestFingerprintSamplesIncludeLanguageAndMedianOnFailure(t *testing.T) {
	ttftA := int64(120)
	ttftB := int64(200)
	detect := &dubias.DetectResult{
		Challenges: []dubias.Challenge{
			{Prompt: "prompt-en", ExpectedCount: 3, Lang: "en"},
			{Prompt: "prompt-zh", ExpectedCount: 4, Lang: "zh"},
		},
		Samples: []dubias.Sample{
			{State: "complete", Count: 3, ExpectedCount: 3, FirstByteMs: &ttftA, RawText: "1 2 3", Text: "1 2 3"},
			{State: "failed", Error: stringPtr("upstream failed"), FirstByteMs: &ttftB},
		},
	}
	result := accounttest.FingerprintResult{}
	fillFingerprintResult(&result, detect, &dubias.Detector{})
	if result.Status != "failed" {
		t.Fatalf("status=%q", result.Status)
	}
	if len(result.Samples) != 2 || result.Samples[0].Lang != "en" || result.Samples[1].Lang != "zh" {
		t.Fatalf("samples lang=%+v", result.Samples)
	}
	if result.MedianTTFTMS == nil || *result.MedianTTFTMS != 160 {
		t.Fatalf("median ttft on failed result=%v", result.MedianTTFTMS)
	}
}

func TestRunChannelFingerprintWithReferenceData(t *testing.T) {
	dubiasDir := strings.TrimSpace(os.Getenv("OCTONEXUS_DUBIAS_DIR"))
	if dubiasDir == "" {
		t.Skip("OCTONEXUS_DUBIAS_DIR is not set; skipping live reference-bank test")
	}
	if _, err := os.Stat(filepath.Join(dubiasDir, "data.bin")); err != nil {
		t.Skipf("Dubias cache missing: %v", err)
	}
	ensureWSTestDB(t)
	t.Setenv("OCTONEXUS_DUBIAS_DIR", dubiasDir)
	t.Setenv("OCTONEXUS_ACCOUNT_TEST_HISTORY", filepath.Join(t.TempDir(), "history.json"))

	numbers := make([]string, 0, 355)
	// A deterministic near-uniform sequence with large steps passes the model-like sequence gate while staying
	// reproducible for assertions.
	for i := 0; i < 355; i++ {
		numbers = append(numbers, fmt.Sprintf("%d", ((i*97+13)%355)+1))
	}
	content := strings.Join(numbers, ", ")
	var capturedBody []byte
	var capturedAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		capturedBody, _ = io.ReadAll(r.Body)
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-fp\",\"model\":\"upstream-real-model\",\"choices\":[{\"index\":0,\"delta\":{\"content\":"+fmt.Sprintf("%q", content)+"},\"finish_reason\":null}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	modelName := "gpt-6.3-astra-" + uniqueTestName("fp")
	// Put the real reference model name in a display alias that still matches the bank? The bank matches exact
	// model ids, so use the real id directly for the claimed-model check.
	modelName = "gpt-6.3-astra"
	channelID, _ := createTestChannelForServer(t, upstream, modelName, model.ProtocolOpenAIChatCompletion, func(detail *model.ChannelDetail) {
		detail.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Test-Header", HeaderValue: "fp-value"}}
		detail.ParamOverride = `{"temperature":0.1,"model":"ignored","stream":false}`
	})

	result, err := RunChannelFingerprint(context.Background(), accounttest.FingerprintRunRequest{
		BatchID:   "test-batch",
		ChannelID: channelID,
		KeyName:   "default",
		Model:     modelName,
		Effort:    "high",
	})
	if err != nil {
		t.Fatalf("RunChannelFingerprint failed: %v", err)
	}
	if result.Status != "completed" {
		t.Fatalf("status=%q error=%q samples=%+v", result.Status, result.Error, result.Samples)
	}
	if result.Decision == "" || result.MatchVerdict == "" || len(result.Candidates) == 0 {
		t.Fatalf("analysis missing: %+v", result)
	}
	if result.PredictionID == "" || result.PredictionName == "" {
		t.Fatalf("prediction missing: %+v", result)
	}
	if len(result.Samples) != 3 {
		t.Fatalf("samples=%d", len(result.Samples))
	}
	for i, sample := range result.Samples {
		if sample.Status != "completed" || sample.AcceptedCount < 200 {
			t.Fatalf("sample %d = %+v", i, sample)
		}
		if sample.ResponseModel != "upstream-real-model" {
			t.Fatalf("sample response model=%q", sample.ResponseModel)
		}
	}
	if len(result.ResponseModels) != 1 || result.ResponseModels[0] != "upstream-real-model" {
		t.Fatalf("response models=%v", result.ResponseModels)
	}
	if result.DetectorModelCount < 2 || result.DetectorBuiltAt == "" {
		t.Fatalf("detector meta missing: built_at=%q count=%d", result.DetectorBuiltAt, result.DetectorModelCount)
	}
	if result.Protocol != uint8(model.ProtocolOpenAIChatCompletion) {
		t.Fatalf("protocol=%d", result.Protocol)
	}
	if capturedAuth != "Bearer upstream-secret" {
		t.Fatalf("upstream auth=%q", capturedAuth)
	}
	if gjson.GetBytes(capturedBody, "model").String() != modelName {
		t.Fatalf("upstream model=%s body=%s", gjson.GetBytes(capturedBody, "model").String(), capturedBody)
	}
	if gjson.GetBytes(capturedBody, "temperature").Float() != 0.1 {
		t.Fatalf("param override missing: %s", capturedBody)
	}
	if !gjson.GetBytes(capturedBody, "stream").Bool() {
		t.Fatalf("stream override must stay true: %s", capturedBody)
	}
	if gjson.GetBytes(capturedBody, "messages.0.content").String() == "" {
		t.Fatalf("prompt missing: %s", capturedBody)
	}
}
