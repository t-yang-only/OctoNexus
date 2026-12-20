package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/relay/bodycache"
	"github.com/gin-gonic/gin"
)

func patternPayload(size int, seed byte) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i*37 + int(seed)) % 251)
	}
	return data
}

func buildTestMultipartBody(t *testing.T, boundary string, fields [][2]string, fileField, filename, fileContentType string, fileData []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if err := writer.SetBoundary(boundary); err != nil {
		t.Fatalf("set boundary: %v", err)
	}
	for _, field := range fields {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatalf("write field %s: %v", field[0], err)
		}
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fileField, filename))
	header.Set("Content-Type", fileContentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatalf("create file part: %v", err)
	}
	if _, err := part.Write(fileData); err != nil {
		t.Fatalf("write file part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return buf.Bytes()
}

type parsedMultipart struct {
	fields    map[string]string
	files     map[string][]byte
	fileTypes map[string]string
	boundary  string
}

func parseTestMultipart(t *testing.T, r *http.Request) parsedMultipart {
	t.Helper()
	result := parsedMultipart{
		fields:    map[string]string{},
		files:     map[string][]byte{},
		fileTypes: map[string]string{},
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") {
		t.Errorf("upstream received content-type %q: %v", r.Header.Get("Content-Type"), err)
		return result
	}
	result.boundary = params["boundary"]
	reader := multipart.NewReader(r.Body, result.boundary)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("read upstream multipart: %v", err)
			return result
		}
		data, err := io.ReadAll(part)
		_ = part.Close()
		if err != nil {
			t.Errorf("read upstream part: %v", err)
			return result
		}
		if part.FileName() != "" {
			result.files[part.FormName()] = data
			result.fileTypes[part.FormName()] = part.Header.Get("Content-Type")
		} else {
			result.fields[part.FormName()] = string(data)
		}
	}
	return result
}

func parseMultipartBytes(t *testing.T, body []byte, boundary string) parsedMultipart {
	t.Helper()
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	result := parsedMultipart{
		fields:    map[string]string{},
		files:     map[string][]byte{},
		fileTypes: map[string]string{},
		boundary:  boundary,
	}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read multipart: %v", err)
		}
		data, err := io.ReadAll(part)
		_ = part.Close()
		if err != nil {
			t.Fatalf("read part: %v", err)
		}
		if part.FileName() != "" {
			result.files[part.FormName()] = data
			result.fileTypes[part.FormName()] = part.Header.Get("Content-Type")
		} else {
			result.fields[part.FormName()] = string(data)
		}
	}
	return result
}

func newImageTestEngine(apiKeyID int, supportedModels []string) *gin.Engine {
	return newRelayTestEngine(apiKeyID, supportedModels, func(engine *gin.Engine) {
		engine.POST("/v1/images/generations", ForwardImage("generations"))
		engine.POST("/v1/images/edits", ForwardImage("edits"))
		engine.POST("/v1/images/variations", ForwardImage("variations"))
	})
}

func TestWriteMultipartWithModelStreamingDiskSpill(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("OCTOPUS_IMAGES_BODY_MAX_MB", "8")
	t.Setenv("OCTOPUS_IMAGES_BODY_MEMORY_THRESHOLD_MB", "1")
	t.Setenv("OCTOPUS_IMAGES_BODY_TMP_DIR", tmpDir)

	boundary := "octopus-boundary-123"
	binaryData := patternPayload(2*1024*1024+77, 9)
	body := buildTestMultipartBody(t, boundary, [][2]string{
		{"model", "group-name"},
		{"prompt", "make it blue"},
		{"size", "1024x1024"},
	}, "image", "input.png", "image/png", binaryData)

	cache, err := bodycache.New(io.NopCloser(bytes.NewReader(body)))
	if err != nil {
		t.Fatalf("bodycache.New: %v", err)
	}
	defer cache.Close()
	if !cache.IsFile() {
		t.Fatalf("expected large multipart body to spill to disk")
	}
	if _, err := probeMultipartModel(cache, boundary); err != nil {
		t.Fatalf("probeMultipartModel: %v", err)
	}

	var out bytes.Buffer
	if err := writeMultipartWithModel(&out, cache, boundary, "provider-model"); err != nil {
		t.Fatalf("writeMultipartWithModel: %v", err)
	}
	if !bytes.HasPrefix(out.Bytes(), []byte("--"+boundary+"\r\n")) {
		t.Fatalf("rewritten multipart does not preserve boundary: %q", out.Bytes()[:min(len(out.Bytes()), 64)])
	}
	parsed := parseMultipartBytes(t, out.Bytes(), boundary)
	if parsed.fields["model"] != "provider-model" {
		t.Fatalf("model=%q want provider-model", parsed.fields["model"])
	}
	if parsed.fields["prompt"] != "make it blue" || parsed.fields["size"] != "1024x1024" {
		t.Fatalf("other fields changed: %+v", parsed.fields)
	}
	if !bytes.Equal(parsed.files["image"], binaryData) {
		t.Fatalf("binary image payload corrupted (len=%d want=%d)", len(parsed.files["image"]), len(binaryData))
	}
	if parsed.fileTypes["image"] != "image/png" {
		t.Fatalf("file content-type=%q want image/png", parsed.fileTypes["image"])
	}

	// 多轮重试必须都能得到相同结果, 证明缓存可重复读取且不修改原缓存。
	var second bytes.Buffer
	if err := writeMultipartWithModel(&second, cache, boundary, "provider-model"); err != nil {
		t.Fatalf("second rewrite: %v", err)
	}
	if !bytes.Equal(out.Bytes(), second.Bytes()) {
		t.Fatalf("multipart rewrite is not deterministic across retries")
	}
}

