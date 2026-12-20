package sitesync

import (
	"context"
	"path/filepath"
	"sort"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

func setupSiteSyncTestDB(t *testing.T) context.Context {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "octopus-sitesync-test.db")
	if err := dbpkg.InitDB("sqlite", dbPath, false); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	t.Cleanup(func() { _ = dbpkg.Close() })

	conn := dbpkg.GetDB()
	if err := conn.AutoMigrate(
		&model.Site{},
		&model.SiteAccount{},
		&model.SiteToken{},
		&model.SiteUserGroup{},
		&model.SiteModel{},
		&model.SiteChannelBinding{},
		&model.StatsSiteModelHourly{},
	); err != nil {
		t.Fatalf("AutoMigrate site models failed: %v", err)
	}
	// 首次 InitDB 会在迁移 006 中删除 groups.match_regex; 生产环境由迁移 015 补回,
	// 测试库在 InitDB 后重新 AutoMigrate groups 以补齐该列。
	if err := conn.AutoMigrate(&model.Group{}); err != nil {
		t.Fatalf("AutoMigrate group failed: %v", err)
	}
	if err := op.InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
	return context.Background()
}

type projectionFixture struct {
	site    *model.Site
	account *model.SiteAccount
	group   *model.SiteUserGroup
}

func createProjectionFixture(t *testing.T, ctx context.Context, platform model.SitePlatform, baseURL string, routeBaseURLs []model.SiteRouteBaseURL, headers []model.CustomHeader) projectionFixture {
	t.Helper()
	site := &model.Site{
		Name:          "Project Site",
		Platform:      platform,
		BaseURL:       baseURL,
		Enabled:       true,
		CustomHeader:  headers,
		RouteBaseURLs: routeBaseURLs,
	}
	if err := op.SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate failed: %v", err)
	}
	account := &model.SiteAccount{
		SiteID:         site.ID,
		Name:           "Primary",
		CredentialType: model.SiteCredentialTypeAccessToken,
		AccessToken:    "test-access-token",
		Enabled:        true,
		AutoSync:       true,
		AutoCheckin:    false,
	}
	if err := op.SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate failed: %v", err)
	}
	group := &model.SiteUserGroup{
		SiteAccountID:   account.ID,
		GroupKey:        model.SiteDefaultGroupKey,
		Name:            "Default",
		ModelSyncStatus: model.SiteGroupModelSyncStatusIdle,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(group).Error; err != nil {
		t.Fatalf("create site group failed: %v", err)
	}
	return projectionFixture{site: site, account: account, group: group}
}

func addSiteToken(t *testing.T, ctx context.Context, accountID int, name string, token string, enabled bool) *model.SiteToken {
	t.Helper()
	row := &model.SiteToken{
		SiteAccountID: accountID,
		Name:          name,
		Token:         token,
		ValueStatus:   model.SiteTokenValueStatusReady,
		GroupKey:      model.SiteDefaultGroupKey,
		GroupName:     model.SiteDefaultGroupName,
		Enabled:       enabled,
		Source:        "sync",
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(row).Error; err != nil {
		t.Fatalf("create site token failed: %v", err)
	}
	return row
}

func addSiteModel(t *testing.T, ctx context.Context, accountID int, name string, routeType model.SiteModelRouteType) *model.SiteModel {
	t.Helper()
	row := &model.SiteModel{
		SiteAccountID: accountID,
		GroupKey:      model.SiteDefaultGroupKey,
		ModelName:     name,
		Source:        "sync",
		RouteType:     routeType,
		RouteSource:   model.SiteModelRouteSourceSyncInferred,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(row).Error; err != nil {
		t.Fatalf("create site model failed: %v", err)
	}
	return row
}

func loadChannelsByBindingGroupKey(t *testing.T, ctx context.Context, accountID int) map[string]model.Channel {
	t.Helper()
	var bindings []model.SiteChannelBinding
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", accountID).Find(&bindings).Error; err != nil {
		t.Fatalf("load bindings failed: %v", err)
	}
	result := make(map[string]model.Channel, len(bindings))
	for _, binding := range bindings {
		var channel model.Channel
		if err := dbpkg.GetDB().WithContext(ctx).First(&channel, binding.ChannelID).Error; err != nil {
			t.Fatalf("load channel %d failed: %v", binding.ChannelID, err)
		}
		result[binding.GroupKey] = channel
	}
	return result
}

func loadChannelKeys(t *testing.T, ctx context.Context, channelID int) []model.ChannelKey {
	t.Helper()
	var keys []model.ChannelKey
	if err := dbpkg.GetDB().WithContext(ctx).Where("channel_id = ?", channelID).Order("name ASC").Find(&keys).Error; err != nil {
		t.Fatalf("load channel keys failed: %v", err)
	}
	return keys
}

func loadChannelModels(t *testing.T, ctx context.Context, channelID int) []model.ChannelModel {
	t.Helper()
	var models []model.ChannelModel
	if err := dbpkg.GetDB().WithContext(ctx).Where("channel_id = ?", channelID).Order("name ASC").Find(&models).Error; err != nil {
		t.Fatalf("load channel models failed: %v", err)
	}
	return models
}

type grantView struct {
	ModelName string
	KeyName   string
	Protocols model.Protocol
}

func loadChannelGrants(t *testing.T, ctx context.Context, channelID int) []grantView {
	t.Helper()
	var grants []model.ChannelGrant
	if err := dbpkg.GetDB().WithContext(ctx).
		Joins("JOIN channel_models ON channel_models.id = channel_grants.channel_model_id").
		Where("channel_models.channel_id = ?", channelID).
		Find(&grants).Error; err != nil {
		t.Fatalf("load channel grants failed: %v", err)
	}
	views := make([]grantView, 0, len(grants))
	for _, grant := range grants {
		var channelModel model.ChannelModel
		var channelKey model.ChannelKey
		if err := dbpkg.GetDB().WithContext(ctx).First(&channelModel, grant.ChannelModelID).Error; err != nil {
			t.Fatalf("load channel model failed: %v", err)
		}
		if err := dbpkg.GetDB().WithContext(ctx).First(&channelKey, grant.ChannelKeyID).Error; err != nil {
			t.Fatalf("load channel key failed: %v", err)
		}
		views = append(views, grantView{ModelName: channelModel.Name, KeyName: channelKey.Name, Protocols: grant.Protocols})
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].ModelName != views[j].ModelName {
			return views[i].ModelName < views[j].ModelName
		}
		return views[i].KeyName < views[j].KeyName
	})
	return views
}

