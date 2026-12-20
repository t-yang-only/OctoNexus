package op

import (
	"context"
	"sort"
	"strconv"
	"testing"

	dbpkg "github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func createAutoGroupTestGroup(t *testing.T, ctx context.Context, name string, matchRegex string) *model.Group {
	t.Helper()
	req := &model.GroupCreateRequest{Name: name}
	if matchRegex != "" {
		regex := matchRegex
		req.MatchRegex = &regex
	}
	group, err := GroupCreate(req, ctx)
	if err != nil {
		t.Fatalf("GroupCreate failed: %v", err)
	}
	return group
}

func groupItemModelNames(t *testing.T, ctx context.Context, groupID int) []string {
	t.Helper()
	group, err := GroupGet(groupID)
	if err != nil {
		t.Fatalf("GroupGet failed: %v", err)
	}
	names := make([]string, 0, len(group.Items))
	for _, item := range group.Items {
		names = append(names, item.ModelName)
	}
	sort.Strings(names)
	return names
}

// #105: 配置了 match_regex 的分组必须在 Fuzzy/Exact/Regex 以及旧版 "true" 模式下
// 都优先按正则匹配, 确保 ^gpt-5\.4(-pro)?$ 不会把 gpt-5.4-mini / gpt-5.4-nano 拉进分组。
func TestChannelAutoGroupRegexExcludesPartialMatchesAcrossModes(t *testing.T) {
	legacyTrueMode, ok := model.ParseAutoGroupSettingValue("true")
	if !ok || legacyTrueMode != model.AutoGroupTypeFuzzy {
		t.Fatalf("ParseAutoGroupSettingValue(\"true\") = (%v,%v), want (Fuzzy,true)", legacyTrueMode, ok)
	}
	cases := []struct {
		name string
		mode model.AutoGroupType
	}{
		{name: "fuzzy", mode: model.AutoGroupTypeFuzzy},
		{name: "exact", mode: model.AutoGroupTypeExact},
		{name: "regex", mode: model.AutoGroupTypeRegex},
		{name: "legacy_true", mode: legacyTrueMode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := setupSiteOpTestDB(t)
			group := createAutoGroupTestGroup(t, ctx, "gpt-5.4", `^gpt-5\.4(-pro)?$`)
			channel := createChannelForAutoGroupTest(t, ctx, "auto-group-regex-channel",
				[]string{"gpt-5.4", "gpt-5.4-pro", "gpt-5.4-mini", "gpt-5.4-nano"}, model.AutoGroupTypeNone)

			ChannelAutoGroupWithMode(channel, tc.mode, ctx)

			got := groupItemModelNames(t, ctx, group.ID)
			want := []string{"gpt-5.4", "gpt-5.4-pro"}
			if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
				t.Fatalf("matched models = %v, want %v", got, want)
			}
			// 重复执行应保持幂等, 不产生重复成员且不重置已有优先级。
			var before []model.GroupItem
			if err := dbpkg.GetDB().WithContext(ctx).Where("group_id = ?", group.ID).Order("priority ASC, id ASC").Find(&before).Error; err != nil {
				t.Fatalf("load group items failed: %v", err)
			}
			ChannelAutoGroupWithMode(channel, tc.mode, ctx)
			var after []model.GroupItem
			if err := dbpkg.GetDB().WithContext(ctx).Where("group_id = ?", group.ID).Order("priority ASC, id ASC").Find(&after).Error; err != nil {
				t.Fatalf("reload group items failed: %v", err)
			}
			if len(before) != len(after) {
				t.Fatalf("group items duplicated on second run: before=%d after=%d", len(before), len(after))
			}
			for i := range before {
				if before[i].ID != after[i].ID || before[i].Priority != after[i].Priority {
					t.Fatalf("group items changed on second run: before=%+v after=%+v", before, after)
				}
			}
		})
	}
}

func TestChannelAutoGroupInvalidRegexSkipsGroup(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	group := createAutoGroupTestGroup(t, ctx, "gpt-5.4", `(`)
	channel := createChannelForAutoGroupTest(t, ctx, "auto-group-invalid-regex-channel",
		[]string{"gpt-5.4", "gpt-5.4-mini"}, model.AutoGroupTypeNone)

	ChannelAutoGroupWithMode(channel, model.AutoGroupTypeFuzzy, ctx)

	if got := groupItemModelNames(t, ctx, group.ID); len(got) != 0 {
		t.Fatalf("expected invalid regex to skip group, got items %v", got)
	}
}

