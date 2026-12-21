package relay

import (
	"fmt"
	"strings"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
	"github.com/tidwall/gjson"
)

// 视频内容策略:
// axonhub 当前的跨协议转换不会完整保留视频片段: Responses 入站只识别 input_text/input_image/input_file,
// Responses 出站不输出 video_url, Anthropic 只支持 text/image_url, 混合消息中的 video_url 会被直接跳过。
// 为保证视频内容绝不被静默丢弃, 含视频片段的请求只允许同协议透传成员承载:
//   - 故障转移时跳过只能跨协议转换的成员, 且不写入共享冷却状态;
//   - 手动模式选中的成员若只能转换则直接返回明确错误;
//   - 分组内不存在支持客户端协议透传的成员时返回清晰错误, 不继续降级转换。
//
// requestContainsVideo 判断客户端请求是否携带视频内容片段。
func requestContainsVideo(format llm.APIFormat, body []byte) bool {
	if len(body) == 0 {
		return false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return false
	}
	if messagesContainVideo(root.Get("messages")) {
		return true
	}
	if format == llm.APIFormatOpenAIResponse || !root.Get("input").Exists() {
		if responsesInputContainsVideo(root.Get("input")) {
			return true
		}
	}
	return false
}

// pickGroupItemForVideo 为含视频内容的请求选择成员: 故障转移模式只考虑支持客户端协议透传的成员,
// 手动模式仍返回人工指定的成员并由调用方校验。
func pickGroupItemForVideo(group model.Group, protocol model.Protocol) model.GroupItem {
	if group.Mode == model.GroupModeManual {
		return pickGroupItem(group)
	}
	// 在进入路由锁之前先确定允许的成员, 避免持锁期间访问授权缓存。
	allowed := make(map[int]struct{}, len(group.Items))
	for _, item := range group.Items {
		grant, err := op.ChannelGrantGet(item.ChannelGrantID)
		if err != nil {
			// 授权暂不可用的成员保留给原有失败与等待逻辑处理, 不在此静默跳过。
			allowed[item.ID] = struct{}{}
			continue
		}
		if grant.Protocols&protocol != 0 {
			allowed[item.ID] = struct{}{}
		}
	}
	return pickGroupItemMatching(group, func(item model.GroupItem) bool {
		_, ok := allowed[item.ID]
		return ok
	})
}

// pickGroupItemForVideoWithCapacity 为含视频内容的请求选择成员并原子预占凭据并发槽。
// 故障转移与负载均衡模式仍只考虑支持客户端协议透传的成员, 手动模式由调用方在选中后校验协议;
// 凭据并发已满的成员跳过且不写入冷却, 全部已满时返回 capacityBlocked 等待槽释放。
func pickGroupItemForVideoWithCapacity(group model.Group, protocol model.Protocol, targets map[int]keyCapacityTarget) (model.GroupItem, *keyConcurrencySlot, bool) {
	if group.Mode == model.GroupModeManual {
		return pickGroupItemWithCapacity(group, targets, nil)
	}
	// 在进入路由锁之前先确定允许的成员, 避免持锁期间访问授权缓存。
	allowed := make(map[int]struct{}, len(group.Items))
	for _, item := range group.Items {
		grant, err := op.ChannelGrantGet(item.ChannelGrantID)
		if err != nil {
			// 授权暂不可用的成员保留给原有失败与等待逻辑处理, 不在此静默跳过。
			allowed[item.ID] = struct{}{}
			continue
		}
		if grant.Protocols&protocol != 0 {
			allowed[item.ID] = struct{}{}
		}
	}
	return pickGroupItemWithCapacity(group, targets, func(item model.GroupItem) bool {
		_, ok := allowed[item.ID]
		return ok
	})
}

