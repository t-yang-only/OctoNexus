package op

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

const (
	defaultChannelStatusRecentLimit = 60
	maxChannelStatusRecentLimit     = 120
	maxAutoDiscoveredStatusTargets  = 24
	maxClientAnalyticsIPRows        = 200
)

// ChannelStatusRecentRecord 是状态条上的单次请求明细, 按时间正序(PAST -> NOW)返回。
type ChannelStatusRecentRecord struct {
	ID         uint64  `json:"id"`
	StartedAt  string  `json:"started_at"`
	Status     string  `json:"status"`
	LatencyMS  int64   `json:"latency_ms"`
	TTFTMS     int64   `json:"ttft_ms"`
	TPS        float64 `json:"tps"`
	Tokens     int64   `json:"tokens"`
	Protocol   uint8   `json:"protocol"`
	ClientIP   string  `json:"client_ip,omitempty"`
	ClientType string  `json:"client_type,omitempty"`
	Error      string  `json:"error,omitempty"`
}

// ChannelModelStatusCard 描述单个「渠道 + 模型」在时间窗内的完整健康度、速度与错误率统计。
type ChannelModelStatusCard struct {
	ChannelID      int                         `json:"channel_id"`
	ChannelName    string                      `json:"channel_name"`
	ChannelEnabled bool                        `json:"channel_enabled"`
	ModelName      string                      `json:"model_name"`
	Label          string                      `json:"label,omitempty"`
	Protocols      uint8                       `json:"protocols"`
	Pinned         bool                        `json:"pinned"`
	Health         string                      `json:"health"` // operational | degraded | outage | nodata
	Requests       int64                       `json:"requests"`
	Success        int64                       `json:"success"`
	Failed         int64                       `json:"failed"`
	Canceled       int64                       `json:"canceled"`
	Availability   float64                     `json:"availability"` // 0..100
	ErrorRate      float64                     `json:"error_rate"`   // 0..100
	AvgLatencyMS   int64                       `json:"avg_latency_ms"`
	P50LatencyMS   int64                       `json:"p50_latency_ms"`
	P95LatencyMS   int64                       `json:"p95_latency_ms"`
	AvgTTFTMS      int64                       `json:"avg_ttft_ms"`
	P95TTFTMS      int64                       `json:"p95_ttft_ms"`
	AvgTPS         float64                     `json:"avg_tps"`
	TotalTokens    int64                       `json:"total_tokens"`
	InputTokens    int64                       `json:"input_tokens"`
	OutputTokens   int64                       `json:"output_tokens"`
	CachedTokens   int64                       `json:"cached_tokens"`
	Cost           float64                     `json:"cost"`
	LastStatus     string                      `json:"last_status,omitempty"`
	LastError      string                      `json:"last_error,omitempty"`
	LastRequestAt  int64                       `json:"last_request_at"`
	Recent         []ChannelStatusRecentRecord `json:"recent"`
}

// ChannelStatusMonitorResult 是 GET /api/v1/monitor/channel-status 的响应负载。
type ChannelStatusMonitorResult struct {
	Days          int                         `json:"days"`
	Mode          string                      `json:"mode"`           // pinned | auto（兼容字段）
	DiscoveryMode string                      `json:"discovery_mode"` // auto(有调用自动建立) | manual(仅手动配置)
	OverallStatus string                      `json:"overall_status"` // operational | degraded | outage | nodata
	GeneratedAt   int64                       `json:"generated_at"`
	Targets       []model.ChannelStatusTarget `json:"targets"`
	Items         []ChannelModelStatusCard    `json:"items"`
}

// ClientAnalyticsSummary 是客户端与 IP 维度的顶部汇总指标。
type ClientAnalyticsSummary struct {
	TotalRequests     int64   `json:"total_requests"`
	Success           int64   `json:"success"`
	Failed            int64   `json:"failed"`
	Canceled          int64   `json:"canceled"`
	ErrorRate         float64 `json:"error_rate"`
	UniqueIPs         int     `json:"unique_ips"`
	UniqueClientTypes int     `json:"unique_client_types"`
	TotalTokens       int64   `json:"total_tokens"`
	InputTokens       int64   `json:"input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	CachedTokens      int64   `json:"cached_tokens"`
	Cost              float64 `json:"cost"`
	AvgLatencyMS      int64   `json:"avg_latency_ms"`
}

// ClientTypeStat 是单个客户端类型的聚合指标。
type ClientTypeStat struct {
	ClientType   string  `json:"client_type"`
	Requests     int64   `json:"requests"`
	Success      int64   `json:"success"`
	Failed       int64   `json:"failed"`
	Canceled     int64   `json:"canceled"`
	ErrorRate    float64 `json:"error_rate"`
	Share        float64 `json:"share"`
	UniqueIPs    int     `json:"unique_ips"`
	AvgLatencyMS int64   `json:"avg_latency_ms"`
	AvgTTFTMS    int64   `json:"avg_ttft_ms"`
	AvgTPS       float64 `json:"avg_tps"`
	TotalTokens  int64   `json:"total_tokens"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	Cost         float64 `json:"cost"`
	TopModel     string  `json:"top_model"`
	LastSeenAt   int64   `json:"last_seen_at"`
}

