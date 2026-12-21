package op

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func routePolicyInt(value int) *int { return &value }

// openRoutePolicyOpTestDB 创建独立的 SQLite 数据库并刷新缓存, 避免受其他测试关闭共享库影响。
func openRoutePolicyOpTestDB(t *testing.T) {
	t.Helper()
	if db.GetDB() != nil {
		_ = db.Close()
	}
	dbPath := filepath.Join(t.TempDir(), "route-policy-op-test.db")
	if err := db.InitDB("sqlite", dbPath, false); err != nil {
		t.Fatalf("init route policy test db: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("init route policy test cache: %v", err)
	}
}

// setupRoutePolicyOpTestDB 在独立测试库基础上登记关闭清理。
func setupRoutePolicyOpTestDB(t *testing.T) {
	t.Helper()
	openRoutePolicyOpTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
}

func uniqueTestName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}

func mustRoutePolicyJSON(t *testing.T, value any) string {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return string(payload)
}

// saveRoutePolicyDefaults 保存全局默认路由策略并在测试结束时恢复, 避免测试之间相互影响。
func saveRoutePolicyDefaults(t *testing.T) {
	t.Helper()
	key := model.SettingKeyRoutePolicyDefaults
	old, err := SettingGetString(key)
	if err != nil || old == "" {
		old = model.DefaultRoutePolicyDefaultsJSON()
	}
	t.Cleanup(func() {
		settingCache.Set(key, old)
		_ = db.GetDB().Model(&model.Setting{}).Where("key = ?", key).Update("value", old).Error
	})
}

func TestResolveRoutePolicyPrecedence(t *testing.T) {
	setupRoutePolicyOpTestDB(t)
	saveRoutePolicyDefaults(t)

	global := model.DefaultGroupRelayConfig()
	global.MemberMaxAttempts = 5
	global.MemberRetryIntervalSeconds = 7
	global.MemberNonStreamResponseTimeoutSeconds = 111
	global.MemberStreamFirstEventTimeoutSeconds = 22
	global.MemberCooldownSeconds = 33
	global.MemberAffinitySeconds = 44
	global.MaxTotalAttempts = 9
	if err := SettingSetString(model.SettingKeyRoutePolicyDefaults, mustRoutePolicyJSON(t, global)); err != nil {
		t.Fatalf("set global route policy defaults: %v", err)
	}

	custom := model.DefaultGroupRelayConfig()
	custom.MemberMaxAttempts = 3
	custom.MemberRetryIntervalSeconds = 4
	custom.MemberCooldownSeconds = 50
	custom.MaxTotalAttempts = 6
	channel := &model.Channel{ChannelConfig: model.ChannelConfig{
		RoutePolicy: model.RoutePolicy{
			MemberMaxAttempts:                     routePolicyInt(2),
			MemberNonStreamResponseTimeoutSeconds: routePolicyInt(77),
			MaxTotalAttempts:                      routePolicyInt(4),
		},
	}}

	// custom 模式: 只使用分组自身配置, 忽略全局默认与渠道覆盖。
	customGroup := &model.Group{Mode: model.GroupModeLoadBalance, RelayConfig: custom}
	resolved := ResolveRoutePolicy(customGroup, channel)
	if resolved != custom {
		t.Fatalf("custom resolve = %+v, want group config %+v", resolved, custom)
	}
	emptyModeGroup := &model.Group{RelayConfig: custom}
	if got := ResolveRoutePolicy(emptyModeGroup, channel); got != custom {
		t.Fatalf("empty route policy mode should behave as custom: %+v", got)
	}
	unknownModeGroup := &model.Group{RoutePolicyMode: "unknown", RelayConfig: custom}
	if got := ResolveRoutePolicy(unknownModeGroup, channel); got != custom {
		t.Fatalf("unknown route policy mode should fall back to custom: %+v", got)
	}

	// inherit 模式: 全局默认作为基础。
	inheritGroup := &model.Group{RoutePolicyMode: model.GroupRoutePolicyModeInherit, RelayConfig: custom}
	if got := ResolveRoutePolicy(inheritGroup, nil); got != global {
		t.Fatalf("inherit without channel = %+v, want global %+v", got, global)
	}
	if got := ResolveRoutePolicy(inheritGroup, &model.Channel{}); got != global {
		t.Fatalf("inherit with empty channel policy = %+v, want global %+v", got, global)
	}

	// inherit 模式叠加渠道非空字段, 其余字段继续来自全局默认。
	want := global
	want.MemberMaxAttempts = 2
	want.MemberNonStreamResponseTimeoutSeconds = 77
	want.MaxTotalAttempts = 4
	if got := ResolveRoutePolicy(inheritGroup, channel); got != want {
		t.Fatalf("inherit with channel overlay = %+v, want %+v", got, want)
	}

	// 缺失分组时安全回落到全局默认; 配置缺省字段补齐默认值, 超限值被夹到上限。
	if got := ResolveRoutePolicy(nil, channel); got != global {
		t.Fatalf("nil group resolve = %+v, want global %+v", got, global)
	}
	clampedGroup := &model.Group{RelayConfig: model.GroupRelayConfig{
		MemberMaxAttempts: 10,
		MaxTotalAttempts:  model.MaxGroupTotalAttempts + 50,
	}}
	clamped := ResolveRoutePolicy(clampedGroup, nil)
	if clamped.MemberMaxAttempts != 10 || clamped.MaxTotalAttempts != model.MaxGroupTotalAttempts ||
		clamped.MemberRetryIntervalSeconds != model.DefaultGroupRelayConfig().MemberRetryIntervalSeconds {
		t.Fatalf("clamped resolve = %+v", clamped)
	}
}

