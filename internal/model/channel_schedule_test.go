package model

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func mustLoadLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load location %q: %v", name, err)
	}
	return loc
}

func TestChannelScheduleSameDayWindow(t *testing.T) {
	base := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "09:00",
		ScheduleEnd:      "17:00",
		ScheduleTimezone: "UTC",
	}
	// 2024-01-15 是周一。
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"before open", time.Date(2024, 1, 15, 8, 59, 0, 0, time.UTC), false},
		{"exact start inclusive", time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC), true},
		{"inside", time.Date(2024, 1, 15, 12, 30, 0, 0, time.UTC), true},
		{"last minute", time.Date(2024, 1, 15, 16, 59, 59, 0, time.UTC), true},
		{"exact end exclusive", time.Date(2024, 1, 15, 17, 0, 0, 0, time.UTC), false},
		{"after close", time.Date(2024, 1, 15, 23, 0, 0, 0, time.UTC), false},
	}
	for _, tc := range cases {
		if got := base.IsAvailableAt(tc.now); got != tc.want {
			t.Errorf("%s: IsAvailableAt(%s)=%v want %v", tc.name, tc.now.Format(time.RFC3339), got, tc.want)
		}
	}
}

func TestChannelScheduleMasterAndDisabledSemantics(t *testing.T) {
	now := time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC)
	open := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "09:00",
		ScheduleEnd:      "17:00",
		ScheduleTimezone: "UTC",
	}
	if !open.IsAvailableAt(now) {
		t.Fatalf("expected open window to be available")
	}
	// 总开关是主控开关: 即使处于窗口内也不可用, 且不修改 Enabled。
	disabled := open
	disabled.Enabled = false
	if disabled.IsAvailableAt(now) {
		t.Fatalf("disabled master must make channel unavailable")
	}
	if !disabled.IsInScheduleAt(now) {
		t.Fatalf("InSchedule should ignore master switch")
	}
	if disabled.Enabled {
		t.Fatalf("IsAvailableAt must not mutate Enabled")
	}
	// 未启用定时窗口时, 忽略窗口内容, 只看总开关。
	unscheduled := ChannelConfig{Enabled: true, ScheduleEnabled: false, ScheduleStart: "09:00", ScheduleEnd: "10:00"}
	if !unscheduled.IsAvailableAt(now) {
		t.Fatalf("schedule disabled should only follow Enabled=true")
	}
	if unscheduled.NextScheduleChangeAt(now) != nil {
		t.Fatalf("schedule disabled should have no next change")
	}
}

func TestChannelScheduleWeekdayFilter(t *testing.T) {
	cfg := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "09:00",
		ScheduleEnd:      "17:00",
		ScheduleDays:     []int{1, 3, 5}, // 周一, 周三, 周五。
		ScheduleTimezone: "UTC",
	}
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)) { // 周一。
		t.Errorf("Monday should be allowed")
	}
	if cfg.IsAvailableAt(time.Date(2024, 1, 16, 10, 0, 0, 0, time.UTC)) { // 周二。
		t.Errorf("Tuesday should not be allowed")
	}
	if !cfg.IsAvailableAt(time.Date(2024, 1, 17, 10, 0, 0, 0, time.UTC)) { // 周三。
		t.Errorf("Wednesday should be allowed")
	}
	// 空星期表示每天。
	cfg.ScheduleDays = nil
	for day := 15; day <= 21; day++ {
		if !cfg.IsAvailableAt(time.Date(2024, 1, day, 10, 0, 0, 0, time.UTC)) {
			t.Errorf("empty days should allow 2024-01-%d", day)
		}
	}
}

