package relay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/tidwall/sjson"
)

// outboundCandidate 是同一成员本轮可尝试的一个上游协议候选。
type outboundCandidate struct {
	outbound    transformer.Outbound // 按目标协议构造的出站转换器。
	protocol    model.Protocol       // 目标上游协议。
	passthrough bool                 // 是否同协议原样透传。
}

// mainstreamChatProtocols 是参与自动协议兼容的主流协议, 保持 Chat -> Responses -> Anthropic 顺序。
var mainstreamChatProtocols = []model.Protocol{
	model.ProtocolOpenAIChatCompletion,
	model.ProtocolOpenAIResponse,
	model.ProtocolAnthropicMessage,
}

// chatProtocolMask 是三种支持跨协议转换与自动兜底的协议位掩码。
const chatProtocolMask = model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage

// buildOutboundTransformer 按目标协议与渠道配置的路径/方言/地址及凭据构造出站转换器。
func buildOutboundTransformer(channel model.Channel, channelKey model.ChannelKey, protocol model.Protocol) (transformer.Outbound, error) {
	key := auth.NewStaticKeyProvider(channelKey.Key)
	switch protocol {
	case model.ProtocolOpenAIChatCompletion:
		return openai.NewOutboundTransformerWithConfig(&openai.Config{PlatformType: openai.PlatformOpenAI, BaseURL: channel.BaseURL, EndpointPath: channel.OpenAIChatCompletionPath, APIKeyProvider: key})
	case model.ProtocolOpenAIResponse:
		return responses.NewOutboundTransformerWithConfig(&responses.Config{BaseURL: channel.BaseURL, EndpointPath: channel.OpenAIResponsePath, APIKeyProvider: key})
	case model.ProtocolAnthropicMessage:
		return anthropic.NewOutboundTransformerWithConfig(&anthropic.Config{Type: anthropic.PlatformDirect, BaseURL: channel.BaseURL, EndpointPath: channel.AnthropicMessagePath, APIKeyProvider: key})
	default:
		return nil, fmt.Errorf("unsupported chat protocol: %d", protocol)
	}
}

// buildOutboundCandidates 构造本轮成员按顺序尝试的出站协议候选:
//  1. 授权声明支持 want 时, want 同协议透传;
//  2. 授权声明的其余协议按原有转换优先级 Anthropic -> Responses -> Chat 排列;
//  3. 尚未声明的其余主流协议按 Chat -> Responses -> Anthropic 自动兜底, 落到 want 时仍直接透传。
//
// 图片协议不参与此处选路: 它没有跨协议转换余地, 由 ForwardImage 自行过滤成员并原样透传,
// 只登记图片协议的授权仍返回无可用聊天协议错误。
func buildOutboundCandidates(channel model.Channel, grant model.ChannelGrant, channelKey model.ChannelKey, want model.Protocol) ([]outboundCandidate, error) {
	if grant.Protocols&chatProtocolMask == 0 {
		return nil, fmt.Errorf("channel grant %d supports no chat protocol: %d", grant.ID, grant.Protocols)
	}
	var protocols []model.Protocol
	seen := make(map[model.Protocol]bool, len(mainstreamChatProtocols))
	add := func(protocol model.Protocol) {
		if protocol == 0 || protocol&chatProtocolMask == 0 || seen[protocol] {
			return
		}
		seen[protocol] = true
		protocols = append(protocols, protocol)
	}

	if want != 0 && grant.Protocols&want != 0 {
		add(want)
	}
	for _, protocol := range []model.Protocol{
		model.ProtocolAnthropicMessage,
		model.ProtocolOpenAIResponse,
		model.ProtocolOpenAIChatCompletion,
	} {
		if protocol != want && grant.Protocols&protocol != 0 {
			add(protocol)
		}
	}
	for _, protocol := range mainstreamChatProtocols {
		add(protocol)
	}
	modelName := ""
	if grant.ChannelModel != nil {
		modelName = grant.ChannelModel.Name
	}
	protocols = applyLearnedProtocolOrder(channel.ID, modelName, protocols)

	candidates := make([]outboundCandidate, 0, len(protocols))
	var lastErr error
	for _, protocol := range protocols {
		outbound, err := buildOutboundTransformer(channel, channelKey, protocol)
		if err != nil {
			lastErr = err
			continue
		}
		candidates = append(candidates, outboundCandidate{
			outbound:    outbound,
			protocol:    protocol,
			passthrough: protocol == want,
		})
	}
	if len(candidates) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("channel grant %d supports no chat protocol: %d", grant.ID, grant.Protocols)
	}
	return candidates, nil
}