// ClientIPStat 是单个调用 IP 的聚合指标。
type ClientIPStat struct {
	ClientIP      string   `json:"client_ip"`
	Requests      int64    `json:"requests"`
	Success       int64    `json:"success"`
	Failed        int64    `json:"failed"`
	Canceled      int64    `json:"canceled"`
	ErrorRate     float64  `json:"error_rate"`
	Share         float64  `json:"share"`
	AvgLatencyMS  int64    `json:"avg_latency_ms"`
	TotalTokens   int64    `json:"total_tokens"`
	InputTokens   int64    `json:"input_tokens"`
	OutputTokens  int64    `json:"output_tokens"`
	Cost          float64  `json:"cost"`
	TopClientType string   `json:"top_client_type"`
	ClientTypes   []string `json:"client_types"`
	TopModel      string   `json:"top_model"`
	TopAPIKey     string   `json:"top_api_key"`
	LastSeenAt    int64    `json:"last_seen_at"`
}

// ClientAnalyticsResult 是 GET /api/v1/monitor/clients 的响应负载。
type ClientAnalyticsResult struct {
	Days         int                    `json:"days"`
	StartAt      int64                  `json:"start_at"`
	EndAt        int64                  `json:"end_at"`
	Summary      ClientAnalyticsSummary `json:"summary"`
	ByClientType []ClientTypeStat       `json:"by_client_type"`
	ByClientIP   []ClientIPStat         `json:"by_client_ip"`
}

func channelStatusPairKey(channelID int, modelName string) string {
	return fmt.Sprintf("%d:%s", channelID, strings.TrimSpace(modelName))
}

func upsertMonitorSetting(ctx context.Context, key model.SettingKey, value string) error {
	if err := SettingSetString(key, value); err != nil {
		conn := db.GetDB().WithContext(ctx)
		setting := model.Setting{Key: key, Value: value}
		if saveErr := conn.Save(&setting).Error; saveErr != nil {
			return fmt.Errorf("save %s: %w", key, saveErr)
		}
		settingCache.Set(key, value)
	}
	return nil
}

func readMonitorSetting(ctx context.Context, key model.SettingKey) string {
	if raw, err := SettingGetString(key); err == nil {
		return raw
	}
	var row model.Setting
	if dbErr := db.GetDB().WithContext(ctx).Where("key = ?", key).First(&row).Error; dbErr == nil {
		return row.Value
	}
	return ""
}

// MonitorChannelStatusModeGet 读取渠道监控发现模式（auto / manual，默认 auto）。
func MonitorChannelStatusModeGet(ctx context.Context) string {
	raw := readMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusMode)
	mode, err := model.NormalizeMonitorChannelStatusMode(raw)
	if err != nil {
		return model.MonitorChannelStatusModeAuto
	}
	return mode
}

// MonitorChannelStatusModeSave 校验并持久化渠道监控发现模式（auto / manual）。
func MonitorChannelStatusModeSave(ctx context.Context, rawMode string) (string, error) {
	mode, err := model.NormalizeMonitorChannelStatusMode(rawMode)
	if err != nil {
		return "", err
	}
	if err := upsertMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusMode, mode); err != nil {
		return "", err
	}
	return mode, nil
}

// MonitorChannelStatusDismissedGet 读取已手动删除的自动监控项时间戳映射。
func MonitorChannelStatusDismissedGet(ctx context.Context) map[string]int64 {
	raw := readMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusDismissed)
	m, err := model.ParseMonitorChannelStatusDismissed(raw)
	if err != nil {
		return map[string]int64{}
	}
	return m
}

func saveMonitorChannelStatusDismissed(ctx context.Context, m map[string]int64) error {
	// 防止长期累积超限，超出上限时保留最新的记录。
	const maxDismissed = 500
	if len(m) > maxDismissed {
		type kv struct {
			k  string
			ts int64
		}
		list := make([]kv, 0, len(m))
		for k, ts := range m {
			list = append(list, kv{k: k, ts: ts})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ts > list[j].ts })
		trimmed := make(map[string]int64, maxDismissed)
		for _, item := range list[:maxDismissed] {
			trimmed[item.k] = item.ts
		}
		m = trimmed
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return upsertMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusDismissed, string(encoded))
}

