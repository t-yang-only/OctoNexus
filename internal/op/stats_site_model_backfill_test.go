package op

import (
	"testing"
	"time"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestStatsSiteModelHourlyBackfillFromEntries(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	site := &model.Site{Name: "Backfill Site One", Platform: model.SitePlatformAPI, BaseURL: "https://backfill1.example.com", Enabled: true}
	if err := SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate failed: %v", err)
	}
	account := &model.SiteAccount{SiteID: site.ID, Name: "Primary", CredentialType: model.SiteCredentialTypeAPIKey, APIKey: "test-key-one", Enabled: true}
	if err := SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate failed: %v", err)
	}
	binding := model.SiteChannelBinding{SiteID: site.ID, SiteAccountID: account.ID, GroupKey: "default", ChannelID: 42}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&binding).Error; err != nil {
		t.Fatalf("create binding failed: %v", err)
	}
	ts := time.Now().Add(-time.Hour).Unix()
	written, err := StatsSiteModelBackfillFromEntries(ctx, []StatsSiteModelBackfillEntry{
		{Timestamp: ts, ChannelID: 42, ModelName: "gpt-5.4", Success: true},
		{Timestamp: ts + 10, ChannelID: 42, ModelName: "gpt-5.4", Success: false},
		{Timestamp: ts, ChannelID: 99, ModelName: "unbound-model", Success: true},
	})
	if err != nil {
		t.Fatalf("StatsSiteModelBackfillFromEntries failed: %v", err)
	}
	if written != 1 {
		t.Fatalf("written rows = %d, want 1", written)
	}
	// 再次写入同一批次应保持幂等(DoNothing)。
	if _, err := StatsSiteModelBackfillFromEntries(ctx, []StatsSiteModelBackfillEntry{
		{Timestamp: ts, ChannelID: 42, ModelName: "gpt-5.4", Success: true},
	}); err != nil {
		t.Fatalf("second StatsSiteModelBackfillFromEntries failed: %v", err)
	}
	var rows []model.StatsSiteModelHourly
	if err := dbpkg.GetDB().WithContext(ctx).Find(&rows).Error; err != nil {
		t.Fatalf("load rows failed: %v", err)
	}
	if len(rows) != 1 || rows[0].SiteAccountID != account.ID || rows[0].GroupKey != "default" || rows[0].ModelName != "gpt-5.4" {
		t.Fatalf("unexpected backfilled rows: %+v", rows)
	}
	if rows[0].RequestSuccess != 1 || rows[0].RequestFailed != 1 || rows[0].LastRequestAt != ts+10 {
		t.Fatalf("unexpected backfilled metrics: %+v", rows[0])
	}
}

func TestStatsSiteModelBackfillReadsRequestLogsTable(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	site := &model.Site{Name: "Backfill Site Two", Platform: model.SitePlatformAPI, BaseURL: "https://backfill2.example.com", Enabled: true}
	if err := SiteCreate(site, ctx); err != nil {
		t.Fatalf("SiteCreate failed: %v", err)
	}
	account := &model.SiteAccount{SiteID: site.ID, Name: "Primary", CredentialType: model.SiteCredentialTypeAPIKey, APIKey: "test-key-two", Enabled: true}
	if err := SiteAccountCreate(account, ctx); err != nil {
		t.Fatalf("SiteAccountCreate failed: %v", err)
	}
	binding := model.SiteChannelBinding{SiteID: site.ID, SiteAccountID: account.ID, GroupKey: "default", ChannelID: 43}
	if err := dbpkg.GetDB().WithContext(ctx).Create(&binding).Error; err != nil {
		t.Fatalf("create binding failed: %v", err)
	}
	if err := dbpkg.GetDB().WithContext(ctx).Exec(`CREATE TABLE IF NOT EXISTS request_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		started_at DATETIME,
		channel_id INTEGER,
		model TEXT,
		target_model TEXT,
		status TEXT
	)`).Error; err != nil {
		t.Fatalf("create request_logs table failed: %v", err)
	}
	ts := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := dbpkg.GetDB().WithContext(ctx).Exec(
		`INSERT INTO request_logs (started_at, channel_id, model, target_model, status) VALUES (?, ?, ?, ?, ?)`,
		ts, 43, "gpt-5.4", "gpt-5.4", "success",
	).Error; err != nil {
		t.Fatalf("insert request_logs row failed: %v", err)
	}
	if err := dbpkg.GetDB().WithContext(ctx).Exec(
		`INSERT INTO request_logs (started_at, channel_id, model, target_model, status) VALUES (?, ?, ?, ?, ?)`,
		ts.Add(time.Second), 43, "fallback-model", "", "failed",
	).Error; err != nil {
		t.Fatalf("insert request_logs row failed: %v", err)
	}

	StatsSiteModelBackfill(ctx)

	var rows []model.StatsSiteModelHourly
	if err := dbpkg.GetDB().WithContext(ctx).Where("site_account_id = ?", account.ID).Order("model_name ASC").Find(&rows).Error; err != nil {
		t.Fatalf("load backfilled rows failed: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 backfilled rows, got %+v", rows)
	}
	if rows[0].ModelName != "fallback-model" || rows[0].RequestFailed != 1 {
		t.Fatalf("unexpected fallback model row: %+v", rows[0])
	}
	if rows[1].ModelName != "gpt-5.4" || rows[1].RequestSuccess != 1 || rows[1].LastRequestAt != ts.Unix() {
		t.Fatalf("unexpected target model row: %+v", rows[1])
	}
	value, err := SettingGetString(model.SettingKeyStatsSiteModelBackfilled)
	if err != nil || value != "true" {
		t.Fatalf("backfilled setting = (%q,%v), want true", value, err)
	}
}
