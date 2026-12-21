package relay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/tidwall/gjson"
)

func flushRelayRequestLogs(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := op.RequestLogFlush(ctx); err != nil {
		t.Fatalf("flush request logs: %v", err)
	}
}

func loadPersistedRequestLog(t *testing.T, requestID uint64) model.RequestLog {
	t.Helper()
	flushRelayRequestLogs(t)
	var row model.RequestLog
	if err := db.GetDB().Where("request_id = ?", requestID).Order("id DESC").First(&row).Error; err != nil {
		t.Fatalf("load persisted request log %d: %v", requestID, err)
	}
	return row
}

// waitFinishedRequestState 等待指定模型名的请求进入终态, 避免流式响应末尾的状态定稿竞态。
func waitFinishedRequestState(t *testing.T, modelName string) RequestState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshot, stream := OpenRequestStream()
		CloseRequestStream(stream)
		var found *RequestState
		for i := range snapshot {
			if snapshot[i].Model == modelName {
				if found == nil || snapshot[i].ID > found.ID {
					state := snapshot[i]
					found = &state
				}
			}
		}
		if found != nil && found.Status != StatusRunning && found.Status != StatusCommitted {
			return *found
		}
		if time.Now().After(deadline) {
			if found != nil {
				t.Fatalf("request state did not reach terminal status: %+v", *found)
			}
			t.Fatalf("request state for model %q not found", modelName)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEffectiveRequestPersistedForPassthroughAndConverted(t *testing.T) {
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
		wantEffort         string
		wantAuthHeaderLine string
		wantBodyCheck      func(t *testing.T, body []byte, channelModelName string)
	}{
		{
			name:       "openai chat passthrough",
			clientPath: "/v1/chat/completions",
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`, groupName)
			},
			protocols:          model.ProtocolOpenAIChatCompletion,
			paramOverride:      `{"temperature":0.25,"reasoning_effort":"low"}`,
			upstreamPath:       "/v1/chat/completions",
			upstreamResponse:   testOpenAIChatResponseBody,
			wantEffort:         "low",
			wantAuthHeaderLine: "Authorization: [REDACTED]\n",
			wantBodyCheck: func(t *testing.T, body []byte, channelModelName string) {
				t.Helper()
				if gjson.GetBytes(body, "model").String() != channelModelName {
					t.Fatalf("effective body model=%q want %q; body=%s", gjson.GetBytes(body, "model").String(), channelModelName, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.25 {
					t.Fatalf("effective body temperature=%v body=%s", gjson.GetBytes(body, "temperature"), body)
				}
				if gjson.GetBytes(body, "reasoning_effort").String() != "low" {
					t.Fatalf("effective body reasoning_effort=%q body=%s", gjson.GetBytes(body, "reasoning_effort").String(), body)
				}
			},
		},
		{
			name:       "openai chat converted to anthropic",
			clientPath: "/v1/chat/completions",
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`, groupName)
			},
			protocols:          model.ProtocolAnthropicMessage,
			paramOverride:      `{"temperature":0.3,"output_config":{"effort":"medium"}}`,
			upstreamPath:       "/v1/messages",
			upstreamResponse:   testAnthropicResponseBody,
			wantEffort:         "medium",
			wantAuthHeaderLine: "X-Api-Key: [REDACTED]\n",
			wantBodyCheck: func(t *testing.T, body []byte, channelModelName string) {
				t.Helper()
				if gjson.GetBytes(body, "model").String() != channelModelName {
					t.Fatalf("effective body model=%q want %q; body=%s", gjson.GetBytes(body, "model").String(), channelModelName, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.3 {
					t.Fatalf("effective body temperature=%v body=%s", gjson.GetBytes(body, "temperature"), body)
				}
				if gjson.GetBytes(body, "output_config.effort").String() != "medium" {
					t.Fatalf("effective body output_config.effort=%q body=%s", gjson.GetBytes(body, "output_config.effort").String(), body)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suffix := uniqueTestName("effective")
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
				upstreamBodies <- body
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.upstreamResponse))
			}))
			defer upstream.Close()

			_, grantID := createTestChannelForServer(t, upstream, channelModelName, tc.protocols, func(detail *model.ChannelDetail) {
				detail.ParamOverride = tc.paramOverride
				detail.CustomHeader = []model.CustomHeader{
					{HeaderKey: "X-Channel-Tag", HeaderValue: "channel-visible"},
					{HeaderKey: "X-Channel-Secret", HeaderValue: "custom-secret-value"},
					{HeaderKey: "X-Channel-Token", HeaderValue: "custom-token-value"},
				}
			})
			createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
			apiKeyID := createTestAPIKey(t)
			server := httptest.NewServer(newForwardTestEngine(apiKeyID))
			defer server.Close()

			requestURL := server.URL + tc.clientPath + "?api_key=client-query-key&token=query-token&access_token=query-access-token&secret=query-secret&foo=bar"
			resp, err := doJSONRequestForTest(http.MethodPost, requestURL, tc.clientBody(groupName), map[string]string{
				"Authorization": "Bearer client-jwt-secret",
				"X-Api-Key":     "client-api-key-secret",
			})
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
			}

			var upstreamBody []byte
			select {
			case upstreamBody = <-upstreamBodies:
			case <-time.After(time.Second):
				t.Fatalf("upstream request not received")
			}
			state := waitFinishedRequestState(t, groupName)
			if state.Status != StatusSuccess {
				t.Fatalf("state status=%s error=%s", state.Status, state.Error)
			}
			if state.ClientReasoningEffort != "high" || state.ReasoningEffort != tc.wantEffort {
				t.Fatalf("state efforts client=%q effective=%q want high/%q", state.ClientReasoningEffort, state.ReasoningEffort, tc.wantEffort)
			}

			row := loadPersistedRequestLog(t, state.ID)
			if string(row.EffectiveRequestBody) != string(upstreamBody) {
				t.Fatalf("persisted effective body mismatch: got=%s want=%s", row.EffectiveRequestBody, upstreamBody)
			}
			tc.wantBodyCheck(t, []byte(row.EffectiveRequestBody), channelModelName)
			if row.ReasoningEffort != tc.wantEffort {
				t.Fatalf("persisted reasoning_effort=%q want %q", row.ReasoningEffort, tc.wantEffort)
			}

			headers := string(row.EffectiveRequestHeaders)
			if !strings.Contains(headers, "X-Channel-Tag: channel-visible\n") {
				t.Fatalf("effective headers missing custom header: %q", headers)
			}
			if !strings.Contains(headers, "X-Channel-Secret: [REDACTED]\n") ||
				!strings.Contains(headers, "X-Channel-Token: [REDACTED]\n") ||
				!strings.Contains(headers, tc.wantAuthHeaderLine) {
				t.Fatalf("effective headers not redacted correctly: %q", headers)
			}
			for _, secret := range []string{
				"upstream-secret", "client-jwt-secret", "client-api-key-secret",
				"custom-secret-value", "custom-token-value",
			} {
				if strings.Contains(headers, secret) {
					t.Fatalf("effective headers leaked secret %q: %q", secret, headers)
				}
			}
			lines := strings.Split(strings.TrimSuffix(headers, "\n"), "\n")
			for i := 1; i < len(lines); i++ {
				prevName := strings.SplitN(lines[i-1], ":", 2)[0]
				curName := strings.SplitN(lines[i], ":", 2)[0]
				if prevName > curName {
					t.Fatalf("effective headers not sorted: %q", headers)
				}
			}

			effectiveURL := row.EffectiveRequestURL
			if !strings.HasPrefix(effectiveURL, upstream.URL+tc.upstreamPath+"?") {
				t.Fatalf("effective URL prefix mismatch: %q", effectiveURL)
			}
			for _, sanitized := range []string{
				"api_key=[REDACTED]", "token=[REDACTED]", "access_token=[REDACTED]", "secret=[REDACTED]", "foo=bar",
			} {
				if !strings.Contains(effectiveURL, sanitized) {
					t.Fatalf("effective URL missing sanitized param %q: %q", sanitized, effectiveURL)
				}
			}
			for _, secret := range []string{
				"client-query-key", "query-token", "query-access-token", "query-secret",
			} {
				if strings.Contains(effectiveURL, secret) {
					t.Fatalf("effective URL leaked secret %q: %q", secret, effectiveURL)
				}
			}
			if string(row.UpstreamResponseBody) != tc.upstreamResponse {
				t.Fatalf("persisted upstream response body mismatch: got=%q want=%q", row.UpstreamResponseBody, tc.upstreamResponse)
			}
		})
	}
}