func TestChannelScheduleCrossMidnight(t *testing.T) {
	cfg := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "22:00",
		ScheduleEnd:      "06:00",
		ScheduleDays:     []int{1}, // 仅周一开始的窗口。
		ScheduleTimezone: "UTC",
	}
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"monday before start", time.Date(2024, 1, 15, 21, 59, 0, 0, time.UTC), false},
		{"monday start inclusive", time.Date(2024, 1, 15, 22, 0, 0, 0, time.UTC), true},
		{"monday late night", time.Date(2024, 1, 15, 23, 59, 0, 0, time.UTC), true},
		{"tuesday after midnight belongs to monday", time.Date(2024, 1, 16, 0, 0, 0, 0, time.UTC), true},
		{"tuesday early morning belongs to monday", time.Date(2024, 1, 16, 5, 59, 0, 0, time.UTC), true},
		{"tuesday exact end belongs to monday and closed", time.Date(2024, 1, 16, 6, 0, 0, 0, time.UTC), false},
		{"tuesday evening not allowed", time.Date(2024, 1, 16, 22, 30, 0, 0, time.UTC), false},
		{"wednesday early morning not allowed", time.Date(2024, 1, 17, 2, 0, 0, 0, time.UTC), false},
		{"monday midday gap", time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC), false},
	}
	for _, tc := range cases {
		if got := cfg.IsAvailableAt(tc.now); got != tc.want {
			t.Errorf("%s: IsAvailableAt(%s)=%v want %v", tc.name, tc.now.Format(time.RFC3339), got, tc.want)
		}
	}

	// 周日开始的跨午夜窗口覆盖到周一凌晨; Weekday 中周日为 0。
	sunday := cfg
	sunday.ScheduleDays = []int{0}
	if !sunday.IsAvailableAt(time.Date(2024, 1, 15, 2, 0, 0, 0, time.UTC)) { // 周一凌晨, 属于周日窗口。
		t.Errorf("monday early morning should belong to sunday window")
	}
	if sunday.IsAvailableAt(time.Date(2024, 1, 15, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("monday evening should not be allowed when only sunday is selected")
	}
	if !sunday.IsAvailableAt(time.Date(2024, 1, 14, 23, 0, 0, 0, time.UTC)) { // 周日 23:00。
		t.Errorf("sunday late night should be allowed")
	}

	// 星期为空时跨午夜窗口每天生效, 中间的空档仍不可用。
	everyDay := cfg
	everyDay.ScheduleDays = nil
	for _, tc := range []struct {
		hour, minute int
		want         bool
	}{
		{21, 59, false},
		{22, 0, true},
		{23, 30, true},
		{0, 0, true},
		{5, 59, true},
		{6, 0, false},
		{12, 0, false},
	} {
		now := time.Date(2024, 1, 16, tc.hour, tc.minute, 0, 0, time.UTC)
		if got := everyDay.IsAvailableAt(now); got != tc.want {
			t.Errorf("every-day cross-midnight at %02d:%02d = %v want %v", tc.hour, tc.minute, got, tc.want)
		}
	}
}

func TestChannelScheduleFullDayAndEqualBounds(t *testing.T) {
	// 开始等于结束表示当天全天可用, 仍受星期过滤约束。
	cfg := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "00:00",
		ScheduleEnd:      "00:00",
		ScheduleDays:     []int{1},
		ScheduleTimezone: "UTC",
	}
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("monday midnight should be allowed for full-day window")
	}
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 23, 59, 0, 0, time.UTC)) {
		t.Errorf("monday late night should be allowed for full-day window")
	}
	if cfg.IsAvailableAt(time.Date(2024, 1, 16, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("tuesday should not be allowed for monday full-day window")
	}
	// 非 00:00 的相同起止同样视为全天。
	cfg.ScheduleStart = "12:00"
	cfg.ScheduleEnd = "12:00"
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("equal non-midnight bounds should mean full day")
	}
}

