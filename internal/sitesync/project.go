package sitesync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/bestruirui/octopus/internal/price"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
)

// ProjectAccount 把站点账号的可用分组投影为上游 Channel + ChannelKey + ChannelModel + ChannelGrant,
// 并维护 SiteChannelBinding 与自动分组成员关系。
func ProjectAccount(ctx context.Context, accountID int) ([]int, error) {
	siteRecord, account, err := loadSiteAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}

	if !siteRecord.Enabled || !account.Enabled {
		bindings, err := listChannelBindingsByAccount(ctx, account.ID)
		if err != nil {
			return nil, err
		}
		channelIDs := make([]int, 0, len(bindings))
		for _, binding := range bindings {
			channelIDs = append(channelIDs, binding.ChannelID)
			if err := op.ChannelEnabled(binding.ChannelID, false, ctx); err != nil {
				log.Warnf("failed to disable managed channel %d: %v", binding.ChannelID, err)
			}
		}
		return channelIDs, nil
	}

	groupMap := make(map[string]model.SiteUserGroup)
	for _, item := range account.UserGroups {
		key := model.NormalizeSiteGroupKey(item.GroupKey)
		item.GroupKey = key
		item.Name = model.NormalizeSiteGroupName(key, item.Name)
		groupMap[key] = item
	}
	if len(groupMap) == 0 {
		groupMap[model.SiteDefaultGroupKey] = model.SiteUserGroup{SiteAccountID: account.ID, GroupKey: model.SiteDefaultGroupKey, Name: model.SiteDefaultGroupName}
	}

	tokenGroups := make(map[string][]model.SiteToken)
	for _, token := range account.Tokens {
		groupKey := model.NormalizeSiteGroupKey(token.GroupKey)
		token.GroupKey = groupKey
		token.GroupName = model.NormalizeSiteGroupName(groupKey, token.GroupName)
		tokenGroups[groupKey] = append(tokenGroups[groupKey], token)
		if _, ok := groupMap[groupKey]; !ok {
			groupMap[groupKey] = model.SiteUserGroup{SiteAccountID: account.ID, GroupKey: groupKey, Name: model.NormalizeSiteGroupName(groupKey, token.GroupName)}
		}
	}

	modelsByGroup := make(map[string][]model.SiteModel)
	for _, item := range account.Models {
		name := strings.TrimSpace(item.ModelName)
		if name == "" {
			continue
		}
		if item.Disabled {
			continue
		}
		groupKey := model.NormalizeSiteGroupKey(item.GroupKey)
		group, ok := groupMap[groupKey]
		if !ok || !isSiteGroupProjectionActive(siteRecord, account, group, tokenGroups[groupKey]) {
			continue
		}
		item.GroupKey = groupKey
		item.ModelName = name
		if !siteModelBelongsToProjectedGroup(item, groupKey) {
			continue
		}
		if strings.TrimSpace(string(item.RouteType)) == "" {
			item.RouteType = model.InferSiteModelRouteType(item.ModelName)
		} else {
			item.RouteType = model.NormalizeSiteModelRouteType(item.RouteType)
		}
		modelsByGroup[groupKey] = append(modelsByGroup[groupKey], item)
	}
	for groupKey, items := range modelsByGroup {
		modelsByGroup[groupKey] = compactSiteModels(items)
	}
	if err := syncProjectedModelPrices(ctx, modelsByGroup); err != nil {
		log.Warnf("failed to sync projected model prices (account=%d): %v", account.ID, err)
	}

	existingBindings, err := listChannelBindingsByAccount(ctx, account.ID)
	if err != nil {
		return nil, err
	}
	bindingMap := make(map[string]model.SiteChannelBinding, len(existingBindings))
	for _, binding := range existingBindings {
		bindingMap[model.NormalizeSiteGroupKey(binding.GroupKey)] = binding
	}

	desiredKeys := make([]string, 0, len(groupMap))
	for groupKey, group := range groupMap {
		if isSiteGroupProjectionActive(siteRecord, account, group, tokenGroups[groupKey]) {
			desiredKeys = append(desiredKeys, groupKey)
		}
	}
	slices.Sort(desiredKeys)

	managedChannelIDs := make([]int, 0, len(desiredKeys))
	shouldSplit := model.ShouldSplitSiteChannels(siteRecord, account)

	for _, groupKey := range desiredKeys {
		group := groupMap[groupKey]
		groupTokens := tokenGroups[groupKey]
		groupModels := modelsByGroup[groupKey]
		modelBuckets := partitionSiteModelsByRouteType(groupModels, shouldSplit, siteRecord)
		routeTypes := make([]model.SiteModelRouteType, 0, len(modelBuckets))
		for routeType := range modelBuckets {
			routeTypes = append(routeTypes, routeType)
		}
		sort.Slice(routeTypes, func(i, j int) bool { return routeTypes[i] < routeTypes[j] })

		for _, routeType := range routeTypes {
			bucketModels := modelBuckets[routeType]
			if len(bucketModels) == 0 {
				continue
			}
			protocol, supported := routeType.ToProtocol()
			if !supported {
				log.Warnf("skip projecting unsupported site model route type %q (site=%d account=%d group=%s)", routeType, siteRecord.ID, account.ID, groupKey)
				continue
			}
			keyConfigs := buildChannelKeyConfigs(groupTokens, siteRecord.Platform)
			if len(keyConfigs) == 0 {
				continue
			}
			modelNames := extractSiteModelNames(bucketModels)
			if len(modelNames) == 0 {
				continue
			}
			grants := make([]model.ChannelGrantConfig, 0, len(modelNames)*len(keyConfigs))
			for _, modelName := range modelNames {
				for _, keyConfig := range keyConfigs {
					grants = append(grants, model.ChannelGrantConfig{
						ModelName: modelName,
						KeyName:   keyConfig.Name,
						Protocols: protocol,
					})
				}
			}

			bindingKey := model.ComposeSiteChannelBindingKey(groupKey, routeType, shouldSplit)
			baseURL, chatPath, responsePath, anthropicPath := resolveProjectedChannelPaths(siteRecord, routeType)
			enabled := siteRecord.Enabled && account.Enabled && hasUsableToken(groupTokens)
			proxy, channelProxy := resolveProjectedChannelProxy(siteRecord, account)
			desiredName := buildManagedChannelName(siteRecord, account, group, routeType)

			binding, exists := bindingMap[bindingKey]
			var existingChannel model.Channel
			haveExisting := false
			if exists {
				channel, getErr := op.ChannelGet(binding.ChannelID)
				if getErr != nil {
					if err := db.GetDB().WithContext(ctx).Delete(&model.SiteChannelBinding{}, binding.ID).Error; err != nil {
						return nil, fmt.Errorf("failed to delete broken site channel binding: %w", err)
					}
					delete(bindingMap, bindingKey)
					exists = false
					op.InvalidateSiteBindingCache()
				} else {
					existingChannel = channel
					haveExisting = true
				}
			}

			ownChannelID := 0
			if haveExisting {
				ownChannelID = existingChannel.ID
			}
			channelName, err := uniqueManagedChannelName(ctx, desiredName, ownChannelID)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve managed channel name: %w", err)
			}

			config := model.ChannelConfig{
				Name:                     channelName,
				Dialect:                  model.DialectGeneric,
				Enabled:                  enabled,
				BaseURL:                  baseURL,
				OpenAIChatCompletionPath: chatPath,
				OpenAIResponsePath:       responsePath,
				AnthropicMessagePath:     anthropicPath,
				Proxy:                    proxy,
				ChannelProxy:             channelProxy,
				CustomHeader:             nonNilSiteCustomHeaders(siteRecord.CustomHeader),
				AutoGroup:                model.AutoGroupTypeNone,
			}
			if haveExisting {
				// 自动分组、参数覆盖与匹配过滤由用户在渠道/站点渠道页维护, 投影更新时保留。
				config.ParamOverride = existingChannel.ParamOverride
				config.MatchRegex = existingChannel.MatchRegex
				config.AutoGroup = existingChannel.AutoGroup
				config.WSMode = existingChannel.WSMode
			}
			detail := model.ChannelDetail{
				ChannelConfig: config,
				Keys:          keyConfigs,
				Models:        modelNames,
				Grants:        grants,
			}

			if !exists {
				created, createErr := op.ChannelCreate(&detail, ctx)
				if createErr != nil {
					return nil, fmt.Errorf("failed to create managed channel: %w", createErr)
				}
				binding = model.SiteChannelBinding{
					SiteID:        siteRecord.ID,
					SiteAccountID: account.ID,
					GroupKey:      bindingKey,
					ChannelID:     created.ID,
				}
				if group.ID != 0 {
					binding.SiteUserGroupID = &group.ID
				}
				if err := db.GetDB().WithContext(ctx).Create(&binding).Error; err != nil {
					_ = op.ChannelDel(created.ID, ctx)
					return nil, fmt.Errorf("failed to create site channel binding: %w", err)
				}
				bindingMap[bindingKey] = binding
				managedChannelIDs = append(managedChannelIDs, created.ID)
				op.InvalidateSiteBindingCache()
				applyProjectedChannelAutoGroup(created.ID, ctx)
				continue
			}

			detail.ID = binding.ChannelID
			if _, updateErr := op.ChannelUpdate(&detail, ctx); updateErr != nil {
				return nil, fmt.Errorf("failed to update managed channel: %w", updateErr)
			}
			updateBinding := map[string]any{"group_key": bindingKey}
			if group.ID != 0 {
				updateBinding["site_user_group_id"] = group.ID
			} else {
				updateBinding["site_user_group_id"] = nil
			}
			if err := db.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("id = ?", binding.ID).Updates(updateBinding).Error; err != nil {
				return nil, fmt.Errorf("failed to update site channel binding: %w", err)
			}
			managedChannelIDs = append(managedChannelIDs, binding.ChannelID)
			op.InvalidateSiteBindingCache()
			applyProjectedChannelAutoGroup(binding.ChannelID, ctx)
		}
	}

	desiredSet := make(map[string]struct{})
	for _, groupKey := range desiredKeys {
		modelBuckets := partitionSiteModelsByRouteType(modelsByGroup[groupKey], shouldSplit, siteRecord)
		for routeType, bucketModels := range modelBuckets {
			if len(bucketModels) == 0 {
				continue
			}
			if _, supported := routeType.ToProtocol(); !supported {
				continue
			}
			desiredSet[model.ComposeSiteChannelBindingKey(groupKey, routeType, shouldSplit)] = struct{}{}
		}
	}

	for _, binding := range existingBindings {
		bindingKey := model.NormalizeSiteGroupKey(binding.GroupKey)
		if _, ok := desiredSet[bindingKey]; ok {
			continue
		}
		baseGroupKey, _ := model.ParseSiteChannelBindingKey(bindingKey)
		if group, ok := groupMap[baseGroupKey]; ok && isSiteGroupProjectionSystemPaused(group) {
			if err := updateSiteChannelBindingGroup(ctx, binding.ID, group); err != nil {
				return nil, err
			}
			if err := op.ChannelEnabled(binding.ChannelID, false, ctx); err != nil {
				log.Warnf("failed to disable system-paused managed channel %d: %v", binding.ChannelID, err)
			}
			continue
		}
		if err := op.ChannelDel(binding.ChannelID, ctx); err != nil {
			log.Warnf("failed to delete stale managed channel %d: %v", binding.ChannelID, err)
		}
		if err := db.GetDB().WithContext(ctx).Delete(&model.SiteChannelBinding{}, binding.ID).Error; err != nil {
			return nil, fmt.Errorf("failed to delete stale site channel binding: %w", err)
		}
		op.InvalidateSiteBindingCache()
	}

	return managedChannelIDs, nil
}