func TestMultipartModelOnlyFilePartRejected(t *testing.T) {
	boundary := "octopus-boundary-file"
	// 名为 model 但带 filename 的文件字段不应被当作文本 model 字段改写。
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	_ = writer.SetBoundary(boundary)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="model"; filename="model.txt"`)
	header.Set("Content-Type", "text/plain")
	part, _ := writer.CreatePart(header)
	_, _ = part.Write([]byte("not-the-model"))
	_ = writer.Close()

	cache, err := bodycache.New(io.NopCloser(bytes.NewReader(buf.Bytes())))
	if err != nil {
		t.Fatalf("bodycache.New: %v", err)
	}
	defer cache.Close()
	if _, err := probeMultipartModel(cache, boundary); err == nil {
		t.Fatalf("file-only model part should be rejected as missing model")
	}
	var out bytes.Buffer
	if err := writeMultipartWithModel(&out, cache, boundary, "provider"); err == nil {
		t.Fatalf("rewrite should fail when no text model field exists")
	}
}

func TestImageGenerationPassthroughAndUsage(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("gen")
	groupName := "group-" + suffix
	channelModelName := "img-upstream-" + suffix
	// 配置价格验证 usage 与费用统计: input 12 tokens * 1_000_000 / 1e6 + output 34 * 2_000_000 / 1e6 = 80。
	if err := op.LLMCreate(model.LLMInfo{
		Name:     strings.ToLower(channelModelName),
		LLMPrice: model.LLMPrice{Input: 1_000_000, Output: 2_000_000},
	}, context.Background()); err != nil {
		t.Fatalf("create test price: %v", err)
	}

	var upstreamHits atomic.Int32
	upstreamBody := []byte(`{"created":123,"data":[{"b64_json":"QUJDREVGRw=="}],"usage":{"input_tokens":12,"output_tokens":34,"total_tokens":46}}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("upstream method=%s", r.Method)
		}
		if r.URL.Path != "/v1/images/generations" {
			t.Errorf("upstream path=%s", r.URL.Path)
		}
		if r.URL.RawQuery != "foo=bar" {
			t.Errorf("upstream query=%s", r.URL.RawQuery)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer upstream-secret" {
			t.Errorf("upstream authorization=%q", got)
		}
		if got := r.Header.Get("X-Channel"); got != "client-abc" {
			t.Errorf("custom header placeholder=%q", got)
		}
		if got := r.Header.Get("X-Client-Only"); got != "kept" {
			t.Errorf("client header not forwarded: %q", got)
		}
		if got := r.Header.Get("X-Api-Key"); got != "" {
			t.Errorf("client api key leaked upstream: %q", got)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode upstream body: %v", err)
		}
		if payload["model"] != channelModelName {
			t.Errorf("upstream model=%v want %s", payload["model"], channelModelName)
		}
		if payload["quality"] != "hd" {
			t.Errorf("param override quality=%v want hd", payload["quality"])
		}
		if payload["prompt"] != "a cat" {
			t.Errorf("prompt=%v", payload["prompt"])
		}
		if _, exists := payload["stream"]; exists {
			t.Errorf("stream override must be ignored")
		}
		extra, _ := payload["extra"].(map[string]any)
		if extra == nil || extra["keep"] != "yes" {
			t.Errorf("extra field lost: %v", payload["extra"])
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream", "yes")
		w.Header().Set("Connection", "X-Remove-Me")
		w.Header().Set("X-Remove-Me", "secret")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(upstreamBody)
	}))
	defer upstream.Close()

	channelID, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIImage, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"quality":"hd","model":"evil","stream":true}`
		detail.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Channel", HeaderValue: "{client_header:X-Client}"}}
	})
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	apiKeyID := createTestAPIKey(t)
	engine := newImageTestEngine(apiKeyID, []string{groupName})
	server := httptest.NewServer(engine)
	defer server.Close()

	requestBody := fmt.Sprintf(`{"model":%q,"prompt":"a cat","n":1,"extra":{"keep":"yes"}}`, groupName)
	resp, err := http.NewRequest(http.MethodPost, server.URL+"/v1/images/generations?foo=bar", strings.NewReader(requestBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Set("Authorization", "Bearer client-secret")
	resp.Header.Set("X-Api-Key", "client-api-key")
	resp.Header.Set("X-Client", "client-abc")
	resp.Header.Set("X-Client-Only", "kept")
	httpResp, err := http.DefaultClient.Do(resp)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	responseBody, err := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if httpResp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", httpResp.StatusCode, string(responseBody))
	}
	if !bytes.Equal(responseBody, upstreamBody) {
		t.Fatalf("response body mismatch: %s", string(responseBody))
	}
	if httpResp.Header.Get("X-Upstream") != "yes" {
		t.Fatalf("upstream header not forwarded")
	}
	if httpResp.Header.Get("X-Remove-Me") != "" {
		t.Fatalf("header listed in Connection must be stripped")
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstream hits=%d want 1", upstreamHits.Load())
	}

	state := findFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess {
		t.Fatalf("state status=%s error=%s", state.Status, state.Error)
	}
	if state.Protocol != model.ProtocolOpenAIImage || state.TargetProtocol != model.ProtocolOpenAIImage {
		t.Fatalf("protocol=%d target=%d", state.Protocol, state.TargetProtocol)
	}
	if state.TargetModel != channelModelName {
		t.Fatalf("target model=%q want %q", state.TargetModel, channelModelName)
	}
	channel, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatalf("ChannelGet: %v", err)
	}
	if state.TargetChannelKey != channel.Name+" · default" {
		t.Fatalf("target channel key=%q want %q", state.TargetChannelKey, channel.Name+" · default")
	}
	if state.Usage.PromptTokens != 12 || state.Usage.CompletionTokens != 34 || state.Usage.TotalTokens != 46 {
		t.Fatalf("usage=%+v", state.Usage)
	}
	if diff := state.Cost - 80; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("cost=%v want 80", state.Cost)
	}
	if got := RequestBody(state.ID); got != fmt.Sprintf("<image request body omitted: %d bytes>", len(requestBody)) {
		t.Fatalf("request body log=%q", got)
	}
	if got := ResponseBody(state.ID); got != fmt.Sprintf("<image response %d bytes>", len(upstreamBody)) {
		t.Fatalf("response body log=%q", got)
	}
	if strings.Contains(ResponseBody(state.ID), "b64_json") || strings.Contains(RequestBody(state.ID), "a cat") {
		t.Fatalf("image logs must use compact placeholders")
	}
}

func TestImageEndpointsCustomPathsMultipartBinary(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("endpoints")
	groupName := "group-" + suffix
	channelModelName := "img-model-" + suffix
	boundary := "client-boundary-98765"
	binaryInput := patternPayload(128*1024+13, 3)
	binaryPNG := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff}, []byte(`"usage":{"input_tokens":999,"output_tokens":999,"total_tokens":1998}`)...)
	binaryWebP := append([]byte("RIFF\x00\x00\x00\x00WEBP\x00\xff"), patternPayload(4096, 11)...)

	var seenPaths atomic.Int32
	var parsedMu sync.Mutex
	var editParsed parsedMultipart
	var variationParsed parsedMultipart
	var editCustomHeader, editAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/custom/images/generations":
			seenPaths.Add(1)
			if r.Header.Get("Authorization") != "Bearer upstream-secret" {
				t.Errorf("generations auth=%q", r.Header.Get("Authorization"))
			}
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode generations body: %v", err)
			}
			if payload["model"] != channelModelName {
				t.Errorf("generations model=%v want %s", payload["model"], channelModelName)
			}
			if payload["prompt"] != "generate this" {
				t.Errorf("generations prompt=%v", payload["prompt"])
			}
			if r.URL.Query().Get("api-version") != "2025-01-01" {
				t.Errorf("generations query=%q", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"url":"http://example.invalid/image.png"}]}`))
		case "/custom/images/edits":
			seenPaths.Add(1)
			parsed := parseTestMultipart(t, r)
			parsedMu.Lock()
			editAuth = r.Header.Get("Authorization")
			editCustomHeader = r.Header.Get("X-Channel")
			editParsed = parsed
			parsedMu.Unlock()
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(binaryPNG)
		case "/custom/images/variations":
			seenPaths.Add(1)
			parsed := parseTestMultipart(t, r)
			parsedMu.Lock()
			variationParsed = parsed
			parsedMu.Unlock()
			w.Header().Set("Content-Type", "IMAGE/WEBP")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(binaryWebP)
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIImage, func(detail *model.ChannelDetail) {
		detail.OpenAIImageGenerationPath = "/custom/images/generations"
		detail.OpenAIImageEditPath = "/custom/images/edits"
		detail.OpenAIImageVariationPath = "/custom/images/variations"
		detail.ParamOverride = `{"quality":"hd"}`
		detail.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Channel", HeaderValue: "{client_header:X-Client}"}}
	})
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	// 1. generations JSON
	genBody := fmt.Sprintf(`{"model":%q,"prompt":"generate this"}`, groupName)
	genResp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/images/generations?api-version=2025-01-01", genBody, map[string]string{
		"Accept": "application/json",
	})
	if err != nil {
		t.Fatalf("generations request: %v", err)
	}
	genRaw, _ := io.ReadAll(genResp.Body)
	_ = genResp.Body.Close()
	if genResp.StatusCode != http.StatusOK || !strings.Contains(string(genRaw), "example.invalid/image.png") {
		t.Fatalf("generations status=%d body=%s", genResp.StatusCode, string(genRaw))
	}
	genState := findFinishedRequestState(t, groupName)
	if genState.Status != StatusSuccess || genState.TargetModel != channelModelName {
		t.Fatalf("generations state=%+v", genState)
	}
	if strings.Contains(ResponseBody(genState.ID), "example.invalid") {
		t.Fatalf("generations response body log must be placeholder")
	}

	// 2. edits multipart
	editBody := buildTestMultipartBody(t, boundary, [][2]string{
		{"model", groupName},
		{"prompt", "edit this image"},
		{"size", "512x512"},
	}, "image", "photo.png", "image/png", binaryInput)
	editReq, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/images/edits", bytes.NewReader(editBody))
	editReq.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	editReq.Header.Set("X-Client", "client-xyz")
	editReq.Header.Set("Authorization", "Bearer client-secret")
	editResp, err := http.DefaultClient.Do(editReq)
	if err != nil {
		t.Fatalf("edits request: %v", err)
	}
	editRaw, _ := io.ReadAll(editResp.Body)
	_ = editResp.Body.Close()
	if editResp.StatusCode != http.StatusOK {
		t.Fatalf("edits status=%d body=%s", editResp.StatusCode, string(editRaw))
	}
	if !bytes.Equal(editRaw, binaryPNG) || editResp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("edits binary response corrupted: ct=%q len=%d", editResp.Header.Get("Content-Type"), len(editRaw))
	}
	parsedMu.Lock()
	editSnapshot := editParsed
	editAuthSnapshot := editAuth
	editCustomHeaderSnapshot := editCustomHeader
	parsedMu.Unlock()
	if editSnapshot.boundary != boundary {
		t.Fatalf("upstream multipart boundary=%q want %q", editSnapshot.boundary, boundary)
	}
	if editSnapshot.fields["model"] != channelModelName {
		t.Fatalf("edits upstream model=%q want %q", editSnapshot.fields["model"], channelModelName)
	}
	if editSnapshot.fields["prompt"] != "edit this image" || editSnapshot.fields["size"] != "512x512" {
		t.Fatalf("edits fields changed: %+v", editSnapshot.fields)
	}
	if !bytes.Equal(editSnapshot.files["image"], binaryInput) || editSnapshot.fileTypes["image"] != "image/png" {
		t.Fatalf("edits upstream binary corrupted len=%d type=%q", len(editSnapshot.files["image"]), editSnapshot.fileTypes["image"])
	}
	if editAuthSnapshot != "Bearer upstream-secret" {
		t.Fatalf("edits auth=%q", editAuthSnapshot)
	}
	if editCustomHeaderSnapshot != "client-xyz" {
		t.Fatalf("edits custom header=%q", editCustomHeaderSnapshot)
	}
	editState := findFinishedRequestState(t, groupName)
	if editState.Status != StatusSuccess || editState.TargetModel != channelModelName {
		t.Fatalf("edits state=%+v", editState)
	}
	if editState.Usage.TotalTokens != 0 {
		t.Fatalf("binary image response must not be scanned for usage: %+v", editState.Usage)
	}
	if got := ResponseBody(editState.ID); got != fmt.Sprintf("<image response %d bytes>", len(binaryPNG)) {
		t.Fatalf("edits response log=%q", got)
	}
	if got := RequestBody(editState.ID); got != fmt.Sprintf("<image request body omitted: %d bytes>", len(editBody)) {
		t.Fatalf("edits request log=%q", got)
	}

	// 3. variations multipart
	varBody := buildTestMultipartBody(t, boundary, [][2]string{
		{"model", groupName},
		{"n", "2"},
	}, "image", "variant.webp", "image/webp", binaryInput)
	varReq, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/images/variations", bytes.NewReader(varBody))
	varReq.Header.Set("Content-Type", "Multipart/Form-Data; boundary=\""+boundary+"\"")
	varResp, err := http.DefaultClient.Do(varReq)
	if err != nil {
		t.Fatalf("variations request: %v", err)
	}
	varRaw, _ := io.ReadAll(varResp.Body)
	_ = varResp.Body.Close()
	if varResp.StatusCode != http.StatusOK {
		t.Fatalf("variations status=%d body=%s", varResp.StatusCode, string(varRaw))
	}
	if !bytes.Equal(varRaw, binaryWebP) || !strings.EqualFold(varResp.Header.Get("Content-Type"), "image/webp") {
		t.Fatalf("variations binary response corrupted ct=%q len=%d", varResp.Header.Get("Content-Type"), len(varRaw))
	}
	parsedMu.Lock()
	variationSnapshot := variationParsed
	parsedMu.Unlock()
	if variationSnapshot.boundary != boundary {
		t.Fatalf("variations boundary=%q want %q", variationSnapshot.boundary, boundary)
	}
	if variationSnapshot.fields["model"] != channelModelName || variationSnapshot.fields["n"] != "2" {
		t.Fatalf("variations fields=%+v", variationSnapshot.fields)
	}
	if !bytes.Equal(variationSnapshot.files["image"], binaryInput) {
		t.Fatalf("variations upstream binary corrupted")
	}
	if seenPaths.Load() != 3 {
		t.Fatalf("upstream paths seen=%d want 3", seenPaths.Load())
	}
}

