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

// ChannelConcurrencyProbeWave 记录单轮并发探测的实测结果。
type ChannelConcurrencyProbeWave struct {
	Concurrency  int    `json:"concurrency"`            // 本轮同时发起的请求数。
	Succeeded    int    `json:"succeeded"`              // 上游成功接纳（2xx 且无错误负载）的请求数。
	RateLimited  int    `json:"rate_limited"`           // 命中并发/速率限制（429/503/529 或限流文案）的请求数。
	Failed       int    `json:"failed"`                 // 其他失败（4xx/5xx/超时/传输错误）的请求数。
	AvgLatencyMS int64  `json:"avg_latency_ms"`         // 本轮请求平均首响应耗时毫秒数。
	MaxLatencyMS int64  `json:"max_latency_ms"`         // 本轮请求最大首响应耗时毫秒数。
	SampleError  string `json:"sample_error,omitempty"` // 脱敏后的首个失败原因摘要。
}

// ChannelConcurrencyProbeResult 是渠道单 Key 自动并发上限探测的汇总结果。
// 探测只读配置或使用表单草稿配置, 不写入请求日志也不影响运行态统计或冷却。
type ChannelConcurrencyProbeResult struct {
	OK                     bool                          `json:"ok"`                      // 单并发基线探测是否通过。
	ChannelID              int                           `json:"channel_id"`              // 已保存渠道主键; 草稿态探测时为 0。
	Model                  string                        `json:"model"`                   // 本次探测使用的模型名称。
	KeyName                string                        `json:"key_name"`                // 被探测凭据名称。
	Protocol               Protocol                      `json:"protocol"`                // 实际生效的上游协议位。
	MaxProbe               int                           `json:"max_probe"`               // 本次探测设置的并发上限天花板。
	RecommendedConcurrency int                           `json:"recommended_concurrency"` // 探测得到的推荐并发上限（最高全部通过的并发数; 失败为 0）。
	ReachedCeiling         bool                          `json:"reached_ceiling"`         // 是否在 max_probe 仍全部通过（实际并发上限 >= max_probe）。
	ElapsedMS              int64                         `json:"elapsed_ms"`              // 全部探测轮次总耗时毫秒数。
	Message                string                        `json:"message"`                 // 失败或补充说明（已脱敏）。
	Waves                  []ChannelConcurrencyProbeWave `json:"waves"`                   // 按执行顺序记录的每轮探测明细。
	CheckedAt              time.Time                     `json:"checked_at"`              // 探测完成时间, UTC。
}