// applyProjectedChannelAutoGroup 在渠道完成投影后按生效的自动分组模式补充分组成员。
func applyProjectedChannelAutoGroup(channelID int, ctx context.Context) {
	channel, err := op.ChannelGet(channelID)
	if err != nil {
		return
	}
	if effective := op.EffectiveProjectedChannelAutoGroup(channel); effective != model.AutoGroupTypeNone {
		op.ChannelAutoGroupWithMode(&channel, effective, ctx)
	}
}

func isSiteGroupProjectionActive(siteRecord *model.Site, account *model.SiteAccount, group model.SiteUserGroup, tokens []model.SiteToken) bool {
	if siteRecord == nil || account == nil {
		return false
	}
	if !siteRecord.Enabled || !account.Enabled {
		return false
	}
	if !hasUsableToken(tokens) {
		return false
	}
	if group.ProjectionDisabled || group.ProjectionSuspended {
		return false
	}
	switch group.ModelSyncStatus {
	case "", model.SiteGroupModelSyncStatusIdle,
		model.SiteGroupModelSyncStatusSynced,
		model.SiteGroupModelSyncStatusStale,
		model.SiteGroupModelSyncStatusFailed,
		model.SiteGroupModelSyncStatusUnresolved:
		return true
	default:
		return false
	}
}

