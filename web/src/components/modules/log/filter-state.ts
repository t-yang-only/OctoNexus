import { useEffect, useState } from 'react';
import { parseChannelIds, type LogQuery } from '@/api/log';

// 时间范围的预设; 自定义时用起止日期。
export type LogRange = '1h' | '24h' | '7d' | '30d' | 'all' | 'custom';

// LogFilterState 是筛选栏的完整状态, 与请求参数分开: 自定义日期要换算成时间戳后才能发请求。
export interface LogFilterState {
    range: LogRange;
    startDate: string;
    endDate: string;
    status: string;
    model: string;
    apiKeyID: string;
    keyword: string;
    channelIds: number[];
}

// DEFAULT_LOG_FILTER 默认查看最近 24 小时, 与日志页打开时的关注点一致。
export const DEFAULT_LOG_FILTER: LogFilterState = {
    range: '24h',
    startDate: '',
    endDate: '',
    status: 'all',
    model: 'all',
    apiKeyID: 'all',
    keyword: '',
    channelIds: [],
};

// RANGE_KEYS 是时间范围按钮的展示顺序。
export const RANGE_KEYS: LogRange[] = ['1h', '24h', '7d', '30d', 'all', 'custom'];

const RANGE_HOURS: Record<Exclude<LogRange, 'all' | 'custom'>, number> = {
    '1h': 1,
    '24h': 24,
    '7d': 24 * 7,
    '30d': 24 * 30,
};

// 结束日期包含当天全天。
const END_OF_DAY = '23:59:59';

// toLogQuery 把筛选状态换算成后端查询参数; 页码与页大小由调用方补充。
export function toLogQuery(filter: LogFilterState): Omit<LogQuery, 'page' | 'page_size'> {
    const now = Date.now();
    let startAt: number | undefined;
    let endAt: number | undefined;

    if (filter.range === 'custom') {
        if (filter.startDate) {
            const start = new Date(`${filter.startDate}T00:00:00`);
            if (!Number.isNaN(start.getTime())) startAt = Math.floor(start.getTime() / 1000);
        }
        if (filter.endDate) {
            const end = new Date(`${filter.endDate}T${END_OF_DAY}`);
            if (!Number.isNaN(end.getTime())) endAt = Math.floor(end.getTime() / 1000);
        }
    } else if (filter.range === '7d' || filter.range === '30d') {
        // 按自然日对齐: 近 7/30 天从第 N-1 天的零点算起, 使按天柱状图正好有 N 根柱子。
        const days = filter.range === '7d' ? 7 : 30;
        const start = new Date();
        start.setHours(0, 0, 0, 0);
        start.setDate(start.getDate() - (days - 1));
        startAt = Math.floor(start.getTime() / 1000);
    } else if (filter.range !== 'all') {
        startAt = Math.floor((now - RANGE_HOURS[filter.range] * 3600_000) / 1000);
    }

    return {
        start_at: startAt,
        end_at: endAt,
        status: filter.status === 'all' ? undefined : filter.status,
        model: filter.model === 'all' ? undefined : filter.model,
        api_key_id: filter.apiKeyID === 'all' ? undefined : Number(filter.apiKeyID),
        keyword: filter.keyword.trim() || undefined,
        channel_ids: filter.channelIds.length > 0 ? filter.channelIds : undefined,
    };
}

// isLogFilterActive 判断当前是否施加了默认范围以外的筛选条件。
export function isLogFilterActive(filter: LogFilterState): boolean {
    return (
        filter.range !== DEFAULT_LOG_FILTER.range ||
        filter.status !== 'all' ||
        filter.model !== 'all' ||
        filter.apiKeyID !== 'all' ||
        filter.keyword.trim() !== '' ||
        filter.channelIds.length > 0 ||
        (filter.range === 'custom' && (filter.startDate !== '' || filter.endDate !== ''))
    );
}