func TestImageMultipartSkipsParamOverride(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("multipart-override")
	groupName := "group-" + suffix
	channelModelName := "img-model-" + suffix
	boundary := "override-boundary-1"
	binaryInput := patternPayload(64*1024+5, 7)

	var upstreamParsed parsedMultipart
	var parsedMu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parsed := parseTestMultipart(t, r)
		parsedMu.Lock()
		upstreamParsed = parsed
		parsedMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIImage, func(detail *model.ChannelDetail) {
		detail.ParamOverride = `{"quality":"hd"}`
	})
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	body := buildTestMultipartBody(t, boundary, [][2]string{
		{"model", groupName},
		{"prompt", "keep binary"},
	}, "image", "image.bin", "application/octet-stream", binaryInput)
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	parsedMu.Lock()
	snapshot := upstreamParsed
	parsedMu.Unlock()
	if snapshot.fields["model"] != channelModelName || snapshot.fields["prompt"] != "keep binary" {
		t.Fatalf("multipart fields=%+v", snapshot.fields)
	}
	if !bytes.Equal(snapshot.files["image"], binaryInput) {
		t.Fatalf("multipart binary corrupted")
	}
	if _, exists := snapshot.fields["quality"]; exists {
		t.Fatalf("JSON ParamOverride must not be injected into multipart body")
	}
}