func isSiteGroupProjectionSystemPaused(group model.SiteUserGroup) bool {
	if group.ProjectionDisabled {
		return false
	}
	if group.ProjectionSuspended {
		return true
	}
	switch group.ModelSyncStatus {
	case model.SiteGroupModelSyncStatusEmpty, model.SiteGroupModelSyncStatusMissingKey:
		return true
	default:
		return false
	}
}

func updateSiteChannelBindingGroup(ctx context.Context, bindingID int, group model.SiteUserGroup) error {
	updates := map[string]any{}
	if group.ID != 0 {
		updates["site_user_group_id"] = group.ID
	} else {
		updates["site_user_group_id"] = nil
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("id = ?", bindingID).Updates(updates).Error; err != nil {
		return fmt.Errorf("failed to update paused site channel binding: %w", err)
	}
	return nil
}

func ProjectSite(ctx context.Context, siteID int) error {
	siteRecord, err := op.SiteGet(siteID, ctx)
	if err != nil {
		return err
	}
	for _, account := range siteRecord.Accounts {
		if _, err := ProjectAccount(ctx, account.ID); err != nil {
			return err
		}
	}
	return nil
}

func buildManagedChannelName(siteRecord *model.Site, account *model.SiteAccount, group model.SiteUserGroup, routeType model.SiteModelRouteType) string {
	groupName := model.NormalizeSiteGroupName(group.GroupKey, group.Name)
	formatName := model.CompactSiteModelRouteTypeName(routeType)
	return fmt.Sprintf("%s/%s/%s-%s", siteRecord.Name, account.Name, groupName, formatName)
}

// uniqueManagedChannelName 生成不与任何已有渠道(尤其人工创建的普通渠道)冲突的名称;
// 已有渠道名称被占用时追加序号, 绝不占用或改写非本绑定拥有的渠道。
func uniqueManagedChannelName(ctx context.Context, desired string, ownChannelID int) (string, error) {
	desired = strings.TrimSpace(desired)
	if desired == "" {
		desired = "site-channel"
	}
	candidate := desired
	for index := 2; ; index++ {
		var existing model.Channel
		err := db.GetDB().WithContext(ctx).Select("id").Where("name = ?", candidate).First(&existing).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return candidate, nil
			}
			return "", err
		}
		if ownChannelID > 0 && existing.ID == ownChannelID {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s (%d)", desired, index)
	}
}

