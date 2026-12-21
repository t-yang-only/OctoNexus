// 定时可用窗口的纯函数工具，规则与后端 internal/model/channel_schedule.go 对齐。
// 窗口按规则时区的墙钟时间判定，只精确到分钟；开始与结束相同表示全天，开始晚于结束表示跨午夜。

// COMMON_TIMEZONES 是时区输入框的常用 IANA 候选项，用户仍可输入任意合法 IANA 时区。
export const COMMON_TIMEZONES = [
    'UTC',
    'Asia/Shanghai',
    'Asia/Hong_Kong',
    'Asia/Taipei',
    'Asia/Tokyo',
    'Asia/Seoul',
    'Asia/Singapore',
    'Asia/Kolkata',
    'Asia/Dubai',
    'Europe/London',
    'Europe/Paris',
    'Europe/Berlin',
    'America/New_York',
    'America/Chicago',
    'America/Denver',
    'America/Los_Angeles',
    'Australia/Sydney',
    'Pacific/Auckland',
] as const;

// parseScheduleClock 解析 HH:MM（小时允许一位或两位数字，分钟固定两位）为当天分钟数；非法返回 null。
export function parseScheduleClock(value: string): number | null {
    const match = /^(\d{1,2}):(\d{2})$/.exec(value.trim());
    if (!match) return null;
    const hour = Number(match[1]);
    const minute = Number(match[2]);
    if (hour < 0 || hour > 23 || minute < 0 || minute > 59) return null;
    return hour * 60 + minute;
}

// isValidScheduleClock 判断时间字符串是否满足后端的 HH:MM 约束。
export function isValidScheduleClock(value: string): boolean {
    return parseScheduleClock(value) !== null;
}

// formatScheduleClock 把分钟数格式化为两位的 HH:MM。
export function formatScheduleClock(minutes: number): string {
    return `${String(Math.floor(minutes / 60)).padStart(2, '0')}:${String(minutes % 60).padStart(2, '0')}`;
}

// normalizeScheduleDays 过滤非法值、去重并按升序排列；空数组表示每天。
export function normalizeScheduleDays(days: number[]): number[] {
    return [...new Set(
        days.filter((day) => Number.isInteger(day) && day >= 0 && day <= 6),
    )].sort((a, b) => a - b);
}

// isValidScheduleTimeZone 校验 IANA 时区名；空串合法，表示服务器本地时区。
export function isValidScheduleTimeZone(value: string): boolean {
    const trimmed = value.trim();
    if (trimmed === '') return true;
    try {
        new Intl.DateTimeFormat(undefined, { timeZone: trimmed });
        return true;
    } catch {
        return false;
    }
}
