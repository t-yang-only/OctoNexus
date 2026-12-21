package model

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// TextBody 是大正文列的类型: MySQL 的 TEXT 上限只有 64KB, 达不到日志 512KB 的截断长度,
// 写入时会报 Data too long; 因此该方言下改用 LONGTEXT, 其余方言仍然是 TEXT。
type TextBody string

// GormDBDataType 让同一份模型在不同方言下落成合适的列类型。
func (TextBody) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	if db.Dialector.Name() == "mysql" {
		return "LONGTEXT"
	}
	return "TEXT"
}

// RequestLog 是已完成请求的持久化记录。
// 进程内状态只保留最近少量请求供实时流展示, 历史查询一律走这张表。
type RequestLog struct {
	ID                      uint64    `json:"id" gorm:"primaryKey;autoIncrement"`                              // 数据库主键, 与进程内请求 ID 无关, 重启后不复用。
	RequestID               uint64    `json:"request_id" gorm:"index:idx_request_log_request_id"`              // 进程内请求 ID, 用于与实时状态流对齐。
	Status                  string    `json:"status" gorm:"size:16;not null;index:idx_request_log_status"`     // 终态: success / failed / canceled。
	StartedAt               time.Time `json:"started_at" gorm:"index:idx_request_log_started_at"`              // 请求到达时间, 也是保留期的判断依据。
	Duration                int64     `json:"duration"`                                                        // 请求总耗时, 单位纳秒。
	FirstTokenDuration      int64     `json:"first_token_duration"`                                            // 首个 token 耗时, 单位纳秒。
	StreamDuration          int64     `json:"stream_duration"`                                                 // 流式传输耗时, 单位纳秒。
	ResponseDuration        int64     `json:"response_duration"`                                               // 非流式完整响应耗时, 单位纳秒。
	Model                   string    `json:"model" gorm:"size:255;index:idx_request_log_model"`               // 客户端请求的模型名称, 即分组名称。
	ClientReasoningEffort   string    `json:"client_reasoning_effort" gorm:"size:64"`                          // 客户端入站解析出的原始思考等级。
	ReasoningEffort         string    `json:"reasoning_effort" gorm:"size:64"`                                 // 生效的上游思考等级(含渠道 ParamOverride 覆盖)。
	Protocol                uint8     `json:"protocol"`                                                        // 客户端协议位。
	GroupID                 int       `json:"group_id"`                                                        // 承载本请求的分组 ID。
	APIKeyID                int       `json:"api_key_id" gorm:"index:idx_request_log_api_key_id"`              // 发起请求的 API Key ID。
	APIKeyName              string    `json:"api_key_name" gorm:"size:255"`                                    // 发起请求时的 API Key 名称快照。
	PromptTokens            int64     `json:"prompt_tokens"`                                                   // 输入 token。
	CompletionTokens        int64     `json:"completion_tokens"`                                               // 输出 token。
	CachedTokens            int64     `json:"cached_tokens"`                                                   // 输入中命中缓存的部分。
	WriteCachedTokens       int64     `json:"write_cached_tokens"`                                             // 输入中写入缓存的部分。
	Cost                    float64   `json:"cost" gorm:"not null;default:0"`                                  // 请求累计费用, 保留官方计价结果。
	OutputChars             int       `json:"output_chars"`                                                    // 流式过程中的事件计数, 仅用于展示。
	Round                   int       `json:"round"`                                                           // 请求内经过的轮次总数。
	ChannelID               int       `json:"channel_id" gorm:"index:idx_request_log_channel_id"`              // 最终响应的渠道 ID。
	ChannelName             string    `json:"channel_name" gorm:"size:255"`                                    // 最终响应的渠道名称快照。
	KeyName                 string    `json:"key_name" gorm:"size:255"`                                        // 最终响应的渠道凭据名称快照。
	TargetChannelKey        string    `json:"target_channel_key" gorm:"size:512"`                              // 渠道名称与凭据名称的展示串, 以 " · " 分隔。
	TargetModel             string    `json:"target_model" gorm:"size:255;index:idx_request_log_target_model"` // 最终请求上游的模型名称。
	TargetProtocol          uint8     `json:"target_protocol"`                                                 // 最终一轮上游协议位。
	ClientIP                string    `json:"client_ip" gorm:"size:64;index:idx_request_log_client_ip"`        // 发起请求的客户端 IP。
	ClientType              string    `json:"client_type" gorm:"size:64;index:idx_request_log_client_type"`    // 识别出的客户端类型(如 Claude Code, Codex CLI, Cursor, cURL 等)。
	UserAgent               string    `json:"user_agent" gorm:"size:512"`                                      // 客户端原始 User-Agent(截断保存)。
	Cleared                 bool      `json:"-" gorm:"not null;default:false"`                                 // 是否已被清空历史: 列表隐藏, 统计仍计入。
	Error                   string    `json:"error" gorm:"type:text"`                                          // 终态错误原因, 成功时为空。
	RequestBody             TextBody  `json:"-"`                                                               // 客户端原始请求体, 只在详情接口返回。
	ResponseBody            TextBody  `json:"-"`                                                               // 聚合后的最终响应体, 只在详情接口返回。
	EffectiveRequestBody    TextBody  `json:"-"`                                                               // 实际发往上游的最终请求体, 只在详情接口返回。
	EffectiveRequestHeaders TextBody  `json:"-"`                                                               // 实际发往上游的请求头(敏感头已脱敏), 只在详情接口返回。
	EffectiveRequestURL     string    `json:"-" gorm:"size:2048"`                                              // 实际发往上游的请求地址(已脱敏), 只在详情接口返回。
	UpstreamResponseBody    TextBody  `json:"-"`                                                               // 上游返回的原始响应体(含错误正文), 只在详情接口返回。
}

