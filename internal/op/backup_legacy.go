package op

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

// legacyDBDump 是 0.9.x ~ 0.12.x 旧版导出的并集。
// 这些版本的导出结构互有差异: 0.9.x 使用 BaseUrls/ChannelKeys/数字类型与数字分组模式,
// 0.10/0.11 使用单 BaseURL/Key 与字符串 provider, 0.12 的渠道模型和分组项改按 ChannelModelID 引用。
type legacyDBDump struct {
	Version      int       `json:"version"`
	ExportedAt   time.Time `json:"exported_at"`
	IncludeLogs  bool      `json:"include_logs"`
	IncludeStats bool      `json:"include_stats"`

	Channels      []legacyChannel      `json:"channels"`
	ChannelKeys   []legacyChannelKey   `json:"channel_keys"`
	ChannelModels []legacyChannelModel `json:"channel_models"`
	Groups        []legacyGroup        `json:"groups"`
	GroupItems    []legacyGroupItem    `json:"group_items"`
	LLMInfos      []model.LLMInfo      `json:"llm_infos"`
	APIKeys       []legacyAPIKey       `json:"api_keys"`
	Settings      []legacySetting      `json:"settings"`

	StatsTotal  []model.StatsTotal  `json:"stats_total"`
	StatsDaily  []model.StatsDaily  `json:"stats_daily"`
	StatsHourly []model.StatsHourly `json:"stats_hourly"`
	StatsAPIKey []model.StatsAPIKey `json:"stats_api_key"`

	RelayLogs []legacyRelayLog `json:"relay_logs"`
}

type legacyBaseURL struct {
	URL   string `json:"url"`
	Delay int    `json:"delay"`
}

type legacyChannelKey struct {
	ID               int     `json:"id"`
	ChannelID        int     `json:"channel_id"`
	Enabled          *bool   `json:"enabled"`
	ChannelKey       string  `json:"channel_key"`
	StatusCode       int     `json:"status_code"`
	LastUseTimeStamp int64   `json:"last_use_time_stamp"`
	TotalCost        float64 `json:"total_cost"`
	Remark           string  `json:"remark"`
}

type legacyChannelModel struct {
	ID        int    `json:"id"`
	ChannelID int    `json:"channel_id"`
	Name      string `json:"name"`
	Source    string `json:"source"`
}

type legacyStats struct {
	InputToken     int64   `json:"input_token"`
	OutputToken    int64   `json:"output_token"`
	InputCost      float64 `json:"input_cost"`
	OutputCost     float64 `json:"output_cost"`
	WaitTime       int64   `json:"wait_time"`
	RequestSuccess int64   `json:"request_success"`
	RequestFailed  int64   `json:"request_failed"`
}

type legacyChannel struct {
	ID            int                  `json:"id"`
	Name          string               `json:"name"`
	Type          json.RawMessage      `json:"type"`
	Enabled       *bool                `json:"enabled"`
	BaseURL       string               `json:"base_url"`
	BaseURLs      []legacyBaseURL      `json:"base_urls"`
	Key           string               `json:"key"`
	Keys          []legacyChannelKey   `json:"keys"`
	Model         string               `json:"model"`
	CustomModel   string               `json:"custom_model"`
	Models        []legacyChannelModel `json:"models"`
	Proxy         bool                 `json:"proxy"`
	AutoSync      bool                 `json:"auto_sync"`
	AutoGroup     int                  `json:"auto_group"`
	CustomHeader  []model.CustomHeader `json:"custom_header"`
	ParamOverride *string              `json:"param_override"`
	ChannelProxy  *string              `json:"channel_proxy"`
	MatchRegex    *string              `json:"match_regex"`
	Stats         *legacyStats         `json:"stats"`
}

