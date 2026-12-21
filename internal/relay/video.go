package relay

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/looplj/axonhub/llm"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 视频内容跨协议保留层:
// axonhub 的转换器不会完整保留视频片段: Responses 入站只识别文本/图片/文件, Responses 出站不输出
// video_url, Anthropic 出站只支持 text/image_url, 混合消息中的视频片段会被直接跳过。
// 为保证视频内容在 Chat Completions / Responses / Anthropic 任意跨协议组合中都不被静默丢弃:
//   - 转换前把入站请求正文中的每个视频片段原位替换为随机文本占位符, 让管线正常完成消息/工具/参数转换;
//   - 出站转换完成后、应用渠道参数覆盖与记录实际请求之前, 按目标上游协议把占位符恢复成对应的视频片段;
//   - 同协议透传不经过该层, 原始正文保持原样。
// 入站解析失败或目标协议无法编码时返回清晰错误, 绝不把占位符泄漏给上游。

// requestContainsVideo 判断客户端请求是否携带视频内容片段, 仅供测试与诊断使用。
func requestContainsVideo(format llm.APIFormat, body []byte) bool {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return false
	}
	return len(collectVideoOccurrences(format, root)) > 0
}

// videoInputError 表示客户端入站视频片段本身 malformed 或不受支持, 属于请求级错误。
type videoInputError struct {
	err error
}

func (e *videoInputError) Error() string {
	if e == nil || e.err == nil {
		return "invalid video content"
	}
	return e.err.Error()
}

