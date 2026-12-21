package op

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func scheduleTestDetail(name string, config model.ChannelConfig) *model.ChannelDetail {
	config.Name = name
	config.Enabled = true
	config.BaseURL = "https://schedule.example.test"
	return &model.ChannelDetail{
		ChannelConfig: config,
		Keys:          []model.ChannelKeyConfig{{Name: "default", Key: "sk-schedule-test", Enabled: true}},
		Models:        []string{"schedule-model"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "schedule-model", KeyName: "default", Protocols: model.ProtocolOpenAIChatCompletion},
		},
	}
}

// closedScheduleConfig 返回一个在任何运行时刻都确定关闭的定时配置: 只允许未来某一天的固定一小时窗口。
func closedScheduleConfig() model.ChannelConfig {
	day := (int(time.Now().UTC().Weekday()) + 3) % 7
	return model.ChannelConfig{
		ScheduleEnabled:  true,
		ScheduleStart:    "10:00",
		ScheduleEnd:      "11:00",
		ScheduleDays:     []int{day},
		ScheduleTimezone: "UTC",
	}
}

// openScheduleConfig 返回全天生效的定时配置: 任意时刻均处于窗口内。
func openScheduleConfig() model.ChannelConfig {
	return model.ChannelConfig{
		ScheduleEnabled: true,
		ScheduleStart:   "00:00",
		ScheduleEnd:     "00:00",
		ScheduleDays:    []int{},
	}
}

// crossMidnightAroundNowConfig 返回一个当前时刻必然落在其中的跨午夜窗口(UTC 当前时间前后一小时)。
func crossMidnightAroundNowConfig() model.ChannelConfig {
	now := time.Now().UTC()
	minutes := now.Hour()*60 + now.Minute()
	start := (minutes + 23*60) % (24 * 60)
	end := (minutes + 60) % (24 * 60)
	return model.ChannelConfig{
		ScheduleEnabled:  true,
		ScheduleStart:    fmt.Sprintf("%02d:%02d", start/60, start%60),
		ScheduleEnd:      fmt.Sprintf("%02d:%02d", end/60, end%60),
		ScheduleDays:     []int{},
		ScheduleTimezone: "UTC",
	}
}

func findChannelStatsListItem(stats []model.ChannelStats, channelID int) (model.ChannelStats, bool) {
	for _, item := range stats {
		if item.ChannelID == channelID {
			return item, true
		}
	}
	return model.ChannelStats{}, false
}

func TestChannelSchedulePersistenceRoundtrip(t *testing.T) {
	ctx := setupBackupTestDB(t)

	detail := scheduleTestDetail("schedule-roundtrip", model.ChannelConfig{
		ScheduleEnabled:  true,
		ScheduleStart:    " 9:05 ",
		ScheduleEnd:      "17:30",
		ScheduleDays:     []int{5, 1},
		ScheduleTimezone: " Asia/Shanghai ",
	})
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatalf("ChannelCreate schedule channel: %v", err)
	}
	if !created.ScheduleEnabled || created.ScheduleStart != "09:05" || created.ScheduleEnd != "17:30" ||
		created.ScheduleTimezone != "Asia/Shanghai" || !reflect.DeepEqual(created.ScheduleDays, []int{1, 5}) {
		t.Fatalf("created schedule not normalized: %+v", created.ChannelConfig)
	}

	// 重新从数据库加载缓存, 确认所有新列都真正落库。
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache: %v", err)
	}
	reloaded, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet: %v", err)
	}
	if !reloaded.ScheduleEnabled || reloaded.ScheduleStart != "09:05" || reloaded.ScheduleEnd != "17:30" ||
		reloaded.ScheduleTimezone != "Asia/Shanghai" || !reflect.DeepEqual(reloaded.ScheduleDays, []int{1, 5}) {
		t.Fatalf("reloaded schedule mismatch: %+v", reloaded.ChannelConfig)
	}

	// 更新: 关闭定时窗口并换成跨午夜配置, 验证 Update 的 Select 覆盖全部定时列, 包括零值与空数组。
	reloaded.ScheduleEnabled = false
	reloaded.ScheduleStart = "22:00"
	reloaded.ScheduleEnd = "06:00"
	reloaded.ScheduleDays = []int{6, 0}
	reloaded.ScheduleTimezone = "UTC"
	updated, err := ChannelUpdate(&reloaded, ctx)
	if err != nil {
		t.Fatalf("ChannelUpdate schedule channel: %v", err)
	}
	if updated.ScheduleEnabled || updated.ScheduleStart != "22:00" || updated.ScheduleEnd != "06:00" ||
		updated.ScheduleTimezone != "UTC" || !reflect.DeepEqual(updated.ScheduleDays, []int{0, 6}) {
		t.Fatalf("updated schedule mismatch: %+v", updated.ChannelConfig)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after update: %v", err)
	}
	reloaded, err = ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet after update: %v", err)
	}
	if reloaded.ScheduleEnabled || reloaded.ScheduleStart != "22:00" || reloaded.ScheduleEnd != "06:00" ||
		reloaded.ScheduleTimezone != "UTC" || !reflect.DeepEqual(reloaded.ScheduleDays, []int{0, 6}) {
		t.Fatalf("updated schedule not persisted: %+v", reloaded.ChannelConfig)
	}

	// 再次更新为关闭定时且清空字段, 验证零值列不会因按零值跳过而残留旧值。
	reloaded.ScheduleStart = ""
	reloaded.ScheduleEnd = ""
	reloaded.ScheduleDays = nil
	reloaded.ScheduleTimezone = ""
	if _, err := ChannelUpdate(&reloaded, ctx); err != nil {
		t.Fatalf("ChannelUpdate clear schedule: %v", err)
	}
	if err := InitCache(); err != nil {
		t.Fatalf("InitCache after clear: %v", err)
	}
	cleared, err := ChannelDetailGet(created.ID)
	if err != nil {
		t.Fatalf("ChannelDetailGet after clear: %v", err)
	}
	if cleared.ScheduleStart != "" || cleared.ScheduleEnd != "" || cleared.ScheduleTimezone != "" ||
		cleared.ScheduleDays == nil || len(cleared.ScheduleDays) != 0 {
		t.Fatalf("cleared schedule mismatch: %+v", cleared.ChannelConfig)
	}

	// 非法定时配置在创建与更新时均被拒绝。
	if _, err := ChannelCreate(scheduleTestDetail("schedule-invalid", model.ChannelConfig{
		ScheduleEnabled: true, ScheduleStart: "25:00", ScheduleEnd: "10:00",
	}), ctx); err == nil {
		t.Fatalf("invalid schedule should fail ChannelCreate")
	}
	reloaded.ScheduleEnabled = true
	reloaded.ScheduleStart = "09:00"
	reloaded.ScheduleEnd = "17:00"
	reloaded.ScheduleTimezone = "Invalid/Zone"
	if _, err := ChannelUpdate(&reloaded, ctx); err == nil {
		t.Fatalf("invalid schedule timezone should fail ChannelUpdate")
	}
}

