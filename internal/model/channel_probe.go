package model

import "time"

// ChannelProbeResult 是单个渠道模型探测的结果。
// 上游失败也以该形状返回: OK 为假并带上状态码与原因, 供界面直接展示探测结论。
type ChannelProbeResult struct {
	OK         bool      `json:"ok"`          // 探测是否成功: 上游返回 2xx 时为真。
	ChannelID  int       `json:"channel_id"`  // 渠道主键。
	Model      string    `json:"model"`       // 被探测的渠道模型名称。
	KeyName    string    `json:"key_name"`    // 实际使用的渠道凭据名称。
	Protocol   Protocol  `json:"protocol"`    // 本次探测使用的协议位。
	StatusCode int       `json:"status_code"` // 上游 HTTP 状态码; 未取得响应时为 0。
	LatencyMS  int64     `json:"latency_ms"`  // 上游请求耗时毫秒数。
	Message    string    `json:"message"`     // 失败原因; 成功时为空字符串。
	CheckedAt  time.Time `json:"checked_at"`  // 探测完成时间, UTC。
}