func TestRoutePolicyDefaultsFallbackAndRoundtrip(t *testing.T) {
	setupRoutePolicyOpTestDB(t)
	saveRoutePolicyDefaults(t)
	key := model.SettingKeyRoutePolicyDefaults
	defaults := model.DefaultGroupRelayConfig()

	// 缓存值非法: 读取安全回落到内置默认。
	settingCache.Set(key, "{invalid-json")
	if got := RoutePolicyDefaults(); got != defaults {
		t.Fatalf("invalid stored defaults fallback = %+v, want %+v", got, defaults)
	}
	// 缓存缺失: 同样安全回落。
	settingCache.Del(key)
	if got := RoutePolicyDefaults(); got != defaults {
		t.Fatalf("missing stored defaults fallback = %+v, want %+v", got, defaults)
	}
	// 模拟缓存缺失后从数据库重新加载, 再验证后续保存路径。
	if err := settingRefreshCache(context.Background()); err != nil {
		t.Fatalf("refresh settings cache: %v", err)
	}

	// 保存部分 JSON 时由 SettingSetString 规范化并落库, 再读取得到完整配置。
	partial := `{"member_cooldown_seconds":5,"max_total_attempts":11}`
	if err := SettingSetString(key, partial); err != nil {
		t.Fatalf("set partial route policy defaults: %v", err)
	}
	stored, err := SettingGetString(key)
	if err != nil {
		t.Fatalf("read normalized route policy defaults: %v", err)
	}
	var decoded model.GroupRelayConfig
	if err := json.Unmarshal([]byte(stored), &decoded); err != nil {
		t.Fatalf("decode normalized defaults %q: %v", stored, err)
	}
	if decoded.MemberCooldownSeconds != 5 || decoded.MaxTotalAttempts != 11 ||
		decoded.MemberMaxAttempts != defaults.MemberMaxAttempts ||
		decoded.MemberRetryIntervalSeconds != defaults.MemberRetryIntervalSeconds {
		t.Fatalf("normalized defaults = %+v (raw %q)", decoded, stored)
	}
	if got := RoutePolicyDefaults(); got != decoded {
		t.Fatalf("RoutePolicyDefaults = %+v, want %+v", got, decoded)
	}

	// 非法值拒绝写入且不覆盖现有值。
	for _, invalid := range []string{"", "not-json", `{"max_total_attempts":1001}`, `{"member_max_attempts":-2}`} {
		if err := SettingSetString(key, invalid); err == nil {
			t.Fatalf("invalid defaults %q should be rejected", invalid)
		}
	}
	if after, _ := SettingGetString(key); after != stored {
		t.Fatalf("invalid save changed stored defaults: %q -> %q", stored, after)
	}
}

