package handlers

import (
	"net/http"

	"github.com/bestruirui/octopus/internal/relay"
	"github.com/bestruirui/octopus/internal/server/middleware"
	"github.com/bestruirui/octopus/internal/server/router"
	"github.com/looplj/axonhub/llm"
)

func init() {
	router.NewGroupRouter("/v1").
		Use(middleware.APIKeyAuth()).
		AddRoute(
			router.NewRoute("/chat/completions", http.MethodPost).
				Handle(relay.Forward(llm.APIFormatOpenAIChatCompletion)),
		).
		AddRoute(
			router.NewRoute("/responses", http.MethodPost).
				Handle(relay.Forward(llm.APIFormatOpenAIResponse)),
		).
		// Responses WebSocket 入站复用同一 API Key 鉴权组, 握手成功后按消息复用 POST 的转发管线。
		AddRoute(
			router.NewRoute("/responses", http.MethodGet).
				Handle(relay.HandleWSResponse),
		).
		AddRoute(
			router.NewRoute("/messages", http.MethodPost).
				Handle(relay.Forward(llm.APIFormatAnthropicMessage)),
		).
		// 图片接口没有对应的 axonhub APIFormat, 直接原样透传 JSON 或 multipart 正文。
		AddRoute(
			router.NewRoute("/images/generations", http.MethodPost).
				Handle(relay.ForwardImage("generations")),
		).
		AddRoute(
			router.NewRoute("/images/edits", http.MethodPost).
				Handle(relay.ForwardImage("edits")),
		).
		AddRoute(
			router.NewRoute("/images/variations", http.MethodPost).
				Handle(relay.ForwardImage("variations")),
		)
}