// TableName 固定表名, 避免复数化规则把 RequestLog 变成 request_logs 之外的形状。
func (RequestLog) TableName() string { return "request_logs" }

// RequestLogDetail 是单条日志的详情: 概览字段加请求体与响应体。
// 正文在列表接口里一律不返回, 只有这里显式暴露, 以免分页查询拖动大字段。
type RequestLogDetail struct {
	RequestLog
	RequestBody             TextBody `json:"request_body"`              // 客户端原始请求体。
	ResponseBody            TextBody `json:"response_body"`             // 聚合后的最终响应体。
	EffectiveRequestBody    TextBody `json:"effective_request_body"`    // 实际发往上游的最终请求体。
	EffectiveRequestHeaders TextBody `json:"effective_request_headers"` // 实际发往上游的请求头(敏感头已脱敏)。
	EffectiveRequestURL     string   `json:"effective_request_url"`     // 实际发往上游的请求地址(已脱敏)。
	UpstreamResponseBody    TextBody `json:"upstream_response_body"`    // 上游返回的原始响应体。
}

// LogQuery 是日志列表与汇总统计共用的筛选条件; 零值字段表示不限制。
type LogQuery struct {
	StartAt    int64  `json:"start_at"`    // 起始时间, Unix 秒。
	EndAt      int64  `json:"end_at"`      // 结束时间, Unix 秒。
	Status     string `json:"status"`      // 终态: success / failed / canceled。
	Model      string `json:"model"`       // 客户端模型名称, 精确匹配。
	Channel    string `json:"channel"`     // 渠道名称, 精确匹配。
	ChannelIDs []int  `json:"channel_ids"` // 渠道 ID 多选筛选, 空表示不限制。
	APIKeyID   int    `json:"api_key_id"`  // API Key 主键, 0 表示不限制。
	Keyword    string `json:"keyword"`     // 在模型名, 渠道名, API Key 名与错误信息中模糊匹配。
	Page       int    `json:"page"`        // 页码, 从 1 开始。
	PageSize   int    `json:"page_size"`   // 每页条数。
}

