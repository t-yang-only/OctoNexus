package model

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // 内嵌 IANA 时区数据库, 保证无系统时区库的环境也能解析时区名。
)

// 定时可用窗口以本地墙钟时间判定, 只精确到分钟。
// 开始与结束相同表示当天全天可用(仅受星期过滤约束); 开始晚于结束表示窗口跨午夜,
// 结束时间归属开始日, 星期过滤按开始日判定。窗口为左闭右开区间 [start, end)。
// 未启用定时窗口时, 渠道可用性完全由总开关 Enabled 决定。

const scheduleMinutesPerDay = 24 * 60 // 一天的分钟数。

// scheduleSpec 是解析并校验后的定时窗口规则, 供可用性与下次切换时间共用。
type scheduleSpec struct {
	start   int            // 窗口开始分钟数, 0 到 1439。
	end     int            // 窗口结束分钟数, 0 到 1439。
	fullDay bool           // 开始与结束相同, 表示全天可用。
	days    [7]bool        // 生效星期, 0 为周日。
	allDays bool           // 星期列表为空, 表示每天生效。
	loc     *time.Location // 规则时区; 未配置时为进程本地时区。
}

// parseScheduleClock 解析 HH:MM 为当天分钟数; 小时允许一位或两位数字, 分钟固定两位。
func parseScheduleClock(value string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(value), ":")
	if len(parts) != 2 {
		return 0, false
	}
	hourText, minuteText := parts[0], parts[1]
	if len(hourText) == 0 || len(hourText) > 2 || len(minuteText) != 2 {
		return 0, false
	}
	for _, r := range hourText + minuteText {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	hour, err := strconv.Atoi(hourText)
	if err != nil || hour < 0 || hour > 23 {
		return 0, false
	}
	minute, err := strconv.Atoi(minuteText)
	if err != nil || minute < 0 || minute > 59 {
		return 0, false
	}
	return hour*60 + minute, true
}