func (e *videoInputError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// videoRestoreError 表示目标协议无法编码或恢复视频占位符, 不会把占位符泄漏给上游。
type videoRestoreError struct {
	err error
}

func (e *videoRestoreError) Error() string {
	if e == nil || e.err == nil {
		return "unable to convert video content"
	}
	return e.err.Error()
}

func (e *videoRestoreError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// videoDescriptor 是跨协议传递的规范化视频描述。
// 基64来源统一规范成 data URL, 便于 Chat/Responses 直接使用并与 Anthropic 互转。
type videoDescriptor struct {
	marker       string          // 本次转换中该视频片段的唯一文本占位符。
	url          string          // http(s) URL 或 data URL。
	mediaType    string          // 已知的 MIME 类型, 可为空。
	detail       string          // 可选的 detail 提示。
	cacheControl json.RawMessage // 可选的 Anthropic cache_control, 跨协议到 Anthropic 时保留。
}

// videoConversionContext 保存一次跨协议转换请求内全部视频描述与占位符映射。
type videoConversionContext struct {
	markers     map[string]int    // 占位符文本 -> 描述下标。
	descriptors []videoDescriptor // 按消息内出现顺序保存的视频描述。
	restored    map[string]bool   // 已成功恢复的占位符集合。
}

// videoOccurrence 表示原始入站正文中的一个视频片段位置。
type videoOccurrence struct {
	path              string // 片段在原始 JSON 中的 sjson 路径。
	part              gjson.Result
	topLevelResponses bool // Responses 顶层 input 项, 需要保持消息结构。
}

// looksLikeVideoPart 判断一个内容片段是否为视频类片段。
// 仅用于已限定在消息/输入内容数组内扫描, 不会匹配工具 schema 里的同名属性。
func looksLikeVideoPart(part gjson.Result) bool {
	if !part.IsObject() {
		return false
	}
	partType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
	switch partType {
	case "video_url", "input_video", "video", "video_url_delta":
		return true
	}
	return part.Get("video_url").Exists()
}

// collectVideoOccurrences 按入站协议收集所有视频片段及其路径, 保持原有顺序/角色/消息结构。
func collectVideoOccurrences(format llm.APIFormat, root gjson.Result) []videoOccurrence {
	var out []videoOccurrence
	switch format {
	case llm.APIFormatOpenAIResponse:
		collectResponsesVideo(root.Get("input"), "input", true, &out)
	case llm.APIFormatAnthropicMessage:
		collectAnthropicMessages(root.Get("messages"), &out)
	default:
		collectChatMessages(root.Get("messages"), &out)
	}
	return out
}

// collectChatMessages 扫描 Chat 请求 messages[].content[] 中的视频片段。
func collectChatMessages(messages gjson.Result, out *[]videoOccurrence) {
	if !messages.IsArray() {
		return
	}
	for i, message := range messages.Array() {
		if !message.IsObject() {
			continue
		}
		content := message.Get("content")
		if content.IsArray() {
			collectVideoContentArray(content, fmt.Sprintf("messages.%d.content", i), out)
		} else if content.IsObject() && content.Get("items").IsArray() {
			collectVideoContentArray(content.Get("items"), fmt.Sprintf("messages.%d.content.items", i), out)
		}
	}
}

// collectAnthropicMessages 扫描 Anthropic Messages 的 content blocks, 包含 tool_result 内嵌内容。
func collectAnthropicMessages(messages gjson.Result, out *[]videoOccurrence) {
	if !messages.IsArray() {
		return
	}
	for i, message := range messages.Array() {
		if !message.IsObject() {
			continue
		}
		content := message.Get("content")
		if content.IsArray() {
			collectAnthropicBlocks(content, fmt.Sprintf("messages.%d.content", i), out)
		} else if content.IsObject() && content.Get("items").IsArray() {
			collectAnthropicBlocks(content.Get("items"), fmt.Sprintf("messages.%d.content.items", i), out)
		}
	}
}

func collectAnthropicBlocks(blocks gjson.Result, base string, out *[]videoOccurrence) {
	if !blocks.IsArray() {
		return
	}
	for i, block := range blocks.Array() {
		path := fmt.Sprintf("%s.%d", base, i)
		if !block.IsObject() {
			continue
		}
		if looksLikeVideoPart(block) {
			*out = append(*out, videoOccurrence{path: path, part: block})
			continue
		}
		if strings.EqualFold(block.Get("type").String(), "tool_result") {
			content := block.Get("content")
			if content.IsArray() {
				collectAnthropicBlocks(content, path+".content", out)
			} else if content.IsObject() && content.Get("items").IsArray() {
				collectAnthropicBlocks(content.Get("items"), path+".content.items", out)
			}
		}
	}
}

// collectVideoContentArray 扫描通用内容数组中的视频片段。
func collectVideoContentArray(parts gjson.Result, base string, out *[]videoOccurrence) {
	if !parts.IsArray() {
		return
	}
	for i, part := range parts.Array() {
		if looksLikeVideoPart(part) {
			*out = append(*out, videoOccurrence{path: fmt.Sprintf("%s.%d", base, i), part: part})
		}
	}
}

// collectResponsesVideo 扫描 Responses 的 input 顶层数组/对象及嵌套 message content 数组。
func collectResponsesVideo(input gjson.Result, base string, topLevel bool, out *[]videoOccurrence) {
	if !input.Exists() {
		return
	}
	if input.IsArray() {
		for i, item := range input.Array() {
			collectResponsesItem(item, fmt.Sprintf("%s.%d", base, i), true, out)
		}
		return
	}
	if input.IsObject() {
		collectResponsesItem(input, base, topLevel, out)
	}
}

func collectResponsesItem(item gjson.Result, path string, topLevel bool, out *[]videoOccurrence) {
	if !item.IsObject() {
		return
	}
	if topLevel && looksLikeVideoPart(item) {
		*out = append(*out, videoOccurrence{path: path, part: item, topLevelResponses: true})
		return
	}
	content := item.Get("content")
	if content.IsArray() {
		collectVideoContentArray(content, path+".content", out)
	} else if content.IsObject() && content.Get("items").IsArray() {
		collectVideoContentArray(content.Get("items"), path+".content.items", out)
	}
	output := item.Get("output")
	if output.IsArray() {
		collectVideoContentArray(output, path+".output", out)
	} else if output.IsObject() && output.Get("items").IsArray() {
		collectVideoContentArray(output.Get("items"), path+".output.items", out)
	}
}

// placeholderTextPart 是入站协议内合法的文本占位片段形状。
type placeholderTextPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// responsesPlaceholderMessage 把 Responses 顶层 input 视频项包成用户消息, 避免转换后丢失角色。
type responsesPlaceholderMessage struct {
	Type    string                `json:"type"`
	Role    string                `json:"role"`
	Content []placeholderTextPart `json:"content"`
}

// randomVideoToken 生成每次转换随机的占位符标记前缀。
func randomVideoToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// prepareVideoConversion 解析入站正文中的视频片段并替换为文本占位符, 返回转换上下文与改写后的正文。
// 不含视频时返回 nil 上下文与原正文, 调用方无需克隆或修改请求。
func prepareVideoConversion(format llm.APIFormat, body []byte) (*videoConversionContext, []byte, error) {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return nil, body, nil
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return nil, body, nil
	}
	occurrences := collectVideoOccurrences(format, root)
	if len(occurrences) == 0 {
		return nil, body, nil
	}

	var token string
	for attempt := 0; attempt < 4; attempt++ {
		candidate, err := randomVideoToken()
		if err != nil {
			return nil, nil, fmt.Errorf("generate video placeholder marker: %w", err)
		}
		token = candidate
		if !bytes.Contains(body, []byte("__OCTO_VIDEO_"+token+"_")) {
			break
		}
	}

	ctx := &videoConversionContext{
		markers:  make(map[string]int, len(occurrences)),
		restored: make(map[string]bool, len(occurrences)),
	}
	out := body
	for _, occurrence := range occurrences {
		desc, ok, err := parseVideoPart(occurrence.part)
		if err != nil {
			return nil, nil, &videoInputError{err: fmt.Errorf("invalid video content in %s request: %w", apiFormatLabel(format), err)}
		}
		if !ok {
			continue
		}
		idx := len(ctx.descriptors)
		marker := fmt.Sprintf("__OCTO_VIDEO_%s_%d__", token, idx)
		desc.marker = marker
		ctx.descriptors = append(ctx.descriptors, desc)
		ctx.markers[marker] = idx

		placeholder, err := videoPlaceholderJSON(format, marker, occurrence.topLevelResponses, occurrence.part.Get("role").String())
		if err != nil {
			return nil, nil, err
		}
		next, err := sjson.SetRawBytes(out, occurrence.path, placeholder)
		if err != nil {
			return nil, nil, fmt.Errorf("replace video content with placeholder: %w", err)
		}
		out = next
	}
	if len(ctx.descriptors) == 0 {
		return nil, body, nil
	}
	return ctx, out, nil
}

// videoPlaceholderJSON 构造入站协议合法的文本占位片段。
func videoPlaceholderJSON(format llm.APIFormat, marker string, topLevelResponses bool, role string) ([]byte, error) {
	if format == llm.APIFormatOpenAIResponse {
		part := placeholderTextPart{Type: "input_text", Text: marker}
		if topLevelResponses {
			role = strings.TrimSpace(role)
			if role == "" {
				role = "user"
			}
			return json.Marshal(responsesPlaceholderMessage{Type: "message", Role: role, Content: []placeholderTextPart{part}})
		}
		return json.Marshal(part)
	}
	return json.Marshal(placeholderTextPart{Type: "text", Text: marker})
}

// parseVideoPart 把各协议变体中的视频片段解析为统一描述。
func parseVideoPart(part gjson.Result) (videoDescriptor, bool, error) {
	if !looksLikeVideoPart(part) {
		return videoDescriptor{}, false, nil
	}
	partType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
	videoType := partType == "video_url" || partType == "input_video" || partType == "video" || partType == "video_url_delta"
	source := part.Get("source")
	videoURL := part.Get("video_url")

	var desc videoDescriptor
	switch {
	case source.Exists() && source.IsObject():
		parsed, err := parseVideoSource(source)
		if err != nil {
			return videoDescriptor{}, true, err
		}
		desc = parsed
	case videoURL.Exists():
		parsed, err := parseVideoURLField(videoURL)
		if err != nil {
			return videoDescriptor{}, true, err
		}
		desc = parsed
	case videoType && part.Get("url").Exists():
		rawURL := strings.TrimSpace(part.Get("url").String())
		if rawURL == "" {
			return videoDescriptor{}, true, errors.New("video url is empty")
		}
		desc = videoDescriptor{url: rawURL}
	case videoType && part.Get("data").Exists():
		data := strings.TrimSpace(part.Get("data").String())
		if data == "" {
			return videoDescriptor{}, true, errors.New("video base64 data is empty")
		}
		mediaType := firstNonEmptyString(part.Get("media_type").String(), part.Get("mime_type").String())
		if mediaType == "" {
			mediaType = "video/mp4"
		}
		if err := validateVideoBase64(data); err != nil {
			return videoDescriptor{}, true, fmt.Errorf("invalid video base64 data: %w", err)
		}
		desc = videoDescriptor{url: buildVideoDataURL(mediaType, data), mediaType: mediaType}
	default:
		return videoDescriptor{}, true, fmt.Errorf("video content part type %q is missing video_url, source, url or data", partType)
	}

	if desc.mediaType == "" {
		desc.mediaType = strings.TrimSpace(firstNonEmptyString(part.Get("mime_type").String(), part.Get("media_type").String()))
	} else {
		desc.mediaType = strings.TrimSpace(desc.mediaType)
	}
	if desc.detail == "" {
		desc.detail = strings.TrimSpace(part.Get("detail").String())
	}
	if cc := part.Get("cache_control"); cc.Exists() && cc.Type == gjson.JSON && cc.Raw != "null" {
		desc.cacheControl = json.RawMessage(cc.Raw)
	}
	if err := finalizeVideoDescriptor(&desc); err != nil {
		return videoDescriptor{}, true, err
	}
	return desc, true, nil
}

// parseVideoSource 解析 Anthropic 风格或通用 source 对象 (url/base64)。
func parseVideoSource(source gjson.Result) (videoDescriptor, error) {
	sourceType := strings.ToLower(strings.TrimSpace(source.Get("type").String()))
	mediaType := strings.TrimSpace(firstNonEmptyString(source.Get("media_type").String(), source.Get("mime_type").String()))
	switch sourceType {
	case "url":
		url := strings.TrimSpace(source.Get("url").String())
		if url == "" {
			return videoDescriptor{}, errors.New("video source url is required")
		}
		return videoDescriptor{url: url, mediaType: mediaType}, nil
	case "base64":
		data := strings.TrimSpace(source.Get("data").String())
		if data == "" {
			return videoDescriptor{}, errors.New("video base64 data is required")
		}
		if mediaType == "" {
			mediaType = "video/mp4"
		}
		if err := validateVideoBase64(data); err != nil {
			return videoDescriptor{}, fmt.Errorf("invalid video base64 data: %w", err)
		}
		return videoDescriptor{url: buildVideoDataURL(mediaType, data), mediaType: mediaType}, nil
	case "":
		if url := strings.TrimSpace(source.Get("url").String()); url != "" {
			return videoDescriptor{url: url, mediaType: mediaType}, nil
		}
		if data := strings.TrimSpace(source.Get("data").String()); data != "" {
			if mediaType == "" {
				mediaType = "video/mp4"
			}
			if err := validateVideoBase64(data); err != nil {
				return videoDescriptor{}, fmt.Errorf("invalid video base64 data: %w", err)
			}
			return videoDescriptor{url: buildVideoDataURL(mediaType, data), mediaType: mediaType}, nil
		}
		return videoDescriptor{}, errors.New("video source is missing url or data")
	default:
		return videoDescriptor{}, fmt.Errorf("unsupported video source type %q", sourceType)
	}
}

// parseVideoURLField 解析 video_url 字段的字符串或对象变体。
func parseVideoURLField(videoURL gjson.Result) (videoDescriptor, error) {
	switch videoURL.Type {
	case gjson.String:
		url := strings.TrimSpace(videoURL.String())
		if url == "" {
			return videoDescriptor{}, errors.New("video_url is empty")
		}
		return videoDescriptor{url: url}, nil
	case gjson.JSON:
		if !videoURL.IsObject() {
			return videoDescriptor{}, errors.New("video_url must be a string or object")
		}
		url := strings.TrimSpace(videoURL.Get("url").String())
		mediaType := strings.TrimSpace(firstNonEmptyString(videoURL.Get("mime_type").String(), videoURL.Get("media_type").String()))
		detail := strings.TrimSpace(videoURL.Get("detail").String())
		if url == "" {
			data := strings.TrimSpace(videoURL.Get("data").String())
			if data == "" {
				return videoDescriptor{}, errors.New("video_url object is missing url")
			}
			if mediaType == "" {
				mediaType = "video/mp4"
			}
			if err := validateVideoBase64(data); err != nil {
				return videoDescriptor{}, fmt.Errorf("invalid video base64 data: %w", err)
			}
			return videoDescriptor{url: buildVideoDataURL(mediaType, data), mediaType: mediaType, detail: detail}, nil
		}
		lower := strings.ToLower(url)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "data:") && mediaType != "" {
			if err := validateVideoBase64(url); err == nil {
				url = buildVideoDataURL(mediaType, url)
			}
		}
		return videoDescriptor{url: url, mediaType: mediaType, detail: detail}, nil
	default:
		return videoDescriptor{}, errors.New("video_url must be a string or object")
	}
}