func TestChannelStatsScheduleFields(t *testing.T) {
	ctx := setupBackupTestDB(t)

	closed, err := ChannelCreate(scheduleTestDetail("schedule-stats-closed", closedScheduleConfig()), ctx)
	if err != nil {
		t.Fatalf("create closed schedule channel: %v", err)
	}
	open, err := ChannelCreate(scheduleTestDetail("schedule-stats-open", openScheduleConfig()), ctx)
	if err != nil {
		t.Fatalf("create open schedule channel: %v", err)
	}
	disabledDetail := scheduleTestDetail("schedule-stats-disabled-master", openScheduleConfig())
	disabledDetail.Enabled = false
	disabled, err := ChannelCreate(disabledDetail, ctx)
	if err != nil {
		t.Fatalf("create disabled master channel: %v", err)
	}
	if err := ChannelEnabled(disabled.ID, false, ctx); err != nil {
		t.Fatalf("ChannelEnabled false: %v", err)
	}
	noSchedule, err := ChannelCreate(scheduleTestDetail("schedule-stats-none", model.ChannelConfig{}), ctx)
	if err != nil {
		t.Fatalf("create no-schedule channel: %v", err)
	}

	stats := ChannelStatsList()
	closedStats, ok := findChannelStatsListItem(stats, closed.ID)
	if !ok {
		t.Fatalf("closed channel stats missing")
	}
	if !closedStats.ScheduleEnabled || closedStats.ScheduleStart != "10:00" || closedStats.ScheduleEnd != "11:00" ||
		closedStats.ScheduleTimezone != "UTC" || len(closedStats.ScheduleDays) != 1 {
		t.Fatalf("closed stats schedule fields mismatch: %+v", closedStats)
	}
	if closedStats.InSchedule || closedStats.EffectiveEnabled || !closedStats.Enabled {
		t.Fatalf("closed channel should be in schedule=false effective=false enabled=true: %+v", closedStats)
	}
	if closedStats.NextScheduleChangeAt == nil || *closedStats.NextScheduleChangeAt <= time.Now().UnixMilli() {
		t.Fatalf("closed channel should expose a future next_schedule_change_at: %v", closedStats.NextScheduleChangeAt)
	}

	openStats, ok := findChannelStatsListItem(stats, open.ID)
	if !ok {
		t.Fatalf("open channel stats missing")
	}
	if !openStats.InSchedule || !openStats.EffectiveEnabled || !openStats.ScheduleEnabled {
		t.Fatalf("open channel should be in schedule and effective: %+v", openStats)
	}
	if openStats.ScheduleDays == nil || len(openStats.ScheduleDays) != 0 {
		t.Fatalf("open channel schedule_days should be empty array, got %#v", openStats.ScheduleDays)
	}
	if openStats.NextScheduleChangeAt != nil {
		t.Fatalf("full-day every-day schedule has no next change, got %v", *openStats.NextScheduleChangeAt)
	}

	disabledStats, ok := findChannelStatsListItem(stats, disabled.ID)
	if !ok {
		t.Fatalf("disabled master stats missing")
	}
	if !disabledStats.InSchedule || disabledStats.EffectiveEnabled || disabledStats.Enabled {
		t.Fatalf("disabled master should be in_schedule=true effective=false enabled=false: %+v", disabledStats)
	}

	noneStats, ok := findChannelStatsListItem(stats, noSchedule.ID)
	if !ok {
		t.Fatalf("no-schedule stats missing")
	}
	if noneStats.ScheduleEnabled || !noneStats.InSchedule || !noneStats.EffectiveEnabled || !noneStats.Enabled {
		t.Fatalf("no-schedule channel should ignore window and follow Enabled: %+v", noneStats)
	}
	if noneStats.ScheduleDays == nil || len(noneStats.ScheduleDays) != 0 || noneStats.NextScheduleChangeAt != nil {
		t.Fatalf("no-schedule channel should have empty days and nil next change: %+v", noneStats)
	}
}

