package op

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func ensureChannelTestDB(t *testing.T) {
	t.Helper()
	// 同包其他测试会换库或关闭全局数据库, 因此每次先探测当前连接是否可用;
	// 不可用时重新建一份临时库, 而不是依赖一次性的 sync.Once。
	if conn := db.GetDB(); conn != nil {
		if sqlDB, err := conn.DB(); err == nil && sqlDB.Ping() == nil {
			if err := InitCache(); err != nil {
				t.Fatalf("init cache for op test db: %v", err)
			}
			return
		}
		_ = db.Close()
	}
	var testDBErr error
	func() {
		dir, err := os.MkdirTemp("", "octopus-op-test-*")
		if err != nil {
			testDBErr = err
			return
		}
		testDBErr = db.InitDB("sqlite", filepath.Join(dir, "test.db"), false)
		if testDBErr != nil {
			return
		}
		testDBErr = InitCache()
	}()
	if testDBErr != nil {
		t.Fatalf("init op test db: %v", testDBErr)
	}
}

func TestNormalizeChannelConfigImagePaths(t *testing.T) {
	config, err := normalizeChannelConfig(model.ChannelConfig{
		Name:    "  test-channel  ",
		BaseURL: "  https://example.test  ",
	})
	if err != nil {
		t.Fatalf("normalize defaults: %v", err)
	}
	if config.Name != "test-channel" || config.BaseURL != "https://example.test" {
		t.Fatalf("unexpected trimmed config: %+v", config)
	}
	if config.OpenAIImageGenerationPath != "/v1/images/generations" {
		t.Fatalf("generation default=%q", config.OpenAIImageGenerationPath)
	}
	if config.OpenAIImageEditPath != "/v1/images/edits" {
		t.Fatalf("edit default=%q", config.OpenAIImageEditPath)
	}
	if config.OpenAIImageVariationPath != "/v1/images/variations" {
		t.Fatalf("variation default=%q", config.OpenAIImageVariationPath)
	}

	custom, err := normalizeChannelConfig(model.ChannelConfig{
		Name:                      "custom",
		BaseURL:                   "https://example.test",
		OpenAIImageGenerationPath: "  /images/gen  ",
		OpenAIImageEditPath:       "  /images/edit  ",
		OpenAIImageVariationPath:  "  /images/var  ",
	})
	if err != nil {
		t.Fatalf("normalize custom: %v", err)
	}
	if custom.OpenAIImageGenerationPath != "/images/gen" ||
		custom.OpenAIImageEditPath != "/images/edit" ||
		custom.OpenAIImageVariationPath != "/images/var" {
		t.Fatalf("custom image paths not preserved: %+v", custom)
	}

	for _, field := range []string{"generation", "edit", "variation"} {
		cfg := model.ChannelConfig{Name: "bad", BaseURL: "https://example.test"}
		switch field {
		case "generation":
			cfg.OpenAIImageGenerationPath = "images/generations"
		case "edit":
			cfg.OpenAIImageEditPath = "images/edits"
		case "variation":
			cfg.OpenAIImageVariationPath = "images/variations"
		}
		if _, err := normalizeChannelConfig(cfg); err == nil {
			t.Fatalf("%s path without leading slash should be rejected", field)
		}
	}
}

func TestDefinedProtocolsIncludesOpenAIImage(t *testing.T) {
	if definedProtocols&model.ProtocolOpenAIImage == 0 {
		t.Fatalf("definedProtocols does not include ProtocolOpenAIImage")
	}
	if model.ProtocolOpenAIImage != 1<<4 {
		t.Fatalf("ProtocolOpenAIImage=%d want 16", model.ProtocolOpenAIImage)
	}
}

func TestChannelPersistsImageProtocolAndPaths(t *testing.T) {
	ensureChannelTestDB(t)
	ctx := context.Background()

	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:                      "image-channel-create",
			Enabled:                   true,
			BaseURL:                   "https://image.example.test",
			OpenAIImageGenerationPath: "/custom/images/generations",
			OpenAIImageEditPath:       "/custom/images/edits",
			OpenAIImageVariationPath:  "/custom/images/variations",
		},
		Keys:   []model.ChannelKeyConfig{{Name: "default", Key: "secret", Enabled: true}},
		Models: []string{"gpt-image-1"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "gpt-image-1", KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIImage},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate with image protocol: %v", err)
	}
	if len(created.Grants) != 1 || created.Grants[0].Protocols != model.ProtocolOpenAIChatCompletion|model.ProtocolOpenAIImage {
		t.Fatalf("created grants=%+v", created.Grants)
	}
	if created.OpenAIImageGenerationPath != "/custom/images/generations" ||
		created.OpenAIImageEditPath != "/custom/images/edits" ||
		created.OpenAIImageVariationPath != "/custom/images/variations" {
		t.Fatalf("created image paths=%+v", created.ChannelConfig)
	}

	// 更新时只提交图片协议位并改写路径, 验证 ChannelUpdate 的 Select 列覆盖新增路径字段。
	created.OpenAIImageGenerationPath = "/updated/generations"
	created.OpenAIImageEditPath = "/updated/edits"
	created.OpenAIImageVariationPath = "/updated/variations"
	created.Grants = []model.ChannelGrantConfig{
		{ModelName: "gpt-image-1", KeyName: "default", Protocols: model.ProtocolOpenAIImage},
	}
	if _, err := ChannelUpdate(created, ctx); err != nil {
		t.Fatalf("ChannelUpdate image channel: %v", err)
	}
	// 刷新缓存从数据库重新加载, 确认路径列与协议位确实落库。
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet: %v", err)
	}
	if reloaded.OpenAIImageGenerationPath != "/updated/generations" ||
		reloaded.OpenAIImageEditPath != "/updated/edits" ||
		reloaded.OpenAIImageVariationPath != "/updated/variations" {
		t.Fatalf("updated image paths not persisted: %+v", reloaded.ChannelConfig)
	}
	if len(reloaded.Grants) != 1 || reloaded.Grants[0].Protocols != model.ProtocolOpenAIImage {
		t.Fatalf("updated grants not persisted: %+v", reloaded.Grants)
	}

	// 未定义协议位仍应被拒绝。
	bad := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "image-channel-bad", Enabled: true, BaseURL: "https://image.example.test"},
		Keys:          []model.ChannelKeyConfig{{Name: "default", Key: "secret", Enabled: true}},
		Models:        []string{"gpt-image-1"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "gpt-image-1", KeyName: "default", Protocols: model.Protocol(1 << 7)},
		},
	}
	if _, err := ChannelCreate(bad, ctx); err == nil {
		t.Fatalf("undefined protocol bit should be rejected")
	}
}
