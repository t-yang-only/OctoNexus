package relay

import (
	"encoding/base64"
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

const (
	videoTestURL  = "https://example.invalid/reference/video.mp4"
	videoRawBytes = "fake-video-bytes"
)

var (
	videoTestBase64  = base64.StdEncoding.EncodeToString([]byte(videoRawBytes))
	videoTestDataURL = "data:video/mp4;base64," + videoTestBase64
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
			name:   "chat input_video string variant",
			format: llm.APIFormatOpenAIChatCompletion,
			body:   `{"model":"g","messages":[{"role":"user","content":[{"type":"input_video","video_url":"https://example.invalid/v.mp4"}]}]}`,
			want:   true,
		},
		{
			name:   "chat video object variant",
			format: llm.APIFormatOpenAIChatCompletion,
			body:   `{"model":"g","messages":[{"role":"user","content":[{"type":"video","video_url":{"url":"data:video/mp4;base64,AAAA"}}]}]}`,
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
			name:   "anthropic base64 video block",
			format: llm.APIFormatAnthropicMessage,
			body:   `{"model":"g","max_tokens":32,"messages":[{"role":"user","content":[{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"AAAA"}}]}]}`,
			want:   true,
		},
		{
			name:   "anthropic video_url variant",
			format: llm.APIFormatAnthropicMessage,
			body:   `{"model":"g","max_tokens":32,"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"https://example.invalid/v.mp4"}}]}]}`,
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

const testAnthropicStreamBody = "" +
	"event: message_start\n" +
	"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_s\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-test\",\"usage\":{\"input_tokens\":3,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"video ok\"}}\n\n" +
	"event: content_block_stop\n" +
	"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\n" +
	"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n" +
	"event: message_stop\n" +
	"data: {\"type\":\"message_stop\"}\n\n"

func TestVideoContentPassthroughChatAndResponses(t *testing.T) {
	Clear()
	defer Clear()

	videoURL := videoTestURL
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
				if strings.Contains(string(body), "OCTO_VIDEO") {
					t.Fatalf("passthrough body leaked placeholder: %s", body)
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
		{
			name:       "anthropic non-stream",
			clientPath: "/v1/messages",
			protocols:  model.ProtocolAnthropicMessage,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video","source":{"type":"url","url":%q}}]}]}`, groupName, videoURL)
			},
			upstreamResponse: testAnthropicResponseBody,
			upstreamRespType: "application/json",
			checkVideoInBody: func(t *testing.T, body []byte) {
				t.Helper()
				if got := gjson.GetBytes(body, "messages.0.content.1.type").String(); got != "video" {
					t.Fatalf("video block type=%q body=%s", got, body)
				}
				if got := gjson.GetBytes(body, "messages.0.content.1.source.url").String(); got != videoURL {
					t.Fatalf("video url=%q want %q body=%s", got, videoURL, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.42 {
					t.Fatalf("param override not applied: %s", body)
				}
			},
			checkClientResult: func(t *testing.T, body string) {
				t.Helper()
				if !strings.Contains(body, `"msg_test"`) || !strings.Contains(body, `"ok"`) {
					t.Fatalf("anthropic body corrupted: %s", body)
				}
			},
		},
		{
			name:       "anthropic streaming",
			clientPath: "/v1/messages",
			protocols:  model.ProtocolAnthropicMessage,
			stream:     true,
			clientBody: func(groupName string) string {
				return fmt.Sprintf(`{"model":%q,"max_tokens":32,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video","source":{"type":"url","url":%q}}]}]}`, groupName, videoURL)
			},
			upstreamResponse: testAnthropicStreamBody,
			upstreamRespType: "text/event-stream",
			checkVideoInBody: func(t *testing.T, body []byte) {
				t.Helper()
				if got := gjson.GetBytes(body, "messages.0.content.1.type").String(); got != "video" {
					t.Fatalf("video block type=%q body=%s", got, body)
				}
				if got := gjson.GetBytes(body, "messages.0.content.1.source.url").String(); got != videoURL {
					t.Fatalf("video url=%q want %q body=%s", got, videoURL, body)
				}
				if gjson.GetBytes(body, "temperature").Float() != 0.42 {
					t.Fatalf("param override not applied: %s", body)
				}
			},
			checkClientResult: func(t *testing.T, body string) {
				t.Helper()
				if !strings.Contains(body, "message_stop") || !strings.Contains(body, `"video ok"`) {
					t.Fatalf("anthropic stream corrupted: %s", body)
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

func videoClientPath(protocol model.Protocol) string {
	switch protocol {
	case model.ProtocolOpenAIResponse:
		return "/v1/responses"
	case model.ProtocolAnthropicMessage:
		return "/v1/messages"
	default:
		return "/v1/chat/completions"
	}
}

func videoUpstreamPath(protocol model.Protocol) string {
	return videoClientPath(protocol)
}

func videoProtocolName(protocol model.Protocol) string {
	switch protocol {
	case model.ProtocolOpenAIResponse:
		return "responses"
	case model.ProtocolAnthropicMessage:
		return "anthropic"
	default:
		return "chat"
	}
}

func videoSourceURL(sourceKind string) string {
	if sourceKind == "base64" {
		return videoTestDataURL
	}
	return videoTestURL
}

// buildVideoClientBody 构造带系统提示, 工具, 多轮文本顺序与视频片段的客户端请求。
func buildVideoClientBody(protocol model.Protocol, groupName, sourceKind string, stream bool) string {
	streamField := ""
	if stream {
		streamField = `,"stream":true`
	}
	switch protocol {
	case model.ProtocolOpenAIResponse:
		videoPart := fmt.Sprintf(`{"type":"input_video","video_url":%q}`, videoSourceURL(sourceKind))
		return fmt.Sprintf(`{"model":%q%s,"instructions":"be concise","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"watch closely"},%s,{"type":"input_text","text":"then summarize"}]},{"type":"message","role":"assistant","content":"sure"},{"type":"message","role":"user","content":"final question"}],"tools":[{"type":"function","name":"lookup","description":"d","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]}`,
			groupName, streamField, videoPart)
	case model.ProtocolAnthropicMessage:
		videoPart := fmt.Sprintf(`{"type":"video","source":{"type":"url","url":%q}}`, videoTestURL)
		if sourceKind == "base64" {
			videoPart = fmt.Sprintf(`{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":%q}}`, videoTestBase64)
		}
		return fmt.Sprintf(`{"model":%q%s,"max_tokens":64,"system":"be concise","messages":[{"role":"user","content":[{"type":"text","text":"watch closely"},%s,{"type":"text","text":"then summarize"}]},{"role":"assistant","content":"sure"},{"role":"user","content":"final question"}],"tools":[{"name":"lookup","description":"d","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}]}`,
			groupName, streamField, videoPart)
	default:
		videoPart := fmt.Sprintf(`{"type":"video_url","video_url":{"url":%q,"mime_type":"video/mp4"}}`, videoSourceURL(sourceKind))
		return fmt.Sprintf(`{"model":%q%s,"messages":[{"role":"system","content":"be concise"},{"role":"user","content":[{"type":"text","text":"watch closely"},%s,{"type":"text","text":"then summarize"}]},{"role":"assistant","content":"sure"},{"role":"user","content":"final question"}],"tools":[{"type":"function","function":{"name":"lookup","description":"d","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]}`,
			groupName, streamField, videoPart)
	}
}

func videoUpstreamReply(protocol model.Protocol, streaming bool) (contentType, body string) {
	switch protocol {
	case model.ProtocolOpenAIResponse:
		if streaming {
			return "text/event-stream", testResponsesStreamBody
		}
		return "application/json", testResponsesNonStreamBody
	case model.ProtocolAnthropicMessage:
		if streaming {
			return "text/event-stream", testAnthropicStreamBody
		}
		return "application/json", testAnthropicResponseBody
	default:
		if streaming {
			return "text/event-stream", testChatStreamBody
		}
		return "application/json", testOpenAIChatResponseBody
	}
}

func findVideoContentArray(t *testing.T, root gjson.Result, containerField, role, expectedFirstText string) gjson.Result {
	t.Helper()
	items := root.Get(containerField)
	if !items.IsArray() {
		t.Fatalf("%s is not an array: %s", containerField, root.Raw)
	}
	for _, item := range items.Array() {
		if item.Get("role").String() != role {
			continue
		}
		content := item.Get("content")
		if !content.IsArray() {
			continue
		}
		if content.Get("0.text").String() == expectedFirstText {
			return content
		}
	}
	t.Fatalf("no %s %s content array starting with %q in: %s", role, containerField, expectedFirstText, root.Raw)
	return gjson.Result{}
}

// assertVideoUpstreamBody 校验上游协议目标形状, 文本顺序, 系统提示, 工具, 参数覆盖与无占位符泄漏。
func assertVideoUpstreamBody(t *testing.T, protocol model.Protocol, body []byte, sourceKind, channelModelName string) {
	t.Helper()
	if strings.Contains(string(body), "__OCTO_VIDEO_") || strings.Contains(string(body), "OCTO_VIDEO") {
		t.Fatalf("video placeholder leaked to %s upstream: %s", videoProtocolName(protocol), body)
	}
	root := gjson.ParseBytes(body)
	if root.Get("model").String() != channelModelName {
		t.Fatalf("model=%q want %q body=%s", root.Get("model").String(), channelModelName, body)
	}
	if root.Get("temperature").Float() != 0.42 {
		t.Fatalf("param override temperature not applied: %s", body)
	}

	switch protocol {
	case model.ProtocolOpenAIResponse:
		if root.Get("instructions").String() != "be concise" {
			t.Fatalf("responses instructions=%q body=%s", root.Get("instructions").String(), body)
		}
		parts := findVideoContentArray(t, root, "input", "user", "watch closely")
		if len(parts.Array()) != 3 {
			t.Fatalf("responses user content len=%d body=%s", len(parts.Array()), body)
		}
		if parts.Get("1.type").String() != "input_video" || parts.Get("1.video_url").String() != videoSourceURL(sourceKind) {
			t.Fatalf("responses video part wrong: %s body=%s", parts.Get("1").Raw, body)
		}
		if parts.Get("2.type").String() != "input_text" || parts.Get("2.text").String() != "then summarize" {
			t.Fatalf("responses text order lost: %s body=%s", parts.Raw, body)
		}
		if len(root.Get("tools").Array()) == 0 || root.Get("tools.0.name").String() != "lookup" {
			t.Fatalf("responses tools lost: %s body=%s", root.Get("tools").Raw, body)
		}
	case model.ProtocolAnthropicMessage:
		if root.Get("system").String() != "be concise" {
			t.Fatalf("anthropic system=%q body=%s", root.Get("system").Raw, body)
		}
		parts := findVideoContentArray(t, root, "messages", "user", "watch closely")
		if len(parts.Array()) != 3 {
			t.Fatalf("anthropic user content len=%d body=%s", len(parts.Array()), body)
		}
		videoBlock := parts.Get("1")
		if videoBlock.Get("type").String() != "video" {
			t.Fatalf("anthropic video block type=%q body=%s", videoBlock.Get("type").String(), body)
		}
		if sourceKind == "base64" {
			if videoBlock.Get("source.type").String() != "base64" ||
				videoBlock.Get("source.media_type").String() != "video/mp4" ||
				videoBlock.Get("source.data").String() != videoTestBase64 {
				t.Fatalf("anthropic base64 video block wrong: %s body=%s", videoBlock.Raw, body)
			}
		} else if videoBlock.Get("source.type").String() != "url" ||
			videoBlock.Get("source.url").String() != videoTestURL {
			t.Fatalf("anthropic url video block wrong: %s body=%s", videoBlock.Raw, body)
		}
		if parts.Get("2.type").String() != "text" || parts.Get("2.text").String() != "then summarize" {
			t.Fatalf("anthropic text order lost: %s body=%s", parts.Raw, body)
		}
		if len(root.Get("tools").Array()) == 0 || root.Get("tools.0.name").String() != "lookup" {
			t.Fatalf("anthropic tools lost: %s body=%s", root.Get("tools").Raw, body)
		}
	default:
		if root.Get("messages.0.role").String() != "system" || root.Get("messages.0.content").String() != "be concise" {
			t.Fatalf("chat system message lost: %s body=%s", root.Get("messages").Raw, body)
		}
		parts := findVideoContentArray(t, root, "messages", "user", "watch closely")
		if len(parts.Array()) != 3 {
			t.Fatalf("chat user content len=%d body=%s", len(parts.Array()), body)
		}
		if parts.Get("1.type").String() != "video_url" ||
			parts.Get("1.video_url.url").String() != videoSourceURL(sourceKind) {
			t.Fatalf("chat video part wrong: %s body=%s", parts.Get("1").Raw, body)
		}
		if sourceKind == "base64" && parts.Get("1.video_url.mime_type").String() != "video/mp4" {
			t.Fatalf("chat base64 video missing mime_type: %s body=%s", parts.Get("1").Raw, body)
		}
		if parts.Get("2.type").String() != "text" || parts.Get("2.text").String() != "then summarize" {
			t.Fatalf("chat text order lost: %s body=%s", parts.Raw, body)
		}
		if len(root.Get("tools").Array()) == 0 || root.Get("tools.0.function.name").String() != "lookup" {
			t.Fatalf("chat tools lost: %s body=%s", root.Get("tools").Raw, body)
		}
	}
}

func TestVideoCrossProtocolMatrix(t *testing.T) {
	Clear()
	defer Clear()

	protocols := []model.Protocol{
		model.ProtocolOpenAIChatCompletion,
		model.ProtocolOpenAIResponse,
		model.ProtocolAnthropicMessage,
	}
	sourceKinds := []string{"url", "base64"}

	for _, clientProtocol := range protocols {
		for _, upstreamProtocol := range protocols {
			for _, sourceKind := range sourceKinds {
				for _, streaming := range []bool{false, true} {
					name := fmt.Sprintf("%s_client_to_%s_upstream_%s_streaming=%v",
						videoProtocolName(clientProtocol), videoProtocolName(upstreamProtocol), sourceKind, streaming)
					t.Run(name, func(t *testing.T) {
						suffix := uniqueTestName("video-matrix")
						groupName := "group-" + suffix
						channelModelName := "model-" + suffix

						type capturedRequest struct {
							path    string
							headers http.Header
							body    []byte
						}
						captured := make(chan capturedRequest, 1)
						contentType, replyBody := videoUpstreamReply(upstreamProtocol, streaming)
						upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							body, err := io.ReadAll(r.Body)
							if err != nil {
								t.Errorf("read upstream body: %v", err)
							}
							captured <- capturedRequest{path: r.URL.Path, headers: r.Header.Clone(), body: body}
							w.Header().Set("Content-Type", contentType)
							_, _ = w.Write([]byte(replyBody))
						}))
						defer upstream.Close()

						_, grantID := createTestChannelForServer(t, upstream, channelModelName, upstreamProtocol, func(detail *model.ChannelDetail) {
							detail.ParamOverride = `{"temperature":0.42}`
							detail.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Video-Test", HeaderValue: "matrix-yes"}}
						})
						createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
						server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
						defer server.Close()

						requestBody := buildVideoClientBody(clientProtocol, groupName, sourceKind, streaming)
						resp, err := doJSONRequestForTest(http.MethodPost, server.URL+videoClientPath(clientProtocol), requestBody, nil)
						if err != nil {
							t.Fatalf("request: %v", err)
						}
						respBody, _ := io.ReadAll(resp.Body)
						_ = resp.Body.Close()
						if resp.StatusCode != http.StatusOK {
							t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
						}
						if streaming {
							if !strings.Contains(string(respBody), "video ok") {
								t.Fatalf("streaming client response missing content: %s", respBody)
							}
						} else if !strings.Contains(string(respBody), "ok") {
							t.Fatalf("non-streaming client response missing content: %s", respBody)
						}

						var req capturedRequest
						select {
						case req = <-captured:
						case <-time.After(time.Second):
							t.Fatalf("upstream request not received")
						}
						if req.path != videoUpstreamPath(upstreamProtocol) {
							t.Fatalf("upstream path=%q want %q", req.path, videoUpstreamPath(upstreamProtocol))
						}
						if req.headers.Get("X-Video-Test") != "matrix-yes" {
							t.Fatalf("custom header not forwarded: %q", req.headers.Get("X-Video-Test"))
						}
						assertVideoUpstreamBody(t, upstreamProtocol, req.body, sourceKind, channelModelName)

						state := waitFinishedRequestState(t, groupName)
						if state.Status != StatusSuccess {
							t.Fatalf("state status=%s error=%s", state.Status, state.Error)
						}
						if state.Protocol != clientProtocol || state.TargetProtocol != upstreamProtocol {
							t.Fatalf("protocol=%v target=%v want %v/%v", state.Protocol, state.TargetProtocol, clientProtocol, upstreamProtocol)
						}
						row := loadPersistedRequestLog(t, state.ID)
						if string(row.EffectiveRequestBody) != string(req.body) {
							t.Fatalf("effective body mismatch: got=%s want=%s", row.EffectiveRequestBody, req.body)
						}
						assertVideoUpstreamBody(t, upstreamProtocol, []byte(row.EffectiveRequestBody), sourceKind, channelModelName)
						if !strings.Contains(string(row.EffectiveRequestHeaders), "X-Video-Test: matrix-yes") {
							t.Fatalf("effective headers missing custom header: %s", row.EffectiveRequestHeaders)
						}
						if row.Error != "" {
							t.Fatalf("persisted error=%q", row.Error)
						}
					})
				}
			}
		}
	}
}

func TestVideoExtractionAndRestorationVariants(t *testing.T) {
	t.Run("chat variants and anthropic default base64 media type", func(t *testing.T) {
		body := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"input_video","video_url":{"url":"https://example.invalid/a.mp4","mime_type":"video/webm","detail":"high"}},{"type":"video","video_url":"https://example.invalid/b.mp4"}]}]}`)
		vc, prepared, err := prepareVideoConversion(llm.APIFormatOpenAIChatCompletion, body)
		if err != nil {
			t.Fatalf("prepareVideoConversion: %v", err)
		}
		if vc == nil || len(vc.descriptors) != 2 {
			t.Fatalf("descriptors=%d want 2", len(vc.descriptors))
		}
		if len(vc.markers) != 2 {
			t.Fatalf("markers=%d want 2", len(vc.markers))
		}
		if strings.Contains(string(prepared), "video_url") || strings.Contains(string(prepared), "input_video") {
			t.Fatalf("prepared body still contains video shape: %s", prepared)
		}
		if gjson.GetBytes(prepared, "messages.0.content.0.type").String() != "text" ||
			gjson.GetBytes(prepared, "messages.0.content.1.type").String() != "text" {
			t.Fatalf("chat placeholders not valid text parts: %s", prepared)
		}
		restored, err := restoreVideoPlaceholders(llm.APIFormatOpenAIChatCompletion, []byte(fmt.Sprintf(
			`{"messages":[{"role":"user","content":[{"type":"text","text":"before"},{"type":"text","text":%q},{"type":"text","text":"after"},{"type":"text","text":%q}]}]}`,
			vc.descriptors[0].marker, vc.descriptors[1].marker,
		)), vc)
		if err != nil {
			t.Fatalf("restore chat: %v", err)
		}
		if gjson.GetBytes(restored, "messages.0.content.1.type").String() != "video_url" ||
			gjson.GetBytes(restored, "messages.0.content.1.video_url.url").String() != "https://example.invalid/a.mp4" ||
			gjson.GetBytes(restored, "messages.0.content.1.video_url.mime_type").String() != "video/webm" ||
			gjson.GetBytes(restored, "messages.0.content.1.video_url.detail").String() != "high" {
			t.Fatalf("chat restore mismatch: %s", restored)
		}
		if gjson.GetBytes(restored, "messages.0.content.2.type").String() != "text" {
			t.Fatalf("chat text segment order broken: %s", restored)
		}
		if gjson.GetBytes(restored, "messages.0.content.3.type").String() != "video_url" ||
			gjson.GetBytes(restored, "messages.0.content.3.video_url.url").String() != "https://example.invalid/b.mp4" {
			t.Fatalf("chat second video restore mismatch: %s", restored)
		}

		// Anthropic base64 source 缺少 media_type 时默认 video/mp4。
		anthropicBody := []byte(fmt.Sprintf(`{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"video","source":{"type":"base64","data":%q}},{"type":"video_url","video_url":{"url":%q}}]}]}`, videoTestBase64, videoTestURL))
		vc2, _, err := prepareVideoConversion(llm.APIFormatAnthropicMessage, anthropicBody)
		if err != nil {
			t.Fatalf("prepare anthropic: %v", err)
		}
		if len(vc2.descriptors) != 2 || vc2.descriptors[0].mediaType != "video/mp4" ||
			vc2.descriptors[0].url != videoTestDataURL {
			t.Fatalf("anthropic descriptors=%+v", vc2.descriptors)
		}
		restoredChat, err := restoreVideoPlaceholders(llm.APIFormatOpenAIChatCompletion, []byte(fmt.Sprintf(
			`{"messages":[{"role":"user","content":[{"type":"text","text":%q}]}]}`, vc2.descriptors[0].marker,
		)), vc2)
		if err != nil {
			// 第二个描述未恢复, 必须报错而不是静默丢弃。
			var restoreErr *videoRestoreError
			if !strings.Contains(err.Error(), "video") || !strings.Contains(strings.ToLower(err.Error()), "dropped") {
				t.Fatalf("missing second video marker should report drop, got: %v", err)
			}
			_ = restoreErr
		} else {
			t.Fatalf("restore should fail when a video descriptor is dropped: %s", restoredChat)
		}
		if strings.Contains(string(restoredChat), "OCTO_VIDEO") {
			t.Fatalf("placeholder leaked: %s", restoredChat)
		}
	})

	t.Run("responses top-level input video item", func(t *testing.T) {
		body := []byte(`{"model":"m","input":[{"type":"input_video","video_url":"https://example.invalid/top.mp4"}]}`)
		vc, prepared, err := prepareVideoConversion(llm.APIFormatOpenAIResponse, body)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if vc == nil || len(vc.descriptors) != 1 {
			t.Fatalf("descriptors=%d", len(vc.descriptors))
		}
		if gjson.GetBytes(prepared, "input.0.type").String() != "message" ||
			gjson.GetBytes(prepared, "input.0.role").String() != "user" ||
			gjson.GetBytes(prepared, "input.0.content.0.type").String() != "input_text" {
			t.Fatalf("top-level response placeholder shape wrong: %s", prepared)
		}
		// 模拟转换后 Responses 出站被折叠成字符串 input, 恢复应扩展回数组。
		restored, err := restoreVideoPlaceholders(llm.APIFormatOpenAIResponse,
			[]byte(fmt.Sprintf(`{"input":%q}`, vc.descriptors[0].marker)), vc)
		if err != nil {
			t.Fatalf("restore responses string input: %v", err)
		}
		if !gjson.GetBytes(restored, "input").IsArray() ||
			gjson.GetBytes(restored, "input.0.type").String() != "input_video" ||
			gjson.GetBytes(restored, "input.0.video_url").String() != "https://example.invalid/top.mp4" {
			t.Fatalf("responses restore shape wrong: %s", restored)
		}
	})

	t.Run("embedded markers split in string content and input", func(t *testing.T) {
		chatBody := []byte(`{"model":"m","messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"https://example.invalid/e.mp4"}}]}]}`)
		vc, _, err := prepareVideoConversion(llm.APIFormatOpenAIChatCompletion, chatBody)
		if err != nil {
			t.Fatalf("prepare chat: %v", err)
		}
		marker := vc.descriptors[0].marker
		restored, err := restoreVideoPlaceholders(llm.APIFormatOpenAIChatCompletion,
			[]byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"prefix %s suffix"}]}`, marker)), vc)
		if err != nil {
			t.Fatalf("restore embedded chat: %v", err)
		}
		if gjson.GetBytes(restored, "messages.0.content.0.text").String() != "prefix " ||
			gjson.GetBytes(restored, "messages.0.content.1.type").String() != "video_url" ||
			gjson.GetBytes(restored, "messages.0.content.2.text").String() != " suffix" {
			t.Fatalf("embedded chat split wrong: %s", restored)
		}

		respBody := []byte(`{"model":"m","input":[{"role":"user","content":[{"type":"input_video","video_url":"https://example.invalid/e2.mp4"}]}]}`)
		vc2, _, err := prepareVideoConversion(llm.APIFormatOpenAIResponse, respBody)
		if err != nil {
			t.Fatalf("prepare responses: %v", err)
		}
		restoredResp, err := restoreVideoPlaceholders(llm.APIFormatOpenAIResponse,
			[]byte(fmt.Sprintf(`{"input":"head %s tail"}`, vc2.descriptors[0].marker)), vc2)
		if err != nil {
			t.Fatalf("restore embedded responses: %v", err)
		}
		if gjson.GetBytes(restoredResp, "input.0.type").String() != "input_text" ||
			gjson.GetBytes(restoredResp, "input.0.text").String() != "head " ||
			gjson.GetBytes(restoredResp, "input.1.type").String() != "input_video" ||
			gjson.GetBytes(restoredResp, "input.2.type").String() != "input_text" ||
			gjson.GetBytes(restoredResp, "input.2.text").String() != " tail" {
			t.Fatalf("embedded responses split wrong: %s", restoredResp)
		}

		anthBody := []byte(`{"model":"m","max_tokens":16,"messages":[{"role":"user","content":[{"type":"video","source":{"type":"url","url":"https://example.invalid/e3.mp4"}}]}]}`)
		vc3, _, err := prepareVideoConversion(llm.APIFormatAnthropicMessage, anthBody)
		if err != nil {
			t.Fatalf("prepare anthropic: %v", err)
		}
		restoredAnth, err := restoreVideoPlaceholders(llm.APIFormatAnthropicMessage,
			[]byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"left %s right"}]}`, vc3.descriptors[0].marker)), vc3)
		if err != nil {
			t.Fatalf("restore embedded anthropic: %v", err)
		}
		if gjson.GetBytes(restoredAnth, "messages.0.content.0.text").String() != "left " ||
			gjson.GetBytes(restoredAnth, "messages.0.content.1.type").String() != "video" ||
			gjson.GetBytes(restoredAnth, "messages.0.content.2.text").String() != " right" {
			t.Fatalf("embedded anthropic split wrong: %s", restoredAnth)
		}
	})
}

