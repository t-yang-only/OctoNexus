package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestExtractClientIPPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name       string
		headers    map[string]string
		remoteAddr string
		want       string
	}{
		{
			name: "cf-connecting-ip wins",
			headers: map[string]string{
				"CF-Connecting-IP": "203.0.113.10",
				"X-Real-IP":        "198.51.100.2",
				"X-Forwarded-For":  "192.0.2.1, 10.0.0.1",
			},
			remoteAddr: "127.0.0.1:45678",
			want:       "203.0.113.10",
		},
		{
			name: "x-real-ip over xff",
			headers: map[string]string{
				"X-Real-IP":       "198.51.100.20",
				"X-Forwarded-For": "192.0.2.1, 10.0.0.1",
			},
			remoteAddr: "127.0.0.1:45678",
			want:       "198.51.100.20",
		},
		{
			name: "xff first entry",
			headers: map[string]string{
				"X-Forwarded-For": "192.0.2.55, 10.0.0.1",
			},
			remoteAddr: "127.0.0.1:45678",
			want:       "192.0.2.55",
		},
		{
			name:       "ipv6 remote addr strips brackets and port",
			headers:    map[string]string{},
			remoteAddr: "[2001:db8::1]:54321",
			want:       "2001:db8::1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			req.RemoteAddr = tc.remoteAddr
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			c.Request = req

			got := extractClientIP(c)
			if got != tc.want {
				t.Fatalf("extractClientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifyClientType(t *testing.T) {
	cases := []struct {
		name    string
		ua      string
		headers map[string]string
		want    string
	}{
		{name: "claude code", ua: "claude-cli/1.0.48 (external, cli)", want: "Claude Code"},
		{name: "codex cli", ua: "codex_cli_rs/0.21.0 (Mac OS 15.0)", want: "Codex CLI"},
		{name: "cursor", ua: "Cursor/0.47.5", want: "Cursor"},
		{name: "cherry studio by title", ua: "Mozilla/5.0 Chrome/120.0", headers: map[string]string{"X-Title": "Cherry Studio"}, want: "Cherry Studio"},
		{name: "openai python via stainless", ua: "OpenAI/Python 1.65.0", headers: map[string]string{"X-Stainless-Lang": "python"}, want: "OpenAI Python"},
		{name: "anthropic node via stainless", ua: "", headers: map[string]string{"X-Stainless-Lang": "js", "Anthropic-Version": "2023-06-01"}, want: "Anthropic Node"},
		{name: "curl", ua: "curl/8.7.1", want: "cURL"},
		{name: "browser", ua: "Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36", want: "Browser"},
		{name: "empty ua", ua: "", want: "Unknown"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.headers {
				h.Set(k, v)
			}
			got := classifyClientType(tc.ua, h)
			if got != tc.want {
				t.Fatalf("classifyClientType(%q) = %q, want %q", tc.ua, got, tc.want)
			}
		})
	}
}