// formatScheduleClock 把分钟数格式化为两位的 HH:MM。
func formatScheduleClock(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// normalizeScheduleDays 清理星期列表并校验取值范围与重复项, 返回按升序排列的副本。
func normalizeScheduleDays(days []int) ([]int, error) {
	normalized := make([]int, 0, len(days))
	seen := make(map[int]struct{}, len(days))
	for _, day := range days {
		if day < 0 || day > 6 {
			return nil, fmt.Errorf("schedule day %d is out of range 0-6", day)
		}
		if _, ok := seen[day]; ok {
			return nil, fmt.Errorf("schedule day %d is duplicated", day)
		}
		seen[day] = struct{}{}
		normalized = append(normalized, day)
	}
	sort.Ints(normalized)
	return normalized, nil
}

// NormalizeSchedule 去除定时窗口字段两端空白, 规范化时间格式与星期顺序并校验。
// 启用定时窗口时开始与结束必填且时区必须可解析; 未启用时允许三者留空, 但已填写的值仍须合法。
// 星期列表为空表示每天; 返回的星期切片恒不为 nil。
func (c ChannelConfig) NormalizeSchedule() (ChannelConfig, error) {
	c.ScheduleStart = strings.TrimSpace(c.ScheduleStart)
	c.ScheduleEnd = strings.TrimSpace(c.ScheduleEnd)
	c.ScheduleTimezone = strings.TrimSpace(c.ScheduleTimezone)

	days, err := normalizeScheduleDays(c.ScheduleDays)
	if err != nil {
		return c, err
	}
	c.ScheduleDays = days

	if c.ScheduleStart != "" {
		start, ok := parseScheduleClock(c.ScheduleStart)
		if !ok {
			return c, fmt.Errorf("invalid schedule start %q: expected HH:MM", c.ScheduleStart)
		}
		c.ScheduleStart = formatScheduleClock(start)
	}
	if c.ScheduleEnd != "" {
		end, ok := parseScheduleClock(c.ScheduleEnd)
		if !ok {
			return c, fmt.Errorf("invalid schedule end %q: expected HH:MM", c.ScheduleEnd)
		}
		c.ScheduleEnd = formatScheduleClock(end)
	}
	if (c.ScheduleStart == "") != (c.ScheduleEnd == "") {
		return c, fmt.Errorf("schedule start and end must be provided together")
	}
	if c.ScheduleEnabled && (c.ScheduleStart == "" || c.ScheduleEnd == "") {
		return c, fmt.Errorf("schedule start and end are required when schedule is enabled")
	}
	if c.ScheduleTimezone != "" {
		if _, err := time.LoadLocation(c.ScheduleTimezone); err != nil {
			return c, fmt.Errorf("invalid schedule timezone %q: %w", c.ScheduleTimezone, err)
		}
	}
	return c, nil
}

// ValidateSchedule 校验定时窗口配置; 允许未规范化的输入, 仅返回合法与否。
func (c ChannelConfig) ValidateSchedule() error {
	_, err := c.NormalizeSchedule()
	return err
}

// scheduleSpec 解析当前定时配置; 仅在启用定时窗口且配置合法时返回规则。
func (c ChannelConfig) scheduleSpec() (scheduleSpec, error) {
	if !c.ScheduleEnabled {
		return scheduleSpec{}, fmt.Errorf("schedule is disabled")
	}
	if strings.TrimSpace(c.ScheduleStart) == "" || strings.TrimSpace(c.ScheduleEnd) == "" {
		return scheduleSpec{}, fmt.Errorf("schedule start and end are required when schedule is enabled")
	}
	start, ok := parseScheduleClock(c.ScheduleStart)
	if !ok {
		return scheduleSpec{}, fmt.Errorf("invalid schedule start %q: expected HH:MM", c.ScheduleStart)
	}
	end, ok := parseScheduleClock(c.ScheduleEnd)
	if !ok {
		return scheduleSpec{}, fmt.Errorf("invalid schedule end %q: expected HH:MM", c.ScheduleEnd)
	}
	days, err := normalizeScheduleDays(c.ScheduleDays)
	if err != nil {
		return scheduleSpec{}, err
	}
	spec := scheduleSpec{
		start:   start,
		end:     end,
		fullDay: start == end,
		allDays: len(days) == 0,
		loc:     time.Local,
	}
	for _, day := range days {
		spec.days[day] = true
	}
	if timezone := strings.TrimSpace(c.ScheduleTimezone); timezone != "" {
		loc, err := time.LoadLocation(timezone)
		if err != nil {
			return scheduleSpec{}, fmt.Errorf("invalid schedule timezone %q: %w", timezone, err)
		}
		spec.loc = loc
	}
	return spec, nil
}

// dayAllowed 判断指定星期是否在生效范围内。
func (s scheduleSpec) dayAllowed(weekday int) bool {
	if s.allDays {
		return true
	}
	weekday = ((weekday % 7) + 7) % 7
	return s.days[weekday]
}

// isOpen 判断给定时刻是否处于定时窗口内; 按规则时区的墙钟时间判定。
func (s scheduleSpec) isOpen(now time.Time) bool {
	local := now.In(s.loc)
	minutes := local.Hour()*60 + local.Minute()
	weekday := int(local.Weekday())
	if s.fullDay {
		return s.dayAllowed(weekday)
	}
	if s.start < s.end {
		return s.dayAllowed(weekday) && minutes >= s.start && minutes < s.end
	}
	// 跨午夜窗口: [start, 24:00) 属于开始当天, [00:00, end) 属于前一天开始的窗口。
	if minutes >= s.start {
		return s.dayAllowed(weekday)
	}
	if minutes < s.end {
		return s.dayAllowed((weekday + 6) % 7)
	}
	return false
}

// IsInScheduleAt 判断 now 时刻是否落在定时窗口内, 不考虑总开关 Enabled。
// 未启用定时窗口时恒为真; 启用但配置非法时按不可用处理(fail-closed)。
func (c ChannelConfig) IsInScheduleAt(now time.Time) bool {
	if !c.ScheduleEnabled {
		return true
	}
	spec, err := c.scheduleSpec()
	if err != nil {
		return false
	}
	return spec.isOpen(now)
}

// IsAvailableAt 判断渠道在 now 时刻是否可用: 总开关 Enabled 必须为真且处于定时窗口内。
// 定时窗口只作为计算得出的可用性闸门, 不会改写 Enabled。
func (c ChannelConfig) IsAvailableAt(now time.Time) bool {
	return c.Enabled && c.IsInScheduleAt(now)
}

// NextScheduleChangeAt 返回 now 之后最近一次定时窗口开闭切换的时刻。
// 未启用定时窗口或配置非法时返回 nil; 总开关 Enabled 不参与计算, 调度边界仍按其时区给出。
func (c ChannelConfig) NextScheduleChangeAt(now time.Time) *time.Time {
	if !c.ScheduleEnabled {
		return nil
	}
	spec, err := c.scheduleSpec()
	if err != nil {
		return nil
	}
	localNow := now.In(spec.loc)
	baseDate := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, spec.loc)
	candidates := make([]time.Time, 0, 20)
	// 覆盖 week 前后各一天及未来一周, 任何合法规则(含跨午夜与仅某几天生效)都至少有一次边界。
	for offset := -1; offset <= 8; offset++ {
		day := time.Date(baseDate.Year(), baseDate.Month(), baseDate.Day()+offset, 0, 0, 0, 0, spec.loc)
		if !spec.dayAllowed(int(day.Weekday())) {
			continue
		}
		var start, end time.Time
		if spec.fullDay {
			start = day
			end = time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, spec.loc)
		} else {
			start = time.Date(day.Year(), day.Month(), day.Day(), spec.start/60, spec.start%60, 0, 0, spec.loc)
			if spec.start < spec.end {
				end = time.Date(day.Year(), day.Month(), day.Day(), spec.end/60, spec.end%60, 0, 0, spec.loc)
			} else {
				end = time.Date(day.Year(), day.Month(), day.Day()+1, spec.end/60, spec.end%60, 0, 0, spec.loc)
			}
		}
		candidates = append(candidates, start, end)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Before(candidates[j]) })
	for _, candidate := range candidates {
		if !candidate.After(now) {
			continue
		}
		// 相邻生效日的全天窗口在午夜处连续开放, 只有切换前后状态确实不同才算一次变更。
		if spec.isOpen(candidate.Add(-time.Second)) == spec.isOpen(candidate) {
			continue
		}
		next := candidate
		return &next
	}
	return nil
}
