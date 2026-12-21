import type { TokenMonitorDay, TokenMonitorSeries } from '@/api/monitor';
import { formatMoney } from '@/lib/utils';

// 多系列折线图配色：高定亮感色板，在深色墨灰与浅色瓷白上均保持高对比度与通透感。
export const TOKEN_SERIES_COLORS = [
    '#34d399', // luminous emerald
    '#38bdf8', // electric sky
    '#a78bfa', // radiant violet
    '#fb7185', // coral rose
    '#fbbf24', // luminous amber
    '#22d3ee', // neon cyan
    '#f472b6', // orchid pink
    '#818cf8', // periwinkle indigo
] as const;

// 超出 Top N 后合并而成的「其他」系列使用中性灰，避免与真实系列混淆。
export const OTHER_SERIES_COLOR = '#94a3b8';
export const OTHER_SERIES_ID = '__other__';
export const MAX_PLOTTED_SERIES = 10;

export function getSeriesColor(index: number): string {
    const length = TOKEN_SERIES_COLORS.length;
    const normalized = ((index % length) + length) % length;
    return TOKEN_SERIES_COLORS[normalized];
}

export function toFiniteNumber(value: unknown): number {
    return typeof value === 'number' && Number.isFinite(value) ? value : 0;
}

// intlLocale 把 use-intl 的语言标签映射为数字/日期格式化使用的 BCP 47 区域。
export function intlLocale(locale: string): string {
    const normalized = locale.toLowerCase();
    if (normalized.startsWith('zh-hant') || normalized.startsWith('zh-tw') || normalized.startsWith('zh-hk')) return 'zh-TW';
    if (normalized.startsWith('zh')) return 'zh-CN';
    return 'en-US';
}

function isTraditionalChinese(locale: string): boolean {
    return intlLocale(locale) === 'zh-TW';
}

function isChinese(locale: string): boolean {
    return locale.toLowerCase().startsWith('zh');
}

type CompactUnit = { threshold: number; suffix: string };

function compactUnits(locale: string): CompactUnit[] {
    if (isTraditionalChinese(locale)) {
        return [
            { threshold: 1e8, suffix: '億' },
            { threshold: 1e4, suffix: '萬' },
        ];
    }
    if (isChinese(locale)) {
        return [
            { threshold: 1e8, suffix: '亿' },
            { threshold: 1e4, suffix: '万' },
        ];
    }
    return [
        { threshold: 1e9, suffix: 'B' },
        { threshold: 1e6, suffix: 'M' },
        { threshold: 1e3, suffix: 'K' },
    ];
}

export type CompactNumber = {
    value: string;
    unit: string;
    text: string;
};

// formatCompactNumber 按语言把数字压缩成 亿/万（繁中：億/萬）或 B/M/K，并去掉多余的尾随 0。
export function formatCompactNumber(input: number | null | undefined, locale: string, maxDecimals = 2): CompactNumber {
    const value = toFiniteNumber(input);
    const sign = value < 0 ? '-' : '';
    const abs = Math.abs(value);
    const numberLocale = intlLocale(locale);

    const units = compactUnits(locale);
    for (let index = 0; index < units.length; index += 1) {
        const unit = units[index];
        if (abs < unit.threshold) continue;

        const scaled = abs / unit.threshold;
        const rounded = Number(scaled.toFixed(maxDecimals));
        // 四舍五入后可能刚好进位到更大的单位，例如 9999.9999 万应显示为 1 亿。
        if (index > 0) {
            const largerUnit = units[index - 1];
            const promoteAt = largerUnit.threshold / unit.threshold;
            if (rounded >= promoteAt) {
                const promotedRounded = Number((abs / largerUnit.threshold).toFixed(maxDecimals));
                const promotedText = new Intl.NumberFormat(numberLocale, {
                    maximumFractionDigits: maxDecimals,
                    useGrouping: false,
                }).format(promotedRounded);
                return {
                    value: `${sign}${promotedText}`,
                    unit: largerUnit.suffix,
                    text: `${sign}${promotedText}${largerUnit.suffix}`,
                };
            }
        }

        const valueText = new Intl.NumberFormat(numberLocale, {
            maximumFractionDigits: maxDecimals,
            useGrouping: false,
        }).format(rounded);
        return {
            value: `${sign}${valueText}`,
            unit: unit.suffix,
            text: `${sign}${valueText}${unit.suffix}`,
        };
    }

    const rawText = new Intl.NumberFormat(numberLocale, { maximumFractionDigits: maxDecimals }).format(Math.round(abs));
    return {
        value: `${sign}${rawText}`,
        unit: '',
        text: `${sign}${rawText}`,
    };
}