// finalizeVideoDescriptor 校验并规范化视频 URL/data URL。
func finalizeVideoDescriptor(desc *videoDescriptor) error {
	desc.url = strings.TrimSpace(desc.url)
	if desc.url == "" {
		return errors.New("video url or data is required")
	}
	lower := strings.ToLower(desc.url)
	if strings.HasPrefix(lower, "data:") {
		mediaType, isBase64, data, err := parseVideoDataURL(desc.url)
		if err != nil {
			return fmt.Errorf("invalid video data URL: %w", err)
		}
		if !isBase64 {
			return errors.New("video data URL must be base64 encoded")
		}
		if err := validateVideoBase64(data); err != nil {
			return fmt.Errorf("invalid video data URL payload: %w", err)
		}
		if desc.mediaType == "" {
			desc.mediaType = mediaType
		}
	} else if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		// 部分 OpenAI 兼容上游直接把原始 base64 放在 video_url 中; 有明确类型或足够长的 base64 负载时
		// 规范成 data URL, 便于跨协议恢复并保留默认媒体类型。
		if desc.mediaType != "" {
			if err := validateVideoBase64(desc.url); err == nil {
				desc.url = buildVideoDataURL(desc.mediaType, desc.url)
			}
		} else if len(desc.url) >= 16 && isVideoBase64Alphabet(desc.url) {
			if err := validateVideoBase64(desc.url); err == nil {
				desc.mediaType = "video/mp4"
				desc.url = buildVideoDataURL(desc.mediaType, desc.url)
			}
		}
	}
	desc.mediaType = strings.TrimSpace(desc.mediaType)
	desc.detail = strings.TrimSpace(desc.detail)
	return nil
}