func TestChannelRoutePolicyPersistenceAndValidation(t *testing.T) {
	setupRoutePolicyOpTestDB(t)
	ctx := context.Background()
	channelName := "route-policy-channel-" + uniqueTestName("ch")
	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    channelName,
			Enabled: true,
			BaseURL: "https://policy.example.test",
			RoutePolicy: model.RoutePolicy{
				MemberMaxAttempts:     routePolicyInt(3),
				MemberCooldownSeconds: routePolicyInt(9),
				MaxTotalAttempts:      routePolicyInt(4),
			},
		},
		Keys:   []model.ChannelKeyConfig{{Name: "default", Key: "secret", Enabled: true}},
		Models: []string{"policy-model"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "policy-model", KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate with route policy: %v", err)
	}
	if created.RoutePolicy.MemberMaxAttempts == nil || *created.RoutePolicy.MemberMaxAttempts != 3 ||
		created.RoutePolicy.MemberCooldownSeconds == nil || *created.RoutePolicy.MemberCooldownSeconds != 9 ||
		created.RoutePolicy.MaxTotalAttempts == nil || *created.RoutePolicy.MaxTotalAttempts != 4 ||
		created.RoutePolicy.MemberRetryIntervalSeconds != nil {
		t.Fatalf("created route policy = %+v", created.RoutePolicy)
	}

	// 清空缓存后重新从数据库加载, 确认 serializer 列真实持久化。
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet: %v", err)
	}
	if reloaded.RoutePolicy.MemberMaxAttempts == nil || *reloaded.RoutePolicy.MemberMaxAttempts != 3 ||
		reloaded.RoutePolicy.MaxTotalAttempts == nil || *reloaded.RoutePolicy.MaxTotalAttempts != 4 {
		t.Fatalf("reloaded route policy = %+v", reloaded.RoutePolicy)
	}
	cached, err := ChannelGet(created.ID)
	if err != nil || cached.RoutePolicy.MemberCooldownSeconds == nil || *cached.RoutePolicy.MemberCooldownSeconds != 9 {
		t.Fatalf("cached channel route policy = %+v err=%v", cached.RoutePolicy, err)
	}

	// 更新时 Select 必须包含 route_policy: 清空覆盖后数据库中不能残留旧值。
	reloaded.RoutePolicy = model.RoutePolicy{MemberRetryIntervalSeconds: routePolicyInt(2)}
	if _, err := ChannelUpdate(&reloaded, ctx); err != nil {
		t.Fatalf("ChannelUpdate route policy: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after update: %v", err)
	}
	updated, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet updated: %v", err)
	}
	if updated.RoutePolicy.MemberMaxAttempts != nil || updated.RoutePolicy.MemberCooldownSeconds != nil ||
		updated.RoutePolicy.MaxTotalAttempts != nil || updated.RoutePolicy.MemberRetryIntervalSeconds == nil ||
		*updated.RoutePolicy.MemberRetryIntervalSeconds != 2 {
		t.Fatalf("updated route policy = %+v", updated.RoutePolicy)
	}

	// 非法范围拒绝保存: 成员尝试次数为 0, 总尝试次数超上限。
	for _, invalid := range []model.RoutePolicy{
		{MemberMaxAttempts: routePolicyInt(0)},
		{MemberAffinitySeconds: routePolicyInt(-1)},
		{MaxTotalAttempts: routePolicyInt(model.MaxGroupTotalAttempts + 1)},
	} {
		bad := updated
		bad.ChannelConfig.Name = channelName + "-bad"
		bad.RoutePolicy = invalid
		if _, err := ChannelCreate(&bad, ctx); err == nil || !strings.Contains(err.Error(), "route policy") {
			t.Fatalf("invalid route policy %+v should be rejected, got %v", invalid, err)
		}
	}
	badUpdate := updated
	badUpdate.RoutePolicy = model.RoutePolicy{MemberMaxAttempts: routePolicyInt(0)}
	if _, err := ChannelUpdate(&badUpdate, ctx); err == nil {
		t.Fatalf("ChannelUpdate invalid route policy should be rejected")
	}
}