func TestImageMultipartRetryRewindAcrossMembers(t *testing.T) {
	Clear()
	defer Clear()
	tmpDir := t.TempDir()
	t.Setenv("OCTOPUS_IMAGES_BODY_MAX_MB", "8")
	t.Setenv("OCTOPUS_IMAGES_BODY_MEMORY_THRESHOLD_MB", "1")
	t.Setenv("OCTOPUS_IMAGES_BODY_TMP_DIR", tmpDir)

	suffix := uniqueTestName("multipart-retry")
	groupName := "group-" + suffix
	modelA := "img-a-" + suffix
	modelB := "img-b-" + suffix
	boundary := "retry-boundary-777"
	binaryInput := patternPayload(1536*1024+31, 5)

	var hitsA, hitsB atomic.Int32
	var parsedMu sync.Mutex
	var parsedA, parsedB parsedMultipart
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		parsed := parseTestMultipart(t, r)
		parsedMu.Lock()
		parsedA = parsed
		parsedMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"try next"}`))
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		parsed := parseTestMultipart(t, r)
		parsedMu.Lock()
		parsedB = parsed
		parsedMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"QUJD"}]}`))
	}))
	defer upstreamB.Close()

	_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIImage, nil)
	_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIImage, nil)
	createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, func(cfg *model.GroupRelayConfig) {
		cfg.MemberMaxAttempts = 1
	})
	server := httptest.NewServer(newImageTestEngine(createTestAPIKey(t), nil))
	defer server.Close()

	body := buildTestMultipartBody(t, boundary, [][2]string{
		{"model", groupName},
		{"prompt", "retry after read"},
	}, "image", "large.png", "image/png", binaryInput)
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "QUJD") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(raw))
	}
	if hitsA.Load() != 1 || hitsB.Load() != 1 {
		t.Fatalf("hitsA=%d hitsB=%d", hitsA.Load(), hitsB.Load())
	}
	parsedMu.Lock()
	snapshotA, snapshotB := parsedA, parsedB
	parsedMu.Unlock()
	if snapshotA.fields["model"] != modelA || snapshotB.fields["model"] != modelB {
		t.Fatalf("upstream models A=%q B=%q want %q/%q", snapshotA.fields["model"], snapshotB.fields["model"], modelA, modelB)
	}
	if snapshotA.boundary != boundary || snapshotB.boundary != boundary {
		t.Fatalf("boundary lost across retry: A=%q B=%q want %q", snapshotA.boundary, snapshotB.boundary, boundary)
	}
	if !bytes.Equal(snapshotA.files["image"], binaryInput) || !bytes.Equal(snapshotB.files["image"], binaryInput) {
		t.Fatalf("binary payload corrupted across retry")
	}
	if entries, err := os.ReadDir(tmpDir); err != nil {
		t.Fatalf("read tmp dir: %v", err)
	} else if len(entries) != 0 {
		t.Fatalf("body cache temp files not cleaned up: %v", entries)
	}
}

