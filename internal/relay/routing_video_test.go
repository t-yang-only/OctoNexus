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
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/tidwall/gjson"
)

func TestRequestContainsVideo(t *testing.T) {
	cases := []struct {
		name   string
		format llm.APIFormat
		body   string
		want   bool
	}{
		{
			name:   "chat video_url part",
			format: llm.APIFormatOpenAIChatCompletion,
			body:   `{"model":"g","messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":"https://example.invalid/v.mp4"}}]}]}`,
			want:   true,
		},
		{
			name:   "chat text only",
			format: llm.APIFormatOpenAIChatCompletion,
			body:   `{"model":"g","messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`,
			want:   false,
		},
		{
			name:   "chat tool schema video_url ignored",
			format: llm.APIFormatOpenAIChatCompletion,
			body:   `{"model":"g","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"properties":{"video_url":{"type":"string"}}}}}]}`,
			want:   false,
		},
		{
			name:   "responses input_video",
			format: llm.APIFormatOpenAIResponse,
			body:   `{"model":"g","input":[{"role":"user","content":[{"type":"input_text","text":"watch"},{"type":"input_video","video_url":"https://example.invalid/v.mp4"}]}]}`,
			want:   true,
		},
		{
			name:   "responses top-level input video",
			format: llm.APIFormatOpenAIResponse,
			body:   `{"model":"g","input":[{"type":"input_video","video_url":"https://example.invalid/v.mp4"}]}`,
			want:   true,
		},
		{
			name:   "responses input text only",
			format: llm.APIFormatOpenAIResponse,
			body:   `{"model":"g","input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}]}`,
			want:   false,
		},
		{
			name:   "anthropic video block",
			format: llm.APIFormatAnthropicMessage,
			body:   `{"model":"g","max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video","source":{"type":"url","url":"https://example.invalid/v.mp4"}}]}]}`,
			want:   true,
		},
		{
			name:   "empty body",
			format: llm.APIFormatOpenAIChatCompletion,
			body:   ``,
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestContainsVideo(tc.format, []byte(tc.body)); got != tc.want {
				t.Fatalf("requestContainsVideo=%v want %v body=%s", got, tc.want, tc.body)
			}
		})
	}
}

const testResponsesNonStreamBody = `{"id":"resp_test","object":"response","created_at":1700000000,"model":"gpt-test","status":"completed","output":[{"id":"msg_test","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"video ok","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`

const testResponsesStreamBody = "" +
	"event: response.created\n" +
	"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_s\",\"object\":\"response\",\"created_at\":1700000000,\"model\":\"gpt-test\",\"status\":\"in_progress\",\"output\":[]}}\n\n" +
	"event: response.output_text.delta\n" +
	"data: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_s\",\"output_index\":0,\"content_index\":0,\"delta\":\"video ok\"}\n\n" +
	"event: response.completed\n" +
	"data: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_s\",\"object\":\"response\",\"created_at\":1700000000,\"model\":\"gpt-test\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_s\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"video ok\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":3,\"output_tokens\":4,\"total_tokens\":7}}}\n\n"

const testChatStreamBody = "" +
	"data: {\"id\":\"chatcmpl-v\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"},\"finish_reason\":null}]}\n\n" +
	"data: {\"id\":\"chatcmpl-v\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-test\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"video ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\n" +
	"data: [DONE]\n\n"