func TestVideoMalformedInputReturnsClearError(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("video-malformed")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testOpenAIChatResponseBody))
	}))
	defer upstream.Close()
	// 授权只声明 Responses, 客户端 Chat 含 malformed 视频 -> 首选转换路径解析失败, 直接 400。
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIResponse, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{}}]}]}`, groupName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d want 400 body=%s", resp.StatusCode, respBody)
	}
	if !strings.Contains(strings.ToLower(string(respBody)), "video") {
		t.Fatalf("error response not clear: %s", respBody)
	}
	if hits.Load() != 0 {
		t.Fatalf("malformed video request reached upstream %d times", hits.Load())
	}
	state := waitFinishedRequestState(t, groupName)
	if state.Status != StatusFailed || !strings.Contains(strings.ToLower(state.Error), "video") {
		t.Fatalf("state=%+v", state)
	}
}

func TestVideoOnlyMessageRestoresCollapsedContent(t *testing.T) {
	Clear()
	defer Clear()

	cases := []struct {
		name             string
		clientProtocol   model.Protocol
		upstreamProtocol model.Protocol
		clientBody       string
		checkBody        func(t *testing.T, body []byte)
	}{
		{
			name:             "anthropic single video to chat",
			clientProtocol:   model.ProtocolAnthropicMessage,
			upstreamProtocol: model.ProtocolOpenAIChatCompletion,
			clientBody:       fmt.Sprintf(`{"model":%%q,"max_tokens":32,"messages":[{"role":"user","content":[{"type":"video","source":{"type":"url","url":%q}}]}]}`, videoTestURL),
			checkBody: func(t *testing.T, body []byte) {
				t.Helper()
				content := gjson.GetBytes(body, "messages.0.content")
				if !content.IsArray() || len(content.Array()) != 1 ||
					content.Get("0.type").String() != "video_url" ||
					content.Get("0.video_url.url").String() != videoTestURL {
					t.Fatalf("chat video array wrong: %s", body)
				}
			},
		},
		{
			name:             "responses top-level video to anthropic",
			clientProtocol:   model.ProtocolOpenAIResponse,
			upstreamProtocol: model.ProtocolAnthropicMessage,
			clientBody:       fmt.Sprintf(`{"model":%%q,"input":[{"type":"input_video","video_url":%q}]}`, videoTestURL),
			checkBody: func(t *testing.T, body []byte) {
				t.Helper()
				content := gjson.GetBytes(body, "messages.0.content")
				if !content.IsArray() || len(content.Array()) != 1 ||
					content.Get("0.type").String() != "video" ||
					content.Get("0.source.type").String() != "url" ||
					content.Get("0.source.url").String() != videoTestURL {
					t.Fatalf("anthropic video array wrong: %s", body)
				}
			},
		},
		{
			name:             "chat single video to responses",
			clientProtocol:   model.ProtocolOpenAIChatCompletion,
			upstreamProtocol: model.ProtocolOpenAIResponse,
			clientBody:       fmt.Sprintf(`{"model":%%q,"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":%q}}]}]}`, videoTestURL),
			checkBody: func(t *testing.T, body []byte) {
				t.Helper()
				content := gjson.GetBytes(body, "input.0.content")
				if !content.IsArray() || len(content.Array()) != 1 ||
					content.Get("0.type").String() != "input_video" ||
					content.Get("0.video_url").String() != videoTestURL {
					t.Fatalf("responses video array wrong: %s", body)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suffix := uniqueTestName("video-only")
			groupName := "group-" + suffix
			channelModelName := "model-" + suffix
			captured := make(chan []byte, 1)
			contentType, reply := videoUpstreamReply(tc.upstreamProtocol, false)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				captured <- body
				w.Header().Set("Content-Type", contentType)
				_, _ = w.Write([]byte(reply))
			}))
			defer upstream.Close()
			_, grantID := createTestChannelForServer(t, upstream, channelModelName, tc.upstreamProtocol, nil)
			createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
			server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
			defer server.Close()

			resp, err := doJSONRequestForTest(http.MethodPost, server.URL+videoClientPath(tc.clientProtocol),
				fmt.Sprintf(tc.clientBody, groupName), nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			respBody, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, respBody)
			}
			select {
			case body := <-captured:
				if strings.Contains(string(body), "OCTO_VIDEO") {
					t.Fatalf("placeholder leaked: %s", body)
				}
				tc.checkBody(t, body)
			case <-time.After(time.Second):
				t.Fatalf("upstream request not received")
			}
		})
	}
}

func TestVideoRestoreEncodingErrorReturnsClearError(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("video-encode")
	groupName := "group-" + suffix
	channelModelName := "model-" + suffix

	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(testAnthropicResponseBody))
	}))
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolAnthropicMessage, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, func(cfg *model.GroupRelayConfig) {
		cfg.MaxTotalAttempts = 1
	})
	server := httptest.NewServer(newForwardTestEngine(createTestAPIKey(t)))
	defer server.Close()

	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":[{"type":"text","text":"watch"},{"type":"video_url","video_url":{"url":"ftp://example.invalid/v.mp4"}}]}]}`, groupName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/chat/completions", body, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d want 400 body=%s", resp.StatusCode, respBody)
	}
	lower := strings.ToLower(string(respBody))
	if !strings.Contains(lower, "video") || !strings.Contains(lower, "http(s)") {
		t.Fatalf("encoding error response not clear: %s", respBody)
	}
	if hits.Load() != 0 {
		t.Fatalf("encoding-failed video request reached upstream %d times", hits.Load())
	}
	if strings.Contains(string(respBody), "OCTO_VIDEO") {
		t.Fatalf("marker leaked in error response: %s", respBody)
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
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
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
