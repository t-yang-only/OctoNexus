package op

import (
	"context"
	"strings"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func createSiteChannelSuspendFixture(t *testing.T, ctx context.Context) (*model.Site, *model.SiteAccount) {
	t.Helper()
	site := &model.Site{Name: "Suspend Site", Platform: model.SitePlatformNewAPI, BaseURL: "https://upstream.example.com", Enabled: true}
	if err := SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate failed: %v", err)
	}
	account := &model.SiteAccount{SiteID: site.ID, Name: "Primary", CredentialType: model.SiteCredentialTypeAccessToken, AccessToken: "test-access-token", Enabled: true, AutoSync: false, AutoCheckin: false}
	if err := SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate failed: %v", err)
	}
	group := model.SiteUserGroup{
		SiteAccountID:           account.ID,
		GroupKey:                model.SiteDefaultGroupKey,
		Name:                    model.SiteDefaultGroupName,
		ProjectionSuspended:     true,
		ProjectionSuspendReason: "missing key",
		ModelSyncStatus:         model.SiteGroupModelSyncStatusMissingKey,
		ModelSyncMessage:        "missing key",
		ModelSyncFailureCount:   2,
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&group).Error; err != nil {
		t.Fatalf("create suspended group failed: %v", err)
	}
	return site, account
}

func TestUpdateSiteSourceKeysRestoresSystemPausedProjection(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	site, account := createSiteChannelSuspendFixture(t, ctx)
	modelRow := model.SiteModel{SiteAccountID: account.ID, GroupKey: model.SiteDefaultGroupKey, ModelName: "gpt-4o-restored", Source: "manual", RouteType: model.SiteModelRouteTypeOpenAIChat, RouteSource: model.SiteModelRouteSourceManualOverride, ManualOverride: true}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&modelRow).Error; err != nil {
		t.Fatalf("create model failed: %v", err)
	}

	req := &model.SiteSourceKeyUpdateRequest{
		GroupKey: model.SiteDefaultGroupKey,
		KeysToAdd: []model.SiteSourceKeyAddRequest{{
			Enabled: true,
			Token:   "key-restored",
			Name:    "restored",
		}},
	}
	if err := UpdateSiteSourceKeys(site.ID, account.ID, req, ctx); err != nil {
		t.Fatalf("UpdateSiteSourceKeys failed: %v", err)
	}

	var group model.SiteUserGroup
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ? AND group_key = ?", account.ID, model.SiteDefaultGroupKey).First(&group).Error; err != nil {
		t.Fatalf("query group failed: %v", err)
	}
	if group.ProjectionSuspended {
		t.Fatalf("expected source key update to restore suspended projection")
	}
	if group.ModelSyncStatus != model.SiteGroupModelSyncStatusIdle {
		t.Fatalf("expected restored sync status idle, got %q", group.ModelSyncStatus)
	}
}

func TestSiteManualModelsAddRestoresSystemPausedProjection(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	site, account := createSiteChannelSuspendFixture(t, ctx)
	token := model.SiteToken{SiteAccountID: account.ID, Name: "ready", Token: "sk-test-ready-key", GroupKey: model.SiteDefaultGroupKey, GroupName: model.SiteDefaultGroupName, Enabled: true, ValueStatus: model.SiteTokenValueStatusReady}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&token).Error; err != nil {
		t.Fatalf("create ready token failed: %v", err)
	}

	req := &model.SiteManualModelAddRequest{
		GroupKey: model.SiteDefaultGroupKey,
		Models: []model.SiteManualModelAddEntry{{
			ModelName: "gpt-4o-manual",
			RouteType: model.SiteModelRouteTypeOpenAIChat,
		}},
	}
	if err := SiteManualModelsAdd(site.ID, account.ID, req, ctx); err != nil {
		t.Fatalf("SiteManualModelsAdd failed: %v", err)
	}

	var group model.SiteUserGroup
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ? AND group_key = ?", account.ID, model.SiteDefaultGroupKey).First(&group).Error; err != nil {
		t.Fatalf("query group failed: %v", err)
	}
	if group.ProjectionSuspended {
		t.Fatalf("expected manual model add to restore suspended projection")
	}
	if group.ModelSyncStatus != model.SiteGroupModelSyncStatusIdle {
		t.Fatalf("expected restored sync status idle, got %q", group.ModelSyncStatus)
	}
}