func TestVideoContentPassthroughChatAndResponses(t *testing.T) {
	Clear()
	defer Clear()

	videoURL := "https://example.invalid/reference/video.mp4"
	cases := []struct {
		name              string
		clientPath        string
		protocols         model.Protocol
		stream            bool
		clientBody        func(groupName string) string
		upstreamResponse  string
		upstreamRespType  string
		checkVideoInBody  func(t *testing.T, body []byte)
		checkClientResult func(t *testing.T, body string)
	}{
		{
			name:       "openai chat non-stream",
			clientPath: "/v1/chat/completions",
			protocols:  model.ProtocolOpenAIChatCompletion,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":%q}}]}]}`, groupName, videoURL)
			},
			upstreamResponse: testOpenAIChatResponseBody,
			upstreamRespType: "application/json",
			checkVideoInBody: func(t *testing.T, body []byte) {
				t.Helper()
				if got := gjson.GetBytes(body, "messages.0.content.1.type").String(); got != "video_url" {
					t.Fatalf("video part type=%q body=%s", got, body)
				}
				if got := gjson.GetBytes(body, "messages.0.content.1.video_url.url").String(); got != videoURL {
					t.Fatalf("video url=%q want %q body=%s", got, videoURL, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.42 {
					t.Fatalf("param override not applied: %s", body)
				}
			},
			checkClientResult: func(t *testing.T, body string) {
				t.Helper()
				if !strings.Contains(body, `"content":"ok"`) {
					t.Fatalf("chat response corrupted: %s", body)
				}
			},
		},
		{
			name:       "openai chat streaming",
			clientPath: "/v1/chat/completions",
			protocols:  model.ProtocolOpenAIChatCompletion,
			stream:     true,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":%q}}]}]}`, groupName, videoURL)
			},
			upstreamResponse: testChatStreamBody,
			upstreamRespType: "text/event-stream",
			checkVideoInBody: func(t *testing.T, body []byte) {
				t.Helper()
				if got := gjson.GetBytes(body, "messages.0.content.1.type").String(); got != "video_url" {
					t.Fatalf("video part type=%q body=%s", got, body)
				}
				if got := gjson.GetBytes(body, "messages.0.content.1.video_url.url").String(); got != videoURL {
					t.Fatalf("video url=%q want %q body=%s", got, videoURL, body)
				}
				if !gjson.GetBytes(body, "stream_options.include_usage").Bool() {
					t.Fatalf("stream_options.include_usage missing: %s", body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.42 {
					t.Fatalf("param override not applied: %s", body)
				}
			},
			checkClientResult: func(t *testing.T, body string) {
				t.Helper()
				if !strings.Contains(body, `"content":"video ok"`) || !strings.Contains(body, "[DONE]") {
					t.Fatalf("chat stream response corrupted: %s", body)
				}
			},
		},
		{
			name:       "openai responses non-stream",
			clientPath: "/v1/responses",
			protocols:  model.ProtocolOpenAIResponse,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"input":[{"role":"user","content":[{"type":"input_text","text":"watch"},{"type":"input_video","video_url":%q}]}]}`, groupName, videoURL)
			},
			upstreamResponse: testResponsesNonStreamBody,
			upstreamRespType: "application/json",
			checkVideoInBody: func(t *testing.T, body []byte) {
				t.Helper()
				if got := gjson.GetBytes(body, "input.0.content.1.type").String(); got != "input_video" {
					t.Fatalf("video part type=%q body=%s", got, body)
				}
				if got := gjson.GetBytes(body, "input.0.content.1.video_url").String(); got != videoURL {
					t.Fatalf("video url=%q want %q body=%s", got, videoURL, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.42 {
					t.Fatalf("param override not applied: %s", body)
				}
			},
			checkClientResult: func(t *testing.T, body string) {
				t.Helper()
				if !strings.Contains(body, `"resp_test"`) || !strings.Contains(body, `"video ok"`) {
					t.Fatalf("responses body corrupted: %s", body)
				}
			},
		},
		{
			name:       "openai responses streaming",
			clientPath: "/v1/responses",
			protocols:  model.ProtocolOpenAIResponse,
			stream:     true,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"stream":true,"input":[{"role":"user","content":[{"type":"input_text","text":"watch"},{"type":"input_video","video_url":%q}]}]}`, groupName, videoURL)
			},
			upstreamResponse: testResponsesStreamBody,
			upstreamRespType: "text/event-stream",
			checkVideoInBody: func(t *testing.T, body []byte) {
				t.Helper()
				if got := gjson.GetBytes(body, "input.0.content.1.type").String(); got != "input_video" {
					t.Fatalf("video part type=%q body=%s", got, body)
				}
				if got := gjson.GetBytes(body, "input.0.content.1.video_url").String(); got != videoURL {
					t.Fatalf("video url=%q want %q body=%s", got, videoURL, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.42 {
					t.Fatalf("param override not applied: %s", body)
				}
			},
			checkClientResult: func(t *testing.T, body string) {
				t.Helper()
				if !strings.Contains(body, "response.output_text.delta") || !strings.Contains(body, `"video ok"`) {
					t.Fatalf("responses stream corrupted: %s", body)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suffix := uniqueTestName("video-pass")
			groupName := "group-" + suffix
			channelModelName := "model-" + suffix
			upstreamBodies := make(chan []byte, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read upstream body: %v", err)
				}
				upstreamBodies <- body
				w.Header().Set("Content-Type", tc.upstreamRespType)
				_, _ = w.Write([]byte(tc.upstreamResponse))
			}))
			defer upstream.Close()
			_, grantID := createTestChannelForServer(t, upstream, channelModelName, tc.protocols, func(detail *model.ChannelDetail) {
				detail.ParamOverride = `{"temperature":0.42}`
			})
			createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
			server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
			defer server.Close()

			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+tc.clientPath, tc.clientBody(groupName), nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
			}
			tc.checkClientResult(t, string(respBody))

			var upstreamBody []byte
			select {
			case upstreamBody = <-upstreamBodies:
			case <-time.After(time.Second):
				t.Fatalf("upstream request not received")
			}
			if gjson.GetBytes(upstreamBody, "model").String() != channelModelName {
				t.Fatalf("upstream model=%q want %q body=%s", gjson.GetBytes(upstreamBody, "model").String(), channelModelName, upstreamBody)
			}
			tc.checkVideoInBody(t, upstreamBody)

			state := waitFinishedRequestState(t, groupName)
			if state.Status != StatusSuccess {
				t.Fatalf("state status=%s error=%s", state.Status, state.Error)
			}
			row := loadPersistedRequestLog(t, state.ID)
			if string(row.EffectiveRequestBody) != string(upstreamBody) {
				t.Fatalf("effective body mismatch: got=%s want=%s", row.EffectiveRequestBody, upstreamBody)
			}
			tc.checkVideoInBody(t, []byte(row.EffectiveRequestBody))
		})
	}
}