// formatInteger 输出带千分位的完整整数，用于 title 提示和总数展示。
export function formatInteger(input: number | null | undefined, locale: string): string {
    const value = toFiniteNumber(input);
    return new Intl.NumberFormat(intlLocale(locale)).format(Math.round(value));
}

function trimFixed(value: number, decimals: number): string {
    return value.toFixed(decimals).replace(/\.?0+$/, '');
}

// formatCost 复用全局 formatMoney 的 $ / K / M / B 规则，并保留极小的非零费用。
export function formatCost(input: number | null | undefined): string {
    const value = toFiniteNumber(input);
    const sign = value < 0 ? '-' : '';
    const abs = Math.abs(value);
    if (abs === 0) return '$0.00';
    if (abs < 0.01) return `${sign}$${trimFixed(Math.max(abs, 0.0001), 4)}`;

    const { value: formattedValue, unit } = formatMoney(abs).formatted;
    return unit === '$' ? `${sign}$${formattedValue}` : `${sign}$${formattedValue}${unit.replace(/\$$/, '')}`;
}

// formatFullCost 输出完整费用，用于 title 提示。
export function formatFullCost(input: number | null | undefined): string {
    const value = toFiniteNumber(input);
    const sign = value < 0 ? '-' : '';
    const abs = Math.abs(value);
    const formatted = new Intl.NumberFormat('en-US', {
        minimumFractionDigits: 2,
        maximumFractionDigits: 4,
    }).format(abs);
    return `${sign}$${formatted}`;
}

// formatPercentValue 输出去掉多余尾随 0 的百分比。
export function formatPercentValue(value: number, maxDecimals = 1): string {
    const rounded = Number(toFiniteNumber(value).toFixed(maxDecimals));
    return `${new Intl.NumberFormat('en-US', { maximumFractionDigits: maxDecimals }).format(rounded)}%`;
}

export function formatSharePercent(part: number, total: number, maxDecimals = 1): string | null {
    const whole = toFiniteNumber(total);
    if (whole <= 0) return null;
    return formatPercentValue((toFiniteNumber(part) / whole) * 100, maxDecimals);
}

// formatSuccessRate 在无请求时返回 null，由调用方展示占位符。
export function formatSuccessRate(success: number, requests: number, maxDecimals = 2): string | null {
    const total = toFiniteNumber(requests);
    if (total <= 0) return null;
    return formatPercentValue((toFiniteNumber(success) / total) * 100, maxDecimals);
}

export type MonitorDateParts = { year: number; month: number; day: number };

// parseMonitorDate 解析后端 YYYYMMDD（兼容 YYYY-MM-DD）日期，非法日期返回 null。
export function parseMonitorDate(value: string | null | undefined): MonitorDateParts | null {
    if (!value) return null;
    const digits = value.trim().replace(/-/g, '');
    if (!/^\d{8}$/.test(digits)) return null;

    const year = Number(digits.slice(0, 4));
    const month = Number(digits.slice(4, 6));
    const day = Number(digits.slice(6, 8));
    if (month < 1 || month > 12 || day < 1 || day > 31) return null;

    const probe = new Date(Date.UTC(year, month - 1, day));
    if (probe.getUTCFullYear() !== year || probe.getUTCMonth() !== month - 1 || probe.getUTCDate() !== day) return null;
    return { year, month, day };
}

function toUtcDate(parts: MonitorDateParts): Date {
    return new Date(Date.UTC(parts.year, parts.month - 1, parts.day));
}

// formatMonitorDate 把 YYYYMMDD 转成界面日期：中文为「12月14日」，英文为「Dec 14」。
export function formatMonitorDate(value: string, locale: string): string {
    const parts = parseMonitorDate(value);
    if (!parts) return value;
    if (isChinese(locale)) return `${parts.month}月${parts.day}日`;
    return new Intl.DateTimeFormat(intlLocale(locale), {
        month: 'short',
        day: 'numeric',
        timeZone: 'UTC',
    }).format(toUtcDate(parts));
}

function formatFullMonitorDate(parts: MonitorDateParts, locale: string): string {
    if (isChinese(locale)) return `${parts.year}年${parts.month}月${parts.day}日`;
    return new Intl.DateTimeFormat(intlLocale(locale), {
        year: 'numeric',
        month: 'short',
        day: 'numeric',
        timeZone: 'UTC',
    }).format(toUtcDate(parts));
}

function formatMonthDay(parts: MonitorDateParts, locale: string): string {
    if (isChinese(locale)) return `${parts.month}月${parts.day}日`;
    return new Intl.DateTimeFormat(intlLocale(locale), {
        month: 'short',
        day: 'numeric',
        timeZone: 'UTC',
    }).format(toUtcDate(parts));
}