func TestProjectAccountCreatesUpstreamChannelGraph(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, []model.CustomHeader{{HeaderKey: "X-Site-Header", HeaderValue: "site-value"}})
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteToken(t, ctx, fixture.account.ID, "backup", "token-two", true)
	masked := &model.SiteToken{
		SiteAccountID: fixture.account.ID,
		Name:          "masked",
		Token:         "abcd****wxyz",
		ValueStatus:   model.SiteTokenValueStatusMaskedPending,
		GroupKey:      model.SiteDefaultGroupKey,
		GroupName:     model.SiteDefaultGroupName,
		Enabled:       false,
		Source:        "sync",
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(masked).Error; err != nil {
		t.Fatalf("create masked token failed: %v", err)
	}
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4-mini", model.SiteModelRouteTypeOpenAIChat)

	channelIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil {
		t.Fatalf("ProjectAccount failed: %v", err)
	}
	if len(channelIDs) != 1 {
		t.Fatalf("expected 1 projected channel, got %v", channelIDs)
	}
	channelID := channelIDs[0]

	var channel model.Channel
	if err := dbpkg.GetDB().WithContext(ctx).First(&channel, channelID).Error; err != nil {
		t.Fatalf("load channel failed: %v", err)
	}
	if channel.Name != "Project Site/Primary/Default-Chat" {
		t.Fatalf("channel name = %q", channel.Name)
	}
	if channel.BaseURL != "https://upstream.example.com" {
		t.Fatalf("channel base url = %q", channel.BaseURL)
	}
	if channel.Dialect != model.DialectGeneric || !channel.Enabled || channel.Proxy || channel.ChannelProxy != "" {
		t.Fatalf("unexpected channel config: %+v", channel.ChannelConfig)
	}
	if channel.OpenAIChatCompletionPath != "/v1/chat/completions" ||
		channel.OpenAIResponsePath != "/v1/responses" ||
		channel.AnthropicMessagePath != "/v1/messages" {
		t.Fatalf("unexpected protocol paths: %+v", channel.ChannelConfig)
	}
	if len(channel.CustomHeader) != 1 || channel.CustomHeader[0].HeaderKey != "X-Site-Header" {
		t.Fatalf("custom header not projected: %+v", channel.CustomHeader)
	}

	keys := loadChannelKeys(t, ctx, channelID)
	if len(keys) != 2 {
		t.Fatalf("expected 2 channel keys, got %d: %+v", len(keys), keys)
	}
	if keys[0].Name != "backup" || keys[0].Key != "sk-token-two" || !keys[0].Enabled {
		t.Fatalf("unexpected backup key: %+v", keys[0].ChannelKeyConfig)
	}
	if keys[1].Name != "primary" || keys[1].Key != "sk-token-one" || !keys[1].Enabled {
		t.Fatalf("unexpected primary key: %+v", keys[1].ChannelKeyConfig)
	}

	models := loadChannelModels(t, ctx, channelID)
	if len(models) != 2 || models[0].Name != "gpt-5.4" || models[1].Name != "gpt-5.4-mini" {
		t.Fatalf("unexpected channel models: %+v", models)
	}

	grants := loadChannelGrants(t, ctx, channelID)
	if len(grants) != 4 {
		t.Fatalf("expected 4 grants, got %d: %+v", len(grants), grants)
	}
	expectedPairs := map[string]bool{
		"gpt-5.4|backup": true, "gpt-5.4|primary": true,
		"gpt-5.4-mini|backup": true, "gpt-5.4-mini|primary": true,
	}
	for _, grant := range grants {
		if grant.Protocols != model.ProtocolOpenAIChatCompletion {
			t.Fatalf("grant %s/%s protocols = %d, want chat", grant.ModelName, grant.KeyName, grant.Protocols)
		}
		delete(expectedPairs, grant.ModelName+"|"+grant.KeyName)
	}
	if len(expectedPairs) != 0 {
		t.Fatalf("missing grant pairs: %v", expectedPairs)
	}

	var bindings []model.SiteChannelBinding
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", fixture.account.ID).Find(&bindings).Error; err != nil {
		t.Fatalf("load bindings failed: %v", err)
	}
	if len(bindings) != 1 {
		t.Fatalf("expected 1 binding, got %d", len(bindings))
	}
	binding := bindings[0]
	if binding.SiteID != fixture.site.ID || binding.SiteAccountID != fixture.account.ID || binding.ChannelID != channelID || binding.GroupKey != "default" {
		t.Fatalf("unexpected binding: %+v", binding)
	}
	if binding.SiteUserGroupID == nil || *binding.SiteUserGroupID != fixture.group.ID {
		t.Fatalf("binding should reference site user group %d: %+v", fixture.group.ID, binding)
	}

	detail, err := op.ChannelDetailGet(channelID)
	if err != nil {
		t.Fatalf("ChannelDetailGet failed: %v", err)
	}
	if len(detail.Keys) != 2 || len(detail.Models) != 2 || len(detail.Grants) != 4 {
		t.Fatalf("unexpected channel detail: keys=%d models=%d grants=%d", len(detail.Keys), len(detail.Models), len(detail.Grants))
	}

	view, err := op.SiteChannelAccountGet(fixture.site.ID, fixture.account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteChannelAccountGet failed: %v", err)
	}
	if len(view.Groups) != 1 {
		t.Fatalf("expected 1 site channel group, got %+v", view.Groups)
	}
	groupView := view.Groups[0]
	if !groupView.HasProjectedChannel || len(groupView.ProjectedChannelIDs) != 1 || groupView.ProjectedChannelIDs[0] != channelID {
		t.Fatalf("unexpected projected channel view: %+v", groupView)
	}
	if groupView.KeyCount != 3 || groupView.EnabledKeyCount != 2 || groupView.MaskedPendingKeyCount != 1 {
		t.Fatalf("unexpected key counts: key=%d enabled=%d masked=%d", groupView.KeyCount, groupView.EnabledKeyCount, groupView.MaskedPendingKeyCount)
	}
	if len(groupView.ProjectedKeys) != 2 || len(groupView.ProjectedChannels) != 1 {
		t.Fatalf("unexpected projected keys/channels: %+v / %+v", groupView.ProjectedKeys, groupView.ProjectedChannels)
	}
	if groupView.ProjectedChannels[0].RouteType != model.SiteModelRouteTypeOpenAIChat || groupView.ProjectedChannels[0].AutoGroup != model.AutoGroupTypeNone {
		t.Fatalf("unexpected projected channel settings: %+v", groupView.ProjectedChannels[0])
	}
	for _, item := range groupView.Models {
		if item.ProjectedChannelID == nil || *item.ProjectedChannelID != channelID {
			t.Fatalf("model %s should link projected channel %d, got %+v", item.ModelName, channelID, item.ProjectedChannelID)
		}
	}
}