func TestVideoRoutingSkipsConversionOnlyMember(t *testing.T) {
	Clear()
	defer Clear()
	videoURL := "https://example.invalid/reference/video.mp4"
	cases := []struct {
		name             string
		stream           bool
		clientBody       func(groupName string) string
		passthroughReply string
		respType         string
	}{
		{
			name:   "non-streaming",
			stream: false,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":%q}}]}]}`, groupName, videoURL)
			},
			passthroughReply: testOpenAIChatResponseBody,
			respType:         "application/json",
		},
		{
			name:   "streaming",
			stream: true,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":%q}}]}]}`, groupName, videoURL)
			},
			passthroughReply: testChatStreamBody,
			respType:         "text/event-stream",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suffix := uniqueTestName("video-route")
			groupName := "group-" + suffix
			modelConvertOnly := "conv-" + suffix
			modelPassthrough := "pass-" + suffix
			var hitsConvert, hitsPassthrough atomic.Int32
			convertUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hitsConvert.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(testAnthropicResponseBody))
			}))
			defer convertUpstream.Close()
			convertBody := make(chan []byte, 1)
			passthroughUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hitsPassthrough.Add(1)
				body, _ := io.ReadAll(r.Body)
				convertBody <- body
				w.Header().Set("Content-Type", tc.respType)
				_, _ = w.Write([]byte(tc.passthroughReply))
			}))
			defer passthroughUpstream.Close()

			_, grantConvert := createTestChannelForServer(t, convertUpstream, modelConvertOnly, model.ProtocolAnthropicMessage, nil)
			_, grantPassthrough := createTestChannelForServer(t, passthroughUpstream, modelPassthrough, model.ProtocolOpenAIChatCompletion, nil)
			createTestGroup(t, groupName, model.GroupModeFailover, []int{grantConvert, grantPassthrough}, func(cfg *model.GroupRelayConfig) {
				cfg.MemberMaxAttempts = 1
				cfg.MemberCooldownSeconds = 60
			})
			server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
			defer server.Close()

			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", tc.clientBody(groupName), nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
			}
			if hitsConvert.Load() != 0 {
				t.Fatalf("conversion-only member was called %d times", hitsConvert.Load())
			}
			if hitsPassthrough.Load() != 1 {
				t.Fatalf("passthrough member calls=%d want 1", hitsPassthrough.Load())
			}
			var upstreamBody []byte
			select {
			case upstreamBody = <-convertBody:
			case <-time.After(time.Second):
				t.Fatalf("passthrough upstream body not received")
			}
			if got := gjson.GetBytes(upstreamBody, "messages.0.content.1.video_url.url").String(); got != videoURL {
				t.Fatalf("video url=%q want %q body=%s", got, videoURL, upstreamBody)
			}
			if gjson.GetBytes(upstreamBody, "model").String() != modelPassthrough {
				t.Fatalf("model=%q want %q", gjson.GetBytes(upstreamBody, "model").String(), modelPassthrough)
			}
			state := waitFinishedRequestState(t, groupName)
			if state.Status != StatusSuccess || state.TargetModel != modelPassthrough {
				t.Fatalf("state=%+v", state)
			}
			row := loadPersistedRequestLog(t, state.ID)
			if !strings.Contains(string(row.EffectiveRequestBody), videoURL) || row.Error != "" {
				t.Fatalf("effective body/error mismatch: body=%s error=%q", row.EffectiveRequestBody, row.Error)
			}

			// 视频请求跳过转换成员不写入共享冷却, 随后的普通文本请求仍可按优先级使用该成员。
			textResp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
				fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}]}`, groupName), nil)
			if err != nil {
				t.Fatalf("text request: %v", err)
			}
			textBody, _ := io.ReadAll(textResp.Body)
			_ = textResp.Body.Close()
			if textResp.StatusCode != http.StatusOK {
				t.Fatalf("text request status=%d body=%s", textResp.StatusCode, textBody)
			}
			if hitsConvert.Load() != 1 {
				t.Fatalf("conversion-only member calls after video request=%d want 1", hitsConvert.Load())
			}
			textState := waitFinishedRequestState(t, groupName)
			if textState.Status != StatusSuccess || textState.TargetModel != modelConvertOnly {
				t.Fatalf("text state=%+v", textState)
			}
		})
	}
}

func TestVideoRequestFailsClearlyWithoutPassthroughMember(t *testing.T) {
	Clear()
	defer Clear()
	videoURL := "https://example.invalid/reference/video.mp4"
	modes := []model.GroupMode{model.GroupModeFailover, model.GroupModeManual}
	for _, mode := range modes {
		t.Run(string(mode), func(t *testing.T) {
			suffix := uniqueTestName("video-no-pass-" + string(mode))
			groupName := "group-" + suffix
			channelModelName := "conv-" + suffix
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(testAnthropicResponseBody))
			}))
			defer upstream.Close()
			_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolAnthropicMessage, nil)
			createTestGroup(t, groupName, mode, []int{grantID}, func(cfg *model.GroupRelayConfig) {
				cfg.MemberMaxAttempts = 1
				cfg.MemberCooldownSeconds = 60
			})
			server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
			defer server.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(fmt.Sprintf(
				`{"model":%q,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":%q}}]}]}`,
				groupName, videoURL,
			)))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				t.Fatalf("video request should fail clearly, got status=200 body=%s", respBody)
			}
			if !strings.Contains(string(respBody), "video") || !strings.Contains(string(respBody), "passthrough") {
				t.Fatalf("error response not clear: status=%d body=%s", resp.StatusCode, respBody)
			}
			if hits.Load() != 0 {
				t.Fatalf("conversion-only upstream was called %d times", hits.Load())
			}
			state := waitFinishedRequestState(t, groupName)
			if state.Status != StatusFailed || !strings.Contains(state.Error, "video") || !strings.Contains(state.Error, "passthrough") {
				t.Fatalf("state=%+v", state)
			}
			row := loadPersistedRequestLog(t, state.ID)
			if row.Status != "failed" || !strings.Contains(row.Error, "video") || !strings.Contains(row.Error, "passthrough") {
				t.Fatalf("persisted row=%+v", row)
			}
		})
	}
}

func TestNonVideoRequestStillUsesConversionOnlyMember(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("text-conv")
	groupName := "group-" + suffix
	channelModelName := "conv-" + suffix
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testAnthropicResponseBody))
	}))
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolAnthropicMessage, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions",
		fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}]}`, groupName), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
	}
	if hits.Load() != 1 {
		t.Fatalf("conversion-only upstream calls=%d want 1", hits.Load())
	}
	state := waitFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess {
		t.Fatalf("state=%+v", state)
	}
}