func TestSanitizeEffectiveHeadersAndURL(t *testing.T) {
	headers := http.Header{
		"Authorization":       []string{"Bearer secret-auth"},
		"Proxy-Authorization": []string{"Basic proxy-secret"},
		"X-Api-Key":           []string{"x-api-key-secret"},
		"Api-Key":             []string{"api-key-secret"},
		"Cookie":              []string{"session=cookie-secret"},
		"Set-Cookie":          []string{"session=set-cookie-secret"},
		"X-Goog-Api-Key":      []string{"google-api-key-secret"},
		"X-Custom-Token":      []string{"custom-token-secret"},
		"X-Custom-Secret":     []string{"custom-secret-secret"},
		"X-Custom-Key":        []string{"custom-key-secret"},
		"Content-Type":        []string{"application/json"},
		"X-Custom":            []string{"visible-one", "visible-two"},
	}
	serialized := serializeEffectiveHeaders(headers)
	for _, secret := range []string{
		"secret-auth", "proxy-secret", "x-api-key-secret", "api-key-secret", "cookie-secret",
		"set-cookie-secret", "google-api-key-secret", "custom-token-secret", "custom-secret-secret", "custom-key-secret",
	} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("serialized headers leaked secret %q: %s", secret, serialized)
		}
	}
	for _, expected := range []string{
		"Authorization: [REDACTED]\n",
		"Proxy-Authorization: [REDACTED]\n",
		"X-Api-Key: [REDACTED]\n",
		"Api-Key: [REDACTED]\n",
		"Cookie: [REDACTED]\n",
		"Set-Cookie: [REDACTED]\n",
		"X-Goog-Api-Key: [REDACTED]\n",
		"X-Custom-Token: [REDACTED]\n",
		"X-Custom-Secret: [REDACTED]\n",
		"X-Custom-Key: [REDACTED]\n",
		"Content-Type: application/json\n",
		"X-Custom: visible-one\n",
		"X-Custom: visible-two\n",
	} {
		if !strings.Contains(serialized, expected) {
			t.Fatalf("serialized headers missing %q: %s", expected, serialized)
		}
	}

	rawURL := "https://alice:userinfo-secret@api.example.com:8443/v1/chat?key=k1&api_key=k2&apikey=k3&token=t1&access_token=t2&secret=s1&foo=bar&Multi=a%20b#frag"
	sanitized := sanitizeEffectiveURL(rawURL)
	for _, secret := range []string{"alice", "userinfo-secret", "k1", "k2", "k3", "t1", "t2", "s1"} {
		if strings.Contains(sanitized, secret) {
			t.Fatalf("sanitized URL leaked %q: %q", secret, sanitized)
		}
	}
	for _, expected := range []string{
		"https://api.example.com:8443/v1/chat?",
		"api_key=[REDACTED]", "apikey=[REDACTED]", "key=[REDACTED]",
		"token=[REDACTED]", "access_token=[REDACTED]", "secret=[REDACTED]", "foo=bar",
	} {
		if !strings.Contains(sanitized, expected) {
			t.Fatalf("sanitized URL missing %q: %q", expected, sanitized)
		}
	}
	if strings.Contains(sanitized, "alice") || strings.HasPrefix(sanitized, "https://alice") {
		t.Fatalf("sanitized URL kept userinfo: %q", sanitized)
	}
	request := &httpclient.Request{URL: "https://api.example.com/v1/chat", Query: url.Values{"api_key": []string{"hidden"}}}
	if got := effectiveRequestURL(request); !strings.Contains(got, "api_key=[REDACTED]") || strings.Contains(got, "hidden") {
		t.Fatalf("effectiveRequestURL = %q", got)
	}
}

