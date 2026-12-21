import { queryOptions, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiRequest } from './client';

// Token 监控支持的统计维度：按分组或按渠道 Key。
export type TokenMonitorDimension = 'group' | 'key';

// 常用时间范围（天）。
export type TokenMonitorDays = 7 | 14 | 30;
export type StatusMonitorDays = 1 | 7 | 15 | 30;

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

// ChannelStatusTarget 表示监控页固定追踪的一组「渠道 + 模型」目标。
export interface ChannelStatusTarget {
    channel_id: number;
    model_name: string;
    label?: string;
}

// ChannelStatusRecentRecord 是状态条上的单次请求明细(PAST -> NOW)。
export interface ChannelStatusRecentRecord {
    id: number;
    started_at: string;
    status: 'success' | 'failed' | 'canceled' | string;
    latency_ms: number;
    ttft_ms: number;
    tps: number;
    tokens: number;
    protocol: number;
    client_ip?: string;
    client_type?: string;
    error?: string;
}

export type ChannelHealthState = 'operational' | 'degraded' | 'outage' | 'nodata';
export type ChannelStatusDiscoveryMode = 'auto' | 'manual';

// ChannelModelStatusCard 描述单个「渠道 + 模型」在时间窗内的完整健康度、速度与错误率统计。
export interface ChannelModelStatusCard {
    channel_id: number;
    channel_name: string;
    channel_enabled: boolean;
    model_name: string;
    label?: string;
    protocols: number;
    pinned: boolean;
    health: ChannelHealthState;
    requests: number;
    success: number;
    failed: number;
    canceled: number;
    availability: number;
    error_rate: number;
    avg_latency_ms: number;
    p50_latency_ms: number;
    p95_latency_ms: number;
    avg_ttft_ms: number;
    p95_ttft_ms: number;
    avg_tps: number;
    total_tokens: number;
    input_tokens: number;
    output_tokens: number;
    cached_tokens: number;
    cost: number;
    last_status?: string;
    last_error?: string;
    last_request_at: number;
    recent: ChannelStatusRecentRecord[];
}

export interface ChannelStatusMonitorResponse {
    days: number;
    mode: 'pinned' | 'auto';
    discovery_mode?: ChannelStatusDiscoveryMode;
    overall_status: ChannelHealthState;
    generated_at: number;
    targets: ChannelStatusTarget[];
    items: ChannelModelStatusCard[];
}

export interface ClientAnalyticsSummary {
    total_requests: number;
    success: number;
    failed: number;
    canceled: number;
    error_rate: number;
    unique_ips: number;
    unique_client_types: number;
    total_tokens: number;
    input_tokens: number;
    output_tokens: number;
    cached_tokens: number;
    cost: number;
    avg_latency_ms: number;
}

export interface ClientTypeStat {
    client_type: string;
    requests: number;
    success: number;
    failed: number;
    canceled: number;
    error_rate: number;
    share: number;
    unique_ips: number;
    avg_latency_ms: number;
    avg_ttft_ms: number;
    avg_tps: number;
    total_tokens: number;
    input_tokens: number;
    output_tokens: number;
    cost: number;
    top_model: string;
    last_seen_at: number;
}

export interface ClientIPStat {
    client_ip: string;
    requests: number;
    success: number;
    failed: number;
    canceled: number;
    error_rate: number;
    share: number;
    avg_latency_ms: number;
    total_tokens: number;
    input_tokens: number;
    output_tokens: number;
    cost: number;
    top_client_type: string;
    client_types: string[];
    top_model: string;
    top_api_key: string;
    last_seen_at: number;
}

export interface ClientAnalyticsResponse {
    days: number;
    start_at: number;
    end_at: number;
    summary: ClientAnalyticsSummary;
    by_client_type: ClientTypeStat[];
    by_client_ip: ClientIPStat[];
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

// useChannelStatusMonitor 获取指定(或自动发现)渠道+模型的速度、延迟、错误率与近 60 次状态条。
export function useChannelStatusMonitor(days: StatusMonitorDays = 7, autoRefresh = true) {
    return useQuery({
        queryKey: ['monitor', 'channel-status', days],
        queryFn: ({ signal }) =>
            apiRequest<ChannelStatusMonitorResponse>(`/api/v1/monitor/channel-status?days=${days}&limit=60`, { signal }),
        staleTime: 10 * 1000,
        refetchInterval: autoRefresh ? 30 * 1000 : false,
        refetchOnMount: 'always',
        refetchOnWindowFocus: false,
    });
}

// useSaveChannelStatusTargets 保存监控页固定追踪的渠道+模型列表。
export function useSaveChannelStatusTargets() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (targets: ChannelStatusTarget[]) =>
            apiRequest<{ targets: ChannelStatusTarget[] }>('/api/v1/monitor/channel-status/targets', {
                method: 'PUT',
                body: { targets },
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['monitor', 'channel-status'] });
        },
    });
}

// useSaveChannelStatusMode 切换渠道监控的自动/手动模式。
export function useSaveChannelStatusMode() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (mode: ChannelStatusDiscoveryMode) =>
            apiRequest<{ discovery_mode: ChannelStatusDiscoveryMode }>('/api/v1/monitor/channel-status/mode', {
                method: 'PUT',
                body: { mode },
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['monitor', 'channel-status'] });
        },
    });
}

// useDeleteChannelStatusItem 删除单个渠道模型监控项（固定项移除，自动项隐藏直至新调用再次触发）。
export function useDeleteChannelStatusItem() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: { channel_id: number; model_name: string }) =>
            apiRequest<{ targets: ChannelStatusTarget[] }>('/api/v1/monitor/channel-status/delete', {
                method: 'POST',
                body: payload,
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['monitor', 'channel-status'] });
        },
    });
}

// useClientAnalyticsMonitor 获取调用 IP 与客户端类型的聚合统计。
export function useClientAnalyticsMonitor(days: StatusMonitorDays = 7) {
    return useQuery({
        queryKey: ['monitor', 'clients', days],
        queryFn: ({ signal }) =>
            apiRequest<ClientAnalyticsResponse>(`/api/v1/monitor/clients?days=${days}`, { signal }),
        staleTime: 20 * 1000,
        refetchInterval: 30 * 1000,
        refetchOnMount: 'always',
        refetchOnWindowFocus: false,
    });
}