// MonitorChannelStatusTargetsGet 读取持久化的渠道状态监控目标列表。
func MonitorChannelStatusTargetsGet(ctx context.Context) ([]model.ChannelStatusTarget, error) {
	raw := readMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusTargets)
	targets, err := model.ParseMonitorChannelStatusTargets(raw)
	if err != nil {
		return []model.ChannelStatusTarget{}, nil
	}
	return targets, nil
}

// MonitorChannelStatusTargetsSave 校验并持久化渠道状态监控目标列表；新固定的项会同步移除删除标记。
func MonitorChannelStatusTargetsSave(ctx context.Context, items []model.ChannelStatusTarget) ([]model.ChannelStatusTarget, error) {
	normalized, err := model.NormalizeMonitorChannelStatusTargets(items)
	if err != nil {
		return nil, err
	}
	encoded, err := model.MarshalMonitorChannelStatusTargets(normalized)
	if err != nil {
		return nil, err
	}
	if err := upsertMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusTargets, encoded); err != nil {
		return nil, err
	}
	if len(normalized) > 0 {
		dismissed := MonitorChannelStatusDismissedGet(ctx)
		changed := false
		for _, t := range normalized {
			pk := channelStatusPairKey(t.ChannelID, t.ModelName)
			if _, ok := dismissed[pk]; ok {
				delete(dismissed, pk)
				changed = true
			}
		}
		if changed {
			_ = saveMonitorChannelStatusDismissed(ctx, dismissed)
		}
	}
	return normalized, nil
}

// MonitorChannelStatusItemDelete 删除单个渠道模型监控项：
// 若存在于手动目标列表中则移除；同时记录删除时间戳，使自动发现项立即隐藏（后续在自动模式下若产生新调用会自动重新建立监控）。
func MonitorChannelStatusItemDelete(ctx context.Context, channelID int, modelName string) ([]model.ChannelStatusTarget, error) {
	modelName = strings.TrimSpace(modelName)
	if channelID <= 0 || modelName == "" {
		return nil, fmt.Errorf("channel_id and model_name are required")
	}
	savedTargets, err := MonitorChannelStatusTargetsGet(ctx)
	if err != nil {
		return nil, err
	}
	filtered := make([]model.ChannelStatusTarget, 0, len(savedTargets))
	removedPinned := false
	for _, t := range savedTargets {
		if t.ChannelID == channelID && t.ModelName == modelName {
			removedPinned = true
			continue
		}
		filtered = append(filtered, t)
	}
	if removedPinned {
		encoded, err := model.MarshalMonitorChannelStatusTargets(filtered)
		if err != nil {
			return nil, err
		}
		if err := upsertMonitorSetting(ctx, model.SettingKeyMonitorChannelStatusTargets, encoded); err != nil {
			return nil, err
		}
	}
	dismissed := MonitorChannelStatusDismissedGet(ctx)
	dismissed[channelStatusPairKey(channelID, modelName)] = time.Now().Unix()
	if err := saveMonitorChannelStatusDismissed(ctx, dismissed); err != nil {
		return nil, err
	}
	return filtered, nil
}

// statusLogRow 是监控聚合查询读取的轻量投影, 避免加载任何大体积正文列。
type statusLogRow struct {
	ID                 uint64
	Status             string
	StartedAt          time.Time
	Duration           int64
	FirstTokenDuration int64
	StreamDuration     int64
	ResponseDuration   int64
	Model              string
	APIKeyName         string
	PromptTokens       int64
	CompletionTokens   int64
	CachedTokens       int64
	Cost               float64
	ChannelID          int
	ChannelName        string
	TargetModel        string
	TargetProtocol     uint8
	ClientIP           string
	ClientType         string
	Error              string
}

type channelMetaSnapshot struct {
	ID            int
	Name          string
	Enabled       bool
	ModelProtoMap map[string]uint8
}

func loadChannelMetaSnapshots(ctx context.Context) map[int]*channelMetaSnapshot {
	conn := db.GetDB().WithContext(ctx)
	result := make(map[int]*channelMetaSnapshot)

	var channels []struct {
		ID      int
		Name    string
		Enabled bool
	}
	if err := conn.Table("channels").Select("id, name, enabled").Find(&channels).Error; err == nil {
		for _, ch := range channels {
			result[ch.ID] = &channelMetaSnapshot{
				ID:            ch.ID,
				Name:          ch.Name,
				Enabled:       ch.Enabled,
				ModelProtoMap: make(map[string]uint8),
			}
		}
	}

	var grantRows []struct {
		ChannelID int
		ModelName string
		Protocols uint8
	}
	if err := conn.Table("channel_grants").
		Select("channel_grants.channel_id AS channel_id, channel_models.name AS model_name, channel_grants.protocols AS protocols").
		Joins("JOIN channel_models ON channel_models.id = channel_grants.model_id").
		Find(&grantRows).Error; err == nil {
		for _, row := range grantRows {
			snap, ok := result[row.ChannelID]
			if !ok {
				continue
			}
			snap.ModelProtoMap[row.ModelName] |= row.Protocols
		}
	}
	return result
}

