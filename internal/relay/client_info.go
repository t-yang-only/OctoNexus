package relay

import (
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	maxClientIPLen    = 64
	maxClientTypeLen  = 64
	maxUserAgentLen   = 512
	unknownClientType = "Unknown"
)

// ClientInfo 保存单次请求提取到的客户端来源 IP、归类后的客户端类型及原始 User-Agent。
type ClientInfo struct {
	IP         string
	ClientType string
	UserAgent  string
}

// extractClientInfo 从 gin 上下文提取真实客户端 IP、User-Agent 与归类后的客户端类型。
func extractClientInfo(c *gin.Context) ClientInfo {
	if c == nil || c.Request == nil {
		return ClientInfo{ClientType: unknownClientType}
	}
	headers := c.Request.Header
	ua := truncateASCII(strings.TrimSpace(headers.Get("User-Agent")), maxUserAgentLen)
	ip := extractClientIP(c)
	clientType := classifyClientType(ua, headers)
	return ClientInfo{
		IP:         ip,
		ClientType: clientType,
		UserAgent:  ua,
	}
}

// extractClientIP 依次读取反代头与 gin ClientIP, 统一去掉端口与方括号并限制长度。
func extractClientIP(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	headers := c.Request.Header
	for _, key := range []string{"CF-Connecting-IP", "True-Client-IP", "X-Real-IP"} {
		if ip := normalizeIPCandidate(headers.Get(key)); ip != "" {
			return ip
		}
	}
	if xff := headers.Get("X-Forwarded-For"); xff != "" {
		for _, part := range strings.Split(xff, ",") {
			if ip := normalizeIPCandidate(part); ip != "" {
				return ip
			}
		}
	}
	if ip := normalizeIPCandidate(c.ClientIP()); ip != "" {
		return ip
	}
	return normalizeIPCandidate(c.Request.RemoteAddr)
}

func normalizeIPCandidate(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.Trim(trimmed, `"'`)
	if host, _, err := net.SplitHostPort(trimmed); err == nil && host != "" {
		trimmed = host
	}
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	if parsed := net.ParseIP(trimmed); parsed != nil {
		return truncateASCII(parsed.String(), maxClientIPLen)
	}
	return truncateASCII(trimmed, maxClientIPLen)
}

