package relay

import (
	"bytes"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	redactedLogValue  = "[REDACTED]" // 日志脱敏后的占位值。
	relayLogBodyLimit = 512 * 1024   // 与 op.requestLogBodyLimit 保持一致, 落库前由 op 截断并追加标记。
	relayLogURLLimit  = 2048         // 与数据库 effective_request_url 列宽保持一致。
	// 多保留几字节用于截断后裁剪不完整 UTF-8 尾部, 同时仍让 op 截断逻辑识别超限并追加截断标记。
	upstreamCaptureLimit = relayLogBodyLimit + 4
)

// isSensitiveLogHeader 判断请求头是否需要在日志中脱敏。
// 除库内置敏感列表外, 名称包含 token/secret/key 的头也一律脱敏, 避免自定义凭据头泄漏。
func isSensitiveLogHeader(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false
	}
	canonical := http.CanonicalHeaderKey(trimmed)
	if httpclient.IsSensitiveHeader(canonical) {
		return true
	}
	switch strings.ToLower(canonical) {
	case "authorization", "proxy-authorization", "x-api-key", "api-key", "cookie", "set-cookie", "x-goog-api-key":
		return true
	}
	lower := strings.ToLower(canonical)
	return strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "key")
}

// serializeEffectiveHeaders 把请求头按名称排序序列化为 "Name: value\n";
// 敏感头的值统一替换为 [REDACTED], 同名多值按行输出。
func serializeEffectiveHeaders(headers http.Header) string {
	if len(headers) == 0 {
		return ""
	}
	merged := make(map[string][]string, len(headers))
	for key, values := range headers {
		canonical := http.CanonicalHeaderKey(strings.TrimSpace(key))
		if canonical == "" {
			continue
		}
		if isSensitiveLogHeader(canonical) {
			merged[canonical] = []string{redactedLogValue}
			continue
		}
		merged[canonical] = append(merged[canonical], values...)
	}
	if len(merged) == 0 {
		return ""
	}
	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)

	var builder strings.Builder
	for _, name := range names {
		for _, value := range merged[name] {
			builder.WriteString(name)
			builder.WriteString(": ")
			builder.WriteString(value)
			builder.WriteByte('\n')
		}
	}
	return builder.String()
}

// isSecretQueryParam 判断查询参数名是否属于凭据类参数, 命中后值替换为 [REDACTED]。
func isSecretQueryParam(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	compact := strings.NewReplacer("_", "", "-", "").Replace(lower)
	switch compact {
	case "key", "apikey", "token", "accesstoken", "secret", "clientsecret", "apisecret", "authtoken", "authorization":
		return true
	}
	return strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.HasSuffix(lower, "key")
}

// effectiveRequestURL 还原实际请求地址: 与 httpclient.BuildHttpRequest 一致,
// 把 Request.Query 追加到 Request.URL 后再做脱敏。
func effectiveRequestURL(request *httpclient.Request) string {
	if request == nil {
		return ""
	}
	raw := request.URL
	query := ""
	if len(request.Query) > 0 {
		query = request.Query.Encode()
	}
	if query != "" {
		if strings.Contains(raw, "?") {
			raw += "&" + query
		} else {
			raw += "?" + query
		}
	}
	return sanitizeEffectiveURL(raw)
}

// sanitizeEffectiveURL 去掉地址中的用户信息并按参数名脱敏凭据类查询参数。
func sanitizeEffectiveURL(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return truncateEffectiveURL(stripURLUserInfo(raw))
	}
	parsed.User = nil
	if parsed.RawQuery != "" {
		values, parseErr := url.ParseQuery(parsed.RawQuery)
		if parseErr == nil {
			names := make([]string, 0, len(values))
			for name := range values {
				names = append(names, name)
			}
			sort.Strings(names)
			pairs := make([]string, 0, len(names))
			for _, name := range names {
				if isSecretQueryParam(name) {
					pairs = append(pairs, url.QueryEscape(name)+"="+redactedLogValue)
					continue
				}
				paramValues := values[name]
				if len(paramValues) == 0 {
					pairs = append(pairs, url.QueryEscape(name)+"=")
					continue
				}
				for _, value := range paramValues {
					pairs = append(pairs, url.QueryEscape(name)+"="+url.QueryEscape(value))
				}
			}
			parsed.RawQuery = strings.Join(pairs, "&")
		}
	}
	return truncateEffectiveURL(parsed.String())
}