// RequestLogChannelModelStatus 按指定(或自动发现的)渠道+模型目标计算延迟、首字、输出速度、错误率与近 N 次状态条。
func RequestLogChannelModelStatus(ctx context.Context, days int, recentLimit int) (*ChannelStatusMonitorResult, error) {
	if days < 1 {
		days = 7
	}
	if recentLimit <= 0 {
		recentLimit = defaultChannelStatusRecentLimit
	}
	if recentLimit > maxChannelStatusRecentLimit {
		recentLimit = maxChannelStatusRecentLimit
	}

	now := time.Now()
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)

	savedTargets, err := MonitorChannelStatusTargetsGet(ctx)
	if err != nil {
		return nil, err
	}
	discoveryMode := MonitorChannelStatusModeGet(ctx)
	dismissed := MonitorChannelStatusDismissedGet(ctx)

	var rows []statusLogRow
	if err := db.GetDB().WithContext(ctx).
		Model(&model.RequestLog{}).
		Select("id, status, started_at, duration, first_token_duration, stream_duration, response_duration, model, api_key_name, prompt_tokens, completion_tokens, cached_tokens, cost, channel_id, channel_name, target_model, target_protocol, client_ip, client_type, error").
		Where("started_at >= ? AND channel_id > 0", cutoff).
		Order("started_at ASC, id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("query channel status logs: %w", err)
	}

	type pairKey struct {
		channelID int
		modelName string
	}
	grouped := make(map[pairKey][]statusLogRow)
	for _, row := range rows {
		// 仅统计渠道实际被调用的上游模型(TargetModel); 未路由到具体上游模型的记录不生成伪模型卡片。
		modelName := strings.TrimSpace(row.TargetModel)
		if modelName == "" {
			continue
		}
		key := pairKey{channelID: row.ChannelID, modelName: modelName}
		grouped[key] = append(grouped[key], row)
	}

	channelMeta := loadChannelMetaSnapshots(ctx)

	type targetEntry struct {
		target model.ChannelStatusTarget
		pinned bool
	}

	mode := "auto"
	if discoveryMode == model.MonitorChannelStatusModeManual || len(savedTargets) > 0 {
		mode = "pinned"
	}

	// 1. 已在监控管理中配置的「渠道 + 模型」始终展示（按配置顺序排在前面，即使暂无调用）。
	seen := make(map[pairKey]struct{}, len(savedTargets))
	entries := make([]targetEntry, 0, len(savedTargets)+len(grouped))
	for _, target := range savedTargets {
		key := pairKey{channelID: target.ChannelID, modelName: target.ModelName}
		seen[key] = struct{}{}
		entries = append(entries, targetEntry{target: target, pinned: true})
	}

	// 2. 自动模式下，自动追加在时间窗内实际发生过调用的「渠道 + 模型」；
	// 若曾被手动删除且之后无新调用则保持隐藏，之后产生新调用会自动重新建立监控（仅统计删除后的新记录）。
	// 手动模式下跳过自动发现，仅展示手动配置的监控项。
	autoBuckets := make(map[pairKey][]statusLogRow)
	if discoveryMode == model.MonitorChannelStatusModeAuto {
		type discovered struct {
			key   pairKey
			count int
			last  time.Time
		}
		extra := make([]discovered, 0, len(grouped))
		for k, bucket := range grouped {
			if _, exists := seen[k]; exists || len(bucket) == 0 {
				continue
			}
			effectiveBucket := bucket
			if dismissedAt := dismissed[channelStatusPairKey(k.channelID, k.modelName)]; dismissedAt > 0 {
				filtered := make([]statusLogRow, 0, len(bucket))
				for _, row := range bucket {
					if row.StartedAt.Unix() > dismissedAt {
						filtered = append(filtered, row)
					}
				}
				if len(filtered) == 0 {
					continue
				}
				effectiveBucket = filtered
			}
			autoBuckets[k] = effectiveBucket
			extra = append(extra, discovered{
				key:   k,
				count: len(effectiveBucket),
				last:  effectiveBucket[len(effectiveBucket)-1].StartedAt,
			})
		}
		sort.Slice(extra, func(i, j int) bool {
			if extra[i].count != extra[j].count {
				return extra[i].count > extra[j].count
			}
			if !extra[i].last.Equal(extra[j].last) {
				return extra[i].last.After(extra[j].last)
			}
			if extra[i].key.channelID != extra[j].key.channelID {
				return extra[i].key.channelID < extra[j].key.channelID
			}
			return extra[i].key.modelName < extra[j].key.modelName
		})
		if len(extra) > maxAutoDiscoveredStatusTargets {
			extra = extra[:maxAutoDiscoveredStatusTargets]
		}
		for _, d := range extra {
			entries = append(entries, targetEntry{
				target: model.ChannelStatusTarget{
					ChannelID: d.key.channelID,
					ModelName: d.key.modelName,
				},
				pinned: false,
			})
		}
	}

	items := make([]ChannelModelStatusCard, 0, len(entries))
	hasAnyData := false
	anyOutage := false
	anyDegraded := false
	var overallTotal, overallSuccess int64

	for _, entry := range entries {
		key := pairKey{channelID: entry.target.ChannelID, modelName: entry.target.ModelName}
		bucket := grouped[key]
		if !entry.pinned {
			if filtered, ok := autoBuckets[key]; ok {
				bucket = filtered
			}
		}
		meta := channelMeta[entry.target.ChannelID]

		card := buildChannelModelStatusCard(entry.target, bucket, meta, entry.pinned, recentLimit)
		items = append(items, card)

		if card.Requests > 0 {
			hasAnyData = true
			overallTotal += card.Requests
			overallSuccess += card.Success
		}
		switch card.Health {
		case "outage":
			anyOutage = true
		case "degraded":
			anyDegraded = true
		}
	}

	overallStatus := "nodata"
	if hasAnyData {
		overallAvail := 100.0
		if overallTotal > 0 {
			overallAvail = float64(overallSuccess) * 100.0 / float64(overallTotal)
		}
		switch {
		case anyOutage || overallAvail < 80:
			overallStatus = "outage"
		case anyDegraded || overallAvail < 97:
			overallStatus = "degraded"
		default:
			overallStatus = "operational"
		}
	}

	return &ChannelStatusMonitorResult{
		Days:          days,
		Mode:          mode,
		DiscoveryMode: discoveryMode,
		OverallStatus: overallStatus,
		GeneratedAt:   now.Unix(),
		Targets:       savedTargets,
		Items:         items,
	}, nil
}