// isVideoBase64Alphabet 判断字符串是否只包含标准 base64 字符。
func isVideoBase64Alphabet(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' {
			continue
		}
		return false
	}
	return true
}

// parseVideoDataURL 解析 data URL, 返回媒体类型, 是否 base64 与负载。
func parseVideoDataURL(raw string) (mediaType string, isBase64 bool, data string, err error) {
	if !strings.HasPrefix(strings.ToLower(raw), "data:") {
		return "", false, "", errors.New("missing data: prefix")
	}
	rest := raw[len("data:"):]
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return "", false, "", errors.New("missing comma separator")
	}
	meta := rest[:comma]
	data = rest[comma+1:]
	if data == "" {
		return "", false, "", errors.New("payload is empty")
	}
	for i, token := range strings.Split(meta, ";") {
		token = strings.TrimSpace(token)
		if strings.EqualFold(token, "base64") {
			isBase64 = true
			continue
		}
		if i == 0 && token != "" && mediaType == "" {
			mediaType = token
		}
	}
	return mediaType, isBase64, data, nil
}

func buildVideoDataURL(mediaType, data string) string {
	mediaType = strings.TrimSpace(mediaType)
	if mediaType == "" {
		mediaType = "video/mp4"
	}
	return "data:" + mediaType + ";base64," + data
}

// validateVideoBase64 校验 base64 负载是否可解码, 允许标准与无填充两种写法。
func validateVideoBase64(data string) error {
	data = strings.TrimSpace(data)
	if data == "" {
		return errors.New("base64 data is empty")
	}
	var lastErr error
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if _, err := io.Copy(io.Discard, base64.NewDecoder(encoding, strings.NewReader(data))); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func apiFormatLabel(format llm.APIFormat) string {
	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		return "OpenAI Chat"
	case llm.APIFormatOpenAIResponse:
		return "OpenAI Responses"
	case llm.APIFormatAnthropicMessage:
		return "Anthropic Messages"
	default:
		return fmt.Sprintf("protocol(%s)", format.String())
	}
}

// ---- 转换后占位符恢复 ----

