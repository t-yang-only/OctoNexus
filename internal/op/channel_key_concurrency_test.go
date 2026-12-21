package op

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func keyConfigsByName(keys []model.ChannelKeyConfig) map[string]model.ChannelKeyConfig {
	result := make(map[string]model.ChannelKeyConfig, len(keys))
	for _, key := range keys {
		result[key.Name] = key
	}
	return result
}

func TestChannelKeyMaxConcurrencyPersistence(t *testing.T) {
	ensureChannelTestDB(t)
	ctx := context.Background()
	channelName := "key-concurrency-" + uniqueTestName("channel")
	modelName := "key-concurrency-model"

	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    channelName,
			Enabled: true,
			BaseURL: "https://key-concurrency.example.test",
		},
		Keys: []model.ChannelKeyConfig{
			{Name: "plain", Key: "sk-plain", Enabled: true, MaxConcurrency: 0},
			{Name: "limited", Key: "sk-limited", Enabled: true, MaxConcurrency: 4},
		},
		Models: []string{modelName},
		Grants: []model.ChannelGrantConfig{
			{ModelName: modelName, KeyName: "plain", Protocols: model.ProtocolOpenAIChatCompletion},
			{ModelName: modelName, KeyName: "limited", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate: %v", err)
	}
	createdKeys := keyConfigsByName(created.Keys)
	if createdKeys["plain"].MaxConcurrency != 0 || createdKeys["limited"].MaxConcurrency != 4 {
		t.Fatalf("created keys = %+v, want plain=0 limited=4", created.Keys)
	}

	// 读取副本, 缓存授权与数据库列三处都应带上同一份并发上限。
	got, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet: %v", err)
	}
	gotKeys := keyConfigsByName(got.Keys)
	if gotKeys["plain"].MaxConcurrency != 0 || gotKeys["limited"].MaxConcurrency != 4 {
		t.Fatalf("detail keys = %+v, want plain=0 limited=4", got.Keys)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	if !strings.Contains(string(raw), `"max_concurrency":4`) {
		t.Fatalf("detail JSON missing max_concurrency: %s", raw)
	}
	var grantID int
	for _, candidate := range ChannelGrantCandidates() {
		if candidate.ChannelID == created.ID && candidate.ModelName == modelName && candidate.KeyName == "limited" {
			grantID = candidate.ID
		}
	}
	if grantID == 0 {
		t.Fatalf("limited grant not found for channel %d", created.ID)
	}
	grant, err := ChannelGrantGet(grantID)
	if err != nil {
		t.Fatalf("ChannelGrantGet: %v", err)
	}
	if grant.ChannelKey.MaxConcurrency != 4 {
		t.Fatalf("grant key max_concurrency = %d, want 4", grant.ChannelKey.MaxConcurrency)
	}

	var stored model.ChannelKey
	if err := dbpkg.GetDB().Where("channel_id = ? AND name = ?", created.ID, "limited").First(&stored).Error; err != nil {
		t.Fatalf("load limited key: %v", err)
	}
	if stored.MaxConcurrency != 4 {
		t.Fatalf("stored max_concurrency = %d, want 4", stored.MaxConcurrency)
	}

	// 整体替换: 按名称更新/清零已有凭据, 新增带上限凭据, 删除未提交凭据。
	created.Keys = []model.ChannelKeyConfig{
		{Name: "limited", Key: "sk-limited", Enabled: true, MaxConcurrency: 0},
		{Name: "added", Key: "sk-added", Enabled: true, MaxConcurrency: 7},
	}
	created.Grants = []model.ChannelGrantConfig{
		{ModelName: modelName, KeyName: "limited", Protocols: model.ProtocolOpenAIChatCompletion},
		{ModelName: modelName, KeyName: "added", Protocols: model.ProtocolOpenAIChatCompletion},
	}
	updated, err := ChannelUpdate(created, ctx)
	if err != nil {
		t.Fatalf("ChannelUpdate: %v", err)
	}
	updatedKeys := keyConfigsByName(updated.Keys)
	if len(updatedKeys) != 2 || updatedKeys["limited"].MaxConcurrency != 0 || updatedKeys["added"].MaxConcurrency != 7 {
		t.Fatalf("updated keys = %+v, want limited=0 added=7", updated.Keys)
	}
	if _, plainExists := updatedKeys["plain"]; plainExists {
		t.Fatalf("removed key plain still present: %+v", updated.Keys)
	}

	// 再次更新把清零后的凭据重新设为非零, 确认更新分支不会跳过并发字段。
	updated.Keys = []model.ChannelKeyConfig{
		{Name: "limited", Key: "sk-limited", Enabled: true, MaxConcurrency: 5},
		{Name: "added", Key: "sk-added", Enabled: true, MaxConcurrency: 7},
	}
	reupdated, err := ChannelUpdate(updated, ctx)
	if err != nil {
		t.Fatalf("ChannelUpdate second: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	reloaded, err := ChannelDetailGet(reupdated.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet reloaded: %v", err)
	}
	reloadedKeys := keyConfigsByName(reloaded.Keys)
	if reloadedKeys["limited"].MaxConcurrency != 5 || reloadedKeys["added"].MaxConcurrency != 7 {
		t.Fatalf("reloaded keys = %+v, want limited=5 added=7", reloaded.Keys)
	}
	var storedKeys []model.ChannelKey
	if err := dbpkg.GetDB().Where("channel_id = ?", reupdated.ID).Find(&storedKeys).Error; err != nil {
		t.Fatalf("load stored keys: %v", err)
	}
	if len(storedKeys) != 2 {
		t.Fatalf("stored keys len = %d, want 2", len(storedKeys))
	}
	storedByConfig := make(map[string]int, len(storedKeys))
	for _, key := range storedKeys {
		storedByConfig[key.Name] = key.MaxConcurrency
	}
	if storedByConfig["limited"] != 5 || storedByConfig["added"] != 7 {
		t.Fatalf("stored max_concurrency = %+v, want limited=5 added=7", storedByConfig)
	}
}