func TestImageSSEStreamingAndUsageScan(t *testing.T) {
	Clear()
	defer Clear()
	suffix := uniqueTestName("sse")
	groupName := "group-" + suffix
	channelModelName := "img-model-" + suffix
	sseBody := "event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\",\"b64_json\":\"QUJD\"}\n\n" +
		"event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":7,\"total_tokens\":12}}\n\n"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "Text/Event-Stream; charset=utf-8")
		w.Header().Set("X-Stream", "yes")
		w.WriteHeader(http.StatusOK)
		// 把 usage 关键字拆到两次写入中, 验证扫描器跨块工作。
		split := strings.Index(sseBody, `"usage"`)
		split += 3
		_, _ = w.Write([]byte(sseBody[:split]))
		w.(http.Flusher).Flush()
		_, _ = w.Write([]byte(sseBody[split:]))
		w.(http.Flusher).Flush()
	}))
	defer upstream.Close()

	_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIImage, nil)
	createTestGroup(t, groupName, model.GroupModeManual, []int{grantID}, nil)
	apiKeyID := createTestAPIKey(t)
	server := httptest.NewServer(newImageTestEngine(apiKeyID, nil))
	defer server.Close()

	body := fmt.Sprintf(`{"model":%q,"prompt":"stream","stream":true}`, groupName)
	resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/images/generations", body, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(raw))
	}
	if string(raw) != sseBody {
		t.Fatalf("SSE body changed: %q", string(raw))
	}
	if resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("Cache-Control=%q", resp.Header.Get("Cache-Control"))
	}
	if resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("X-Accel-Buffering=%q", resp.Header.Get("X-Accel-Buffering"))
	}
	if resp.Header.Get("X-Stream") != "yes" {
		t.Fatalf("upstream SSE header missing")
	}
	state := findFinishedRequestState(t, groupName)
	if state.Status != StatusSuccess {
		t.Fatalf("state status=%s error=%s", state.Status, state.Error)
	}
	if state.Usage.PromptTokens != 5 || state.Usage.CompletionTokens != 7 || state.Usage.TotalTokens != 12 {
		t.Fatalf("SSE usage=%+v", state.Usage)
	}
	if got := ResponseBody(state.ID); got != fmt.Sprintf("<image response %d bytes>", len(sseBody)) {
		t.Fatalf("SSE response log=%q", got)
	}
}