func TestUpstreamCaptureBoundedAndSSEFrame(t *testing.T) {
	capture := newUpstreamCapture()
	chunk := bytes.Repeat([]byte("x"), 200*1024)
	capture.Append(chunk)
	capture.Append(chunk)
	capture.Append(chunk)
	if got := len(capture.Bytes()); got != upstreamCaptureLimit {
		t.Fatalf("capture length=%d want capped %d", got, upstreamCaptureLimit)
	}
	capture.SetBytes([]byte("short"))
	if got := capture.String(); got != "short" {
		t.Fatalf("SetBytes did not replace content: %q", got)
	}

	sseCapture := newUpstreamCapture()
	sseCapture.AppendEvent(&httpclient.StreamEvent{
		Type:        "message_delta",
		LastEventID: "7",
		Data:        []byte("{\"type\":\"message_delta\",\"extra\":{\"kept\":true}}"),
	})
	want := "event: message_delta\nid: 7\ndata: {\"type\":\"message_delta\",\"extra\":{\"kept\":true}}\n\n"
	if got := sseCapture.String(); got != want {
		t.Fatalf("SSE frame=%q want %q", got, want)
	}
}

func TestRequestStateEffectiveRequestSanitizeAndRoundReset(t *testing.T) {
	Clear()
	defer Clear()
	request := newRequestState(context.Background(), "state-fidelity-model", "", 0, model.ProtocolOpenAIChatCompletion, "{}", 0)
	request.startRound(func() {}, 1, "channel-a", "key-a", "model-a", model.ProtocolOpenAIChatCompletion)
	request.setEffectiveRequest(
		[]byte(`{"model":"model-a"}`),
		http.Header{
			"Authorization": []string{"Bearer upstream-secret"},
			"X-Custom":      []string{"visible"},
			"X-Secret-Key":  []string{"hidden"},
		},
		"https://user:pass@api.example.com/v1/chat?api_key=hidden&foo=bar",
	)
	request.setUpstreamResponseBody([]byte(`{"raw":"upstream"}`))

	if strings.Contains(request.effectiveRequestHeaders, "upstream-secret") ||
		!strings.Contains(request.effectiveRequestHeaders, "Authorization: [REDACTED]\n") ||
		!strings.Contains(request.effectiveRequestHeaders, "X-Custom: visible\n") ||
		!strings.Contains(request.effectiveRequestHeaders, "X-Secret-Key: [REDACTED]\n") {
		t.Fatalf("state headers = %q", request.effectiveRequestHeaders)
	}
	if strings.Contains(request.effectiveRequestURL, "pass") ||
		strings.Contains(request.effectiveRequestURL, "hidden") ||
		!strings.Contains(request.effectiveRequestURL, "api_key=[REDACTED]") ||
		!strings.Contains(request.effectiveRequestURL, "foo=bar") {
		t.Fatalf("state URL = %q", request.effectiveRequestURL)
	}
	if request.effectiveRequestBody != `{"model":"model-a"}` ||
		request.upstreamResponseBody != `{"raw":"upstream"}` {
		t.Fatalf("state effective fields = %q / %q", request.effectiveRequestBody, request.upstreamResponseBody)
	}

	// 新一轮开始必须清空上一轮的实际出站请求与原始响应。
	request.startRound(func() {}, 2, "channel-b", "key-b", "model-b", model.ProtocolAnthropicMessage)
	if request.effectiveRequestBody != "" || request.effectiveRequestHeaders != "" ||
		request.effectiveRequestURL != "" || request.upstreamResponseBody != "" {
		t.Fatalf("startRound did not reset fidelity fields: %+v", request)
	}
	request.setEffectiveRequest([]byte(`{"model":"model-b"}`), http.Header{"X-Custom": []string{"round2"}}, "https://api2.example.com/v1/messages")
	request.setUpstreamResponseBody([]byte(`{"raw":"round2"}`))
	request.markSucceeded(`{"ok":true}`, &llm.Usage{PromptTokens: 1, CompletionTokens: 2})

	row := loadPersistedRequestLog(t, request.ID)
	if string(row.EffectiveRequestBody) != `{"model":"model-b"}` ||
		string(row.EffectiveRequestHeaders) != "X-Custom: round2\n" ||
		row.EffectiveRequestURL != "https://api2.example.com/v1/messages" ||
		string(row.UpstreamResponseBody) != `{"raw":"round2"}` {
		t.Fatalf("persisted state fidelity fields mismatch: %+v", row)
	}
}