func TestChannelScheduleTimezoneAndDST(t *testing.T) {
	cfg := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "09:00",
		ScheduleEnd:      "17:00",
		ScheduleTimezone: "America/New_York",
	}
	// 2024-01-15 纽约为 EST (UTC-5): 14:00 UTC 是 09:00, 21:59 UTC 是 16:59, 22:00 UTC 是 17:00。
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 14, 0, 0, 0, time.UTC)) {
		t.Errorf("09:00 EST should be open")
	}
	if cfg.IsAvailableAt(time.Date(2024, 1, 15, 13, 59, 0, 0, time.UTC)) {
		t.Errorf("08:59 EST should be closed")
	}
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 21, 59, 0, 0, time.UTC)) {
		t.Errorf("16:59 EST should be open")
	}
	if cfg.IsAvailableAt(time.Date(2024, 1, 15, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("17:00 EST should be closed")
	}
	// 同一 UTC 时刻换成上海时区配置应落在 22:00, 超出窗口。
	cfg.ScheduleTimezone = "Asia/Shanghai"
	if cfg.IsAvailableAt(time.Date(2024, 1, 15, 14, 0, 0, 0, time.UTC)) {
		t.Errorf("22:00 CST should be closed for 09:00-17:00 window")
	}
	if !cfg.IsAvailableAt(time.Date(2024, 1, 15, 3, 0, 0, 0, time.UTC)) { // 上海 11:00。
		t.Errorf("11:00 CST should be open")
	}

	// 夏令时春季前跳: 2024-03-10 纽约 02:00 直接跳到 03:00 (EST -> EDT)。
	spring := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "01:00",
		ScheduleEnd:      "03:30",
		ScheduleTimezone: "America/New_York",
	}
	if !spring.IsAvailableAt(time.Date(2024, 3, 10, 6, 30, 0, 0, time.UTC)) { // 01:30 EST。
		t.Errorf("01:30 EST during spring forward should be open")
	}
	if !spring.IsAvailableAt(time.Date(2024, 3, 10, 7, 15, 0, 0, time.UTC)) { // 03:15 EDT。
		t.Errorf("03:15 EDT during spring forward should be open")
	}
	if spring.IsAvailableAt(time.Date(2024, 3, 10, 7, 30, 0, 0, time.UTC)) { // 03:30 EDT。
		t.Errorf("03:30 EDT should be closed at exclusive end")
	}
	// 跳过的小时窗口在墙钟上没有任何时刻落入, 应全天不可用。
	skipped := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "02:00",
		ScheduleEnd:      "03:00",
		ScheduleTimezone: "America/New_York",
	}
	if skipped.IsAvailableAt(time.Date(2024, 3, 10, 6, 59, 0, 0, time.UTC)) { // 01:59 EST。
		t.Errorf("01:59 EST is before skipped window")
	}
	if skipped.IsAvailableAt(time.Date(2024, 3, 10, 7, 0, 0, 0, time.UTC)) { // 03:00 EDT。
		t.Errorf("03:00 EDT is at skipped window end")
	}

	// 夏令时秋季回拨: 2024-11-03 01:30 出现两次 (EDT 与 EST), 墙钟判定均落在 01:00-02:00 内。
	fall := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    "01:00",
		ScheduleEnd:      "02:00",
		ScheduleTimezone: "America/New_York",
	}
	if !fall.IsAvailableAt(time.Date(2024, 11, 3, 5, 30, 0, 0, time.UTC)) { // 01:30 EDT。
		t.Errorf("01:30 EDT during fall back should be open")
	}
	if !fall.IsAvailableAt(time.Date(2024, 11, 3, 6, 30, 0, 0, time.UTC)) { // 01:30 EST。
		t.Errorf("01:30 EST during fall back should be open")
	}

	// 时区为空时使用进程本地时区。
	local := ChannelConfig{
		Enabled:         true,
		ScheduleEnabled: true,
		ScheduleStart:   "09:00",
		ScheduleEnd:     "17:00",
	}
	if !local.IsAvailableAt(time.Date(2024, 1, 15, 10, 0, 0, 0, time.Local)) {
		t.Errorf("empty timezone should use process local timezone")
	}
	if local.IsAvailableAt(time.Date(2024, 1, 15, 18, 0, 0, 0, time.Local)) {
		t.Errorf("18:00 local should be closed")
	}
}

