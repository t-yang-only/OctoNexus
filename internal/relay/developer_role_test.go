package relay

import (
	"testing"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/tidwall/gjson"
)

func TestNormalizeDeveloperRoleForConvertedChatCompletion(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"developer","content":"instructions"},{"role":"user","content":"hi"},{"role":"developer","content":"more"}]}`)
	request := &httpclient.Request{Body: append([]byte(nil), body...), JSONBody: append([]byte(nil), body...)}
	normalizeDeveloperRole(llm.APIFormatOpenAIChatCompletion, request)
	if got := gjson.GetBytes(request.Body, "messages.0.role").String(); got != "system" {
		t.Fatalf("messages.0.role=%q want system", got)
	}
	if got := gjson.GetBytes(request.Body, "messages.1.role").String(); got != "user" {
		t.Fatalf("messages.1.role=%q want user", got)
	}
	if got := gjson.GetBytes(request.Body, "messages.2.role").String(); got != "system" {
		t.Fatalf("messages.2.role=%q want system", got)
	}
	if string(request.JSONBody) != string(request.Body) {
		t.Fatalf("JSONBody not synchronized: %s", string(request.JSONBody))
	}

	// 非 chat 协议不改动。
	unchanged := append([]byte(nil), body...)
	other := &httpclient.Request{Body: unchanged}
	normalizeDeveloperRole(llm.APIFormatAnthropicMessage, other)
	if string(other.Body) != string(body) {
		t.Fatalf("non-chat request modified: %s", string(other.Body))
	}

	// 没有 developer 角色时保持原字节不变。
	plain := []byte(`{"messages":[{"role":"user","content":"hi"}]}`)
	reqPlain := &httpclient.Request{Body: append([]byte(nil), plain...), JSONBody: append([]byte(nil), plain...)}
	normalizeDeveloperRole(llm.APIFormatOpenAIChatCompletion, reqPlain)
	if string(reqPlain.Body) != string(plain) {
		t.Fatalf("plain request modified: %s", string(reqPlain.Body))
	}
}