// LogBucket 是一组按名称聚合的调用数据。
type LogBucket struct {
	Name     string  `json:"name"`      // 聚合维度取值, 渠道名或模型名。
	Requests int64   `json:"requests"`  // 调用次数。
	Success  int64   `json:"success"`   // 成功次数。
	Failed   int64   `json:"failed"`    // 失败次数。
	Input    int64   `json:"input"`     // 输入 token。
	Cached   int64   `json:"cached"`    // 命中的缓存 token。
	Output   int64   `json:"output"`    // 输出 token。
	Cost     float64 `json:"cost"`      // 累计费用。
	WaitTime int64   `json:"wait_time"` // 累计耗时, 单位毫秒。
}

// LogDayPoint 是汇总里按天聚合的一个点。
type LogDayPoint struct {
	Date     string  `json:"date"`      // 日期, 格式 20060102。
	Requests int64   `json:"requests"`  // 调用次数。
	Success  int64   `json:"success"`   // 成功次数。
	Failed   int64   `json:"failed"`    // 失败次数。
	Input    int64   `json:"input"`     // 输入 token。
	Output   int64   `json:"output"`    // 输出 token。
	Cost     float64 `json:"cost"`      // 累计费用。
	WaitTime int64   `json:"wait_time"` // 累计耗时, 单位毫秒。
}

// LogSummary 是筛选条件下的调用数据汇总, 与日志列表共用同一套条件。
type LogSummary struct {
	Requests       int64         `json:"requests"`         // 调用次数。
	Success        int64         `json:"success"`          // 成功次数。
	Failed         int64         `json:"failed"`           // 失败次数。
	Canceled       int64         `json:"canceled"`         // 取消次数。
	InputToken     int64         `json:"input_token"`      // 输入 token。
	CachedToken    int64         `json:"cached_token"`     // 命中缓存的输入 token。
	OutputToken    int64         `json:"output_token"`     // 输出 token。
	Cost           float64       `json:"cost"`             // 累计费用。
	WaitTime       int64         `json:"wait_time"`        // 累计耗时, 单位毫秒。
	AvgWaitTime    int64         `json:"avg_wait_time"`    // 平均耗时, 单位毫秒。
	FirstTokenTime int64         `json:"first_token_time"` // 平均首字耗时, 单位毫秒。
	ChannelCount   int64         `json:"channel_count"`    // 涉及的不同渠道数。
	ModelCount     int64         `json:"model_count"`      // 涉及的不同模型数。
	FirstStartedAt int64         `json:"first_started_at"` // 范围内最早的请求时间, Unix 秒, 无数据为 0。
	LastStartedAt  int64         `json:"last_started_at"`  // 范围内最晚的请求时间, Unix 秒, 无数据为 0。
	ByModel        []LogBucket   `json:"by_model"`         // 按模型聚合, 调用次数倒序。
	ByChannel      []LogBucket   `json:"by_channel"`       // 按渠道聚合, 调用次数倒序。
	ByDay          []LogDayPoint `json:"by_day"`           // 按天聚合, 日期正序。
}

// LogListResult 是日志列表的一页数据。
type LogListResult struct {
	Items    []RequestLog `json:"items"`
	Total    int64        `json:"total"`
	Page     int          `json:"page"`
	PageSize int          `json:"page_size"`
}

// LogStats 描述持久化日志的存量情况, 供设置页展示与清理前确认。
type LogStats struct {
	Total     int64 `json:"total"`     // 记录总数(仅未清空)。
	OldestAt  int64 `json:"oldest_at"` // 最早一条的时间, Unix 秒。
	NewestAt  int64 `json:"newest_at"` // 最新一条的时间, Unix 秒。
	Retention int   `json:"retention"` // 当前设置的保留天数, 0 表示永久保留。
}