func TestChannelAutoGroupWithoutRegexUsesMode(t *testing.T) {
	t.Run("fuzzy", func(t *testing.T) {
		ctx := setupSiteOpTestDB(t)
		group := createAutoGroupTestGroup(t, ctx, "gpt-5.4", "")
		channel := createChannelForAutoGroupTest(t, ctx, "fuzzy-channel",
			[]string{"gpt-5.4", "gpt-5.4-mini", "claude-sonnet"}, model.AutoGroupTypeNone)

		ChannelAutoGroupWithMode(channel, model.AutoGroupTypeFuzzy, ctx)

		got := groupItemModelNames(t, ctx, group.ID)
		if len(got) != 2 || got[0] != "gpt-5.4" || got[1] != "gpt-5.4-mini" {
			t.Fatalf("fuzzy matched models = %v", got)
		}
	})
	t.Run("exact", func(t *testing.T) {
		ctx := setupSiteOpTestDB(t)
		group := createAutoGroupTestGroup(t, ctx, "gpt-5.4", "")
		channel := createChannelForAutoGroupTest(t, ctx, "exact-channel",
			[]string{"gpt-5.4", "gpt-5.4-mini"}, model.AutoGroupTypeNone)

		ChannelAutoGroupWithMode(channel, model.AutoGroupTypeExact, ctx)

		got := groupItemModelNames(t, ctx, group.ID)
		if len(got) != 1 || got[0] != "gpt-5.4" {
			t.Fatalf("exact matched models = %v", got)
		}
	})
	t.Run("regex_mode_without_regex_falls_back_to_exact_name", func(t *testing.T) {
		ctx := setupSiteOpTestDB(t)
		group := createAutoGroupTestGroup(t, ctx, "gpt-5.4", "")
		channel := createChannelForAutoGroupTest(t, ctx, "regex-fallback-channel",
			[]string{"gpt-5.4", "gpt-5.4-mini"}, model.AutoGroupTypeNone)

		ChannelAutoGroupWithMode(channel, model.AutoGroupTypeRegex, ctx)

		got := groupItemModelNames(t, ctx, group.ID)
		if len(got) != 1 || got[0] != "gpt-5.4" {
			t.Fatalf("regex fallback matched models = %v", got)
		}
	})
	t.Run("regex_mode_with_match_regex", func(t *testing.T) {
		ctx := setupSiteOpTestDB(t)
		group := createAutoGroupTestGroup(t, ctx, "unrelated-group-name", `^claude-`)
		channel := createChannelForAutoGroupTest(t, ctx, "regex-match-channel",
			[]string{"gpt-5.4", "claude-sonnet", "claude-opus"}, model.AutoGroupTypeNone)

		ChannelAutoGroupWithMode(channel, model.AutoGroupTypeRegex, ctx)

		got := groupItemModelNames(t, ctx, group.ID)
		if len(got) != 2 || got[0] != "claude-opus" || got[1] != "claude-sonnet" {
			t.Fatalf("regex matched models = %v", got)
		}
	})
}