// restoreVideoPlaceholders 在转换后的出站请求正文中恢复视频片段, 并校验无占位符残留/丢失。
func restoreVideoPlaceholders(format llm.APIFormat, body []byte, vc *videoConversionContext) ([]byte, error) {
	if vc == nil || len(vc.descriptors) == 0 {
		return body, nil
	}
	var err error
	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		body, err = vc.restoreChat(body)
	case llm.APIFormatOpenAIResponse:
		body, err = vc.restoreResponses(body)
	case llm.APIFormatAnthropicMessage:
		body, err = vc.restoreAnthropic(body)
	default:
		err = fmt.Errorf("unsupported target protocol")
	}
	if err != nil {
		return nil, &videoRestoreError{err: fmt.Errorf("unable to convert video content for %s upstream: %w", apiFormatLabel(format), err)}
	}
	for _, desc := range vc.descriptors {
		if !vc.restored[desc.marker] {
			return nil, &videoRestoreError{err: fmt.Errorf("unable to convert video content for %s upstream: video content was dropped during conversion", apiFormatLabel(format))}
		}
		if bytes.Contains(body, []byte(desc.marker)) {
			return nil, &videoRestoreError{err: fmt.Errorf("unable to convert video content for %s upstream: video placeholder remains in converted request", apiFormatLabel(format))}
		}
	}
	return body, nil
}

// videoTextSegment 是文本被占位符切分后的一个片段: text 与 desc 二选一。
type videoTextSegment struct {
	text string
	desc *videoDescriptor
}

