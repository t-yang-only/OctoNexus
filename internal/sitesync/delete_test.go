package sitesync

import (
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestDeleteSiteAccountAndSiteCleanupManagedChannels(t *testing.T) {
	ctx := setupSiteSyncTestDB(t)
	fixture := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream.example.com", nil, nil)
	addSiteToken(t, ctx, fixture.account.ID, "primary", "token-one", true)
	addSiteModel(t, ctx, fixture.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)

	ids, err := ProjectAccount(ctx, fixture.account.ID)
	if err != nil || len(ids) != 1 {
		t.Fatalf("ProjectAccount failed: ids=%v err=%v", ids, err)
	}
	channelID := ids[0]

	if err := DeleteSiteAccount(ctx, fixture.account.ID); err != nil {
		t.Fatalf("DeleteSiteAccount failed: %v", err)
	}
	var channelCount, bindingCount, accountCount int64
	dbpkg.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", channelID).Count(&channelCount)
	dbpkg.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("site_account_id = ?", fixture.account.ID).Count(&bindingCount)
	dbpkg.GetDB().WithContext(ctx).Model(&model.SiteAccount{}).Where("id = ?", fixture.account.ID).Count(&accountCount)
	if channelCount != 0 || bindingCount != 0 || accountCount != 0 {
		t.Fatalf("expected account cleanup, got channels=%d bindings=%d accounts=%d", channelCount, bindingCount, accountCount)
	}
	if err := DeleteSite(ctx, fixture.site.ID); err != nil {
		t.Fatalf("DeleteSite (empty site) failed: %v", err)
	}

	// 站点级删除同样清理托管渠道与绑定。
	fixture2 := createProjectionFixture(t, ctx, model.SitePlatformNewAPI, "https://upstream2.example.com", nil, nil)
	addSiteToken(t, ctx, fixture2.account.ID, "primary", "token-two", true)
	addSiteModel(t, ctx, fixture2.account.ID, "gpt-5.4", model.SiteModelRouteTypeOpenAIChat)
	ids2, err := ProjectAccount(ctx, fixture2.account.ID)
	if err != nil || len(ids2) != 1 {
		t.Fatalf("second ProjectAccount failed: ids=%v err=%v", ids2, err)
	}
	if err := DeleteSite(ctx, fixture2.site.ID); err != nil {
		t.Fatalf("DeleteSite failed: %v", err)
	}
	dbpkg.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", ids2[0]).Count(&channelCount)
	dbpkg.GetDB().WithContext(ctx).Model(&model.SiteChannelBinding{}).Where("site_id = ?", fixture2.site.ID).Count(&bindingCount)
	if channelCount != 0 || bindingCount != 0 {
		t.Fatalf("expected site cleanup, got channels=%d bindings=%d", channelCount, bindingCount)
	}
}