func TestChannelAutoGroupAppendsWithoutResettingManualMembers(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	manualChannel := createChannelForAutoGroupTest(t, ctx, "manual-member-channel", []string{"manual-model"}, model.AutoGroupTypeNone)
	var manualGrant model.ChannelGrant
	if err := dbpkg.GetDB().WithContext(ctx).
		Where("channel_model_id IN (?)", dbpkg.GetDB().Model(&model.ChannelModel{}).Select("id").Where("channel_id = ?", manualChannel.ID)).
		First(&manualGrant).Error; err != nil {
		t.Fatalf("load manual grant failed: %v", err)
	}
	group, err := GroupCreate(&model.GroupCreateRequest{
		Name:  "gpt-5.4",
		Items: []model.GroupItemInput{{ChannelGrantID: manualGrant.ID}},
		MatchRegex: func() *string {
			regex := `^gpt-5\.4$`
			return &regex
		}(),
	}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate failed: %v", err)
	}
	channel := createChannelForAutoGroupTest(t, ctx, "auto-append-channel",
		[]string{"gpt-5.4", "gpt-5.4-mini"}, model.AutoGroupTypeNone)

	ChannelAutoGroupWithMode(channel, model.AutoGroupTypeFuzzy, ctx)

	var items []model.GroupItem
	if err := dbpkg.GetDB().WithContext(ctx).Where("group_id = ?", group.ID).Order("priority ASC, id ASC").Find(&items).Error; err != nil {
		t.Fatalf("load group items failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected manual + auto item, got %d items: %+v", len(items), items)
	}
	if items[0].ChannelGrantID != manualGrant.ID || items[0].Priority != 1 {
		t.Fatalf("manual member changed: %+v", items[0])
	}
	if items[1].Priority != 2 {
		t.Fatalf("auto member priority = %d, want 2", items[1].Priority)
	}
	if items[1].ChannelGrantID == manualGrant.ID {
		t.Fatalf("auto member duplicated manual grant")
	}
}

func TestProjectedChannelGlobalAutoGroupSetting(t *testing.T) {
	ctx := setupSiteOpTestDB(t)
	channel := createChannelForAutoGroupTest(t, ctx, "global-setting-channel", []string{"gpt-5.4"}, model.AutoGroupTypeNone)
	createAutoGroupTestGroup(t, ctx, "gpt-5.4", `^gpt-5\.4$`)

	if mode := ProjectedChannelGlobalAutoGroupMode(); mode != model.AutoGroupTypeNone {
		t.Fatalf("default global auto group mode = %v, want None", mode)
	}

	fuzzy := model.AutoGroupTypeFuzzy
	config, err := GroupAutoGroupConfigUpdate(&model.GroupAutoGroupConfigUpdateRequest{
		ProjectedGlobalAutoGroup: &fuzzy,
	}, ctx)
	if err != nil {
		t.Fatalf("GroupAutoGroupConfigUpdate failed: %v", err)
	}
	if config.ProjectedGlobalAutoGroup != model.AutoGroupTypeFuzzy {
		t.Fatalf("global auto group mode = %v, want Fuzzy", config.ProjectedGlobalAutoGroup)
	}
	if mode := ProjectedChannelGlobalAutoGroupMode(); mode != model.AutoGroupTypeFuzzy {
		t.Fatalf("ProjectedChannelGlobalAutoGroupMode = %v, want Fuzzy", mode)
	}
	if got := EffectiveProjectedChannelAutoGroup(*channel); got != model.AutoGroupTypeFuzzy {
		t.Fatalf("effective auto group with global override = %v, want Fuzzy", got)
	}
	if value, err := SettingGetString(model.SettingKeyProjectedChannelAutoGroupEnabled); err != nil || value != strconv.Itoa(int(fuzzy)) {
		t.Fatalf("stored setting = (%q,%v), want %d", value, err, fuzzy)
	}
	// 旧版布尔值 "true" 也应解析为 Fuzzy, 且由全局设置读取路径一致生效。
	if err := SettingSetString(model.SettingKeyProjectedChannelAutoGroupEnabled, "true"); err != nil {
		t.Fatalf("SettingSetString(true) failed: %v", err)
	}
	if mode := ProjectedChannelGlobalAutoGroupMode(); mode != model.AutoGroupTypeFuzzy {
		t.Fatalf("legacy true global mode = %v, want Fuzzy", mode)
	}

	invalid := model.AutoGroupType(9)
	if _, err := GroupAutoGroupConfigUpdate(&model.GroupAutoGroupConfigUpdateRequest{
		ProjectedGlobalAutoGroup: &invalid,
	}, ctx); err == nil {
		t.Fatalf("expected invalid global auto group mode to be rejected")
	}

	// 校验设置值解析与旧版 true 兼容。
	for _, raw := range []string{"true", "false", "0", "1", "2", "3"} {
		if _, ok := model.ParseAutoGroupSettingValue(raw); !ok {
			t.Fatalf("ParseAutoGroupSettingValue(%q) should be valid", raw)
		}
	}
	if _, ok := model.ParseAutoGroupSettingValue("4"); ok {
		t.Fatalf("ParseAutoGroupSettingValue(4) should be invalid")
	}
}
