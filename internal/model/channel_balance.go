package model

// ChannelBalance 是渠道下单个凭据的余额查询结果; 只含展示字段, 不含凭据明文。
// CheckedAt 统一为 Unix 秒, 与请求日志等接口的时间字段保持一致。
type ChannelBalance struct {
	KeyID     int     `json:"key_id"`     // 凭据主键。
	KeyName   string  `json:"key_name"`   // 凭据名称。
	Enabled   bool    `json:"enabled"`    // 凭据是否启用; 禁用的凭据不发网络请求。
	Supported bool    `json:"supported"`  // 当前渠道服务商是否支持余额查询。
	Provider  string  `json:"provider"`   // 识别出的服务商标识; 不支持时为空。
	Currency  string  `json:"currency"`   // 余额币种。
	Balance   float64 `json:"balance"`    // 当前余额。
	Used      float64 `json:"used"`       // 已使用金额; 上游未提供时为 0。
	Total     float64 `json:"total"`      // 总额度; 上游未区分总额与余额时等于余额。
	Message   string  `json:"message"`    // 未查询或查询失败的原因; 成功时为空, 不含凭据明文。
	CheckedAt int64   `json:"checked_at"` // 结果生成时间, Unix 秒。
}