type legacyGroup struct {
	ID                int                     `json:"id"`
	Name              string                  `json:"name"`
	Mode              json.RawMessage         `json:"mode"`
	MatchRegex        string                  `json:"match_regex"`
	FirstTokenTimeOut int                     `json:"first_token_time_out"`
	SessionKeepTime   int                     `json:"session_keep_time"`
	RetryInterval     int                     `json:"retry_interval"`
	ActiveItemID      int                     `json:"active_item_id"`
	RelayConfig       *model.GroupRelayConfig `json:"relay_config"`
	Items             []legacyGroupItem       `json:"items"`
}

type legacyGroupItem struct {
	ID             int    `json:"id"`
	GroupID        int    `json:"group_id"`
	ChannelID      int    `json:"channel_id"`
	ModelName      string `json:"model_name"`
	ChannelModelID int    `json:"channel_model_id"`
	Priority       int    `json:"priority"`
	Weight         int    `json:"weight"`
}

type legacyAPIKey struct {
	ID              int             `json:"id"`
	Name            string          `json:"name"`
	APIKey          string          `json:"api_key"`
	Enabled         *bool           `json:"enabled"`
	ExpireAt        int64           `json:"expire_at"`
	MaxCost         float64         `json:"max_cost"`
	SupportedModels json.RawMessage `json:"supported_models"`
}

type legacySetting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type legacyRelayLog struct {
	ID                int64   `json:"id"`
	Time              int64   `json:"time"`
	RequestModelName  string  `json:"request_model_name"`
	RequestAPIKeyName string  `json:"request_api_key_name"`
	ChannelID         int     `json:"channel"`
	ChannelName       string  `json:"channel_name"`
	ActualModelName   string  `json:"actual_model_name"`
	InputTokens       int64   `json:"input_tokens"`
	OutputTokens      int64   `json:"output_tokens"`
	Ftut              int64   `json:"ftut"`
	UseTime           int64   `json:"use_time"`
	Cost              float64 `json:"cost"`
	RequestContent    string  `json:"request_content"`
	ResponseContent   string  `json:"response_content"`
	Error             string  `json:"error"`
	TotalAttempts     int     `json:"total_attempts"`
}

