package relay

import (
	"strings"

	"github.com/tidwall/gjson"
)

// normalizeReasoningEffort 统一思考等级的读写口径: 去空白并转小写。
func normalizeReasoningEffort(effort string) string {
	return strings.ToLower(strings.TrimSpace(effort))
}

// extractEffectiveReasoningEffort 从实际发往上游的请求体中解析生效的思考等级。
// 覆盖 Anthropic output_config.effort, OpenAI Responses reasoning.effort 与 Chat reasoning_effort,
// 以及 Anthropic thinking 配置到等级的映射; 请求体中没有任何相关字段时返回空串。
func extractEffectiveReasoningEffort(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return ""
	}
	if effort := stringReasoningEffort(root.Get("output_config.effort")); effort != "" {
		return effort
	}
	if effort := stringReasoningEffort(root.Get("reasoning.effort")); effort != "" {
		return effort
	}
	if effort := stringReasoningEffort(root.Get("reasoning_effort")); effort != "" {
		return effort
	}
	return reasoningEffortFromThinking(root.Get("thinking"))
}

// stringReasoningEffort 只接受字符串形式的思考等级, 其他类型视为未设置。
func stringReasoningEffort(result gjson.Result) string {
	if !result.Exists() || result.Type != gjson.String {
		return ""
	}
	return normalizeReasoningEffort(result.Str)
}

// reasoningEffortFromThinking 按 Anthropic thinking 配置推导思考等级, 映射与 axonhub 入站转换保持一致:
// disabled 与 between_tools 视为 none, adaptive 默认 high, enabled 按 budget_tokens 分档, 未给预算时取 medium。
func reasoningEffortFromThinking(thinking gjson.Result) string {
	if !thinking.IsObject() {
		return ""
	}
	switch normalizeReasoningEffort(thinking.Get("type").String()) {
	case "disabled", "between_tools":
		return "none"
	case "adaptive":
		return "high"
	case "enabled":
		budget := thinking.Get("budget_tokens")
		if budget.Exists() && budget.Type == gjson.Number {
			tokens := budget.Int()
			if tokens > 0 {
				switch {
				case tokens <= 5000:
					return "low"
				case tokens <= 15000:
					return "medium"
				case tokens <= 30000:
					return "high"
				default:
					return "xhigh"
				}
			}
		}
		return "medium"
	default:
		return ""
	}
}