func TestChannelKeyMaxConcurrencyRejectsNegative(t *testing.T) {
	ensureChannelTestDB(t)
	ctx := context.Background()
	modelName := "key-concurrency-negative-model"
	baseDetail := func(name string, maxConcurrency int) *model.ChannelDetail {
		return &model.ChannelDetail{
			ChannelConfig: model.ChannelConfig{
				Name:    name,
				Enabled: true,
				BaseURL: "https://key-concurrency.example.test",
			},
			Keys: []model.ChannelKeyConfig{
				{Name: "default", Key: "sk-default", Enabled: true, MaxConcurrency: maxConcurrency},
			},
			Models: []string{modelName},
			Grants: []model.ChannelGrantConfig{
				{ModelName: modelName, KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion},
			},
		}
	}

	if _, err := ChannelCreate(baseDetail("negative-create-"+uniqueTestName("channel"), -1), ctx); err == nil ||
		!strings.Contains(err.Error(), "max_concurrency") {
		t.Fatalf("negative max_concurrency create error = %v, want non-negative validation", err)
	}

	created, err := ChannelCreate(baseDetail("negative-update-"+uniqueTestName("channel"), 2), ctx)
	if err != nil {
		t.Fatalf("ChannelCreate valid: %v", err)
	}
	created.Keys[0].MaxConcurrency = -3
	if _, err := ChannelUpdate(created, ctx); err == nil || !strings.Contains(err.Error(), "max_concurrency") {
		t.Fatalf("negative max_concurrency update error = %v, want non-negative validation", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet after rejected update: %v", err)
	}
	if len(reloaded.Keys) != 1 || reloaded.Keys[0].MaxConcurrency != 2 {
		t.Fatalf("rejected update changed stored keys: %+v", reloaded.Keys)
	}
}

func TestChannelKeyMaxConcurrencyBackupRoundtrip(t *testing.T) {
	ctx := setupBackupTestDB(t)
	modelName := "key-concurrency-backup-model"
	channelName := "key-concurrency-backup-" + uniqueTestName("channel")
	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    channelName,
			Enabled: true,
			BaseURL: "https://key-concurrency.example.test",
		},
		Keys: []model.ChannelKeyConfig{
			{Name: "limited", Key: "sk-limited", Enabled: true, MaxConcurrency: 3},
			{Name: "unlimited", Key: "sk-unlimited", Enabled: true, MaxConcurrency: 0},
		},
		Models: []string{modelName},
		Grants: []model.ChannelGrantConfig{
			{ModelName: modelName, KeyName: "limited", Protocols: model.ProtocolOpenAIChatCompletion},
			{ModelName: modelName, KeyName: "unlimited", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate: %v", err)
	}

	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
	if err != nil {
		t.Fatalf("DBExportAllWithOptions: %v", err)
	}
	found := false
	for _, row := range dump.ChannelKeys {
		if row.ChannelID == created.ID && row.Name == "limited" {
			found = true
			if row.MaxConcurrency != 3 {
				t.Fatalf("exported limited max_concurrency = %d, want 3", row.MaxConcurrency)
			}
		}
	}
	if !found {
		t.Fatalf("exported backup missing limited key for channel %d", created.ID)
	}

	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatalf("marshal dump: %v", err)
	}
	if !strings.Contains(string(raw), `"max_concurrency":3`) {
		t.Fatalf("backup JSON missing max_concurrency: %s", raw)
	}
	var payload model.DBDump
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal dump: %v", err)
	}

	openFreshBackupTestDB(t)
	if _, err := DBImportIncremental(ctx, &payload); err != nil {
		t.Fatalf("DBImportIncremental: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after import: %v", err)
	}
	imported, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet imported: %v", err)
	}
	importedKeys := keyConfigsByName(imported.Keys)
	if len(importedKeys) != 2 || importedKeys["limited"].MaxConcurrency != 3 || importedKeys["unlimited"].MaxConcurrency != 0 {
		t.Fatalf("imported keys = %+v, want limited=3 unlimited=0", imported.Keys)
	}
	var stored model.ChannelKey
	if err := dbpkg.GetDB().Where("channel_id = ? AND name = ?", created.ID, "limited").First(&stored).Error; err != nil {
		t.Fatalf("load imported limited key: %v", err)
	}
	if stored.MaxConcurrency != 3 {
		t.Fatalf("imported stored max_concurrency = %d, want 3", stored.MaxConcurrency)
	}

	// 负数并发上限与接口写入同一口径, 导入时直接拒绝。
	negative := payload
	negative.ChannelKeys = append([]model.ChannelKey(nil), payload.ChannelKeys...)
	for i := range negative.ChannelKeys {
		if negative.ChannelKeys[i].Name == "limited" {
			negative.ChannelKeys[i].MaxConcurrency = -1
		}
	}
	if _, err := DBImportIncremental(ctx, &negative); err == nil || !strings.Contains(err.Error(), "max_concurrency") {
		t.Fatalf("negative max_concurrency import error = %v, want validation failure", err)
	}
}