func TestRawUpstreamResponseCaptureNonStreamAndStream(t *testing.T) {
	Clear()
	defer Clear()

	t.Run("non-stream passthrough", func(t *testing.T) {
		suffix := uniqueTestName("raw-pass")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		rawResponse := strings.Replace(testOpenAIChatResponseBody, `"object":"chat.completion"`, `"object":"chat.completion","upstream_extra":{"trace":"raw-pass"}`, 1)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(rawResponse))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(respBody) != rawResponse {
			t.Fatalf("passthrough response status=%d body=%s", resp.StatusCode, respBody)
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess {
			t.Fatalf("state status=%s error=%s", state.Status, state.Error)
		}
		row := loadPersistedRequestLog(t, state.ID)
		if string(row.UpstreamResponseBody) != rawResponse {
			t.Fatalf("upstream_response_body=%q want=%q", row.UpstreamResponseBody, rawResponse)
		}
		if !gjson.GetBytes([]byte(row.UpstreamResponseBody), "upstream_extra.trace").Exists() {
			t.Fatalf("raw upstream extra field lost: %s", row.UpstreamResponseBody)
		}
	})

	t.Run("non-stream converted", func(t *testing.T) {
		suffix := uniqueTestName("raw-conv")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		rawResponse := strings.Replace(testAnthropicResponseBody, `"type":"message"`, `"type":"message","upstream_extra":{"trace":"raw-conv"}`, 1)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(rawResponse))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolAnthropicMessage, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("converted status=%d body=%s", resp.StatusCode, respBody)
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess {
			t.Fatalf("state status=%s error=%s", state.Status, state.Error)
		}
		row := loadPersistedRequestLog(t, state.ID)
		if string(row.UpstreamResponseBody) != rawResponse {
			t.Fatalf("upstream_response_body=%q want=%q", row.UpstreamResponseBody, rawResponse)
		}
		if !strings.Contains(string(row.UpstreamResponseBody), `"upstream_extra":{"trace":"raw-conv"}`) {
			t.Fatalf("raw upstream extra field lost: %s", row.UpstreamResponseBody)
		}
		if strings.Contains(string(row.ResponseBody), "upstream_extra") {
			t.Fatalf("normalized response should not contain upstream extra: %s", row.ResponseBody)
		}
		if !strings.Contains(string(row.ResponseBody), `"chat.completion"`) {
			t.Fatalf("normalized response body missing expected protocol shape: %s", row.ResponseBody)
		}
	})

	t.Run("streaming passthrough", func(t *testing.T) {
		suffix := uniqueTestName("raw-stream-pass")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		chunk1 := `{"id":"chatcmpl-s","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}],"upstream_extra":{"trace":"stream-pass-1"}}`
		chunk2 := `{"id":"chatcmpl-s","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}],"upstream_extra":{"trace":"stream-pass-2"}}`
		sseBody := "data: " + chunk1 + "\n\n" + "data: " + chunk2 + "\n\n" + "data: [DONE]\n\n"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseBody))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), `"content":"hello"`) {
			t.Fatalf("streaming response status=%d body=%s", resp.StatusCode, respBody)
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess {
			t.Fatalf("state status=%s error=%s", state.Status, state.Error)
		}
		row := loadPersistedRequestLog(t, state.ID)
		raw := string(row.UpstreamResponseBody)
		for _, expected := range []string{
			"data: " + chunk1, "data: " + chunk2, "data: [DONE]", "stream-pass-1", "stream-pass-2",
		} {
			if !strings.Contains(raw, expected) {
				t.Fatalf("raw upstream stream missing %q: %q", expected, raw)
			}
		}
	})

	t.Run("streaming converted", func(t *testing.T) {
		suffix := uniqueTestName("raw-stream-conv")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_s\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-test\",\"usage\":{\"input_tokens\":2,\"output_tokens\":0},\"upstream_extra\":{\"trace\":\"start\"}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"},\"upstream_extra\":{\"trace\":\"raw-stream-conv\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		sseBody := strings.Join(events, "")
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseBody))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolAnthropicMessage, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), "hello") {
			t.Fatalf("converted streaming status=%d body=%s", resp.StatusCode, respBody)
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess {
			t.Fatalf("state status=%s error=%s", state.Status, state.Error)
		}
		row := loadPersistedRequestLog(t, state.ID)
		raw := string(row.UpstreamResponseBody)
		for _, expected := range []string{
			"event: message_start", `"trace":"start"`, "event: content_block_delta", "raw-stream-conv", "event: message_stop",
		} {
			if !strings.Contains(raw, expected) {
				t.Fatalf("raw upstream stream missing %q: %q", expected, raw)
			}
		}
		if strings.Contains(string(row.ResponseBody), "raw-stream-conv") || strings.Contains(string(row.ResponseBody), "message_start") {
			t.Fatalf("normalized streaming response should not contain raw upstream fields: %s", row.ResponseBody)
		}
	})

	t.Run("streaming passthrough truncates raw capture", func(t *testing.T) {
		suffix := uniqueTestName("raw-stream-big")
		groupName := "group-" + suffix
		channelModelName := "model-" + suffix
		bigContent := strings.Repeat("x", relayLogBodyLimit+64*1024)
		chunk := fmt.Sprintf(`{"id":"chatcmpl-big","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":%q},"finish_reason":"stop"}]}`, bigContent)
		sseBody := "data: " + chunk + "\n\n" + "data: [DONE]\n\n"
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sseBody))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
		server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
		defer server.Close()

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBody), `"content":"`+strings.Repeat("x", 32)) {
			t.Fatalf("big stream status=%d bodyLen=%d", resp.StatusCode, len(respBody))
		}
		state := waitFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess {
			t.Fatalf("state status=%s error=%s", state.Status, state.Error)
		}
		row := loadPersistedRequestLog(t, state.ID)
		raw := string(row.UpstreamResponseBody)
		if !strings.HasPrefix(raw, "data: {") || !strings.HasSuffix(raw, "\n...(truncated)") {
			t.Fatalf("raw upstream stream not truncated correctly: head=%q tail=%q len=%d", raw[:min(len(raw), 20)], raw[max(0, len(raw)-20):], len(raw))
		}
		if len(raw) > relayLogBodyLimit+len("\n...(truncated)") {
			t.Fatalf("raw upstream stream exceeds cap: len=%d", len(raw))
		}
	})
}