func buildProjectedChannelBaseURL(siteRecord *model.Site) string {
	if siteRecord == nil {
		return ""
	}

	baseURL := strings.TrimRight(strings.TrimSpace(siteRecord.BaseURL), "/")
	if baseURL == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(baseURL), "/v1") {
		return baseURL
	}
	return baseURL + "/v1"
}

// resolveProjectedChannelBaseURL returns the base URL for a projected channel
// of the given route type. A per-route override on the site (RouteBaseURLs)
// wins and is used verbatim; otherwise the default site base URL handling
// (with the "/v1" convention) applies. This lets one upstream expose different
// protocols under different path prefixes.
func resolveProjectedChannelBaseURL(siteRecord *model.Site, routeType model.SiteModelRouteType) string {
	if override, ok := siteRecord.ResolveRouteBaseURL(routeType); ok {
		return override
	}
	return buildProjectedChannelBaseURL(siteRecord)
}

// resolveProjectedChannelPaths 把站点基础地址拆成上游 Channel 的基础地址与三条协议路径。
// 站点基础地址按 /v1 约定补全后, 若以 /v1 结尾则 BaseURL 去掉该后缀、路径使用 /v1/... 默认形态;
// 若站点配置了不带 /v1 的路由覆盖地址, 则保留覆盖地址并用 Hureru 约定的协议后缀拼接。
func resolveProjectedChannelPaths(siteRecord *model.Site, routeType model.SiteModelRouteType) (string, string, string, string) {
	effectiveBase := resolveProjectedChannelBaseURL(siteRecord, routeType)
	baseRoot := effectiveBase
	prefix := ""
	if strings.HasSuffix(strings.ToLower(effectiveBase), "/v1") && len(effectiveBase) > 3 {
		baseRoot = effectiveBase[:len(effectiveBase)-3]
		prefix = "/v1"
	}
	return baseRoot, prefix + "/chat/completions", prefix + "/responses", prefix + "/messages"
}