func TestUpdateSiteSourceKeysRejectsMaskedPendingTokenWhenInputDoesNotMatch(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	site, account := createSiteChannelSuspendFixture(t, ctx)
	row := model.SiteToken{
		SiteAccountID: account.ID,
		Name:          "legacy",
		Token:         "abcd**********wxyz",
		GroupKey:      model.SiteDefaultGroupKey,
		GroupName:     model.SiteDefaultGroupName,
		Enabled:       false,
		ValueStatus:   model.SiteTokenValueStatusMaskedPending,
		Source:        "sync",
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatalf("create masked token failed: %v", err)
	}

	wrong := "zzzzSOMETHINGqqqq"
	err := UpdateSiteSourceKeys(site.ID, account.ID, &model.SiteSourceKeyUpdateRequest{
		GroupKey: model.SiteDefaultGroupKey,
		KeysToUpdate: []model.SiteSourceKeyUpdateItem{{
			ID:    row.ID,
			Token: &wrong,
		}},
	}, ctx)
	if err == nil || !strings.Contains(err.Error(), "脱敏") {
		t.Fatalf("expected masked-mismatch error, got %v", err)
	}

	updated := "abcdREALREALwxyz"
	if err := UpdateSiteSourceKeys(site.ID, account.ID, &model.SiteSourceKeyUpdateRequest{
		GroupKey: model.SiteDefaultGroupKey,
		KeysToUpdate: []model.SiteSourceKeyUpdateItem{{
			ID:    row.ID,
			Token: &updated,
		}},
	}, ctx); err != nil {
		t.Fatalf("expected masked token to accept matching full key, got %v", err)
	}
	var saved model.SiteToken
	if err := dbpkg.GetDB().WithContext(ctx).First(&saved, row.ID).Error; err != nil {
		t.Fatalf("reload token failed: %v", err)
	}
	if saved.Token != updated || saved.ValueStatus != model.SiteTokenValueStatusReady {
		t.Fatalf("expected ready token after completion, got token=%q status=%q", saved.Token, saved.ValueStatus)
	}
}

func TestSiteChannelHistoryAggregation(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	_, account := createSiteChannelSuspendFixture(t, ctx)

	hour := int64(1_000_000)
	rows := []model.StatsSiteModelHourly{
		{Hour: int(hour), SiteAccountID: account.ID, GroupKey: "default", ModelName: "gpt-5.4", Date: "20260101", LastRequestAt: hour * 3600, StatsMetrics: model.StatsMetrics{RequestSuccess: 2, RequestFailed: 1}},
		{Hour: int(hour + 1), SiteAccountID: account.ID, GroupKey: "default", ModelName: "gpt-5.4", Date: "20260101", LastRequestAt: (hour + 1) * 3600, StatsMetrics: model.StatsMetrics{RequestSuccess: 3}},
	}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&rows).Error; err != nil {
		t.Fatalf("create stats rows failed: %v", err)
	}
	history, err := SiteChannelModelHourlyForAccount(ctx, account.ID)
	if err != nil {
		t.Fatalf("SiteChannelModelHourlyForAccount failed: %v", err)
	}
	summary := history["default\x00gpt-5.4"]
	if summary == nil {
		t.Fatalf("expected history for default/gpt-5.4, got %+v", history)
	}
	if summary.SuccessCount != 5 || summary.FailureCount != 1 {
		t.Fatalf("history counts = %d/%d, want 5/1", summary.SuccessCount, summary.FailureCount)
	}
}

func TestStatsSiteModelHourlyUpsertAccumulates(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	rows := []model.StatsSiteModelHourly{{
		Hour:          123,
		SiteAccountID: 7,
		GroupKey:      "default",
		ModelName:     "gpt-5.4",
		Date:          "20260101",
		LastRequestAt: 1000,
		StatsMetrics:  model.StatsMetrics{RequestSuccess: 2, InputToken: 10},
	}}
	if err := StatsSiteModelHourlyUpsert(ctx, rows); err != nil {
		t.Fatalf("first upsert failed: %v", err)
	}
	rows[0].LastRequestAt = 1500
	rows[0].StatsMetrics = model.StatsMetrics{RequestSuccess: 1, RequestFailed: 2, InputToken: 5}
	if err := StatsSiteModelHourlyUpsert(ctx, rows); err != nil {
		t.Fatalf("second upsert failed: %v", err)
	}
	var saved model.StatsSiteModelHourly
	if err := dbpkg.GetDB().WithContext(ctx).Where("hour = ? AND site_account_id = ? AND group_key = ? AND model_name = ?", 123, 7, "default", "gpt-5.4").First(&saved).Error; err != nil {
		t.Fatalf("load saved stats failed: %v", err)
	}
	if saved.RequestSuccess != 3 || saved.RequestFailed != 2 || saved.InputToken != 15 || saved.LastRequestAt != 1500 {
		t.Fatalf("accumulated stats mismatch: %+v", saved)
	}
}