func TestProjectAccountIsIdempotentAndUpdatesChildren(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)

	firstIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(firstIDs) != 1 {
		t.Fatalf("first ProjectAccount failed: ids=%v err=%v", firstIDs, err)
	}
	channelID := firstIDs[0]
	initialKeys := loadChannelKeys(t, ctx, channelID)
	initialModels := loadChannelModels(t, ctx, channelID)
	initialGrants := loadChannelGrants(t, ctx, channelID)
	if len(initialKeys) != 1 || len(initialModels) != 1 || len(initialGrants) != 1 {
		t.Fatalf("unexpected initial children: keys=%d models=%d grants=%d", len(initialKeys), len(initialModels), len(initialGrants))
	}
	var initialGrant model.ChannelGrant
	if err := dbpkg.GetDB().WithContext(ctx).First(&initialGrant).Error; err != nil {
		t.Fatalf("load initial grant failed: %v", err)
	}

	// 幂等重复投影: 同一渠道/绑定/子项主键保持不变。
	secondIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(secondIDs) != 1 || secondIDs[0] != channelID {
		t.Fatalf("second ProjectAccount failed: ids=%v err=%v", secondIDs, err)
	}
	if keys := loadChannelKeys(t, ctx, channelID); len(keys) != 1 || keys[0].ID != initialKeys[0].ID || keys[0].Key != initialKeys[0].Key {
		t.Fatalf("channel keys changed on idempotent project: before=%+v after=%+v", initialKeys, keys)
	}
	if models := loadChannelModels(t, ctx, channelID); len(models) != 1 || models[0].ID != initialModels[0].ID {
		t.Fatalf("channel models changed on idempotent project: before=%+v after=%+v", initialModels, models)
	}
	var grantCount int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.ChannelGrant{}).Count(&grantCount)
	if grantCount != 1 {
		t.Fatalf("expected 1 grant after idempotent project, got %d", grantCount)
	}
	var storedGrant model.ChannelGrant
	if err := dbpkg.GetDB().WithContext(ctx).First(&storedGrant, initialGrant.ID).Error; err != nil || storedGrant.ChannelModelID != initialGrant.ChannelModelID || storedGrant.ChannelKeyID != initialGrant.ChannelKeyID {
		t.Fatalf("grant changed on idempotent project: stored=%+v err=%v", storedGrant, err)
	}

	// 新增凭证与模型后再次投影: 复用原渠道, 追加子项并保留已有主键。
	addSiteToken(t, ctx, fixture.account.ID, "extra", "token-extra", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.5", model.SiteModelRouteTypeOpenAIChat)
	thirdIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(thirdIDs) != 1 || thirdIDs[0] != channelID {
		t.Fatalf("third ProjectAccount failed: ids=%v err=%v", thirdIDs, err)
	}
	keys := loadChannelKeys(t, ctx, channelID)
	models := loadChannelModels(t, ctx, channelID)
	grants := loadChannelGrants(t, ctx, channelID)
	if len(keys) != 2 || len(models) != 2 || len(grants) != 4 {
		t.Fatalf("unexpected children after add: keys=%d models=%d grants=%d", len(keys), len(models), len(grants))
	}
	var primaryKey, extraKey *model.ChannelKey
	for i := range keys {
		switch keys[i].Name {
		case "primary":
			primaryKey = &keys[i]
		case "extra":
			extraKey = &keys[i]
		}
	}
	if primaryKey == nil || primaryKey.ID != initialKeys[0].ID {
		t.Fatalf("existing key ID should be preserved: before=%+v after=%+v", initialKeys, keys)
	}
	if extraKey == nil || extraKey.ID == initialKeys[0].ID {
		t.Fatalf("new key should be added: before=%+v after=%+v", initialKeys, keys)
	}
	if models[0].ID != initialModels[0].ID || models[1].ID == initialModels[0].ID {
		t.Fatalf("model IDs should keep existing and add new: before=%+v after=%+v", initialModels, models)
	}
	var bindingCount int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("site_account_id = ?", fixture.account.ID).Count(&bindingCount)
	if bindingCount != 1 {
		t.Fatalf("expected single binding after updates, got %d", bindingCount)
	}

	// 禁用模型后从投影中移除。
	modelToDisable := models[1]
	if err := op.SiteModelDisabledUpdate(fixture.account.ID, model.SiteDefaultGroupKey, modelToDisable.Name, true, ctx); err != nil {
		t.Fatalf("SiteModelDisabledUpdate failed: %v", err)
	}
	fourthIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(fourthIDs) != 1 || fourthIDs[0] != channelID {
		t.Fatalf("fourth ProjectAccount failed: ids=%v err=%v", fourthIDs, err)
	}
	if models := loadChannelModels(t, ctx, channelID); len(models) != 1 || models[0].Name != "gpt-5.4" {
		t.Fatalf("disabled model should be excluded, got %+v", models)
	}
	if grants := loadChannelGrants(t, ctx, channelID); len(grants) != 2 {
		t.Fatalf("expected 2 grants for 1 model x 2 keys, got %d", len(grants))
	}
}