func resolveProjectedChannelProxy(siteRecord *model.Site, account *model.SiteAccount) (bool, string) {
	proxyURL, useAppProxy := resolveSiteAccountProxyURL(siteRecord, account)
	if proxyURL != "" {
		return true, proxyURL
	}
	return useAppProxy, ""
}

func nonNilSiteCustomHeaders(headers []model.CustomHeader) []model.CustomHeader {
	if len(headers) == 0 {
		return []model.CustomHeader{}
	}
	result := make([]model.CustomHeader, len(headers))
	copy(result, headers)
	return result
}

// isUsableSiteToken reports whether a token can produce a projected channel
// key: it must be ready, unmasked, and carry a non-empty normalized value.
func isUsableSiteToken(token model.SiteToken) bool {
	if !model.IsReadySiteToken(token) || model.IsMaskedSiteTokenValue(token.Token) {
		return false
	}
	return strings.TrimSpace(token.Token) != ""
}

// hasUsableToken reports whether at least one token would yield a channel key,
// keeping projection activation aligned with buildChannelKeyConfigs.
func hasUsableToken(tokens []model.SiteToken) bool {
	for _, token := range tokens {
		if isUsableSiteToken(token) {
			return true
		}
	}
	return false
}

func sanitizeSiteChannelKeyName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	var builder strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsControl(r):
			continue
		case r == '/' || r == '\\':
			builder.WriteRune('-')
		default:
			builder.WriteRune(r)
		}
	}
	out := strings.TrimSpace(builder.String())
	runes := []rune(out)
	if len(runes) > 64 {
		out = string(runes[:64])
	}
	return out
}