func TestGroupLoadBalanceAndRoutePolicyModePersistence(t *testing.T) {
	setupRoutePolicyOpTestDB(t)
	ctx := context.Background()
	name := "load-balance-group-" + uniqueTestName("g")
	group, err := GroupCreate(&model.GroupCreateRequest{
		Name: name,
		Mode: model.GroupModeLoadBalance,
		RelayConfig: model.GroupRelayConfig{
			MaxTotalAttempts: 5,
		},
	}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate load_balance: %v", err)
	}
	t.Cleanup(func() { _ = GroupDel(group.ID, context.Background()) })
	if group.Mode != model.GroupModeLoadBalance || group.RoutePolicyMode != model.GroupRoutePolicyModeCustom {
		t.Fatalf("created group mode=%q route_policy_mode=%q", group.Mode, group.RoutePolicyMode)
	}
	if group.RelayConfig.MaxTotalAttempts != 5 || group.RelayConfig.MemberMaxAttempts != model.DefaultGroupRelayConfig().MemberMaxAttempts {
		t.Fatalf("created group relay config = %+v", group.RelayConfig)
	}

	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	reloaded, err := GroupGetByName(name)
	if err != nil {
		t.Fatalf("GroupGetByName load balance: %v", err)
	}
	if reloaded.Mode != model.GroupModeLoadBalance || reloaded.RoutePolicyMode != model.GroupRoutePolicyModeCustom {
		t.Fatalf("reloaded group mode=%q route_policy_mode=%q", reloaded.Mode, reloaded.RoutePolicyMode)
	}

	inherit := model.GroupRoutePolicyModeInherit
	updated, err := GroupUpdate(group.ID, &model.GroupUpdateRequest{RoutePolicyMode: &inherit}, ctx)
	if err != nil {
		t.Fatalf("GroupUpdate route_policy_mode: %v", err)
	}
	if updated.RoutePolicyMode != model.GroupRoutePolicyModeInherit {
		t.Fatalf("updated route_policy_mode = %q", updated.RoutePolicyMode)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after update: %v", err)
	}
	reloaded, err = GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet after inherit: %v", err)
	}
	if reloaded.RoutePolicyMode != model.GroupRoutePolicyModeInherit {
		t.Fatalf("reloaded inherit mode = %q", reloaded.RoutePolicyMode)
	}

	invalidMode := "broken"
	if _, err := GroupCreate(&model.GroupCreateRequest{Name: name + "-bad-mode", Mode: model.GroupMode("broken")}, ctx); err == nil {
		t.Fatalf("invalid group mode should be rejected on create")
	}
	if _, err := GroupCreate(&model.GroupCreateRequest{Name: name + "-bad-policy", RoutePolicyMode: "broken"}, ctx); err == nil {
		t.Fatalf("invalid route policy mode should be rejected on create")
	}
	if _, err := GroupUpdate(group.ID, &model.GroupUpdateRequest{RoutePolicyMode: &invalidMode}, ctx); err == nil {
		t.Fatalf("invalid route policy mode should be rejected on update")
	}
	brokenGroupMode := model.GroupMode("broken")
	if _, err := GroupUpdate(group.ID, &model.GroupUpdateRequest{Mode: &brokenGroupMode}, ctx); err == nil {
		t.Fatalf("invalid group mode should be rejected on update")
	}
}

func TestChannelLegacyNullRoutePolicyLoads(t *testing.T) {
	setupRoutePolicyOpTestDB(t)
	ctx := context.Background()
	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    "legacy-null-policy-" + uniqueTestName("ch"),
			Enabled: true,
			BaseURL: "https://legacy.example.test",
		},
		Keys:   []model.ChannelKeyConfig{{Name: "default", Key: "secret", Enabled: true}},
		Models: []string{"legacy-model"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "legacy-model", KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate legacy: %v", err)
	}
	// 模拟迁移 023 为旧渠道补出的可空列: 旧行保持 NULL。
	if err := db.GetDB().Exec("UPDATE channels SET route_policy = NULL WHERE id = ?", created.ID).Error; err != nil {
		t.Fatalf("set legacy route_policy NULL: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache with NULL route_policy: %v", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet with NULL route_policy: %v", err)
	}
	if !reloaded.RoutePolicy.IsEmpty() {
		t.Fatalf("legacy NULL route_policy decoded as %+v", reloaded.RoutePolicy)
	}
}

