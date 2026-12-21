import { queryOptions, useQuery } from '@tanstack/react-query';
import { apiRequest } from './client';

// Token 监控支持的统计维度：按分组或按渠道 Key。
export type TokenMonitorDimension = 'group' | 'key';

// 常用时间范围（天）。
export type TokenMonitorDays = 7 | 14 | 30;

export const DEFAULT_TOKEN_MONITOR_DAYS: TokenMonitorDays = 7;

// TokenMonitorSummary 是所选时间范围内的汇总指标。
export interface TokenMonitorSummary {
    total_tokens: number;
    input_tokens: number;
    output_tokens: number;
    cached_tokens: number;
    requests: number;
    success: number;
    failed: number;
    cost: number;
}

// TokenMonitorSeries 是单个分组或 Key 的区间汇总；Key 维度额外携带渠道与 Key 信息。
export interface TokenMonitorSeries extends TokenMonitorSummary {
    id: string;
    name: string;
    group_id: number;
    channel_id: number;
    key_id: number;
    channel_name: string;
    key_name: string;
}

// TokenMonitorDayValue 是某一天里单个系列的 Token 值。
export interface TokenMonitorDayValue {
    series_id: string;
    name: string;
    total_tokens: number;
}

// TokenMonitorDay 是补零后的单日数据，values 包含每个系列当天的值。
export interface TokenMonitorDay {
    date: string;
    total_tokens: number;
    input_tokens: number;
    output_tokens: number;
    cached_tokens: number;
    requests: number;
    cost: number;
    values: TokenMonitorDayValue[];
}

// TokenMonitorResponse 对应 GET /api/v1/monitor/tokens 的 data 字段。
export interface TokenMonitorResponse {
    dimension: TokenMonitorDimension;
    start_date: string;
    end_date: string;
    summary: TokenMonitorSummary;
    series: TokenMonitorSeries[];
    days: TokenMonitorDay[];
}

export interface TokenMonitorParams {
    dimension: TokenMonitorDimension;
    days?: number;
    startDate?: string;
    endDate?: string;
}

// tokenMonitorQueryOptions 统一页面查询与预加载使用的查询键、请求参数和刷新策略。
export function tokenMonitorQueryOptions({
    dimension,
    days = DEFAULT_TOKEN_MONITOR_DAYS,
    startDate,
    endDate,
}: TokenMonitorParams) {
    const search = new URLSearchParams({
        dimension,
        days: String(days),
    });
    if (startDate) search.set('start_date', startDate);
    if (endDate) search.set('end_date', endDate);

    return queryOptions({
        queryKey: ['monitor', 'tokens', dimension, days, startDate, endDate],
        queryFn: ({ signal }) => apiRequest<TokenMonitorResponse>(`/api/v1/monitor/tokens?${search.toString()}`, { signal }),
        staleTime: 30 * 1000,
        refetchOnMount: 'always',
        refetchOnWindowFocus: false,
    });
}

// useTokenMonitor 获取 Token 监控数据，支持按分组/Key 与时间范围切换。
export function useTokenMonitor({
    dimension,
    days = DEFAULT_TOKEN_MONITOR_DAYS,
    startDate,
    endDate,
}: TokenMonitorParams) {
    return useQuery(tokenMonitorQueryOptions({ dimension, days, startDate, endDate }));
}
