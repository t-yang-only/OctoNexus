package op

import (
	"context"
	"sort"
	"strings"

	"github.com/bestruirui/octopus/internal/model"
)

// LogSiteActionTarget 描述一条请求日志在站点渠道上可执行的禁用模型动作目标。
// 字段形状与前端日志卡片/日志列表的 site-action-targets 响应保持一致。
type LogSiteActionTarget struct {
	SiteID          int    `json:"site_id"`
	SiteName        string `json:"site_name"`
	AccountID       int    `json:"account_id"`
	AccountName     string `json:"account_name"`
	GroupKey        string `json:"group_key"`
	GroupName       string `json:"group_name"`
	ModelName       string `json:"model_name"`
	ModelDisabled   bool   `json:"model_disabled"`
	CanDisableModel bool   `json:"can_disable_model"`
	ChannelID       int    `json:"channel_id"`
	ChannelName     string `json:"channel_name"`
}

// LogSiteActionTargets 是一条日志（含多轮尝试）可用的动作目标集合。
type LogSiteActionTargets struct {
	AttemptTargets    []*LogSiteActionTarget `json:"attempt_targets"`
	LegacyErrorTarget *LogSiteActionTarget   `json:"legacy_error_target,omitempty"`
}

// RequestLogSiteActionTargets 按渠道 ID 批量解析其归属站点/账号/分组下的模型动作元数据。
// 返回 channelID -> 该渠道下按模型名排序的动作目标列表；未绑定站点的渠道不出现在结果中。
// 日志处理器可据此在 Worker B 合并 request_logs 后组装 `/api/v1/log/site-action-targets` 响应：
// 用日志的 channel_id 取本函数结果，再用 ResolveLogSiteActionTarget 按日志模型名选取目标。
func RequestLogSiteActionTargets(ctx context.Context, channelIDs []int) (map[int][]LogSiteActionTarget, error) {
	result := make(map[int][]LogSiteActionTarget)
	if len(channelIDs) == 0 {
		return result, nil
	}
	seenChannels := make(map[int]struct{}, len(channelIDs))
	for _, channelID := range channelIDs {
		if channelID <= 0 {
			continue
		}
		if _, ok := seenChannels[channelID]; ok {
			continue
		}
		seenChannels[channelID] = struct{}{}
		targets, err := siteActionTargetsForChannel(ctx, channelID)
		if err != nil {
			return nil, err
		}
		if len(targets) > 0 {
			result[channelID] = targets
		}
	}
	return result, nil
}

// ResolveLogSiteActionTarget 从渠道的动作目标列表中按模型名选出对应目标。
func ResolveLogSiteActionTarget(targets []LogSiteActionTarget, modelName string) *LogSiteActionTarget {
	modelName = strings.TrimSpace(modelName)
	if modelName == "" || len(targets) == 0 {
		return nil
	}
	for i := range targets {
		if targets[i].ModelName != modelName {
			continue
		}
		target := targets[i]
		return &target
	}
	return nil
}

func siteActionTargetsForChannel(ctx context.Context, channelID int) ([]LogSiteActionTarget, error) {
	channel, err := ChannelGet(channelID)
	if err != nil {
		return nil, nil
	}
	binding, managed, err := ChannelManagedBinding(channelID, ctx)
	if err != nil {
		return nil, err
	}
	if !managed || binding == nil {
		return nil, nil
	}
	site, err := SiteGet(binding.SiteID, ctx)
	if err != nil || site == nil {
		return nil, nil
	}
	var account *model.SiteAccount
	for i := range site.Accounts {
		if site.Accounts[i].ID == binding.SiteAccountID {
			account = &site.Accounts[i]
			break
		}
	}
	if account == nil {
		return nil, nil
	}
	baseGroupKey, _ := model.ParseSiteChannelBindingKey(binding.GroupKey)
	groupName := siteAccountGroupName(*account, baseGroupKey)
	targets := make([]LogSiteActionTarget, 0)
	for _, siteModel := range account.Models {
		if model.NormalizeSiteGroupKey(siteModel.GroupKey) != baseGroupKey {
			continue
		}
		if !siteModelBelongsToGroup(siteModel, baseGroupKey) {
			continue
		}
		modelName := strings.TrimSpace(siteModel.ModelName)
		if modelName == "" {
			continue
		}
		targets = append(targets, LogSiteActionTarget{
			SiteID:          site.ID,
			SiteName:        site.Name,
			AccountID:       account.ID,
			AccountName:     account.Name,
			GroupKey:        baseGroupKey,
			GroupName:       groupName,
			ModelName:       modelName,
			ModelDisabled:   siteModel.Disabled,
			CanDisableModel: true,
			ChannelID:       channel.ID,
			ChannelName:     channel.Name,
		})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].ModelName < targets[j].ModelName })
	return targets, nil
}

func siteAccountGroupName(account model.SiteAccount, groupKey string) string {
	for _, group := range account.UserGroups {
		if model.NormalizeSiteGroupKey(group.GroupKey) == groupKey {
			return model.NormalizeSiteGroupName(groupKey, group.Name)
		}
	}
	return model.NormalizeSiteGroupName(groupKey, groupKey)
}