func TestChannelScheduleNormalizeAndValidate(t *testing.T) {
	input := ChannelConfig{
		Enabled:          true,
		ScheduleEnabled:  true,
		ScheduleStart:    " 9:05 ",
		ScheduleEnd:      "17:30",
		ScheduleDays:     []int{5, 1, 0},
		ScheduleTimezone: " Asia/Shanghai ",
	}
	normalized, err := input.NormalizeSchedule()
	if err != nil {
		t.Fatalf("NormalizeSchedule: %v", err)
	}
	if normalized.ScheduleStart != "09:05" || normalized.ScheduleEnd != "17:30" ||
		normalized.ScheduleTimezone != "Asia/Shanghai" {
		t.Fatalf("unexpected normalized schedule: %+v", normalized)
	}
	if !reflect.DeepEqual(normalized.ScheduleDays, []int{0, 1, 5}) {
		t.Fatalf("normalized days=%v want [0 1 5]", normalized.ScheduleDays)
	}
	if err := normalized.ValidateSchedule(); err != nil {
		t.Fatalf("ValidateSchedule on normalized config: %v", err)
	}
	// nil 星期规范化为空数组。
	emptyDays := ChannelConfig{ScheduleEnabled: true, ScheduleStart: "00:00", ScheduleEnd: "00:00", ScheduleDays: nil}
	normalized, err = emptyDays.NormalizeSchedule()
	if err != nil {
		t.Fatalf("NormalizeSchedule empty days: %v", err)
	}
	if normalized.ScheduleDays == nil || len(normalized.ScheduleDays) != 0 {
		t.Fatalf("nil days should normalize to empty slice, got %#v", normalized.ScheduleDays)
	}
	// 未启用定时时允许空字段。
	if _, err := (ChannelConfig{}).NormalizeSchedule(); err != nil {
		t.Fatalf("disabled schedule with empty fields should be valid: %v", err)
	}

	invalid := []struct {
		name   string
		config ChannelConfig
	}{
		{"hour out of range", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "24:00", ScheduleEnd: "10:00"}},
		{"minute out of range", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "10:60", ScheduleEnd: "11:00"}},
		{"short minute", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "9:5", ScheduleEnd: "10:00"}},
		{"missing colon", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "0900", ScheduleEnd: "10:00"}},
		{"non numeric", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "ab:00", ScheduleEnd: "10:00"}},
		{"signed hour", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "+1:00", ScheduleEnd: "10:00"}},
		{"bad end", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "99:99"}},
		{"enabled missing start", ChannelConfig{ScheduleEnabled: true, ScheduleEnd: "10:00"}},
		{"enabled missing both", ChannelConfig{ScheduleEnabled: true}},
		{"start without end", ChannelConfig{ScheduleStart: "09:00"}},
		{"end without start", ChannelConfig{ScheduleEnd: "10:00"}},
		{"invalid timezone", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "10:00", ScheduleTimezone: "Mars/Olympus"}},
		{"invalid timezone while disabled", ChannelConfig{ScheduleStart: "09:00", ScheduleEnd: "10:00", ScheduleTimezone: "Mars/Olympus"}},
		{"day too low", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "10:00", ScheduleDays: []int{-1}}},
		{"day too high", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "10:00", ScheduleDays: []int{7}}},
		{"duplicate day", ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "10:00", ScheduleDays: []int{1, 1}}},
	}
	for _, tc := range invalid {
		if err := tc.config.ValidateSchedule(); err == nil {
			t.Errorf("%s: expected validation error", tc.name)
		}
		if _, err := tc.config.NormalizeSchedule(); err == nil {
			t.Errorf("%s: expected normalize error", tc.name)
		}
	}

	// 启用但配置非法时按不可用处理, 形成 fail-closed。
	broken := ChannelConfig{Enabled: true, ScheduleEnabled: true, ScheduleStart: "bad", ScheduleEnd: "10:00"}
	if broken.IsAvailableAt(time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("invalid schedule should fail closed")
	}
	if broken.NextScheduleChangeAt(time.Now()) != nil {
		t.Errorf("invalid schedule should have no next change")
	}
}