func TestProjectAccountDisableSuspendAndDelete(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)

	ids, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ProjectAccount failed: ids=%v err=%v", ids, err)
	}
	channelID := ids[0]

	// 禁用站点: 渠道应被禁用但保留绑定。
	if err := op.SiteEnabled(fixture.site.ID, false, ctx); err != nil {
		t.Fatalf("SiteEnabled(false) failed: %v", err)
	}
	ids, err = ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 || ids[0] != channelID {
		t.Fatalf("ProjectAccount after site disable failed: ids=%v err=%v", ids, err)
	}
	channel, err := op.ChannelGet(channelID)
	if err != nil || channel.Enabled {
		t.Fatalf("expected disabled managed channel, got enabled=%v err=%v", channel.Enabled, err)
	}
	if err := op.SiteEnabled(fixture.site.ID, true, ctx); err != nil {
		t.Fatalf("SiteEnabled(true) failed: %v", err)
	}
	ids, err = ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 || ids[0] != channelID {
		t.Fatalf("ProjectAccount after site enable failed: ids=%v err=%v", ids, err)
	}
	if channel, err = op.ChannelGet(channelID); err != nil || !channel.Enabled {
		t.Fatalf("expected enabled managed channel after re-enable, got enabled=%v err=%v", channel.Enabled, err)
	}

	// 禁用账号: 同样禁用渠道。
	if err := op.SiteAccountEnabled(fixture.account.ID, false, ctx); err != nil {
		t.Fatalf("SiteAccountEnabled(false) failed: %v", err)
	}
	if _, err := ProjectAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("ProjectAccount after account disable failed: %v", err)
	}
	if channel, err = op.ChannelGet(channelID); err != nil || channel.Enabled {
		t.Fatalf("expected disabled managed channel after account disable, got enabled=%v err=%v", channel.Enabled, err)
	}
	if err := op.SiteAccountEnabled(fixture.account.ID, true, ctx); err != nil {
		t.Fatalf("SiteAccountEnabled(true) failed: %v", err)
	}
	if _, err := ProjectAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("ProjectAccount after account enable failed: %v", err)
	}
	if channel, err = op.ChannelGet(channelID); err != nil || !channel.Enabled {
		t.Fatalf("expected enabled managed channel after account enable, got enabled=%v err=%v", channel.Enabled, err)
	}

	// 分组因缺失 Key 等原因系统暂停: 保留绑定但禁用渠道。
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.SiteUserGroup{}).Where("id = ?", fixture.group.ID).Updates(map[string]any{
		"projection_suspended":      true,
		"model_sync_status":         model.SiteGroupModelSyncStatusMissingKey,
		"projection_suspend_reason": "missing key",
	}).Error; err != nil {
		t.Fatalf("suspend group failed: %v", err)
	}
	if _, err := ProjectAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("ProjectAccount with suspended group failed: %v", err)
	}
	if channel, err = op.ChannelGet(channelID); err != nil || channel.Enabled {
		t.Fatalf("expected suspended group channel disabled, got enabled=%v err=%v", channel.Enabled, err)
	}
	var bindingCount int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("site_account_id = ?", fixture.account.ID).Count(&bindingCount)
	if bindingCount != 1 {
		t.Fatalf("expected binding retained for system-paused group, got %d", bindingCount)
	}

	// 恢复分组后重新启用渠道。
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.SiteUserGroup{}).Where("id = ?", fixture.group.ID).Updates(map[string]any{
		"projection_suspended":      false,
		"projection_suspend_reason": "",
		"model_sync_status":         model.SiteGroupModelSyncStatusSynced,
	}).Error; err != nil {
		t.Fatalf("restore group failed: %v", err)
	}
	if _, err := ProjectAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("ProjectAccount after group restore failed: %v", err)
	}
	if channel, err = op.ChannelGet(channelID); err != nil || !channel.Enabled {
		t.Fatalf("expected restored group channel enabled, got enabled=%v err=%v", channel.Enabled, err)
	}

	// 用户主动关闭投影: 删除渠道与绑定。
	if err := dbpkg.GetDB().WithContext(ctx).Model(&model.SiteUserGroup{}).Where("id = ?", fixture.group.ID).Update("projection_disabled", true).Error; err != nil {
		t.Fatalf("disable group projection failed: %v", err)
	}
	if _, err := ProjectAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("ProjectAccount after projection disabled failed: %v", err)
	}
	if _, err := op.ChannelGet(channelID); err == nil {
		t.Fatalf("expected channel deleted when group projection disabled")
	}
	var channelCount, remainingBindings int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", channelID).Count(&channelCount)
	dbpkg.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("site_account_id = ?", fixture.account.ID).Count(&remainingBindings)
	if channelCount != 0 || remainingBindings != 0 {
		t.Fatalf("expected channel and binding deleted, got channels=%d bindings=%d", channelCount, remainingBindings)
	}
}