// formatDateRange 输出所选区间的可读日期范围，跨年时两边都带年份。
export function formatDateRange(start: string | null | undefined, end: string | null | undefined, locale: string): string {
    const startParts = parseMonitorDate(start);
    const endParts = parseMonitorDate(end);
    if (!startParts && !endParts) return '';
    if (!startParts || !endParts) return [start, end].filter(Boolean).join(' - ');

    const sameDay = startParts.year === endParts.year && startParts.month === endParts.month && startParts.day === endParts.day;
    if (sameDay) return formatFullMonitorDate(startParts, locale);

    if (startParts.year === endParts.year) {
        if (isChinese(locale)) {
            return `${startParts.year}年${startParts.month}月${startParts.day}日 - ${endParts.month}月${endParts.day}日`;
        }
        return `${formatMonthDay(startParts, locale)} – ${formatFullMonitorDate(endParts, locale)}`;
    }

    const separator = isChinese(locale) ? ' - ' : ' – ';
    return `${formatFullMonitorDate(startParts, locale)}${separator}${formatFullMonitorDate(endParts, locale)}`;
}

// formatMonitorClock 输出刷新时间（时:分:秒）。
export function formatMonitorClock(timestamp: number, locale: string): string {
    if (!Number.isFinite(timestamp) || timestamp <= 0) return '';
    return new Intl.DateTimeFormat(intlLocale(locale), {
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
    }).format(new Date(timestamp));
}

// sortSeriesByTokens 保持与后端一致的 total_tokens 降序；后端已排序时仍做一次稳定排序以防缓存或聚合改变顺序。
export function sortSeriesByTokens(series: TokenMonitorSeries[]): TokenMonitorSeries[] {
    return [...series].sort((a, b) => toFiniteNumber(b.total_tokens) - toFiniteNumber(a.total_tokens));
}

export type PlottedSeries = {
    id: string;
    key: string;
    name: string;
    color: string;
    totalTokens: number;
    isOther: boolean;
    mergedCount: number;
};

export type ChartRow = {
    date: string;
    label: string;
    [dataKey: string]: string | number;
};

export type TokenChartModel = {
    plotted: PlottedSeries[];
    rows: ChartRow[];
    mergedCount: number;
    hasData: boolean;
};

// buildTokenChartModel 把后端按天 + 按系列的数据整理为 Recharts 行数据：
// 只绘制 total_tokens 最高的 10 个系列，其余合并为「其他」；所有天仍保留完整纵轴。
export function buildTokenChartModel(
    series: TokenMonitorSeries[],
    days: TokenMonitorDay[],
    locale: string,
    otherLabel: string
): TokenChartModel {
    const sorted = sortSeriesByTokens(series);
    const top = sorted.slice(0, MAX_PLOTTED_SERIES);
    const rest = sorted.slice(MAX_PLOTTED_SERIES);
    const topIds = new Set(top.map((item) => item.id));

    const plotted: PlottedSeries[] = top.map((item, index) => ({
        id: item.id,
        key: `s${index}`,
        name: item.name,
        color: getSeriesColor(index),
        totalTokens: toFiniteNumber(item.total_tokens),
        isOther: false,
        mergedCount: 1,
    }));

    if (rest.length > 0) {
        plotted.push({
            id: OTHER_SERIES_ID,
            key: `s${top.length}`,
            name: otherLabel,
            color: OTHER_SERIES_COLOR,
            totalTokens: rest.reduce((sum, item) => sum + toFiniteNumber(item.total_tokens), 0),
            isOther: true,
            mergedCount: rest.length,
        });
    }

    const rows: ChartRow[] = days.map((day) => {
        const values = Array.isArray(day.values) ? day.values : [];
        const byId = new Map<string, number>();
        for (const value of values) byId.set(value.series_id, toFiniteNumber(value.total_tokens));

        const row: ChartRow = {
            date: day.date,
            label: formatMonitorDate(day.date, locale),
        };

        top.forEach((item, index) => {
            // 约定 values 包含每个系列；若后端返回空 values 且只有一个系列，则退回使用当日 total_tokens。
            const fallback = values.length === 0 && series.length === 1 ? toFiniteNumber(day.total_tokens) : 0;
            row[`s${index}`] = byId.get(item.id) ?? fallback;
        });

        if (rest.length > 0) {
            let otherTotal = 0;
            for (const value of values) {
                if (!topIds.has(value.series_id)) otherTotal += toFiniteNumber(value.total_tokens);
            }
            row[`s${top.length}`] = otherTotal;
        }

        return row;
    });

    const hasData = plotted.length > 0 && rows.some((row) => plotted.some((item) => toFiniteNumber(row[item.key]) > 0));

    return {
        plotted,
        rows,
        mergedCount: rest.length,
        hasData,
    };
}