// createDefaultLogFilter 返回一份全新的默认筛选状态(数组字段不共享引用)。
export function createDefaultLogFilter(): LogFilterState {
    return { ...DEFAULT_LOG_FILTER, channelIds: [] };
}

const URL_KEYS = {
    range: 'log_range',
    start: 'log_start',
    end: 'log_end',
    status: 'log_status',
    model: 'log_model',
    apiKey: 'log_api_key',
    keyword: 'log_keyword',
    channels: 'log_channels',
} as const;

const VALID_RANGES = new Set<LogRange>(RANGE_KEYS);
const VALID_STATUSES = new Set(['all', 'success', 'failed', 'canceled']);

// readLogFilterFromSearch 从 URL 查询串恢复筛选状态, 忽略非法值并回退到默认值。
export function readLogFilterFromSearch(search: string): LogFilterState {
    const fallback = createDefaultLogFilter();
    if (!search) return fallback;
    const params = new URLSearchParams(search);
    const rawRange = params.get(URL_KEYS.range) as LogRange | null;
    const range = rawRange && VALID_RANGES.has(rawRange) ? rawRange : fallback.range;
    const rawStatus = params.get(URL_KEYS.status) ?? 'all';
    const status = VALID_STATUSES.has(rawStatus) ? rawStatus : 'all';
    const rawApiKey = params.get(URL_KEYS.apiKey);
    const apiKeyID = rawApiKey && /^\d+$/.test(rawApiKey) ? rawApiKey : 'all';
    const datePattern = /^\d{4}-\d{2}-\d{2}$/;
    const startDate = params.get(URL_KEYS.start) ?? '';
    const endDate = params.get(URL_KEYS.end) ?? '';
    return {
        range,
        startDate: datePattern.test(startDate) ? startDate : '',
        endDate: datePattern.test(endDate) ? endDate : '',
        status,
        model: params.get(URL_KEYS.model) || 'all',
        apiKeyID,
        keyword: params.get(URL_KEYS.keyword) ?? '',
        channelIds: parseChannelIds(params.get(URL_KEYS.channels)),
    };
}

// writeLogFilterToSearch 把筛选状态写入 URLSearchParams, 保留其余参数并移除默认值。
export function writeLogFilterToSearch(params: URLSearchParams, filter: LogFilterState): void {
    const setOrDelete = (key: string, value: string, isDefault: boolean) => {
        if (isDefault || !value) params.delete(key);
        else params.set(key, value);
    };
    setOrDelete(URL_KEYS.range, filter.range, filter.range === DEFAULT_LOG_FILTER.range);
    setOrDelete(URL_KEYS.start, filter.startDate, false);
    setOrDelete(URL_KEYS.end, filter.endDate, false);
    setOrDelete(URL_KEYS.status, filter.status, filter.status === 'all');
    setOrDelete(URL_KEYS.model, filter.model, filter.model === 'all');
    setOrDelete(URL_KEYS.apiKey, filter.apiKeyID, filter.apiKeyID === 'all');
    setOrDelete(URL_KEYS.keyword, filter.keyword, false);
    setOrDelete(URL_KEYS.channels, filter.channelIds.join(','), filter.channelIds.length === 0);
}

// useLogFilterState 把筛选状态与地址栏查询参数双向同步, 刷新或分享链接时保留筛选条件。
export function useLogFilterState() {
    const [filter, setFilter] = useState<LogFilterState>(() =>
        readLogFilterFromSearch(typeof window === 'undefined' ? '' : window.location.search)
    );

    useEffect(() => {
        if (typeof window === 'undefined') return;
        const url = new URL(window.location.href);
        writeLogFilterToSearch(url.searchParams, filter);
        const next = `${url.pathname}${url.search}${url.hash}`;
        const current = `${window.location.pathname}${window.location.search}${window.location.hash}`;
        if (next !== current) {
            window.history.replaceState(window.history.state, '', next);
        }
    }, [filter]);

    return [filter, setFilter] as const;
}