func TestProjectAccountRecreatesMissingChannelForExistingBinding(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)

	ids, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("initial ProjectAccount failed: ids=%v err=%v", ids, err)
	}
	oldChannelID := ids[0]
	if err := op.ChannelDel(oldChannelID, ctx); err != nil {
		t.Fatalf("ChannelDel failed: %v", err)
	}
	var oldChannelCount int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", oldChannelID).Count(&oldChannelCount)
	if oldChannelCount != 0 {
		t.Fatalf("expected old channel deleted")
	}

	newIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(newIDs) != 1 {
		t.Fatalf("ProjectAccount after channel delete failed: ids=%v err=%v", newIDs, err)
	}
	newChannelID := newIDs[0]
	if newChannelID == oldChannelID {
		t.Fatalf("expected recreated channel to receive a new id")
	}
	var bindings []model.SiteChannelBinding
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", fixture.account.ID).Find(&bindings).Error; err != nil {
		t.Fatalf("load bindings failed: %v", err)
	}
	if len(bindings) != 1 || bindings[0].ChannelID != newChannelID {
		t.Fatalf("expected single binding pointing to new channel, got %+v", bindings)
	}
	if _, err := op.ChannelGet(newChannelID); err != nil {
		t.Fatalf("recreated channel missing from cache: %v", err)
	}
	againIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(againIDs) != 1 || againIDs[0] != newChannelID {
		t.Fatalf("ProjectAccount after recreate should be idempotent: ids=%v err=%v", againIDs, err)
	}
}