func TestUsageScannerAndContentTypeGuards(t *testing.T) {
	scanner := newUsageScanner()
	// 空 usage 不应终止扫描, 后续真实 usage 仍应被解析; 同时允许冒号后的空白。
	scanner.Feed([]byte(`{"a":1,"usage": {}}`))
	if scanner.Usage() != nil {
		t.Fatalf("empty usage should not be stored")
	}
	payload := []byte(`{"data":"b64","usage" : {"input_tokens": 9, "output_tokens": 4, "total_tokens": 13}}`)
	for i := 0; i < len(payload); i += 7 {
		end := min(i+7, len(payload))
		scanner.Feed(payload[i:end])
	}
	usage := scanner.Usage()
	if usage == nil || usage.InputTokens != 9 || usage.OutputTokens != 4 || usage.TotalTokens != 13 {
		t.Fatalf("scanner usage=%+v", usage)
	}

	if shouldScanImageUsage("image/png") || shouldScanImageUsage("IMAGE/WEBP") || shouldScanImageUsage("application/octet-stream") {
		t.Fatalf("binary content types must never be scanned")
	}
	if !shouldScanImageUsage("application/json; charset=utf-8") || !shouldScanImageUsage("Text/Event-Stream") {
		t.Fatalf("json and sse content types should be scanned")
	}
	if !isEventStreamContentType("TEXT/EVENT-STREAM; charset=utf-8") || isEventStreamContentType("application/json") {
		t.Fatalf("event-stream content type detection failed")
	}

	headers := http.Header{}
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Content-Length", "123")
	headers.Set("Transfer-Encoding", "chunked")
	headers.Set("Connection", "keep-alive, X-Hop")
	headers.Set("Keep-Alive", "timeout=5")
	headers.Set("X-Hop", "drop")
	headers.Set("X-Custom", "keep")
	dst := http.Header{}
	copyImageResponseHeaders(dst, headers, true)
	for _, removed := range []string{"Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "X-Hop"} {
		if dst.Get(removed) != "" {
			t.Fatalf("header %s should be stripped: %v", removed, dst)
		}
	}
	if dst.Get("Content-Type") != "text/event-stream" || dst.Get("X-Custom") != "keep" {
		t.Fatalf("ordinary headers lost: %v", dst)
	}
	if dst.Get("Cache-Control") != "no-cache" || dst.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("streaming headers missing: %v", dst)
	}
}