func TestRoutePolicyBackupRoundtrip(t *testing.T) {
	setupRoutePolicyOpTestDB(t)
	ctx := context.Background()
	channelName := "backup-policy-channel-" + uniqueTestName("ch")
	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:    channelName,
			Enabled: true,
			BaseURL: "https://backup-policy.example.test",
			RoutePolicy: model.RoutePolicy{
				MemberMaxAttempts:                     routePolicyInt(4),
				MemberNonStreamResponseTimeoutSeconds: routePolicyInt(33),
				MaxTotalAttempts:                      routePolicyInt(7),
			},
		},
		Keys:   []model.ChannelKeyConfig{{Name: "default", Key: "secret", Enabled: true}},
		Models: []string{"backup-model"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "backup-model", KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
	channel, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate backup: %v", err)
	}
	grantID := int64(0)
	for _, candidate := range ChannelGrantCandidates() {
		if candidate.ChannelID == channel.ID {
			grantID = int64(candidate.ID)
		}
	}
	groupName := "backup-policy-group-" + uniqueTestName("g")
	group, err := GroupCreate(&model.GroupCreateRequest{
		Name:            groupName,
		Mode:            model.GroupModeLoadBalance,
		RoutePolicyMode: model.GroupRoutePolicyModeInherit,
		RelayConfig:     model.GroupRelayConfig{MaxTotalAttempts: 6},
		Items:           []model.GroupItemInput{{ChannelGrantID: int(grantID)}},
	}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate backup: %v", err)
	}
	saveRoutePolicyDefaults(t)
	global := model.DefaultGroupRelayConfig()
	global.MemberCooldownSeconds = 17
	globalJSON, err := json.Marshal(global)
	if err != nil {
		t.Fatalf("marshal global policy: %v", err)
	}
	if err := SettingSetString(model.SettingKeyRoutePolicyDefaults, string(globalJSON)); err != nil {
		t.Fatalf("set route policy defaults: %v", err)
	}
	expectedDefaults, err := SettingGetString(model.SettingKeyRoutePolicyDefaults)
	if err != nil {
		t.Fatalf("read route policy defaults: %v", err)
	}

	dump, err := DBExportAllWithOptions(ctx, DBExportOptions{})
	if err != nil {
		t.Fatalf("export backup: %v", err)
	}
	foundChannel := false
	for _, row := range dump.Channels {
		if row.ID != channel.ID {
			continue
		}
		foundChannel = true
		if row.RoutePolicy.MemberMaxAttempts == nil || *row.RoutePolicy.MemberMaxAttempts != 4 ||
			row.RoutePolicy.MaxTotalAttempts == nil || *row.RoutePolicy.MaxTotalAttempts != 7 {
			t.Fatalf("exported channel route_policy = %+v", row.RoutePolicy)
		}
	}
	if !foundChannel {
		t.Fatalf("exported backup missing channel %d", channel.ID)
	}
	foundGroup := false
	for _, row := range dump.Groups {
		if row.ID != group.ID {
			continue
		}
		foundGroup = true
		if row.Mode != model.GroupModeLoadBalance || row.RoutePolicyMode != model.GroupRoutePolicyModeInherit {
			t.Fatalf("exported group mode=%q route_policy_mode=%q", row.Mode, row.RoutePolicyMode)
		}
	}
	if !foundGroup {
		t.Fatalf("exported backup missing group %d", group.ID)
	}

	// 导入到全新数据库后, 渠道策略, 分组模式与全局设置都应完整保留。
	openRoutePolicyOpTestDB(t)
	if _, err := DBImportIncremental(ctx, dump); err != nil {
		t.Fatalf("import backup: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after backup import: %v", err)
	}
	importedChannel, err := ChannelDetailGet(channel.ID)
	if err != nil {
		t.Fatalf("imported ChannelDetailGet: %v", err)
	}
	if importedChannel.RoutePolicy.MemberMaxAttempts == nil || *importedChannel.RoutePolicy.MemberMaxAttempts != 4 ||
		importedChannel.RoutePolicy.MemberNonStreamResponseTimeoutSeconds == nil ||
		*importedChannel.RoutePolicy.MemberNonStreamResponseTimeoutSeconds != 33 ||
		importedChannel.RoutePolicy.MaxTotalAttempts == nil || *importedChannel.RoutePolicy.MaxTotalAttempts != 7 {
		t.Fatalf("imported route_policy = %+v", importedChannel.RoutePolicy)
	}
	importedGroup, err := GroupGet(group.ID)
	if err != nil {
		t.Fatalf("imported GroupGet: %v", err)
	}
	if importedGroup.Mode != model.GroupModeLoadBalance || importedGroup.RoutePolicyMode != model.GroupRoutePolicyModeInherit ||
		importedGroup.RelayConfig.MaxTotalAttempts != 6 {
		t.Fatalf("imported group = %+v", importedGroup)
	}
	importedDefaults, err := SettingGetString(model.SettingKeyRoutePolicyDefaults)
	if err != nil {
		t.Fatalf("imported route policy defaults: %v", err)
	}
	if importedDefaults != expectedDefaults {
		t.Fatalf("imported defaults = %q, want %q", importedDefaults, expectedDefaults)
	}
}