func TestProjectAccountNeverOverwritesManualChannel(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)

	manualDetail := model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    "Project Site/Primary/Default-Chat",
			Dialect: model.DialectGeneric,
			Enabled: true,
			BaseURL: "https://manual.example.com",
		},
		Keys:   []model.ChannelKeyConfig{{Name: "manual-key", Key: "sk-manual-secret", Enabled: true}},
		Models: []string{"manual-model"},
		Grants: []model.ChannelGrantConfig{{ModelName: "manual-model", KeyName: "manual-key", Protocols: model.ProtocolOpenAIChatCompletion}},
	}
	manualChannel, err := op.ChannelCreate(&manualDetail, ctx)
	if err != nil {
		t.Fatalf("create manual channel failed: %v", err)
	}

	ids, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ProjectAccount failed: ids=%v err=%v", ids, err)
	}
	if ids[0] == manualChannel.ID {
		t.Fatalf("ProjectAccount must not adopt manual channel")
	}
	managedChannel, err := op.ChannelGet(ids[0])
	if err != nil {
		t.Fatalf("ChannelGet managed failed: %v", err)
	}
	if managedChannel.Name != "Project Site/Primary/Default-Chat (2)" {
		t.Fatalf("managed channel name = %q, want suffixed unique name", managedChannel.Name)
	}
	manualAfter, err := op.ChannelDetailGet(manualChannel.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet manual failed: %v", err)
	}
	if manualAfter.Name != "Project Site/Primary/Default-Chat" || manualAfter.BaseURL != "https://manual.example.com" {
		t.Fatalf("manual channel was modified: %+v", manualAfter.ChannelConfig)
	}
	if len(manualAfter.Keys) != 1 || manualAfter.Keys[0].Name != "manual-key" || manualAfter.Keys[0].Key != "sk-manual-secret" {
		t.Fatalf("manual channel keys modified: %+v", manualAfter.Keys)
	}
	if len(manualAfter.Models) != 1 || manualAfter.Models[0] != "manual-model" || len(manualAfter.Grants) != 1 {
		t.Fatalf("manual channel models/grants modified: models=%v grants=%+v", manualAfter.Models, manualAfter.Grants)
	}
}