// messagesContainVideo 检查 messages[].content[] 中是否存在视频片段。
func messagesContainVideo(messages gjson.Result) bool {
	if !messages.IsArray() {
		return false
	}
	found := false
	messages.ForEach(func(_, message gjson.Result) bool {
		if !message.IsObject() {
			return true
		}
		content := message.Get("content")
		if content.IsArray() && contentPartsContainVideo(content) {
			found = true
			return false
		}
		if content.IsObject() && contentPartsContainVideo(content.Get("items")) {
			found = true
			return false
		}
		return true
	})
	return found
}

// responsesInputContainsVideo 检查 Responses 的 input 数组或单条输入项中是否存在视频片段。
func responsesInputContainsVideo(input gjson.Result) bool {
	if !input.Exists() {
		return false
	}
	if input.IsArray() {
		found := false
		input.ForEach(func(_, item gjson.Result) bool {
			if responsesInputItemContainsVideo(item) {
				found = true
				return false
			}
			return true
		})
		return found
	}
	return responsesInputItemContainsVideo(input)
}

func responsesInputItemContainsVideo(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	if contentPartIsVideo(item) {
		return true
	}
	content := item.Get("content")
	if content.IsArray() && contentPartsContainVideo(content) {
		return true
	}
	if content.IsObject() && contentPartsContainVideo(content.Get("items")) {
		return true
	}
	return false
}

// contentPartsContainVideo 遍历内容片段数组, 判断是否存在视频类片段。
func contentPartsContainVideo(parts gjson.Result) bool {
	if !parts.IsArray() {
		return false
	}
	found := false
	parts.ForEach(func(_, part gjson.Result) bool {
		if contentPartIsVideo(part) {
			found = true
			return false
		}
		return true
	})
	return found
}

// contentPartIsVideo 识别 OpenAI Chat/Responses 与 Anthropic 中常见的视频内容片段形状。
func contentPartIsVideo(part gjson.Result) bool {
	if !part.IsObject() {
		return false
	}
	partType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
	switch partType {
	case "video_url", "input_video", "video", "video_url_delta":
		return true
	}
	if part.Get("video_url").Exists() {
		return true
	}
	// Responses 的消息项会嵌套一层 content 数组, 继续向内检查以识别其中的视频片段。
	content := part.Get("content")
	if content.IsArray() && contentPartsContainVideo(content) {
		return true
	}
	if content.IsObject() && contentPartsContainVideo(content.Get("items")) {
		return true
	}
	return false
}

// groupHasPassthroughMember 判断分组内是否仍有支持指定客户端协议(可同协议透传)的成员。
func groupHasPassthroughMember(group model.Group, protocol model.Protocol) bool {
	for _, item := range group.Items {
		grant, err := op.ChannelGrantGet(item.ChannelGrantID)
		if err != nil {
			continue
		}
		if grant.Protocols&protocol != 0 {
			return true
		}
	}
	return false
}

// protocolLabel 返回协议的中文展示名, 用于视频透传失败时的清晰错误信息。
func protocolLabel(protocol model.Protocol) string {
	switch protocol {
	case model.ProtocolOpenAIChatCompletion:
		return "OpenAI Chat"
	case model.ProtocolOpenAIResponse:
		return "OpenAI Responses"
	case model.ProtocolAnthropicMessage:
		return "Anthropic Messages"
	default:
		return fmt.Sprintf("protocol(%d)", protocol)
	}
}

// videoPassthroughRequiredError 构造视频内容无法跨协议转换时的错误说明。
func videoPassthroughRequiredError(protocol model.Protocol, channelName, modelName string) error {
	return fmt.Errorf(
		"video content requires same-protocol passthrough for %s and cannot be safely converted; channel %q model %q does not support %s passthrough",
		protocolLabel(protocol), channelName, modelName, protocolLabel(protocol),
	)
}

// videoNoPassthroughMemberError 构造分组内没有可透传视频内容的成员时的错误说明。
func videoNoPassthroughMemberError(protocol model.Protocol) error {
	return fmt.Errorf(
		"video content cannot be converted across protocols: no group member supports %s passthrough",
		protocolLabel(protocol),
	)
}
