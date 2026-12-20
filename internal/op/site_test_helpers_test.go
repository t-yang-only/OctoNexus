package op

import (
	"context"
	"path/filepath"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func setupSiteOpTestDB(t *testing.T) context.Context {
	t.Helper()
	if dbpkg.GetDB() != nil {
		_ = dbpkg.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "octopus-site-op-test.db")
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
	// 测试库在 InitDB 后直接重新 AutoMigrate groups 以补齐该列。
	if err := conn.AutoMigrate(&model.Group{}); err != nil {
		t.Fatalf("AutoMigrate group failed: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache failed: %v", err)
	}
	return context.Background()
}

func createChannelForAutoGroupTest(t *testing.T, ctx context.Context, name string, modelNames []string, autoGroup model.AutoGroupType) *model.Channel {
	t.Helper()
	detail := model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:      name,
			Dialect:   model.DialectGeneric,
			Enabled:   true,
			BaseURL:   "https://upstream.example.com",
			AutoGroup: autoGroup,
		},
		Keys: []model.ChannelKeyConfig{{
			Name:    "key-1",
			Key:     "sk-test-channel-key",
			Enabled: true,
		}},
		Models: modelNames,
	}
	for _, modelName := range modelNames {
		detail.Grants = append(detail.Grants, model.ChannelGrantConfig{
			ModelName: modelName,
			KeyName:   "key-1",
			Protocols: model.ProtocolOpenAIChatCompletion,
		})
	}
	created, err := ChannelCreate(&detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate failed: %v", err)
	}
	channel, err := ChannelGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelGet failed: %v", err)
	}
	return &channel
}