func TestProjectAccountRouteTypeMappingAndUnsupportedTypes(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://gateway.example.com",
		[]model.SiteRouteBaseURL{{RouteType: model.SiteModelRouteTypeAnthropic, BaseURL: "https://claude.example.com/v1"}}, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "chat-model", model.SiteModelRouteTypeOpenAIChat)
	addSiteModel(t, ctx, fixture.account.ID, "response-model", model.SiteModelRouteTypeOpenAIResponse)
	addSiteModel(t, ctx, fixture.account.ID, "claude-sonnet", model.SiteModelRouteTypeAnthropic)
	addSiteModel(t, ctx, fixture.account.ID, "gemini-pro", model.SiteModelRouteTypeGemini)
	addSiteModel(t, ctx, fixture.account.ID, "embed-model", model.SiteModelRouteTypeOpenAIEmbedding)

	channelIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil {
		t.Fatalf("ProjectAccount failed: %v", err)
	}
	if len(channelIDs) != 3 {
		t.Fatalf("expected 3 supported route channels, got %d: %v", len(channelIDs), channelIDs)
	}
	channelsByBinding := loadChannelsByBindingGroupKey(t, ctx, fixture.account.ID)
	if len(channelsByBinding) != 3 {
		t.Fatalf("expected 3 bindings, got %v", channelsByBinding)
	}
	chatChannel, ok := channelsByBinding["default"]
	if !ok {
		t.Fatalf("missing default chat binding: %v", channelsByBinding)
	}
	if chatChannel.BaseURL != "https://gateway.example.com" || chatChannel.OpenAIChatCompletionPath != "/v1/chat/completions" {
		t.Fatalf("unexpected chat channel: %+v", chatChannel.ChannelConfig)
	}
	if models := loadChannelModels(t, ctx, chatChannel.ID); len(models) != 1 || models[0].Name != "chat-model" {
		t.Fatalf("unexpected chat channel models: %+v", models)
	}
	if grants := loadChannelGrants(t, ctx, chatChannel.ID); len(grants) != 1 || grants[0].Protocols != model.ProtocolOpenAIChatCompletion {
		t.Fatalf("unexpected chat grants: %+v", grants)
	}

	responseChannel, ok := channelsByBinding["default::openai-response"]
	if !ok {
		t.Fatalf("missing openai_response binding: %v", channelsByBinding)
	}
	if responseChannel.BaseURL != "https://gateway.example.com" || responseChannel.OpenAIResponsePath != "/v1/responses" {
		t.Fatalf("unexpected response channel: %+v", responseChannel.ChannelConfig)
	}
	if grants := loadChannelGrants(t, ctx, responseChannel.ID); len(grants) != 1 || grants[0].Protocols != model.ProtocolOpenAIResponse {
		t.Fatalf("unexpected response grants: %+v", grants)
	}

	anthropicChannel, ok := channelsByBinding["default::anthropic"]
	if !ok {
		t.Fatalf("missing anthropic binding: %v", channelsByBinding)
	}
	if anthropicChannel.BaseURL != "https://claude.example.com" || anthropicChannel.AnthropicMessagePath != "/v1/messages" {
		t.Fatalf("unexpected anthropic channel: %+v", anthropicChannel.ChannelConfig)
	}
	if models := loadChannelModels(t, ctx, anthropicChannel.ID); len(models) != 1 || models[0].Name != "claude-sonnet" {
		t.Fatalf("unexpected anthropic models: %+v", models)
	}
	if grants := loadChannelGrants(t, ctx, anthropicChannel.ID); len(grants) != 1 || grants[0].Protocols != model.ProtocolAnthropicMessage {
		t.Fatalf("unexpected anthropic grants: %+v", grants)
	}

	var totalModels int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.ChannelModel{}).Count(&totalModels)
	if totalModels != 3 {
		t.Fatalf("unsupported route models should not be projected, total channel models=%d", totalModels)
	}
	var unsupportedCount int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.ChannelModel{}).Where("name IN ?", []string{"gemini-pro", "embed-model"}).Count(&unsupportedCount)
	if unsupportedCount != 0 {
		t.Fatalf("unsupported route models were projected")
	}

	view, err := op.SiteChannelAccountGet(fixture.site.ID, fixture.account.ID, ctx)
	if err != nil {
		t.Fatalf("SiteChannelAccountGet failed: %v", err)
	}
	viewByModel := map[string]*model.SiteChannelModel{}
	for i := range view.Groups[0].Models {
		item := view.Groups[0].Models[i]
		viewByModel[item.ModelName] = &item
	}
	for modelName, expectedChannelID := range map[string]int{
		"chat-model":     chatChannel.ID,
		"response-model": responseChannel.ID,
		"claude-sonnet":  anthropicChannel.ID,
	} {
		item := viewByModel[modelName]
		if item == nil || item.ProjectedChannelID == nil || *item.ProjectedChannelID != expectedChannelID {
			t.Fatalf("view model %s projected channel = %+v, want %d", modelName, item, expectedChannelID)
		}
	}
	for _, modelName := range []string{"gemini-pro", "embed-model"} {
		item := viewByModel[modelName]
		if item == nil {
			t.Fatalf("unsupported model %s missing from site channel view", modelName)
		}
		if item.ProjectedChannelID != nil {
			t.Fatalf("unsupported model %s should not link a projected channel, got %d", modelName, *item.ProjectedChannelID)
		}
	}
}

func TestProjectAccountAPIPlatformKeepsSingleRoute(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformAPI, "https://api.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "api-key-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)
	addSiteModel(t, ctx, fixture.account.ID, "claude-sonnet", model.SiteModelRouteTypeAnthropic)

	channelIDs, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(channelIDs) != 1 {
		t.Fatalf("ProjectAccount failed: ids=%v err=%v", channelIDs, err)
	}
	channel, err := op.ChannelGet(channelIDs[0])
	if err != nil {
		t.Fatalf("ChannelGet failed: %v", err)
	}
	if channel.BaseURL != "https://api.example.com" || channel.OpenAIChatCompletionPath != "/v1/chat/completions" {
		t.Fatalf("unexpected API platform channel: %+v", channel.ChannelConfig)
	}
	if channel.Name != "Project Site/Primary/Default-Chat" {
		t.Fatalf("unexpected API platform channel name: %q", channel.Name)
	}
	keys := loadChannelKeys(t, ctx, channelIDs[0])
	if len(keys) != 1 || keys[0].Key != "api-key-one" {
		t.Fatalf("direct provider token should be kept verbatim, got %+v", keys)
	}
	if models := loadChannelModels(t, ctx, channelIDs[0]); len(models) != 2 {
		t.Fatalf("expected both models on single API platform channel, got %+v", models)
	}
	if grants := loadChannelGrants(t, ctx, channelIDs[0]); len(grants) != 2 {
		t.Fatalf("expected 2 grants, got %d", len(grants))
	} else {
		for _, grant := range grants {
			if grant.Protocols != model.ProtocolOpenAIChatCompletion {
				t.Fatalf("API platform single channel grant protocols = %d, want chat", grant.Protocols)
			}
		}
	}
}