// buildChannelKeyConfigs 从就绪站点凭证生成上游 ChannelKey 配置。
// 上游要求同一渠道内凭据名称唯一, 因此名称优先取 token 名称, 重名或空名时附加
// 基于凭据值哈希的稳定后缀(不暴露密钥内容), 保证多次投影名称稳定。
func buildChannelKeyConfigs(tokens []model.SiteToken, platform model.SitePlatform) []model.ChannelKeyConfig {
	type keyCandidate struct {
		token model.SiteToken
		value string
		hash  string
	}
	candidates := make([]keyCandidate, 0, len(tokens))
	seenValues := make(map[string]struct{}, len(tokens))
	for _, token := range tokens {
		if !isUsableSiteToken(token) {
			continue
		}
		normalized := model.NormalizeSiteSyncTokenValueForPlatform(platform, token.Token)
		if normalized == "" {
			continue
		}
		if _, ok := seenValues[normalized]; ok {
			continue
		}
		seenValues[normalized] = struct{}{}
		sum := sha256.Sum256([]byte(normalized))
		candidates = append(candidates, keyCandidate{
			token: token,
			value: normalized,
			hash:  hex.EncodeToString(sum[:4]),
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		left := strings.ToLower(strings.TrimSpace(candidates[i].token.Name))
		right := strings.ToLower(strings.TrimSpace(candidates[j].token.Name))
		if left != right {
			return left < right
		}
		return candidates[i].hash < candidates[j].hash
	})
	usedNames := make(map[string]struct{}, len(candidates))
	result := make([]model.ChannelKeyConfig, 0, len(candidates))
	for _, candidate := range candidates {
		base := sanitizeSiteChannelKeyName(candidate.token.Name)
		if base == "" {
			base = "key-" + candidate.hash
		}
		name := base
		if _, ok := usedNames[name]; ok {
			name = base + "-" + candidate.hash
		}
		for suffix := 2; ; suffix++ {
			if _, ok := usedNames[name]; !ok {
				break
			}
			name = fmt.Sprintf("%s-%s-%d", base, candidate.hash, suffix)
		}
		usedNames[name] = struct{}{}
		result = append(result, model.ChannelKeyConfig{
			Name:    name,
			Key:     candidate.value,
			Enabled: candidate.token.Enabled,
		})
	}
	return result
}

func syncProjectedModelPrices(ctx context.Context, modelsByGroup map[string][]model.SiteModel) error {
	seen := make(map[string]struct{})
	infos := make([]model.LLMInfo, 0)
	for _, groupModels := range modelsByGroup {
		for _, item := range groupModels {
			name := strings.ToLower(strings.TrimSpace(item.ModelName))
			if name == "" {
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			info := model.LLMInfo{Name: name}
			if modelPrice := price.GetLLMPrice(name); modelPrice != nil {
				info.LLMPrice = *modelPrice
			}
			infos = append(infos, info)
		}
	}
	if len(infos) == 0 {
		return nil
	}
	return op.LLMBatchCreate(infos, ctx)
}

func partitionSiteModelsByRouteType(items []model.SiteModel, split bool, site *model.Site) map[model.SiteModelRouteType][]model.SiteModel {
	if !split {
		routeType := site.PlatformDefaultRouteType()
		if len(items) == 0 {
			return map[model.SiteModelRouteType][]model.SiteModel{}
		}
		return map[model.SiteModelRouteType][]model.SiteModel{routeType: items}
	}
	buckets := make(map[model.SiteModelRouteType][]model.SiteModel)
	for _, item := range items {
		routeType := model.NormalizeSiteModelRouteType(item.RouteType)
		if !model.IsProjectedSiteModelRouteType(routeType) {
			continue
		}
		buckets[routeType] = append(buckets[routeType], item)
	}
	return buckets
}

func compactSiteModels(items []model.SiteModel) []model.SiteModel {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	result := make([]model.SiteModel, 0, len(items))
	for _, item := range items {
		key := model.NormalizeSiteGroupKey(item.GroupKey) + "\x00" + strings.TrimSpace(item.ModelName)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, item)
	}
	slices.SortFunc(result, func(a, b model.SiteModel) int {
		return strings.Compare(a.ModelName, b.ModelName)
	})
	return result
}

func extractSiteModelNames(items []model.SiteModel) []string {
	seen := make(map[string]struct{}, len(items))
	names := make([]string, 0, len(items))
	for _, item := range items {
		name := strings.TrimSpace(item.ModelName)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func siteModelBelongsToProjectedGroup(item model.SiteModel, groupKey string) bool {
	metadata, ok := model.ParseSiteModelRouteMetadata(item.RouteRawPayload)
	if !ok || len(metadata.EnableGroups) == 0 {
		return true
	}
	targetGroupKey := model.NormalizeSiteGroupKey(groupKey)
	for _, explicitGroupKey := range metadata.EnableGroups {
		if model.NormalizeSiteGroupKey(explicitGroupKey) == targetGroupKey {
			return true
		}
	}
	return false
}