// stripURLUserInfo 在地址无法解析时兜底移除 userinfo 片段, 避免凭据原文进入日志。
func stripURLUserInfo(raw string) string {
	scheme := strings.Index(raw, "://")
	if scheme < 0 {
		return raw
	}
	rest := raw[scheme+3:]
	end := strings.IndexAny(rest, "/?#")
	authority := rest
	if end >= 0 {
		authority = rest[:end]
	}
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return raw
	}
	return raw[:scheme+3] + rest[at+1:]
}

// truncateEffectiveURL 按字节上限截断地址, 并回退到 UTF-8 字符边界。
func truncateEffectiveURL(value string) string {
	if len(value) <= relayLogURLLimit {
		return value
	}
	const marker = "...(truncated)"
	cut := relayLogURLLimit - len(marker)
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + marker
}

// upstreamCapture 保存本轮上游原始响应或错误正文, 达到上限后停止追加以限制内存占用。
type upstreamCapture struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	truncated bool
}

func newUpstreamCapture() *upstreamCapture {
	return &upstreamCapture{}
}

// SetBytes 用新的原始正文替换当前内容, 超长时截断到上限。
func (c *upstreamCapture) SetBytes(body []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.buffer.Reset()
	c.truncated = false
	c.appendLocked(body)
}

// Append 在当前内容后追加字节, 超过上限的部分直接丢弃。
func (c *upstreamCapture) Append(body []byte) {
	if c == nil || len(body) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	c.appendLocked(body)
}

func (c *upstreamCapture) appendLocked(body []byte) {
	if len(body) == 0 || c.truncated {
		return
	}
	remaining := upstreamCaptureLimit - c.buffer.Len()
	if remaining <= 0 {
		c.truncated = true
		return
	}
	if len(body) > remaining {
		c.buffer.Write(body[:remaining])
		c.truncated = true
		return
	}
	c.buffer.Write(body)
}

// AppendEvent 把上游 SSE 事件还原为原始帧并追加到缓冲区, 保留事件名与未知 JSON 字段。
func (c *upstreamCapture) AppendEvent(event *httpclient.StreamEvent) {
	if c == nil || event == nil {
		return
	}
	var frame bytes.Buffer
	if event.Type != "" {
		frame.WriteString("event: ")
		frame.WriteString(event.Type)
		frame.WriteByte('\n')
	}
	if event.LastEventID != "" {
		frame.WriteString("id: ")
		frame.WriteString(event.LastEventID)
		frame.WriteByte('\n')
	}
	if len(event.Data) > 0 {
		lines := bytes.Split(event.Data, []byte("\n"))
		for _, line := range lines {
			line = bytes.TrimSuffix(line, []byte("\r"))
			frame.WriteString("data: ")
			frame.Write(line)
			frame.WriteByte('\n')
		}
	}
	if event.Type == "" && event.LastEventID == "" && len(event.Data) == 0 {
		return
	}
	frame.WriteByte('\n')
	c.Append(frame.Bytes())
}

// Bytes 返回当前已捕获内容的副本。
func (c *upstreamCapture) Bytes() []byte {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.buffer.Len() == 0 {
		return nil
	}
	result := bytes.Clone(c.buffer.Bytes())
	if c.truncated {
		result = trimIncompleteUTF8Suffix(result)
	}
	return result
}

// String 返回当前已捕获内容的字符串形式。
func (c *upstreamCapture) String() string {
	return string(c.Bytes())
}

// trimIncompleteUTF8Suffix 裁掉截断处可能残留的不完整 UTF-8 字节, 避免 op 把整段正文误判为二进制。
func trimIncompleteUTF8Suffix(data []byte) []byte {
	if len(data) == 0 || utf8.Valid(data) {
		return data
	}
	// UTF-8 单个字符最多 4 字节, 只需回看末尾 3 个字节即可定位截断处的起始字节。
	for offset := 1; offset <= 3 && offset <= len(data); offset++ {
		index := len(data) - offset
		if utf8.RuneStart(data[index]) {
			if utf8.FullRune(data[index:]) {
				return data
			}
			return data[:index]
		}
	}
	return data
}
