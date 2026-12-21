package model

// StatsGroupDaily 是按天与分组维度聚合的 Token 监控数据。
// 主键为日期 + 分组键: 分组键优先按分组主键稳定标识, 无主键时回落到分组名称。
type StatsGroupDaily struct {
	Date             string  `json:"date" gorm:"primaryKey;size:8"`        // 统计日期, 格式 20060102, 取请求开始时间的本地时区日期。
	GroupKey         string  `json:"group_key" gorm:"primaryKey;size:320"` // 分组键: group:<group_id> 或 name:<group_name>。
	GroupID          int     `json:"group_id"`                             // 分组主键, 无主键时为 0。
	GroupName        string  `json:"group_name" gorm:"size:255"`           // 分组名称快照, 取最新值。
	InputToken       int64   `json:"input_token" gorm:"bigint"`            // 输入 token 总数, 含缓存命中与写入部分。
	OutputToken      int64   `json:"output_token" gorm:"bigint"`           // 输出 token 总数。
	CachedToken      int64   `json:"cached_token" gorm:"bigint"`           // 输入中命中缓存的 token 数。
	WriteCachedToken int64   `json:"write_cached_token" gorm:"bigint"`     // 输入中写入缓存的 token 数。
	InputCost        float64 `json:"input_cost" gorm:"type:real"`          // 输入费用。
	OutputCost       float64 `json:"output_cost" gorm:"type:real"`         // 输出费用。
	WaitTime         int64   `json:"wait_time" gorm:"bigint"`              // 累计耗时, 单位毫秒。
	RequestSuccess   int64   `json:"request_success" gorm:"bigint"`        // 成功请求数。
	RequestFailed    int64   `json:"request_failed" gorm:"bigint"`         // 失败请求数, 含取消。
}

// TableName 固定表名, 避免复数化规则漂移。
func (StatsGroupDaily) TableName() string { return "stats_group_dailies" }

// StatsKeyDaily 是按天与渠道凭据维度聚合的 Token 监控数据。
// 主键为日期 + 凭据键: 凭据键优先按凭据主键稳定标识, 无主键时回落到渠道与凭据名称。
type StatsKeyDaily struct {
	Date             string  `json:"date" gorm:"primaryKey;size:8"`      // 统计日期, 格式 20060102, 取请求开始时间的本地时区日期。
	KeyKey           string  `json:"key_key" gorm:"primaryKey;size:320"` // 凭据键: key:<key_id> 或 keyname:<channel_id>:<key_name>。
	ChannelID        int     `json:"channel_id"`                         // 渠道主键。
	ChannelName      string  `json:"channel_name" gorm:"size:255"`       // 渠道名称快照, 取最新值。
	KeyID            int     `json:"key_id"`                             // 渠道凭据主键, 无主键时为 0。
	KeyName          string  `json:"key_name" gorm:"size:255"`           // 渠道凭据名称快照, 取最新值。
	InputToken       int64   `json:"input_token" gorm:"bigint"`          // 输入 token 总数, 含缓存命中与写入部分。
	OutputToken      int64   `json:"output_token" gorm:"bigint"`         // 输出 token 总数。
	CachedToken      int64   `json:"cached_token" gorm:"bigint"`         // 输入中命中缓存的 token 数。
	WriteCachedToken int64   `json:"write_cached_token" gorm:"bigint"`   // 输入中写入缓存的 token 数。
	InputCost        float64 `json:"input_cost" gorm:"type:real"`        // 输入费用。
	OutputCost       float64 `json:"output_cost" gorm:"type:real"`       // 输出费用。
	WaitTime         int64   `json:"wait_time" gorm:"bigint"`            // 累计耗时, 单位毫秒。
	RequestSuccess   int64   `json:"request_success" gorm:"bigint"`      // 成功请求数。
	RequestFailed    int64   `json:"request_failed" gorm:"bigint"`       // 失败请求数, 含取消。
}

// TableName 固定表名, 避免复数化规则漂移。
func (StatsKeyDaily) TableName() string { return "stats_key_dailies" }