// DecodeLegacyDBDump 检测并转换 0.9.x ~ 0.12.x 的旧版备份 JSON。
// 返回 handled=false 时调用方应按当前 DBDump 解析; handled=true 表示已转换为当前版本 6 结构。
func DecodeLegacyDBDump(body []byte) (*model.DBDump, bool, error) {
	var probe struct {
		Version    int                          `json:"version"`
		Channels   []map[string]json.RawMessage `json:"channels"`
		GroupItems []map[string]json.RawMessage `json:"group_items"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, false, err
	}

	legacy := probe.Version >= 1 && probe.Version <= 4
	if !legacy {
		for _, ch := range probe.Channels {
			for _, key := range []string{"base_urls", "keys", "key", "type", "custom_model", "model", "models"} {
				if _, ok := ch[key]; ok {
					legacy = true
					break
				}
			}
			if legacy {
				break
			}
		}
	}
	if !legacy {
		for _, item := range probe.GroupItems {
			for _, key := range []string{"channel_id", "model_name", "channel_model_id"} {
				if _, ok := item[key]; ok {
					legacy = true
					break
				}
			}
			if legacy {
				break
			}
		}
	}
	if !legacy {
		return nil, false, nil
	}

	var raw legacyDBDump
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, true, fmt.Errorf("decode legacy dump: %w", err)
	}
	converted, err := convertLegacyDBDump(&raw)
	if err != nil {
		return nil, true, err
	}
	return converted, true, nil
}

func convertLegacyDBDump(raw *legacyDBDump) (*model.DBDump, error) {
	out := &model.DBDump{
		Version:      dbDumpVersion,
		ExportedAt:   time.Now().UTC(),
		IncludeLogs:  raw.IncludeLogs || len(raw.RelayLogs) > 0,
		IncludeStats: raw.IncludeStats || len(raw.StatsTotal) > 0 || len(raw.StatsDaily) > 0 || len(raw.StatsHourly) > 0 || len(raw.StatsAPIKey) > 0,
		StatsTotal:   raw.StatsTotal,
		StatsDaily:   raw.StatsDaily,
		StatsHourly:  raw.StatsHourly,
		StatsAPIKey:  raw.StatsAPIKey,
	}

	// 先收集旧版全局最大的 Key/Model/Item/Group ID, 为没有 ID 的旧记录分配不冲突的主键。
	maxKeyID, maxModelID, maxGrantID, maxGroupItemID, maxGroupID := 0, 0, 0, 0, 0
	for _, k := range raw.ChannelKeys {
		if k.ID > maxKeyID {
			maxKeyID = k.ID
		}
	}
	for _, m := range raw.ChannelModels {
		if m.ID > maxModelID {
			maxModelID = m.ID
		}
	}
	for _, ch := range raw.Channels {
		for _, k := range ch.Keys {
			if k.ID > maxKeyID {
				maxKeyID = k.ID
			}
		}
		for _, m := range ch.Models {
			if m.ID > maxModelID {
				maxModelID = m.ID
			}
		}
	}
	for _, g := range raw.Groups {
		if g.ID > maxGroupID {
			maxGroupID = g.ID
		}
		for _, it := range g.Items {
			if it.ID > maxGroupItemID {
				maxGroupItemID = it.ID
			}
		}
	}
	for _, it := range raw.GroupItems {
		if it.ID > maxGroupItemID {
			maxGroupItemID = it.ID
		}
	}
	nextKeyID, nextModelID, nextGrantID, nextGroupItemID, nextGroupID := maxKeyID+1, maxModelID+1, maxGrantID+1, maxGroupItemID+1, maxGroupID+1

	// 以全量旧 ChannelModel 建立 ID → (渠道, 模型) 映射, 供 v0.12 分组项引用。
	legacyModelByID := make(map[int]legacyChannelModel)
	for _, m := range raw.ChannelModels {
		if m.ID > 0 {
			legacyModelByID[m.ID] = m
		}
	}
	for _, ch := range raw.Channels {
		for _, m := range ch.Models {
			if m.ID > 0 {
				if m.ChannelID == 0 {
					m.ChannelID = ch.ID
				}
				legacyModelByID[m.ID] = m
			}
		}
	}

	legacyKeysByChannel := make(map[int][]legacyChannelKey)
	for _, k := range raw.ChannelKeys {
		legacyKeysByChannel[k.ChannelID] = append(legacyKeysByChannel[k.ChannelID], k)
	}
	legacyModelsByChannel := make(map[int][]legacyChannelModel)
	for _, m := range raw.ChannelModels {
		legacyModelsByChannel[m.ChannelID] = append(legacyModelsByChannel[m.ChannelID], m)
	}

	usedNames := make(map[string]struct{})
	// key 使用 string 拼接避免 interface 比较问题: "<channelID>|<model>"
	grantIDByChannelModel := make(map[string]int)
	protocolByChannel := make(map[int]model.Protocol)
	legacyChannelIDs := make(map[int]bool)

	for _, ch := range raw.Channels {
		baseURL := chooseLegacyBaseURL(ch)
		baseURL = normalizeLegacyBaseURL(baseURL)
		if baseURL == "" {
			// 没有地址的旧渠道无法使用, 跳过并让引用它的分组项自然忽略。
			continue
		}
		name := strings.TrimSpace(ch.Name)
		if name == "" {
			name = fmt.Sprintf("legacy-channel-%d", ch.ID)
		}
		if _, exists := usedNames[name]; exists && ch.ID > 0 {
			name = fmt.Sprintf("%s-%d", name, ch.ID)
		}
		usedNames[name] = struct{}{}

		protocol := legacyProtocol(ch.Type)
		enabled := true
		if ch.Enabled != nil {
			enabled = *ch.Enabled
		}
		newChannel := model.Channel{ID: ch.ID}
		newChannel.ChannelConfig = model.ChannelConfig{
			Name:                      name,
			Dialect:                   model.DialectGeneric,
			Enabled:                   enabled,
			BaseURL:                   baseURL,
			OpenAIChatCompletionPath:  "/v1/chat/completions",
			OpenAIResponsePath:        "/v1/responses",
			AnthropicMessagePath:      "/v1/messages",
			OpenAIImageGenerationPath: "/v1/images/generations",
			OpenAIImageEditPath:       "/v1/images/edits",
			OpenAIImageVariationPath:  "/v1/images/variations",
			Proxy:                     ch.Proxy,
			ChannelProxy:              derefString(ch.ChannelProxy),
			CustomHeader:              append([]model.CustomHeader(nil), ch.CustomHeader...),
			ParamOverride:             derefString(ch.ParamOverride),
			WSMode:                    model.ChannelWSModeAuto,
			MatchRegex:                derefString(ch.MatchRegex),
		}
		if newChannel.CustomHeader == nil {
			newChannel.CustomHeader = []model.CustomHeader{}
		}
		if ch.Stats != nil {
			newChannel.StatsMetrics = model.StatsMetrics{
				InputToken:     ch.Stats.InputToken,
				OutputToken:    ch.Stats.OutputToken,
				InputCost:      ch.Stats.InputCost,
				OutputCost:     ch.Stats.OutputCost,
				WaitTime:       ch.Stats.WaitTime,
				RequestSuccess: ch.Stats.RequestSuccess,
				RequestFailed:  ch.Stats.RequestFailed,
			}
		}
		out.Channels = append(out.Channels, newChannel)
		legacyChannelIDs[ch.ID] = true
		protocolByChannel[ch.ID] = protocol

		// 凭据: 顶层 channel_keys、内嵌 keys、单 key 三种形态合并去重。
		legacyKeys := append([]legacyChannelKey(nil), legacyKeysByChannel[ch.ID]...)
		legacyKeys = append(legacyKeys, ch.Keys...)
		seenKeyValues := make(map[string]bool)
		keysForChannel := make([]model.ChannelKey, 0)
		for _, lk := range legacyKeys {
			val := strings.TrimSpace(lk.ChannelKey)
			if val == "" || seenKeyValues[val] {
				continue
			}
			seenKeyValues[val] = true
			id := lk.ID
			if id <= 0 || keyIDUsed(out.ChannelKeys, id) {
				id = nextKeyID
				nextKeyID++
			}
			keyEnabled := true
			if lk.Enabled != nil {
				keyEnabled = *lk.Enabled
			}
			keyName := strings.TrimSpace(lk.Remark)
			if keyName == "" {
				keyName = fmt.Sprintf("key-%d", len(keysForChannel)+1)
			}
			keyName = uniqueKeyName(keysForChannel, keyName)
			key := model.ChannelKey{ID: id, ChannelID: ch.ID, ChannelKeyConfig: model.ChannelKeyConfig{Name: keyName, Key: val, Enabled: keyEnabled}}
			keysForChannel = append(keysForChannel, key)
			out.ChannelKeys = append(out.ChannelKeys, key)
		}
		if singleKey := strings.TrimSpace(ch.Key); singleKey != "" && !seenKeyValues[singleKey] {
			seenKeyValues[singleKey] = true
			id := nextKeyID
			nextKeyID++
			key := model.ChannelKey{ID: id, ChannelID: ch.ID, ChannelKeyConfig: model.ChannelKeyConfig{Name: uniqueKeyName(keysForChannel, "default"), Key: singleKey, Enabled: true}}
			keysForChannel = append(keysForChannel, key)
			out.ChannelKeys = append(out.ChannelKeys, key)
		}

		// 模型: model/custom_model 逗号串、内嵌 models、顶层 channel_models 三种来源合并。
		type legacyModelEntry struct {
			id   int
			name string
		}
		var models []legacyModelEntry
		seenModels := make(map[string]bool)
		addModel := func(name string, id int) {
			name = strings.TrimSpace(name)
			if name == "" || seenModels[name] {
				return
			}
			seenModels[name] = true
			if id <= 0 || channelModelIDUsed(out.ChannelModels, id) {
				id = nextModelID
				nextModelID++
			}
			models = append(models, legacyModelEntry{id: id, name: name})
		}
		for _, list := range []string{ch.Model, ch.CustomModel} {
			for _, name := range strings.Split(list, ",") {
				addModel(name, 0)
			}
		}
		for _, lm := range legacyModelsByChannel[ch.ID] {
			addModel(lm.Name, lm.ID)
		}
		for _, lm := range ch.Models {
			addModel(lm.Name, lm.ID)
		}

		modelsForChannel := make([]model.ChannelModel, 0, len(models))
		for _, lm := range models {
			cm := model.ChannelModel{ID: lm.id, ChannelID: ch.ID, Name: lm.name}
			modelsForChannel = append(modelsForChannel, cm)
			out.ChannelModels = append(out.ChannelModels, cm)
		}

		// 授权: 每个模型 × 每个凭据一条, 协议按旧 provider 映射。
		for _, cm := range modelsForChannel {
			for idx, key := range keysForChannel {
				grantID := nextGrantID
				nextGrantID++
				out.ChannelGrants = append(out.ChannelGrants, model.ChannelGrant{
					ID:             grantID,
					ChannelModelID: cm.ID,
					ChannelKeyID:   key.ID,
					Protocols:      protocol,
				})
				ref := legacyChannelModelKey(ch.ID, cm.Name)
				if _, exists := grantIDByChannelModel[ref]; !exists || idx == 0 {
					grantIDByChannelModel[ref] = grantID
				}
			}
		}
	}

	// 旧版分组项可能散落在 Group.Items 或顶层 GroupItems 中, 统一按 GroupID 索引。
	itemsByGroup := make(map[int][]legacyGroupItem)
	for _, it := range raw.GroupItems {
		itemsByGroup[it.GroupID] = append(itemsByGroup[it.GroupID], it)
	}
	for _, g := range raw.Groups {
		for _, it := range g.Items {
			if it.GroupID == 0 {
				it.GroupID = g.ID
			}
			itemsByGroup[g.ID] = append(itemsByGroup[g.ID], it)
		}
	}

	usedGroupNames := make(map[string]bool)
	for _, g := range raw.Groups {
		groupID := g.ID
		if groupID <= 0 {
			groupID = nextGroupID
			nextGroupID++
		}
		name := strings.TrimSpace(g.Name)
		if name == "" {
			name = fmt.Sprintf("legacy-group-%d", groupID)
		}
		if usedGroupNames[name] {
			name = fmt.Sprintf("%s-%d", name, groupID)
		}
		usedGroupNames[name] = true

		mode := legacyGroupMode(g.Mode, g.ActiveItemID > 0)
		relayConfig := model.DefaultGroupRelayConfig()
		if g.RelayConfig != nil {
			relayConfig = *g.RelayConfig
		}
		if g.FirstTokenTimeOut > 0 {
			relayConfig.MemberStreamFirstEventTimeoutSeconds = g.FirstTokenTimeOut
		}
		if g.SessionKeepTime > 0 {
			relayConfig.MemberAffinitySeconds = g.SessionKeepTime
		}
		if g.RetryInterval > 0 {
			relayConfig.MemberRetryIntervalSeconds = g.RetryInterval
		}
		model.NormalizeGroupRelayConfig(&relayConfig)

		oldToNewItemID := make(map[int]int)
		rawItems := itemsByGroup[g.ID]
		priorityCounter := 0
		for _, it := range rawItems {
			itemID := it.ID
			if itemID <= 0 || groupItemIDUsed(out.GroupItems, itemID) {
				itemID = nextGroupItemID
				nextGroupItemID++
			}
			grantID := 0
			if it.ChannelModelID > 0 {
				if lm, ok := legacyModelByID[it.ChannelModelID]; ok {
					grantID = grantIDByChannelModel[legacyChannelModelKey(lm.ChannelID, lm.Name)]
				}
			}
			if grantID == 0 {
				grantID = grantIDByChannelModel[legacyChannelModelKey(it.ChannelID, it.ModelName)]
			}
			if grantID == 0 {
				// 旧数据可能缺模型/凭据/授权, 尝试按渠道与模型补齐可路由的最小授权。
				grantID = ensureLegacyGrant(out, legacyChannelIDs, protocolByChannel, it.ChannelID, it.ModelName, nextGrantID)
				if grantID > 0 {
					nextGrantID = maxInt(nextGrantID, grantID+1)
				}
			}
			if grantID == 0 {
				continue
			}
			priorityCounter++
			priority := it.Priority
			if priority <= 0 {
				priority = priorityCounter
			}
			out.GroupItems = append(out.GroupItems, model.GroupItem{
				ID:             itemID,
				GroupID:        groupID,
				ChannelGrantID: grantID,
				Priority:       priority,
			})
			if it.ID > 0 {
				oldToNewItemID[it.ID] = itemID
			}
		}

		activeItemID := 0
		if g.ActiveItemID > 0 {
			if mapped, ok := oldToNewItemID[g.ActiveItemID]; ok {
				activeItemID = mapped
			}
		}
		// 旧 0.10/0.11 没有显式 Mode, 但带 active_item_id 的分组语义是手动选择。
		if len(g.Mode) == 0 && g.ActiveItemID > 0 && activeItemID > 0 {
			mode = model.GroupModeManual
		}
		if mode == model.GroupModeManual && activeItemID == 0 {
			// 手动模式没有有效当前成员时退回故障转移, 避免导入后分组永久等待人工选择。
			mode = model.GroupModeFailover
		}
		out.Groups = append(out.Groups, model.Group{
			ID:           groupID,
			Name:         name,
			MatchRegex:   strings.TrimSpace(g.MatchRegex),
			Mode:         mode,
			ActiveItemID: activeItemID,
			RelayConfig:  relayConfig,
		})
	}

	// LLM 价格 (字段与旧版一致, 但名称需去重并转小写由 handler 统一处理)。
	seenLLM := make(map[string]bool)
	for _, p := range raw.LLMInfos {
		key := strings.ToLower(strings.TrimSpace(p.Name))
		if key == "" || seenLLM[key] {
			continue
		}
		seenLLM[key] = true
		p.Name = key
		out.LLMInfos = append(out.LLMInfos, p)
	}

	for _, k := range raw.APIKeys {
		enabled := true
		if k.Enabled != nil {
			enabled = *k.Enabled
		}
		apiKey := model.APIKey{
			ID:       k.ID,
			Name:     k.Name,
			APIKey:   k.APIKey,
			Enabled:  enabled,
			ExpireAt: k.ExpireAt,
			MaxCost:  k.MaxCost,
		}
		if len(k.SupportedModels) > 0 {
			var list []string
			if err := json.Unmarshal(k.SupportedModels, &list); err == nil {
				for _, item := range list {
					if trimmed := strings.TrimSpace(item); trimmed != "" {
						apiKey.SupportedModels = append(apiKey.SupportedModels, trimmed)
					}
				}
			} else {
				var csv string
				if err := json.Unmarshal(k.SupportedModels, &csv); err == nil {
					for _, item := range strings.Split(csv, ",") {
						if trimmed := strings.TrimSpace(item); trimmed != "" {
							apiKey.SupportedModels = append(apiKey.SupportedModels, trimmed)
						}
					}
				}
			}
		}
		out.APIKeys = append(out.APIKeys, apiKey)
	}

	knownSettings := map[string]bool{
		"proxy_url":                            true,
		"stats_save_interval":                  true,
		"model_info_update_interval":           true,
		"log_retention_days":                   true,
		"jwt_secret":                           true,
		"cors_allow_origins":                   true,
		"model_filter":                         true,
		"site_sync_interval":                   true,
		"site_checkin_interval":                true,
		"projected_channel_auto_group_enabled": true,
		"stats_site_model_backfilled":          true,
	}
	seenSettings := make(map[string]bool)
	for _, s := range raw.Settings {
		key := strings.TrimSpace(s.Key)
		value := s.Value
		switch key {
		case "relay_log_keep_period":
			key = "log_retention_days"
		case "model_info_update_interval", "stats_save_interval", "proxy_url", "cors_allow_origins", "model_filter", "log_retention_days":
			// 直接保留。
		default:
			if !knownSettings[key] {
				continue
			}
		}
		if !knownSettings[key] || seenSettings[key] {
			continue
		}
		seenSettings[key] = true
		out.Settings = append(out.Settings, model.Setting{Key: model.SettingKey(key), Value: value})
	}

	for _, log := range raw.RelayLogs {
		if log.RequestModelName == "" && log.ID == 0 {
			continue
		}
		status := "success"
		if strings.TrimSpace(log.Error) != "" {
			status = "failed"
		}
		startedAt := time.Unix(log.Time, 0)
		entry := model.RequestLog{
			ID:                 uint64(log.ID),
			Status:             status,
			StartedAt:          startedAt,
			Duration:           log.UseTime * int64(time.Millisecond),
			FirstTokenDuration: log.Ftut * int64(time.Millisecond),
			Model:              log.RequestModelName,
			APIKeyName:         log.RequestAPIKeyName,
			PromptTokens:       log.InputTokens,
			CompletionTokens:   log.OutputTokens,
			Cost:               log.Cost,
			Round:              log.TotalAttempts,
			ChannelID:          log.ChannelID,
			ChannelName:        log.ChannelName,
			TargetModel:        log.ActualModelName,
			TargetChannelKey:   log.ChannelName,
			Error:              log.Error,
			RequestBody:        model.TextBody(truncateLegacyBody(log.RequestContent)),
			ResponseBody:       model.TextBody(truncateLegacyBody(log.ResponseContent)),
		}
		out.RequestLogs = append(out.RequestLogs, entry)
	}

	// 去重/引用清理: 分组项只保留已导入分组与有效授权。
	validGroups := make(map[int]bool, len(out.Groups))
	for _, g := range out.Groups {
		validGroups[g.ID] = true
	}
	validGrants := make(map[int]bool, len(out.ChannelGrants))
	for _, g := range out.ChannelGrants {
		validGrants[g.ID] = true
	}
	items := out.GroupItems[:0]
	for _, it := range out.GroupItems {
		if validGroups[it.GroupID] && validGrants[it.ChannelGrantID] {
			items = append(items, it)
		}
	}
	out.GroupItems = items
	return out, nil
}

func legacyChannelModelKey(channelID int, modelName string) string {
	return fmt.Sprintf("%d|%s", channelID, strings.TrimSpace(modelName))
}

func chooseLegacyBaseURL(ch legacyChannel) string {
	if len(ch.BaseURLs) > 0 {
		best := ""
		bestDelay := 0
		set := false
		for _, item := range ch.BaseURLs {
			u := strings.TrimSpace(item.URL)
			if u == "" {
				continue
			}
			if !set || item.Delay < bestDelay {
				best, bestDelay, set = u, item.Delay, true
			}
		}
		if best != "" {
			return best
		}
	}
	return ch.BaseURL
}

func normalizeLegacyBaseURL(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.TrimRight(u, "/")
	if len(u) > 3 && strings.EqualFold(u[len(u)-3:], "/v1") {
		u = strings.TrimRight(u[:len(u)-3], "/")
	}
	return u
}

func legacyProtocol(raw json.RawMessage) model.Protocol {
	if len(raw) == 0 {
		return model.ProtocolOpenAIChatCompletion
	}
	text := strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	switch text {
	case "1", "openai_responses", "openai-response", "openai_response", "responses":
		return model.ProtocolOpenAIResponse
	case "2", "anthropic", "claude":
		return model.ProtocolAnthropicMessage
	case "0", "openai", "openai_chat", "openai-chat":
		return model.ProtocolOpenAIChatCompletion
	case "3", "gemini", "4", "volcengine", "5", "openai_embedding":
		return model.ProtocolOpenAIChatCompletion
	default:
		return model.ProtocolOpenAIChatCompletion
	}
}

func legacyGroupMode(raw json.RawMessage, hasActiveItem bool) model.GroupMode {
	if len(raw) == 0 {
		if hasActiveItem {
			return model.GroupModeManual
		}
		return model.GroupModeFailover
	}
	text := strings.ToLower(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	switch text {
	case "manual", "0":
		return model.GroupModeManual
	case "failover", "3":
		return model.GroupModeFailover
	case "load_balance", "round_robin", "random", "weighted", "1", "2", "4":
		// 旧版轮询/随机/加权模式在新版中尚无对应持久化模式, 先降级为故障转移。
		return model.GroupModeFailover
	default:
		return model.GroupModeFailover
	}
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}

func keyIDUsed(keys []model.ChannelKey, id int) bool {
	for _, k := range keys {
		if k.ID == id {
			return true
		}
	}
	return false
}

func channelModelIDUsed(models []model.ChannelModel, id int) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

func groupItemIDUsed(items []model.GroupItem, id int) bool {
	for _, it := range items {
		if it.ID == id {
			return true
		}
	}
	return false
}

func uniqueKeyName(existing []model.ChannelKey, desired string) string {
	used := make(map[string]bool, len(existing))
	for _, k := range existing {
		used[k.Name] = true
	}
	name := desired
	for idx := 2; used[name]; idx++ {
		name = fmt.Sprintf("%s-%d", desired, idx)
	}
	return name
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func truncateLegacyBody(s string) string {
	const limit = 512 * 1024
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

// ensureLegacyGrant 为旧分组引用的 (channel, model) 补齐缺失的模型、凭据与授权。
func ensureLegacyGrant(out *model.DBDump, validChannels map[int]bool, protocolByChannel map[int]model.Protocol, channelID int, modelName string, nextGrantID int) int {
	modelName = strings.TrimSpace(modelName)
	if channelID <= 0 || !validChannels[channelID] || modelName == "" {
		return 0
	}
	var modelID, keyID int
	for _, m := range out.ChannelModels {
		if m.ChannelID == channelID && m.Name == modelName {
			modelID = m.ID
			break
		}
	}
	if modelID == 0 {
		maxID := 0
		for _, m := range out.ChannelModels {
			if m.ID > maxID {
				maxID = m.ID
			}
		}
		modelID = maxID + 1
		out.ChannelModels = append(out.ChannelModels, model.ChannelModel{ID: modelID, ChannelID: channelID, Name: modelName})
	}
	for _, k := range out.ChannelKeys {
		if k.ChannelID == channelID {
			keyID = k.ID
			if k.Enabled {
				break
			}
		}
	}
	if keyID == 0 {
		return 0
	}
	for _, g := range out.ChannelGrants {
		if g.ChannelModelID == modelID && g.ChannelKeyID == keyID {
			return g.ID
		}
	}
	maxGrantID := 0
	for _, g := range out.ChannelGrants {
		if g.ID > maxGrantID {
			maxGrantID = g.ID
		}
	}
	grantID := maxInt(nextGrantID, maxGrantID+1)
	protocol := protocolByChannel[channelID]
	if protocol == 0 {
		protocol = model.ProtocolOpenAIChatCompletion
	}
	out.ChannelGrants = append(out.ChannelGrants, model.ChannelGrant{
		ID:             grantID,
		ChannelModelID: modelID,
		ChannelKeyID:   keyID,
		Protocols:      protocol,
	})
	return grantID
}