func TestImageErrorMapping(t *testing.T) {
	Clear()
	defer Clear()
	apiKeyID := createTestAPIKey(t)
	engine := newImageTestEngine(apiKeyID, nil)
	server := httptest.NewServer(engine)
	defer server.Close()

	postJSON := func(t *testing.T, path, body string) (int, map[string]any) {
		t.Helper()
		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+path, body, nil)
		if err != nil {
			t.Fatalf("request %s: %v", path, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var parsed map[string]any
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("decode error response %q: %v", string(raw), err)
		}
		return resp.StatusCode, parsed
	}

	if status, body := postJSON(t, "/v1/images/generations", `{bad`); status != http.StatusBadRequest {
		t.Fatalf("malformed json status=%d body=%v", status, body)
	}
	if status, body := postJSON(t, "/v1/images/generations", `{"prompt":"no model"}`); status != http.StatusBadRequest {
		t.Fatalf("missing model status=%d body=%v", status, body)
	}
	if status, body := postJSON(t, "/v1/images/generations", `[]`); status != http.StatusBadRequest {
		t.Fatalf("non-object json status=%d body=%v", status, body)
	}
	if status, body := postJSON(t, "/v1/images/generations", `{"model":123}`); status != http.StatusBadRequest {
		t.Fatalf("non-string model status=%d body=%v", status, body)
	}
	if status, body := postJSON(t, "/v1/images/generations", `{"model":"missing-group"}`); status != http.StatusNotFound {
		t.Fatalf("unknown group status=%d body=%v", status, body)
	}

	// supported_models 不含请求模型时返回 400。
	rejectEngine := newImageTestEngine(apiKeyID, []string{"only-other-model"})
	rejectServer := httptest.NewServer(rejectEngine)
	defer rejectServer.Close()
	resp, err := doJSONRequestForTest(http.MethodPost, rejectServer.URL+"/v1/images/generations", `{"model":"blocked-group","prompt":"x"}`, nil)
	if err != nil {
		t.Fatalf("supported_models request: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "model not supported by this api key") {
		t.Fatalf("supported_models status=%d body=%s", resp.StatusCode, string(raw))
	}

	// multipart 错误映射。
	postRaw := func(t *testing.T, path, contentType string, body []byte) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("raw request: %v", err)
		}
		defer resp.Body.Close()
		rawResp, _ := io.ReadAll(resp.Body)
		var parsed map[string]any
		if err := json.Unmarshal(rawResp, &parsed); err != nil {
			t.Fatalf("decode raw error %q: %v", string(rawResp), err)
		}
		return resp.StatusCode, parsed
	}
	if status, _ := postRaw(t, "/v1/images/edits", "application/json", []byte(`{}`)); status != http.StatusBadRequest {
		t.Fatalf("non-multipart status=%d", status)
	}
	if status, _ := postRaw(t, "/v1/images/edits", "multipart/form-data", []byte("x")); status != http.StatusBadRequest {
		t.Fatalf("missing boundary status=%d", status)
	}
	noModelBody := buildTestMultipartBody(t, "b-no-model", [][2]string{{"prompt", "hi"}}, "image", "a.png", "image/png", []byte("data"))
	if status, _ := postRaw(t, "/v1/images/edits", "multipart/form-data; boundary=b-no-model", noModelBody); status != http.StatusBadRequest {
		t.Fatalf("missing multipart model status=%d", status)
	}
	if status, _ := postRaw(t, "/v1/images/edits", "multipart/form-data; boundary=cut", []byte("--cut\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\ngroup")); status != http.StatusBadRequest {
		t.Fatalf("truncated multipart status=%d", status)
	}

	// multipart 超过 BodyCache 上限返回 413。
	t.Run("multipart too large", func(t *testing.T) {
		t.Setenv("OCTOPUS_IMAGES_BODY_MAX_MB", "1")
		t.Setenv("OCTOPUS_IMAGES_BODY_MEMORY_THRESHOLD_MB", "1")
		t.Setenv("OCTOPUS_IMAGES_BODY_TMP_DIR", t.TempDir())
		big := buildTestMultipartBody(t, "b-big", [][2]string{{"model", "whatever"}}, "image", "big.bin", "application/octet-stream", patternPayload(1024*1024, 1))
		status, _ := postRaw(t, "/v1/images/edits", "multipart/form-data; boundary=b-big", big)
		if status != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized multipart status=%d want 413", status)
		}
	})

	// generations 超过上限返回 413: Content-Length 快速路径与限长读取函数分别验证。
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = imageGenerationMaxBytes + 1
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized generation status=%d want 413", rec.Code)
	}
	if _, apiErr := readImageBodyLimited(strings.NewReader(strings.Repeat("a", 11)), 10); apiErr == nil || apiErr.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("readImageBodyLimited limit: %+v", apiErr)
	}

	// 分组存在但成员未开启图片协议 -> 503 no available channel。
	t.Run("no available channel", func(t *testing.T) {
		suffix := uniqueTestName("no-image-protocol")
		groupName := "group-" + suffix
		channelModelName := "chat-only-" + suffix
		_, grantID := createTestChannel(t, channelModelName, model.ProtocolOpenAIChatCompletion, nil)
		createTestGroup(t, groupName, model.GroupModeFailover, []int{grantID}, nil)
		status, body := postJSON(t, "/v1/images/generations", fmt.Sprintf(`{"model":%q,"prompt":"x"}`, groupName))
		if status != http.StatusServiceUnavailable {
			t.Fatalf("no image protocol status=%d body=%v", status, body)
		}
	})

	// 单成员上游 500 -> 502 all upstream attempts failed, 只尝试一轮(冷却后无可用成员)。
	t.Run("all upstream attempts failed", func(t *testing.T) {
		suffix := uniqueTestName("all-fail")
		groupName := "group-" + suffix
		channelModelName := "img-" + suffix
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		}))
		defer upstream.Close()
		_, grantID := createTestChannelForServer(t, upstream, channelModelName, model.ProtocolOpenAIImage, nil)
		createTestGroup(t, groupName, model.GroupModeFailover, []int{grantID}, func(cfg *model.GroupRelayConfig) {
			cfg.MemberMaxAttempts = 1
		})
		status, body := postJSON(t, "/v1/images/generations", fmt.Sprintf(`{"model":%q,"prompt":"x"}`, groupName))
		if status != http.StatusBadGateway {
			t.Fatalf("all failed status=%d body=%v", status, body)
		}
		if hits.Load() != 1 {
			t.Fatalf("upstream hits=%d want 1", hits.Load())
		}
		state := findFinishedRequestState(t, groupName)
		if state.Status != StatusFailed || !strings.Contains(state.Error, "upstream responded 500") {
			t.Fatalf("failed state=%+v", state)
		}
	})

	// 上游确定性 400 不重试, 原样透传状态与正文。
	t.Run("deterministic upstream 400 forwarded", func(t *testing.T) {
		suffix := uniqueTestName("client400")
		groupName := "group-" + suffix
		modelA := "img-a-" + suffix
		modelB := "img-b-" + suffix
		var hitsA, hitsB atomic.Int32
		upstream400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitsA.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"bad prompt"}}`))
		}))
		defer upstream400.Close()
		upstream200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitsB.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
		}))
		defer upstream200.Close()
		_, grantA := createTestChannelForServer(t, upstream400, modelA, model.ProtocolOpenAIImage, nil)
		_, grantB := createTestChannelForServer(t, upstream200, modelB, model.ProtocolOpenAIImage, nil)
		createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, nil)

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/images/generations", fmt.Sprintf(`{"model":%q,"prompt":"x"}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		rawResp, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || string(rawResp) != `{"error":{"message":"bad prompt"}}` {
			t.Fatalf("deterministic 400 status=%d body=%s", resp.StatusCode, string(rawResp))
		}
		if hitsA.Load() != 1 || hitsB.Load() != 0 {
			t.Fatalf("deterministic 400 should not fail over: hitsA=%d hitsB=%d", hitsA.Load(), hitsB.Load())
		}
		state := findFinishedRequestState(t, groupName)
		if state.Status != StatusFailed || ResponseBody(state.ID) != fmt.Sprintf("<image response %d bytes>", len(rawResp)) {
			t.Fatalf("deterministic 400 state=%+v body=%q", state, ResponseBody(state.ID))
		}
	})

	// 5xx 故障转移到下一个可用成员成功。
	t.Run("failover 5xx to next member", func(t *testing.T) {
		suffix := uniqueTestName("failover")
		groupName := "group-" + suffix
		modelA := "img-a-" + suffix
		modelB := "img-b-" + suffix
		var hitsA, hitsB atomic.Int32
		upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitsA.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bad gateway"))
		}))
		defer upstreamA.Close()
		binaryOut := append([]byte{0x00, 0xff, 0x10}, []byte("ok-binary-output")...)
		upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hitsB.Add(1)
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(binaryOut)
		}))
		defer upstreamB.Close()
		_, grantA := createTestChannelForServer(t, upstreamA, modelA, model.ProtocolOpenAIImage, nil)
		_, grantB := createTestChannelForServer(t, upstreamB, modelB, model.ProtocolOpenAIImage, nil)
		createTestGroup(t, groupName, model.GroupModeFailover, []int{grantA, grantB}, nil)

		resp, err := doJSONRequestForTest(http.MethodPost, server.URL+"/v1/images/generations", fmt.Sprintf(`{"model":%q,"prompt":"x"}`, groupName), nil)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		rawResp, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Equal(rawResp, binaryOut) {
			t.Fatalf("failover status=%d body=%q", resp.StatusCode, string(rawResp))
		}
		if hitsA.Load() != 1 || hitsB.Load() != 1 {
			t.Fatalf("failover hitsA=%d hitsB=%d", hitsA.Load(), hitsB.Load())
		}
		state := findFinishedRequestState(t, groupName)
		if state.Status != StatusSuccess || state.TargetModel != modelB || state.Usage.TotalTokens != 0 {
			t.Fatalf("failover state=%+v", state)
		}
	})
}

func doJSONRequestForTest(method, target, body string, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	return http.DefaultClient.Do(req)
}