// classifyClientType 根据 User-Agent 及常见客户端特征头识别调用方类型。
func classifyClientType(userAgent string, headers http.Header) string {
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	title := ""
	referer := ""
	stainlessLang := ""
	stainlessPackage := ""
	if headers != nil {
		title = strings.ToLower(strings.TrimSpace(headers.Get("X-Title")))
		referer = strings.ToLower(strings.TrimSpace(headers.Get("HTTP-Referer")))
		if referer == "" {
			referer = strings.ToLower(strings.TrimSpace(headers.Get("Referer")))
		}
		stainlessLang = strings.ToLower(strings.TrimSpace(headers.Get("X-Stainless-Lang")))
		stainlessPackage = strings.ToLower(strings.TrimSpace(headers.Get("X-Stainless-Package-Version")))
	}
	combined := strings.TrimSpace(ua + " " + title + " " + referer)

	// 1. 常见 AI 编程助手 / 桌面应用 / 代理客户端
	switch {
	case containsAny(combined, "claude-cli", "claude-code", "claude code"):
		return "Claude Code"
	case containsAny(combined, "codex_cli", "codex-cli", "codex/", "openai-codex", "codex "):
		return "Codex CLI"
	case containsAny(combined, "cursor/", "cursor ", "cursor.sh", "cursor.com"):
		return "Cursor"
	case containsAny(combined, "windsurf", "codeium"):
		return "Windsurf"
	case containsAny(combined, "roo-code", "roo code", "roocode"):
		return "Roo Code"
	case containsAny(combined, "cline"):
		return "Cline"
	case containsAny(combined, "cherry-studio", "cherrystudio", "cherry studio"):
		return "Cherry Studio"
	case containsAny(combined, "opencode"):
		return "OpenCode"
	case containsAny(combined, "aider"):
		return "Aider"
	case containsAny(combined, "continue.dev", "continue/", "continue "):
		return "Continue"
	case containsAny(combined, "chatbox"):
		return "ChatBox"
	case containsAny(combined, "lobechat", "lobe-chat", "lobehub"):
		return "LobeChat"
	case containsAny(combined, "nextchat", "chatgpt-next-web"):
		return "NextChat"
	case containsAny(combined, "open-webui", "openwebui"):
		return "Open WebUI"
	case containsAny(combined, "dify"):
		return "Dify"
	case containsAny(combined, "silicone", "sillytavern", "silly-tavern"):
		return "SillyTavern"
	case containsAny(combined, "trae"):
		return "Trae"
	case containsAny(combined, "zed/", "zed "):
		return "Zed"
	case containsAny(combined, "jetbrains", "intellij"):
		return "JetBrains AI"
	case containsAny(combined, "antigravity", "orca"):
		return "Antigravity"
	}

	// 2. 官方 SDK (OpenAI / Anthropic / Stainless)
	switch {
	case containsAny(ua, "anthropic-python", "anthropic/python"):
		return "Anthropic Python"
	case containsAny(ua, "anthropic-typescript", "anthropic-js", "anthropic/js", "anthropic/node"):
		return "Anthropic Node"
	case containsAny(ua, "anthropic-go", "anthropic-sdk"):
		return "Anthropic SDK"
	case containsAny(ua, "openai/python", "asyncopenai/python", "openai-python"):
		return "OpenAI Python"
	case containsAny(ua, "openai/js", "openai/node", "openai/typescript", "openai-node"):
		return "OpenAI Node"
	case containsAny(ua, "openai-go", "openai/go"):
		return "OpenAI Go"
	case containsAny(ua, "openai-java", "openai-dotnet", "openai-rust"):
		return "OpenAI SDK"
	}
	if stainlessLang != "" || stainlessPackage != "" {
		hasAnthropic := headers != nil && (headers.Get("Anthropic-Version") != "" || headers.Get("X-Api-Key") != "")
		switch {
		case strings.Contains(stainlessLang, "python"):
			if hasAnthropic {
				return "Anthropic Python"
			}
			return "OpenAI Python"
		case containsAny(stainlessLang, "js", "ts", "node", "javascript", "typescript"):
			if hasAnthropic {
				return "Anthropic Node"
			}
			return "OpenAI Node"
		case strings.Contains(stainlessLang, "go"):
			if hasAnthropic {
				return "Anthropic SDK"
			}
			return "OpenAI Go"
		default:
			if hasAnthropic {
				return "Anthropic SDK"
			}
			return "OpenAI SDK"
		}
	}

	// 3. 通用 CLI / 调试工具 / 语言 HTTP 库 / 浏览器
	switch {
	case containsAny(ua, "curl/"):
		return "cURL"
	case containsAny(ua, "postman", "insomnia", "apifox", "hoppscotch", "httpie"):
		return "API Tool"
	case containsAny(ua, "go-http-client"):
		return "Go HTTP"
	case containsAny(ua, "python-httpx", "python-requests", "aiohttp", "python-urllib", "python/"):
		return "Python"
	case containsAny(ua, "undici", "node-fetch", "axios/", "got/", "node/", "bun/", "deno/"):
		return "Node.js"
	case containsAny(ua, "okhttp", "java/", "apache-httpclient"):
		return "Java"
	case containsAny(ua, "reqwest", "hyper/"):
		return "Rust"
	case containsAny(ua, "mozilla/") && containsAny(ua, "chrome/", "safari/", "firefox/", "edg/", "webkit"):
		return "Browser"
	case ua == "":
		return unknownClientType
	default:
		// 提取第一个产品标识作为可读兜底, 避免把一整串 UA 塞进分类名。
		token := strings.TrimSpace(strings.Split(strings.Split(userAgent, " ")[0], "/")[0])
		if token != "" && len(token) <= 32 {
			return truncateASCII(token, maxClientTypeLen)
		}
		return "Other"
	}
}

func containsAny(s string, patterns ...string) bool {
	for _, p := range patterns {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func truncateASCII(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}