func TestFailedUpstreamRawErrorBodyCapture(t *testing.T) {
	Clear()
	defer Clear()

	suffix := uniqueTestName("raw-error")
	groupName := "group-" + suffix
	modelA := "model-a-" + suffix
	modelB := "model-b-" + suffix
	errorA := `{"error":{"message":"boom-a","upstream_detail":"raw-error-a"}}`
	errorB := `{"error":{"message":"boom-b","upstream_detail":"raw-error-b"}}`
	var hitsA, hitsB chan struct{} = make(chan struct{}, 1), make(chan struct{}, 1)
	upstream := func(body string, hit chan struct{}) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit <- struct{}{}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(body))
		}))
	}
	upstreamA := upstream(errorA, hitsA)
	defer upstreamA.Close()
	upstreamB := upstream(errorB, hitsB)
	defer upstreamB.Close()

	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIChatCompletion, nil)
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIChatCompletion, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
		cfg.MemberRetryIntervalSeconds = 10
	})
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, server.URL+"/v1/chat/completions",
		strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	for i, hit := range []chan struct{}{hitsA, hitsB} {
		select {
		case <-hit:
		case <-time.After(2 * time.Second):
			t.Fatalf("upstream %d not called", i+1)
		}
	}
	// 等待第二轮失败被记录进请求状态后取消客户端请求, 让请求以 canceled 终态定稿。
	var state RequestState
	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshot, stream := OpenRequestStream()
		CloseRequestStream(stream)
		found := false
		for _, candidate := range snapshot {
			if candidate.Model == groupName {
				state = candidate
				found = true
			}
		}
		if found && strings.Contains(state.Error, "raw-error-b") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("last failed round error not recorded: found=%v state=%+v", found, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancelReq()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("request did not finish after cancel")
	}

	deadline = time.Now().Add(2 * time.Second)
	for {
		snapshot, stream := OpenRequestStream()
		CloseRequestStream(stream)
		for _, candidate := range snapshot {
			if candidate.ID == state.ID {
				state = candidate
			}
		}
		if state.Status == StatusCanceled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request state did not become canceled: %+v", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	row := loadPersistedRequestLog(t, state.ID)
	raw := string(row.UpstreamResponseBody)
	if !strings.Contains(raw, "raw-error-b") || strings.Contains(raw, "raw-error-a") {
		t.Fatalf("upstream_response_body should keep last failed round error only: %q", raw)
	}
	if !strings.Contains(string(row.EffectiveRequestBody), modelB) || strings.Contains(string(row.EffectiveRequestBody), modelA) {
		t.Fatalf("effective_request_body should reflect last round model %q: %s", modelB, row.EffectiveRequestBody)
	}
	if !strings.Contains(row.EffectiveRequestURL, "127.0.0.1") {
		t.Fatalf("effective_request_url missing last round upstream: %q", row.EffectiveRequestURL)
	}
}