func buildChannelModelStatusCard(
	target model.ChannelStatusTarget,
	bucket []statusLogRow,
	meta *channelMetaSnapshot,
	pinned bool,
	recentLimit int,
) ChannelModelStatusCard {
	card := ChannelModelStatusCard{
		ChannelID:   target.ChannelID,
		ChannelName: fmt.Sprintf("#%d", target.ChannelID),
		ModelName:   target.ModelName,
		Label:       target.Label,
		Pinned:      pinned,
		Health:      "nodata",
		Recent:      make([]ChannelStatusRecentRecord, 0),
	}
	if meta != nil {
		if strings.TrimSpace(meta.Name) != "" {
			card.ChannelName = meta.Name
		}
		card.ChannelEnabled = meta.Enabled
		card.Protocols = meta.ModelProtoMap[target.ModelName]
	}

	if len(bucket) == 0 {
		return card
	}

	latencies := make([]int64, 0, len(bucket))
	ttfts := make([]int64, 0, len(bucket))
	var latencySum, ttftSum int64
	var tpsTokens int64
	var tpsSeconds float64

	for _, row := range bucket {
		if card.ChannelName == fmt.Sprintf("#%d", target.ChannelID) && strings.TrimSpace(row.ChannelName) != "" {
			card.ChannelName = row.ChannelName
		}
		if row.TargetProtocol != 0 {
			card.Protocols |= row.TargetProtocol
		}

		card.Requests++
		switch row.Status {
		case "success":
			card.Success++
		case "canceled":
			card.Canceled++
		default:
			card.Failed++
		}

		card.InputTokens += row.PromptTokens
		card.OutputTokens += row.CompletionTokens
		card.CachedTokens += row.CachedTokens
		card.TotalTokens += row.PromptTokens + row.CompletionTokens
		card.Cost += row.Cost

		if row.Duration > 0 {
			ms := row.Duration / int64(time.Millisecond)
			latencies = append(latencies, ms)
			latencySum += ms
		}
		if row.FirstTokenDuration > 0 {
			ms := row.FirstTokenDuration / int64(time.Millisecond)
			ttfts = append(ttfts, ms)
			ttftSum += ms
		}
		if sec := effectiveOutputDurationSec(row); row.CompletionTokens > 0 && sec > 0 {
			tpsTokens += row.CompletionTokens
			tpsSeconds += sec
		}
	}

	lastRow := bucket[len(bucket)-1]
	card.LastStatus = lastRow.Status
	card.LastRequestAt = lastRow.StartedAt.Unix()
	for i := len(bucket) - 1; i >= 0; i-- {
		if strings.TrimSpace(bucket[i].Error) != "" {
			card.LastError = truncateRunes(strings.TrimSpace(bucket[i].Error), 240)
			break
		}
	}

	if card.Requests > 0 {
		card.Availability = round2(float64(card.Success) * 100.0 / float64(card.Requests))
		card.ErrorRate = round2(float64(card.Failed+card.Canceled) * 100.0 / float64(card.Requests))
	}
	if len(latencies) > 0 {
		card.AvgLatencyMS = latencySum / int64(len(latencies))
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		card.P50LatencyMS = percentileInt64(latencies, 0.50)
		card.P95LatencyMS = percentileInt64(latencies, 0.95)
	}
	if len(ttfts) > 0 {
		card.AvgTTFTMS = ttftSum / int64(len(ttfts))
		sort.Slice(ttfts, func(i, j int) bool { return ttfts[i] < ttfts[j] })
		card.P95TTFTMS = percentileInt64(ttfts, 0.95)
	}
	if tpsSeconds > 0 {
		card.AvgTPS = round1(float64(tpsTokens) / tpsSeconds)
	}

	// 计算健康状态: 最近连续 3 次失败或可用性 < 80% 判 outage; 可用性 < 97% 或最近一次非成功判 degraded。
	tailFailures := 0
	tailWindow := 3
	if len(bucket) < tailWindow {
		tailWindow = len(bucket)
	}
	for i := len(bucket) - tailWindow; i < len(bucket); i++ {
		if bucket[i].Status != "success" {
			tailFailures++
		}
	}
	switch {
	case card.Availability < 80 || (tailWindow >= 3 && tailFailures == tailWindow):
		card.Health = "outage"
	case card.Availability < 97 || card.LastStatus != "success":
		card.Health = "degraded"
	default:
		card.Health = "operational"
	}

	startIdx := 0
	if len(bucket) > recentLimit {
		startIdx = len(bucket) - recentLimit
	}
	recent := make([]ChannelStatusRecentRecord, 0, len(bucket)-startIdx)
	for _, row := range bucket[startIdx:] {
		var rowTPS float64
		if sec := effectiveOutputDurationSec(row); row.CompletionTokens > 0 && sec > 0 {
			rowTPS = round1(float64(row.CompletionTokens) / sec)
		}
		recent = append(recent, ChannelStatusRecentRecord{
			ID:         row.ID,
			StartedAt:  row.StartedAt.Format(time.RFC3339),
			Status:     row.Status,
			LatencyMS:  row.Duration / int64(time.Millisecond),
			TTFTMS:     row.FirstTokenDuration / int64(time.Millisecond),
			TPS:        rowTPS,
			Tokens:     row.PromptTokens + row.CompletionTokens,
			Protocol:   row.TargetProtocol,
			ClientIP:   row.ClientIP,
			ClientType: row.ClientType,
			Error:      truncateRunes(strings.TrimSpace(row.Error), 160),
		})
	}
	card.Recent = recent
	return card
}

