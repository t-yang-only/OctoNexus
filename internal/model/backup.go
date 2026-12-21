package model

import "time"

// DBDump 是 Octopus 的数据库 JSON 导出格式。
// 导入采用增量语义: 新增不存在的行, 对带自然键的表按自然键跳过或覆盖。
type DBDump struct {
	Version    int       `json:"version"`
	ExportedAt time.Time `json:"exported_at"` // 导出时间, UTC。
	// IncludeLogs/IncludeStats 记录本次导出的选项, 仅作元数据; 导入以实际携带的数据表为准。
	IncludeLogs  bool `json:"include_logs,omitempty"`
	IncludeStats bool `json:"include_stats,omitempty"`

	Channels      []Channel      `json:"channels,omitempty"`       // 渠道数据。
	ChannelKeys   []ChannelKey   `json:"channel_keys,omitempty"`   // 渠道凭据数据。
	ChannelModels []ChannelModel `json:"channel_models,omitempty"` // 渠道模型数据。
	ChannelGrants []ChannelGrant `json:"channel_grants,omitempty"` // 渠道授权数据, 含统计。
	Groups        []Group        `json:"groups,omitempty"`         // 分组数据。
	GroupItems    []GroupItem    `json:"group_items,omitempty"`    // 分组成员数据。
	LLMInfos      []LLMInfo      `json:"llm_infos,omitempty"`      // 模型价格数据, 完整保留官方计价。
	APIKeys       []APIKey       `json:"api_keys,omitempty"`       // API Key 数据。
	Settings      []Setting      `json:"settings,omitempty"`       // 系统设置数据。

	Sites               []Site               `json:"sites,omitempty"`                 // 站点数据。
	SiteAccounts        []SiteAccount        `json:"site_accounts,omitempty"`         // 站点账号数据。
	SiteTokens          []SiteToken          `json:"site_tokens,omitempty"`           // 站点账号凭据数据。
	SiteUserGroups      []SiteUserGroup      `json:"site_user_groups,omitempty"`      // 站点账号分组数据。
	SiteModels          []SiteModel          `json:"site_models,omitempty"`           // 站点模型及路由数据。
	SiteChannelBindings []SiteChannelBinding `json:"site_channel_bindings,omitempty"` // 站点投影渠道绑定数据。

	ProxySubscriptions []ProxySubscription `json:"proxy_subscriptions,omitempty"` // Clash 订阅源配置。
	ProxyNodes         []ProxyNode         `json:"proxy_nodes,omitempty"`         // 订阅解析节点缓存。

	StatsTotal           []StatsTotal           `json:"stats_total,omitempty"`             // 总计统计。
	StatsDaily           []StatsDaily           `json:"stats_daily,omitempty"`             // 按天统计。
	StatsHourly          []StatsHourly          `json:"stats_hourly,omitempty"`            // 按小时统计。
	StatsAPIKey          []StatsAPIKey          `json:"stats_api_key,omitempty"`           // 按 API Key 统计。
	StatsSiteModelHourly []StatsSiteModelHourly `json:"stats_site_model_hourly,omitempty"` // 站点模型按小时统计。
	StatsGroupDaily      []StatsGroupDaily      `json:"stats_group_daily,omitempty"`       // Token 监控按天分组统计。
	StatsKeyDaily        []StatsKeyDaily        `json:"stats_key_daily,omitempty"`         // Token 监控按天渠道凭据统计。

	RequestLogs []RequestLog `json:"request_logs,omitempty"` // 统一请求日志 request_logs。
}

type DBImportResult struct {
	// RowsAffected contains the rows affected for each table operation (insert/upsert depending on table).
	RowsAffected map[string]int64 `json:"rows_affected"`
}