func TestGroupSnapshotHonorsChannelSchedule(t *testing.T) {
	ctx := setupBackupTestDB(t)

	closedChannel, err := ChannelCreate(scheduleTestDetail("schedule-group-closed", closedScheduleConfig()), ctx)
	if err != nil {
		t.Fatalf("create closed channel: %v", err)
	}
	openChannel, err := ChannelCreate(scheduleTestDetail("schedule-group-open", openScheduleConfig()), ctx)
	if err != nil {
		t.Fatalf("create open channel: %v", err)
	}
	crossChannel, err := ChannelCreate(scheduleTestDetail("schedule-group-cross", crossMidnightAroundNowConfig()), ctx)
	if err != nil {
		t.Fatalf("create cross-midnight channel: %v", err)
	}

	candidateByChannel := make(map[int]model.ChannelGrantCandidate)
	for _, candidate := range ChannelGrantCandidates() {
		candidateByChannel[candidate.ChannelID] = candidate
	}
	if candidateByChannel[closedChannel.ID].Available {
		t.Fatalf("closed scheduled channel candidate should be unavailable")
	}
	if !candidateByChannel[openChannel.ID].Available {
		t.Fatalf("open scheduled channel candidate should be available")
	}
	if !candidateByChannel[crossChannel.ID].Available {
		t.Fatalf("cross-midnight channel covering now should be available")
	}

	group, err := GroupCreate(&model.GroupCreateRequest{
		Name: "schedule-group",
		Mode: model.GroupModeFailover,
		Items: []model.GroupItemInput{
			{ChannelGrantID: candidateByChannel[closedChannel.ID].ID},
			{ChannelGrantID: candidateByChannel[openChannel.ID].ID},
			{ChannelGrantID: candidateByChannel[crossChannel.ID].ID},
		},
	}, ctx)
	if err != nil {
		t.Fatalf("GroupCreate: %v", err)
	}

	// 分组列表保留全部成员, 但定时关闭的成员标记为不可用。
	listed, err := GroupGet(group.ID)
	if err != nil {
		t.Fatalf("GroupGet: %v", err)
	}
	availabilityByChannel := make(map[int]bool)
	for _, item := range listed.Items {
		availabilityByChannel[item.ChannelID] = item.Available
	}
	if availabilityByChannel[closedChannel.ID] {
		t.Fatalf("group item for closed scheduled channel should be unavailable")
	}
	if !availabilityByChannel[openChannel.ID] || !availabilityByChannel[crossChannel.ID] {
		t.Fatalf("group items for open channels should be available: %+v", availabilityByChannel)
	}

	// 转发选路使用的 GroupGetByName 会剔除不可用成员, 定时关闭的渠道不会进入候选。
	routable, err := GroupGetByName("schedule-group")
	if err != nil {
		t.Fatalf("GroupGetByName: %v", err)
	}
	routableByChannel := make(map[int]bool)
	for _, item := range routable.Items {
		routableByChannel[item.ChannelID] = true
	}
	if routableByChannel[closedChannel.ID] || len(routable.Items) != 2 {
		t.Fatalf("GroupGetByName should drop closed scheduled member: %+v", routableByChannel)
	}
	if !routableByChannel[openChannel.ID] || !routableByChannel[crossChannel.ID] {
		t.Fatalf("GroupGetByName missing open members: %+v", routableByChannel)
	}
}