// RequestLogClientAnalytics 统计时间窗内的客户端类型分布与调用 IP 明细。
func RequestLogClientAnalytics(ctx context.Context, days int) (*ClientAnalyticsResult, error) {
	if days < 1 {
		days = 7
	}
	now := time.Now()
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)

	var rows []statusLogRow
	if err := db.GetDB().WithContext(ctx).
		Model(&model.RequestLog{}).
		Select("id, status, started_at, duration, first_token_duration, stream_duration, response_duration, model, api_key_name, prompt_tokens, completion_tokens, cached_tokens, cost, client_ip, client_type").
		Where("started_at >= ?", cutoff).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("query client analytics logs: %w", err)
	}

	type typeAcc struct {
		requests      int64
		success       int64
		failed        int64
		canceled      int64
		latencySum    int64
		latencyCount  int64
		ttftSum       int64
		ttftCount     int64
		tpsTokens     int64
		tpsSeconds    float64
		inputTokens   int64
		outputTokens  int64
		cost          float64
		ips           map[string]struct{}
		modelCounts   map[string]int64
		lastSeenUnix  int64
	}
	type ipAcc struct {
		requests     int64
		success      int64
		failed       int64
		canceled     int64
		latencySum   int64
		latencyCount int64
		inputTokens  int64
		outputTokens int64
		cost         float64
		typeCounts   map[string]int64
		modelCounts  map[string]int64
		keyCounts    map[string]int64
		lastSeenUnix int64
	}

	typeMap := make(map[string]*typeAcc)
	ipMap := make(map[string]*ipAcc)
	uniqueIPSet := make(map[string]struct{})
	uniqueTypeSet := make(map[string]struct{})

	var summary ClientAnalyticsSummary
	var totalLatencySum, totalLatencyCount int64

	for _, row := range rows {
		clientType := strings.TrimSpace(row.ClientType)
		if clientType == "" {
			clientType = "Unknown"
		}
		clientIP := strings.TrimSpace(row.ClientIP)
		if clientIP == "" {
			clientIP = "Unknown"
		} else {
			uniqueIPSet[clientIP] = struct{}{}
		}
		if clientType != "Unknown" {
			uniqueTypeSet[clientType] = struct{}{}
		}

		summary.TotalRequests++
		switch row.Status {
		case "success":
			summary.Success++
		case "canceled":
			summary.Canceled++
		default:
			summary.Failed++
		}
		summary.InputTokens += row.PromptTokens
		summary.OutputTokens += row.CompletionTokens
		summary.CachedTokens += row.CachedTokens
		summary.TotalTokens += row.PromptTokens + row.CompletionTokens
		summary.Cost += row.Cost
		if row.Duration > 0 {
			ms := row.Duration / int64(time.Millisecond)
			totalLatencySum += ms
			totalLatencyCount++
		}

		seenAt := row.StartedAt.Unix()
		modelName := strings.TrimSpace(row.Model)
		if modelName == "" {
			modelName = strings.TrimSpace(row.TargetModel)
		}

		ta, ok := typeMap[clientType]
		if !ok {
			ta = &typeAcc{
				ips:         make(map[string]struct{}),
				modelCounts: make(map[string]int64),
			}
			typeMap[clientType] = ta
		}
		ta.requests++
		switch row.Status {
		case "success":
			ta.success++
		case "canceled":
			ta.canceled++
		default:
			ta.failed++
		}
		if row.Duration > 0 {
			ta.latencySum += row.Duration / int64(time.Millisecond)
			ta.latencyCount++
		}
		if row.FirstTokenDuration > 0 {
			ta.ttftSum += row.FirstTokenDuration / int64(time.Millisecond)
			ta.ttftCount++
		}
		if sec := effectiveOutputDurationSec(row); row.CompletionTokens > 0 && sec > 0 {
			ta.tpsTokens += row.CompletionTokens
			ta.tpsSeconds += sec
		}
		ta.inputTokens += row.PromptTokens
		ta.outputTokens += row.CompletionTokens
		ta.cost += row.Cost
		if clientIP != "Unknown" {
			ta.ips[clientIP] = struct{}{}
		}
		if modelName != "" {
			ta.modelCounts[modelName]++
		}
		if seenAt > ta.lastSeenUnix {
			ta.lastSeenUnix = seenAt
		}

		ia, ok := ipMap[clientIP]
		if !ok {
			ia = &ipAcc{
				typeCounts:  make(map[string]int64),
				modelCounts: make(map[string]int64),
				keyCounts:   make(map[string]int64),
			}
			ipMap[clientIP] = ia
		}
		ia.requests++
		switch row.Status {
		case "success":
			ia.success++
		case "canceled":
			ia.canceled++
		default:
			ia.failed++
		}
		if row.Duration > 0 {
			ia.latencySum += row.Duration / int64(time.Millisecond)
			ia.latencyCount++
		}
		ia.inputTokens += row.PromptTokens
		ia.outputTokens += row.CompletionTokens
		ia.cost += row.Cost
		ia.typeCounts[clientType]++
		if modelName != "" {
			ia.modelCounts[modelName]++
		}
		if keyName := strings.TrimSpace(row.APIKeyName); keyName != "" {
			ia.keyCounts[keyName]++
		}
		if seenAt > ia.lastSeenUnix {
			ia.lastSeenUnix = seenAt
		}
	}

	if summary.TotalRequests > 0 {
		summary.ErrorRate = round2(float64(summary.Failed+summary.Canceled) * 100.0 / float64(summary.TotalRequests))
	}
	if totalLatencyCount > 0 {
		summary.AvgLatencyMS = totalLatencySum / totalLatencyCount
	}
	summary.UniqueIPs = len(uniqueIPSet)
	if len(uniqueTypeSet) > 0 {
		summary.UniqueClientTypes = len(uniqueTypeSet)
	} else {
		summary.UniqueClientTypes = len(typeMap)
	}

	byType := make([]ClientTypeStat, 0, len(typeMap))
	for name, acc := range typeMap {
		item := ClientTypeStat{
			ClientType:   name,
			Requests:     acc.requests,
			Success:      acc.success,
			Failed:       acc.failed,
			Canceled:     acc.canceled,
			UniqueIPs:    len(acc.ips),
			InputTokens:  acc.inputTokens,
			OutputTokens: acc.outputTokens,
			TotalTokens:  acc.inputTokens + acc.outputTokens,
			Cost:         acc.cost,
			TopModel:     pickTopMapKey(acc.modelCounts),
			LastSeenAt:   acc.lastSeenUnix,
		}
		if acc.requests > 0 {
			item.ErrorRate = round2(float64(acc.failed+acc.canceled) * 100.0 / float64(acc.requests))
		}
		if summary.TotalRequests > 0 {
			item.Share = round2(float64(acc.requests) * 100.0 / float64(summary.TotalRequests))
		}
		if acc.latencyCount > 0 {
			item.AvgLatencyMS = acc.latencySum / acc.latencyCount
		}
		if acc.ttftCount > 0 {
			item.AvgTTFTMS = acc.ttftSum / acc.ttftCount
		}
		if acc.tpsSeconds > 0 {
			item.AvgTPS = round1(float64(acc.tpsTokens) / acc.tpsSeconds)
		}
		byType = append(byType, item)
	}
	sort.Slice(byType, func(i, j int) bool {
		if byType[i].Requests != byType[j].Requests {
			return byType[i].Requests > byType[j].Requests
		}
		return byType[i].ClientType < byType[j].ClientType
	})

	byIP := make([]ClientIPStat, 0, len(ipMap))
	for ip, acc := range ipMap {
		item := ClientIPStat{
			ClientIP:      ip,
			Requests:      acc.requests,
			Success:       acc.success,
			Failed:        acc.failed,
			Canceled:      acc.canceled,
			InputTokens:   acc.inputTokens,
			OutputTokens:  acc.outputTokens,
			TotalTokens:   acc.inputTokens + acc.outputTokens,
			Cost:          acc.cost,
			TopClientType: pickTopMapKey(acc.typeCounts),
			ClientTypes:   pickTopMapKeys(acc.typeCounts, 5),
			TopModel:      pickTopMapKey(acc.modelCounts),
			TopAPIKey:     pickTopMapKey(acc.keyCounts),
			LastSeenAt:    acc.lastSeenUnix,
		}
		if acc.requests > 0 {
			item.ErrorRate = round2(float64(acc.failed+acc.canceled) * 100.0 / float64(acc.requests))
		}
		if summary.TotalRequests > 0 {
			item.Share = round2(float64(acc.requests) * 100.0 / float64(summary.TotalRequests))
		}
		if acc.latencyCount > 0 {
			item.AvgLatencyMS = acc.latencySum / acc.latencyCount
		}
		byIP = append(byIP, item)
	}
	sort.Slice(byIP, func(i, j int) bool {
		if byIP[i].Requests != byIP[j].Requests {
			return byIP[i].Requests > byIP[j].Requests
		}
		if byIP[i].LastSeenAt != byIP[j].LastSeenAt {
			return byIP[i].LastSeenAt > byIP[j].LastSeenAt
		}
		return byIP[i].ClientIP < byIP[j].ClientIP
	})
	if len(byIP) > maxClientAnalyticsIPRows {
		byIP = byIP[:maxClientAnalyticsIPRows]
	}

	return &ClientAnalyticsResult{
		Days:         days,
		StartAt:      cutoff.Unix(),
		EndAt:        now.Unix(),
		Summary:      summary,
		ByClientType: byType,
		ByClientIP:   byIP,
	}, nil
}

func effectiveOutputDurationSec(row statusLogRow) float64 {
	ns := row.StreamDuration
	if ns <= 0 {
		ns = row.ResponseDuration
	}
	if ns <= 0 {
		ns = row.Duration
	}
	if ns <= 0 {
		return 0
	}
	return float64(ns) / float64(time.Second)
}

func percentileInt64(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

func pickTopMapKey(counts map[string]int64) string {
	topKey := ""
	var topCount int64
	for k, v := range counts {
		if v > topCount || (v == topCount && (topKey == "" || k < topKey)) {
			topKey = k
			topCount = v
		}
	}
	return topKey
}

func pickTopMapKeys(counts map[string]int64, limit int) []string {
	type kv struct {
		key   string
		count int64
	}
	list := make([]kv, 0, len(counts))
	for k, v := range counts {
		list = append(list, kv{key: k, count: v})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].key < list[j].key
	})
	if len(list) > limit {
		list = list[:limit]
	}
	result := make([]string, 0, len(list))
	for _, item := range list {
		result = append(result, item.key)
	}
	return result
}