func (vc *videoConversionContext) containsMarker(s string) bool {
	for marker := range vc.markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// splitText 把文本中的占位符按出现顺序切分成普通文本与视频描述片段。
func (vc *videoConversionContext) splitText(s string) []videoTextSegment {
	if !vc.containsMarker(s) {
		return []videoTextSegment{{text: s}}
	}
	var segments []videoTextSegment
	rest := s
	for len(rest) > 0 {
		bestIndex := -1
		bestMarker := ""
		for marker := range vc.markers {
			idx := strings.Index(rest, marker)
			if idx < 0 {
				continue
			}
			if bestIndex < 0 || idx < bestIndex || (idx == bestIndex && len(marker) > len(bestMarker)) {
				bestIndex = idx
				bestMarker = marker
			}
		}
		if bestIndex < 0 {
			segments = append(segments, videoTextSegment{text: rest})
			break
		}
		if bestIndex > 0 {
			segments = append(segments, videoTextSegment{text: rest[:bestIndex]})
		}
		desc := vc.descriptors[vc.markers[bestMarker]]
		segments = append(segments, videoTextSegment{desc: &desc})
		rest = rest[bestIndex+len(bestMarker):]
	}
	return segments
}

// 目标协议的视频片段形状。
type chatVideoURLPayload struct {
	URL      string `json:"url"`
	MimeType string `json:"mime_type,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

type chatVideoPartPayload struct {
	Type     string              `json:"type"`
	VideoURL chatVideoURLPayload `json:"video_url"`
}

type responsesVideoPartPayload struct {
	Type     string `json:"type"`
	VideoURL string `json:"video_url"`
	MimeType string `json:"mime_type,omitempty"`
}

type anthropicVideoSourcePayload struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicVideoBlockPayload struct {
	Type         string                      `json:"type"`
	Source       anthropicVideoSourcePayload `json:"source"`
	CacheControl json.RawMessage             `json:"cache_control,omitempty"`
}

// buildVideoPart 按目标上游协议构造视频片段并标记该占位符已恢复。
func (vc *videoConversionContext) buildVideoPart(target llm.APIFormat, desc videoDescriptor) ([]byte, error) {
	if vc.restored == nil {
		vc.restored = make(map[string]bool)
	}
	var raw []byte
	var err error
	switch target {
	case llm.APIFormatOpenAIChatCompletion:
		raw, err = json.Marshal(chatVideoPartPayload{
			Type:     "video_url",
			VideoURL: chatVideoURLPayload{URL: desc.url, MimeType: desc.mediaType, Detail: desc.detail},
		})
	case llm.APIFormatOpenAIResponse:
		raw, err = json.Marshal(responsesVideoPartPayload{
			Type:     "input_video",
			VideoURL: desc.url,
			MimeType: desc.mediaType,
		})
	case llm.APIFormatAnthropicMessage:
		source, sourceErr := anthropicVideoSource(desc)
		if sourceErr != nil {
			return nil, sourceErr
		}
		payload := anthropicVideoBlockPayload{Type: "video", Source: source}
		if len(desc.cacheControl) > 0 {
			payload.CacheControl = desc.cacheControl
		}
		raw, err = json.Marshal(payload)
	default:
		return nil, fmt.Errorf("unsupported target protocol %s", target.String())
	}
	if err != nil {
		return nil, err
	}
	vc.restored[desc.marker] = true
	return raw, nil
}

// anthropicVideoSource 把规范描述编码成 Anthropic 的 url 或 base64 source。
func anthropicVideoSource(desc videoDescriptor) (anthropicVideoSourcePayload, error) {
	url := strings.TrimSpace(desc.url)
	lower := strings.ToLower(url)
	if strings.HasPrefix(lower, "data:") {
		mediaType, isBase64, data, err := parseVideoDataURL(url)
		if err != nil {
			return anthropicVideoSourcePayload{}, fmt.Errorf("invalid video data URL: %w", err)
		}
		if !isBase64 {
			return anthropicVideoSourcePayload{}, errors.New("video data URL is not base64 encoded")
		}
		if err := validateVideoBase64(data); err != nil {
			return anthropicVideoSourcePayload{}, fmt.Errorf("invalid video base64 data: %w", err)
		}
		if mediaType == "" {
			mediaType = desc.mediaType
		}
		if mediaType == "" {
			mediaType = "video/mp4"
		}
		return anthropicVideoSourcePayload{Type: "base64", MediaType: mediaType, Data: data}, nil
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return anthropicVideoSourcePayload{Type: "url", URL: url}, nil
	}
	return anthropicVideoSourcePayload{}, fmt.Errorf("video url %q is neither an http(s) URL nor base64 data", truncateForVideoError(url))
}

func truncateForVideoError(value string) string {
	const limit = 120
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}

func setJSONStringField(raw []byte, key, value string) ([]byte, error) {
	next, err := sjson.SetBytes(raw, key, value)
	if err != nil {
		return nil, fmt.Errorf("update %s field: %w", key, err)
	}
	return next, nil
}

func marshalRawArray(parts []json.RawMessage) ([]byte, error) {
	if parts == nil {
		parts = []json.RawMessage{}
	}
	return json.Marshal(parts)
}

// ---- OpenAI Chat 出站恢复 ----

func (vc *videoConversionContext) restoreChat(body []byte) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body, nil
	}
	for i, message := range messages.Array() {
		if !message.IsObject() {
			continue
		}
		content := message.Get("content")
		path := fmt.Sprintf("messages.%d.content", i)
		switch {
		case content.Type == gjson.String:
			if !vc.containsMarker(content.String()) {
				continue
			}
			parts, err := vc.chatPartsFromText(content.String())
			if err != nil {
				return body, err
			}
			raw, err := marshalRawArray(parts)
			if err != nil {
				return body, err
			}
			next, err := sjson.SetRawBytes(body, path, raw)
			if err != nil {
				return body, err
			}
			body = next
		case content.IsArray():
			parts, changed, err := vc.restoreChatParts(content)
			if err != nil {
				return body, err
			}
			if !changed {
				continue
			}
			raw, err := marshalRawArray(parts)
			if err != nil {
				return body, err
			}
			next, err := sjson.SetRawBytes(body, path, raw)
			if err != nil {
				return body, err
			}
			body = next
		case content.IsObject() && content.Get("items").IsArray():
			parts, changed, err := vc.restoreChatParts(content.Get("items"))
			if err != nil {
				return body, err
			}
			if !changed {
				continue
			}
			raw, err := marshalRawArray(parts)
			if err != nil {
				return body, err
			}
			next, err := sjson.SetRawBytes(body, path+".items", raw)
			if err != nil {
				return body, err
			}
			body = next
		}
	}
	return body, nil
}

func (vc *videoConversionContext) chatPartsFromText(text string) ([]json.RawMessage, error) {
	var parts []json.RawMessage
	for _, segment := range vc.splitText(text) {
		if segment.desc != nil {
			raw, err := vc.buildVideoPart(llm.APIFormatOpenAIChatCompletion, *segment.desc)
			if err != nil {
				return nil, err
			}
			parts = append(parts, raw)
			continue
		}
		if segment.text == "" {
			continue
		}
		raw, err := json.Marshal(placeholderTextPart{Type: "text", Text: segment.text})
		if err != nil {
			return nil, err
		}
		parts = append(parts, raw)
	}
	return parts, nil
}

func (vc *videoConversionContext) restoreChatParts(parts gjson.Result) ([]json.RawMessage, bool, error) {
	var out []json.RawMessage
	changed := false
	for _, part := range parts.Array() {
		if !part.IsObject() {
			out = append(out, json.RawMessage(part.Raw))
			continue
		}
		partType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
		isText := partType == "text" || partType == "input_text" || (partType == "" && part.Get("text").Exists())
		textResult := part.Get("text")
		if isText && textResult.Type == gjson.String && vc.containsMarker(textResult.String()) {
			for _, segment := range vc.splitText(textResult.String()) {
				if segment.desc != nil {
					raw, err := vc.buildVideoPart(llm.APIFormatOpenAIChatCompletion, *segment.desc)
					if err != nil {
						return nil, false, err
					}
					out = append(out, raw)
					continue
				}
				if segment.text == "" {
					continue
				}
				raw, err := setJSONStringField([]byte(part.Raw), "text", segment.text)
				if err != nil {
					return nil, false, err
				}
				if partType != "text" {
					raw, err = setJSONStringField(raw, "type", "text")
					if err != nil {
						return nil, false, err
					}
				}
				out = append(out, raw)
			}
			changed = true
			continue
		}
		out = append(out, json.RawMessage(part.Raw))
	}
	return out, changed, nil
}

// ---- Anthropic Messages 出站恢复 ----

func (vc *videoConversionContext) restoreAnthropic(body []byte) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body, nil
	}
	for i, message := range messages.Array() {
		if !message.IsObject() {
			continue
		}
		content := message.Get("content")
		path := fmt.Sprintf("messages.%d.content", i)
		switch {
		case content.Type == gjson.String:
			if !vc.containsMarker(content.String()) {
				continue
			}
			blocks, err := vc.anthropicBlocksFromText(content.String())
			if err != nil {
				return body, err
			}
			raw, err := marshalRawArray(blocks)
			if err != nil {
				return body, err
			}
			next, err := sjson.SetRawBytes(body, path, raw)
			if err != nil {
				return body, err
			}
			body = next
		case content.IsArray():
			blocks, changed, err := vc.restoreAnthropicBlocks(content)
			if err != nil {
				return body, err
			}
			if !changed {
				continue
			}
			raw, err := marshalRawArray(blocks)
			if err != nil {
				return body, err
			}
			next, err := sjson.SetRawBytes(body, path, raw)
			if err != nil {
				return body, err
			}
			body = next
		case content.IsObject() && content.Get("items").IsArray():
			blocks, changed, err := vc.restoreAnthropicBlocks(content.Get("items"))
			if err != nil {
				return body, err
			}
			if !changed {
				continue
			}
			raw, err := marshalRawArray(blocks)
			if err != nil {
				return body, err
			}
			next, err := sjson.SetRawBytes(body, path+".items", raw)
			if err != nil {
				return body, err
			}
			body = next
		}
	}
	return body, nil
}

func (vc *videoConversionContext) anthropicBlocksFromText(text string) ([]json.RawMessage, error) {
	var blocks []json.RawMessage
	for _, segment := range vc.splitText(text) {
		if segment.desc != nil {
			raw, err := vc.buildVideoPart(llm.APIFormatAnthropicMessage, *segment.desc)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, raw)
			continue
		}
		if segment.text == "" {
			continue
		}
		raw, err := json.Marshal(placeholderTextPart{Type: "text", Text: segment.text})
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, raw)
	}
	return blocks, nil
}

func (vc *videoConversionContext) restoreAnthropicBlocks(blocks gjson.Result) ([]json.RawMessage, bool, error) {
	var out []json.RawMessage
	changed := false
	for _, block := range blocks.Array() {
		if !block.IsObject() {
			out = append(out, json.RawMessage(block.Raw))
			continue
		}
		blockType := strings.ToLower(strings.TrimSpace(block.Get("type").String()))
		if blockType == "text" || blockType == "input_text" || (blockType == "" && block.Get("text").Exists()) {
			textResult := block.Get("text")
			if textResult.Type == gjson.String && vc.containsMarker(textResult.String()) {
				for _, segment := range vc.splitText(textResult.String()) {
					if segment.desc != nil {
						raw, err := vc.buildVideoPart(llm.APIFormatAnthropicMessage, *segment.desc)
						if err != nil {
							return nil, false, err
						}
						out = append(out, raw)
						continue
					}
					if segment.text == "" {
						continue
					}
					raw, err := setJSONStringField([]byte(block.Raw), "text", segment.text)
					if err != nil {
						return nil, false, err
					}
					if blockType != "text" {
						raw, err = setJSONStringField(raw, "type", "text")
						if err != nil {
							return nil, false, err
						}
					}
					out = append(out, raw)
				}
				changed = true
				continue
			}
		} else if blockType == "tool_result" {
			inner := block.Get("content")
			if inner.IsArray() {
				innerBlocks, innerChanged, err := vc.restoreAnthropicBlocks(inner)
				if err != nil {
					return nil, false, err
				}
				if innerChanged {
					raw, err := marshalRawArray(innerBlocks)
					if err != nil {
						return nil, false, err
					}
					next, err := sjson.SetRawBytes([]byte(block.Raw), "content", raw)
					if err != nil {
						return nil, false, err
					}
					out = append(out, next)
					changed = true
					continue
				}
			} else if inner.Type == gjson.String && vc.containsMarker(inner.String()) {
				innerBlocks, err := vc.anthropicBlocksFromText(inner.String())
				if err != nil {
					return nil, false, err
				}
				raw, err := marshalRawArray(innerBlocks)
				if err != nil {
					return nil, false, err
				}
				next, err := sjson.SetRawBytes([]byte(block.Raw), "content", raw)
				if err != nil {
					return nil, false, err
				}
				out = append(out, next)
				changed = true
				continue
			}
		}
		out = append(out, json.RawMessage(block.Raw))
	}
	return out, changed, nil
}

// ---- OpenAI Responses 出站恢复 ----

func (vc *videoConversionContext) restoreResponses(body []byte) ([]byte, error) {
	input := gjson.GetBytes(body, "input")
	if !input.Exists() {
		return body, nil
	}
	switch {
	case input.Type == gjson.String:
		if !vc.containsMarker(input.String()) {
			return body, nil
		}
		items, err := vc.responsesPartsFromText(input.String())
		if err != nil {
			return body, err
		}
		raw, err := marshalRawArray(items)
		if err != nil {
			return body, err
		}
		next, err := sjson.SetRawBytes(body, "input", raw)
		if err != nil {
			return body, err
		}
		return next, nil
	case input.IsArray():
		var items []json.RawMessage
		changed := false
		for _, item := range input.Array() {
			restored, itemChanged, err := vc.restoreResponsesItem(item)
			if err != nil {
				return body, err
			}
			if itemChanged {
				changed = true
			}
			items = append(items, restored...)
		}
		if !changed {
			return body, nil
		}
		raw, err := marshalRawArray(items)
		if err != nil {
			return body, err
		}
		next, err := sjson.SetRawBytes(body, "input", raw)
		if err != nil {
			return body, err
		}
		return next, nil
	case input.IsObject():
		restored, changed, err := vc.restoreResponsesItem(input)
		if err != nil {
			return body, err
		}
		if !changed {
			return body, nil
		}
		if len(restored) == 1 {
			next, err := sjson.SetRawBytes(body, "input", restored[0])
			if err != nil {
				return body, err
			}
			return next, nil
		}
		raw, err := marshalRawArray(restored)
		if err != nil {
			return body, err
		}
		next, err := sjson.SetRawBytes(body, "input", raw)
		if err != nil {
			return body, err
		}
		return next, nil
	default:
		return body, nil
	}
}

func (vc *videoConversionContext) responsesPartsFromText(text string) ([]json.RawMessage, error) {
	var parts []json.RawMessage
	for _, segment := range vc.splitText(text) {
		if segment.desc != nil {
			raw, err := vc.buildVideoPart(llm.APIFormatOpenAIResponse, *segment.desc)
			if err != nil {
				return nil, err
			}
			parts = append(parts, raw)
			continue
		}
		if segment.text == "" {
			continue
		}
		raw, err := json.Marshal(placeholderTextPart{Type: "input_text", Text: segment.text})
		if err != nil {
			return nil, err
		}
		parts = append(parts, raw)
	}
	return parts, nil
}

// restoreResponsesItem 还原单条 Responses input 项及其嵌套 content/output; 返回可能展开的多条项。
func (vc *videoConversionContext) restoreResponsesItem(item gjson.Result) ([]json.RawMessage, bool, error) {
	if !item.IsObject() {
		return []json.RawMessage{json.RawMessage(item.Raw)}, false, nil
	}
	changed := false
	obj := json.RawMessage(item.Raw)

	itemType := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if (itemType == "input_text" || itemType == "text" || itemType == "output_text") && !item.Get("content").Exists() {
		textResult := item.Get("text")
		if textResult.Type == gjson.String && vc.containsMarker(textResult.String()) {
			parts, err := vc.responsesPartsFromText(textResult.String())
			if err != nil {
				return nil, false, err
			}
			return parts, true, nil
		}
	}

	if content := item.Get("content"); content.Exists() {
		switch {
		case content.Type == gjson.String && vc.containsMarker(content.String()):
			parts, err := vc.responsesPartsFromText(content.String())
			if err != nil {
				return nil, false, err
			}
			raw, err := marshalRawArray(parts)
			if err != nil {
				return nil, false, err
			}
			next, err := sjson.SetRawBytes(obj, "content", raw)
			if err != nil {
				return nil, false, err
			}
			obj = next
			changed = true
		case content.IsArray():
			parts, partChanged, err := vc.restoreResponsesParts(content)
			if err != nil {
				return nil, false, err
			}
			if partChanged {
				raw, err := marshalRawArray(parts)
				if err != nil {
					return nil, false, err
				}
				next, err := sjson.SetRawBytes(obj, "content", raw)
				if err != nil {
					return nil, false, err
				}
				obj = next
				changed = true
			}
		case content.IsObject() && content.Get("items").IsArray():
			parts, partChanged, err := vc.restoreResponsesParts(content.Get("items"))
			if err != nil {
				return nil, false, err
			}
			if partChanged {
				raw, err := marshalRawArray(parts)
				if err != nil {
					return nil, false, err
				}
				next, err := sjson.SetRawBytes(obj, "content.items", raw)
				if err != nil {
					return nil, false, err
				}
				obj = next
				changed = true
			}
		}
	}

	if output := item.Get("output"); output.Exists() {
		switch {
		case output.Type == gjson.String && vc.containsMarker(output.String()):
			parts, err := vc.responsesPartsFromText(output.String())
			if err != nil {
				return nil, false, err
			}
			raw, err := marshalRawArray(parts)
			if err != nil {
				return nil, false, err
			}
			next, err := sjson.SetRawBytes(obj, "output", raw)
			if err != nil {
				return nil, false, err
			}
			obj = next
			changed = true
		case output.IsArray():
			parts, partChanged, err := vc.restoreResponsesParts(output)
			if err != nil {
				return nil, false, err
			}
			if partChanged {
				raw, err := marshalRawArray(parts)
				if err != nil {
					return nil, false, err
				}
				next, err := sjson.SetRawBytes(obj, "output", raw)
				if err != nil {
					return nil, false, err
				}
				obj = next
				changed = true
			}
		case output.IsObject() && output.Get("items").IsArray():
			parts, partChanged, err := vc.restoreResponsesParts(output.Get("items"))
			if err != nil {
				return nil, false, err
			}
			if partChanged {
				raw, err := marshalRawArray(parts)
				if err != nil {
					return nil, false, err
				}
				next, err := sjson.SetRawBytes(obj, "output.items", raw)
				if err != nil {
					return nil, false, err
				}
				obj = next
				changed = true
			}
		}
	}

	return []json.RawMessage{obj}, changed, nil
}

func (vc *videoConversionContext) restoreResponsesParts(parts gjson.Result) ([]json.RawMessage, bool, error) {
	var out []json.RawMessage
	changed := false
	for _, part := range parts.Array() {
		if !part.IsObject() {
			out = append(out, json.RawMessage(part.Raw))
			continue
		}
		partType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
		textResult := part.Get("text")
		isText := partType == "input_text" || partType == "output_text" || partType == "text" || (partType == "" && textResult.Exists())
		if isText && textResult.Type == gjson.String && vc.containsMarker(textResult.String()) {
			for _, segment := range vc.splitText(textResult.String()) {
				if segment.desc != nil {
					raw, err := vc.buildVideoPart(llm.APIFormatOpenAIResponse, *segment.desc)
					if err != nil {
						return nil, false, err
					}
					out = append(out, raw)
					continue
				}
				if segment.text == "" {
					continue
				}
				raw, err := setJSONStringField([]byte(part.Raw), "text", segment.text)
				if err != nil {
					return nil, false, err
				}
				if partType == "text" || partType == "" {
					raw, err = setJSONStringField(raw, "type", "input_text")
					if err != nil {
						return nil, false, err
					}
				}
				out = append(out, raw)
			}
			changed = true
			continue
		}
		out = append(out, json.RawMessage(part.Raw))
	}
	return out, changed, nil
}
