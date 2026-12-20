package model

// StatsSiteModelHourly 站点渠道按小时聚合的请求统计,
// 用于站点渠道页折线图, 覆盖任意时间跨度的可用性趋势。
type StatsSiteModelHourly struct {
	Hour          int    `json:"hour" gorm:"primaryKey;autoIncrement:false;index:idx_stats_site_model_account_hour,priority:2"`
	SiteAccountID int    `json:"site_account_id" gorm:"primaryKey;index:idx_stats_site_model_account_hour,priority:1"`
	GroupKey      string `json:"group_key" gorm:"primaryKey;type:varchar(128)"`
	ModelName     string `json:"model_name" gorm:"primaryKey;type:varchar(128)"`
	Date          string `json:"date" gorm:"not null;type:varchar(8)"`
	LastRequestAt int64  `json:"last_request_at" gorm:"not null;default:0"`
	StatsMetrics
}