// buildOutbound 保留原有按授权选择单个最优协议构造出站转换器的入口。
func buildOutbound(channel model.Channel, grant model.ChannelGrant, channelKey model.ChannelKey, want model.Protocol) (transformer.Outbound, model.Protocol, bool, error) {
	candidates, err := buildOutboundCandidates(channel, grant, channelKey, want)
	if err != nil {
		return nil, 0, false, err
	}
	first := candidates[0]
	return first.outbound, first.protocol, first.passthrough, nil
}

// clientHeaderPlaceholder 匹配自定义 Header 值中引用的客户端请求头
var clientHeaderPlaceholder = regexp.MustCompile(`\{client_header:[^}]+\}`)

// applyChannelConfig 按渠道配置覆盖上游请求的参数并追加自定义 Header; model 与 stream 由转发流程决定, 不允许覆盖。
func applyChannelConfig(channel model.Channel, request *httpclient.Request) error {
	if channel.ParamOverride != "" {
		body, err := applyParamOverride(channel.ParamOverride, request.Body)
		if err != nil {
			return err
		}
		request.Body = body
		if len(request.JSONBody) > 0 {
			request.JSONBody = slices.Clone(body)
		}
	}
	applyChannelCustomHeaders(request.Headers, channel.CustomHeader, request.Headers.Get)
	return nil
}

// applyParamOverride 把渠道参数覆盖应用到 JSON 请求体; model 与 stream 由转发流程决定, 不允许覆盖。
func applyParamOverride(paramOverride string, body []byte) ([]byte, error) {
	var overrides map[string]json.RawMessage
	if err := json.Unmarshal([]byte(paramOverride), &overrides); err != nil {
		return nil, fmt.Errorf("invalid channel parameter override: %w", err)
	}
	// 覆盖键可能自带点号或冒号, 转义后再作为 sjson 路径使用, 避免被解析成嵌套路径。
	escape := strings.NewReplacer("\\", "\\\\", ".", "\\.", ":", "\\:")
	for key, value := range overrides {
		if key == "model" || key == "stream" {
			continue
		}
		next, err := sjson.SetRawBytes(body, ":"+escape.Replace(key), value)
		if err != nil {
			return nil, fmt.Errorf("apply channel parameter %q: %w", key, err)
		}
		body = next
	}
	return body, nil
}

// applyChannelCustomHeaders 按渠道配置追加自定义 Header, 值中的 {client_header:xxx} 替换为客户端请求头 xxx 的实际值。
// 已经写入的认证等敏感 Header 不允许被自定义配置覆盖。
func applyChannelCustomHeaders(headers http.Header, customHeaders []model.CustomHeader, lookup func(string) string) {
	for _, header := range customHeaders {
		if header.HeaderKey == "" {
			continue
		}
		if headers.Get(header.HeaderKey) != "" && httpclient.IsSensitiveHeader(header.HeaderKey) {
			continue
		}
		// 值中的 {client_header:xxx} 片段替换为客户端请求头 xxx 的实际值。
		value := clientHeaderPlaceholder.ReplaceAllStringFunc(header.HeaderValue, func(placeholder string) string {
			if lookup == nil {
				return ""
			}
			return lookup(placeholder[len("{client_header:") : len(placeholder)-1])
		})
		headers.Set(header.HeaderKey, value)
	}
}