func TestFailedConvertedUpstreamRawErrorBodyCapture(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("raw-conv-error")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix
	upstreamError := `{"type":"error","error":{"type":"invalid_request_error","message":"bad upstream request"},"upstream_detail":"converted-raw-error"}`
	hit := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit <- struct{}{}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(upstreamError))
	}))
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolAnthropicMessage, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberRetryIntervalSeconds = 10
	})
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, server.URL+"/v1/chat/completions",
		strings.NewReader(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, groupName)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-hit:
	case <-time.After(2 * time.Second):
		t.Fatalf("converted upstream not called")
	}
	var state RequestState
	deadline := time.Now().Add(2 * time.Second)
	for {
		snapshot, stream := OpenRequestStream()
		CloseRequestStream(stream)
		found := false
		for _, candidate := range snapshot {
			if candidate.Model == groupName {
				state = candidate
				found = true
			}
		}
		if found && strings.Contains(state.Error, "converted-raw-error") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("converted failed round error not recorded: found=%v state=%+v", found, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancelReq()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("request did not finish after cancel")
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		snapshot, stream := OpenRequestStream()
		CloseRequestStream(stream)
		for _, candidate := range snapshot {
			if candidate.ID == state.ID {
				state = candidate
			}
		}
		if state.Status == StatusCanceled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request state did not become canceled: %+v", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	row := loadPersistedRequestLog(t, state.ID)
	if !strings.Contains(string(row.UpstreamResponseBody), "converted-raw-error") {
		t.Fatalf("upstream_response_body missing converted raw error: %q", row.UpstreamResponseBody)
	}
}