func TestProjectAccountAutoGroupRespectsMatchRegex(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	for _, name := range []string{"gpt-5.4", "gpt-5.4-pro", "gpt-5.4-mini", "gpt-5.4-nano"} {
		addSiteModel(t, ctx, fixture.account.ID, name, model.SiteModelRouteTypeOpenAIChat)
	}
	regex := `^gpt-5\.4(-pro)?$`
	group, err := op.GroupCreate(&model.GroupCreateRequest{Name: "gpt-5.4", MatchRegex: &regex}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate failed: %v", err)
	}

	// 全局自动分组模式(旧版 Fuzzy)下, 正则优先于模式生效。
	fuzzy := model.AutoGroupTypeFuzzy
	if _, err := op.GroupAutoGroupConfigUpdate(&model.GroupAutoGroupConfigUpdateRequest{ProjectedGlobalAutoGroup: &fuzzy}, ctx); err != nil {
		t.Fatalf("set global auto group failed: %v", err)
	}
	ids, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ProjectAccount failed: ids=%v err=%v", ids, err)
	}
	groupView, err := op.GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet failed: %v", err)
	}
	matched := make([]string, 0, len(groupView.Items))
	for _, item := range groupView.Items {
		matched = append(matched, item.ModelName)
	}
	sort.Strings(matched)
	want := []string{"gpt-5.4", "gpt-5.4-pro"}
	if len(matched) != len(want) || matched[0] != want[0] || matched[1] != want[1] {
		t.Fatalf("auto-group matched models = %v, want %v", matched, want)
	}

	// 更新投影渠道设置(自动分组模式/参数覆盖)后, 再次投影需保留这些手工配置。
	channelID := ids[0]
	if err := op.UpdateSiteProjectedChannelSettings(fixture.site.ID, fixture.account.ID, []model.SiteProjectedChannelSettingsUpdateRequest{{
		ChannelID:     channelID,
		AutoGroup:     model.AutoGroupTypeFuzzy,
		ParamOverride: `{"temperature":0.2}`,
	}}, ctx); err != nil {
		t.Fatalf("UpdateSiteProjectedChannelSettings failed: %v", err)
	}
	if _, err := ProjectAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("ProjectAccount after settings update failed: %v", err)
	}
	channel, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatalf("ChannelGet failed: %v", err)
	}
	if channel.AutoGroup != model.AutoGroupTypeFuzzy {
		t.Fatalf("channel auto_group was not preserved: %v", channel.AutoGroup)
	}
	if channel.ParamOverride != `{"temperature":0.2}` {
		t.Fatalf("channel param_override was not preserved: %q", channel.ParamOverride)
	}
	groupView, err = op.GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet after reproject failed: %v", err)
	}
	if len(groupView.Items) != 2 {
		t.Fatalf("reprojection duplicated auto group items: %d", len(groupView.Items))
	}
}

func TestStatsSiteModelHourlyMapsChannelBinding(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)

	ids, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ProjectAccount failed: ids=%v err=%v", ids, err)
	}
	binding, ok := op.SiteChannelBindingForChannel(ids[0])
	if !ok || binding.SiteAccountID != fixture.account.ID || binding.BaseGroupKey != model.SiteDefaultGroupKey {
		t.Fatalf("unexpected channel binding lookup: %+v ok=%v", binding, ok)
	}

	op.StatsSiteModelHourlyUpdate(ids[0], "gpt-5.4", model.StatsMetrics{RequestSuccess: 1, RequestFailed: 2})
	history, err := op.SiteChannelModelHourlyForAccount(ctx, fixture.account.ID)
	if err != nil {
		t.Fatalf("SiteChannelModelHourlyForAccount failed: %v", err)
	}
	summary := history[model.SiteDefaultGroupKey+"\x00gpt-5.4"]
	if summary == nil || summary.SuccessCount != 1 || summary.FailureCount != 2 {
		t.Fatalf("unexpected pending history summary: %+v", summary)
	}
	if err := op.StatsSiteModelHourlySaveDB(ctx); err != nil {
		t.Fatalf("StatsSiteModelHourlySaveDB failed: %v", err)
	}
	var rows []model.StatsSiteModelHourly
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", fixture.account.ID).Find(&rows).Error; err != nil {
		t.Fatalf("load hourly rows failed: %v", err)
	}
	if len(rows) != 1 || rows[0].ModelName != "gpt-5.4" || rows[0].RequestSuccess != 1 || rows[0].RequestFailed != 2 {
		t.Fatalf("unexpected persisted hourly rows: %+v", rows)
	}
}