func TestChannelScheduleNextChange(t *testing.T) {
	utc := time.UTC
	cases := []struct {
		name string
		cfg  ChannelConfig
		now  time.Time
		want *time.Time
	}{
		{
			name: "same day closes later",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "17:00", ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 15, 10, 0, 0, 0, utc),
			want: ptrTime(time.Date(2024, 1, 15, 17, 0, 0, 0, utc)),
		},
		{
			name: "after close opens next day",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "17:00", ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 15, 18, 0, 0, 0, utc),
			want: ptrTime(time.Date(2024, 1, 16, 9, 0, 0, 0, utc)),
		},
		{
			name: "exact boundary moves to next change",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "17:00", ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 15, 17, 0, 0, 0, utc),
			want: ptrTime(time.Date(2024, 1, 16, 9, 0, 0, 0, utc)),
		},
		{
			name: "weekday filter skips weekend",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "17:00", ScheduleDays: []int{1, 2, 3, 4, 5}, ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 19, 18, 0, 0, 0, utc),         // 周五 18:00。
			want: ptrTime(time.Date(2024, 1, 22, 9, 0, 0, 0, utc)), // 下周一 09:00。
		},
		{
			name: "cross midnight closes next morning",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "22:00", ScheduleEnd: "06:00", ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 15, 23, 0, 0, 0, utc),
			want: ptrTime(time.Date(2024, 1, 16, 6, 0, 0, 0, utc)),
		},
		{
			name: "cross midnight opens same evening",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "22:00", ScheduleEnd: "06:00", ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 16, 7, 0, 0, 0, utc),
			want: ptrTime(time.Date(2024, 1, 16, 22, 0, 0, 0, utc)),
		},
		{
			name: "full day single weekday opens at midnight",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "00:00", ScheduleEnd: "00:00", ScheduleDays: []int{6}, ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 19, 12, 0, 0, 0, utc),         // 周五中午。
			want: ptrTime(time.Date(2024, 1, 20, 0, 0, 0, 0, utc)), // 周六零点。
		},
		{
			name: "full day single weekday closes next midnight",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "00:00", ScheduleEnd: "00:00", ScheduleDays: []int{6}, ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 20, 12, 0, 0, 0, utc), // 周六中午。
			want: ptrTime(time.Date(2024, 1, 21, 0, 0, 0, 0, utc)),
		},
		{
			name: "full day every day never changes",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "00:00", ScheduleEnd: "00:00", ScheduleTimezone: "UTC"},
			now:  time.Date(2024, 1, 20, 12, 0, 0, 0, utc),
			want: nil,
		},
		{
			name: "timezone converted next change",
			cfg:  ChannelConfig{ScheduleEnabled: true, ScheduleStart: "09:00", ScheduleEnd: "17:00", ScheduleTimezone: "America/New_York"},
			now:  time.Date(2024, 1, 15, 15, 0, 0, 0, utc),          // 纽约 10:00 EST。
			want: ptrTime(time.Date(2024, 1, 15, 22, 0, 0, 0, utc)), // 纽约 17:00 EST。
		},
		{
			name: "schedule disabled",
			cfg:  ChannelConfig{ScheduleEnabled: false, ScheduleStart: "09:00", ScheduleEnd: "17:00"},
			now:  time.Date(2024, 1, 15, 15, 0, 0, 0, utc),
			want: nil,
		},
	}
	for _, tc := range cases {
		got := tc.cfg.NextScheduleChangeAt(tc.now)
		if (got == nil) != (tc.want == nil) {
			t.Errorf("%s: next=%v want=%v", tc.name, got, tc.want)
			continue
		}
		if got != nil && !got.Equal(*tc.want) {
			t.Errorf("%s: next=%s want=%s", tc.name, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
		}
	}
}

func ptrTime(value time.Time) *time.Time { return &value }

func TestChannelConfigScheduleJSONFields(t *testing.T) {
	cfg := ChannelConfig{
		ScheduleEnabled:  true,
		ScheduleStart:    "09:00",
		ScheduleEnd:      "17:00",
		ScheduleDays:     []int{1, 2},
		ScheduleTimezone: "UTC",
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal channel config: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal channel config: %v", err)
	}
	for _, key := range []string{
		"schedule_enabled", "schedule_start", "schedule_end", "schedule_days", "schedule_timezone",
	} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("channel config JSON missing %q: %s", key, string(raw))
		}
	}
	typ := reflect.TypeOf(ChannelConfig{})
	for _, fieldName := range []string{"ScheduleEnabled", "ScheduleStart", "ScheduleEnd", "ScheduleDays", "ScheduleTimezone"} {
		field, ok := typ.FieldByName(fieldName)
		if !ok {
			t.Fatalf("missing field %s", fieldName)
		}
		if field.Tag.Get("json") == "" {
			t.Fatalf("field %s missing json tag", fieldName)
		}
	}
	daysField, _ := typ.FieldByName("ScheduleDays")
	if !reflect.DeepEqual(daysField.Tag.Get("gorm"), "serializer:json") {
		t.Fatalf("ScheduleDays gorm tag=%q want serializer:json", daysField.Tag.Get("gorm"))
	}
	enabledField, _ := typ.FieldByName("ScheduleEnabled")
	if enabledField.Tag.Get("gorm") != "default:false" {
		t.Fatalf("ScheduleEnabled gorm tag=%q want default:false", enabledField.Tag.Get("gorm"))
	}
}
