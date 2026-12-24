import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useMemo, useState } from 'react';
import { ApiError, apiRequest, apiUnauthorizedEvent } from './client';

// RequestState 表示 Relay 请求的状态: running/committed 为进行中, success/failed/canceled 为终态。
export type RequestState = 'running' | 'committed' | 'success' | 'failed' | 'canceled';

// isPendingStatus 判断请求是否仍在进程内(未落库终态)。
export function isPendingStatus(status: RequestState): boolean {
    return status === 'running' || status === 'committed';
}

// RelayUsage 保存请求结束后确认的统一 Token 用量。
export interface RelayUsage {
    prompt_tokens: number;
    completion_tokens: number;
    total_tokens?: number;
    prompt_tokens_details: {
        cached_tokens: number;
        write_cached_tokens?: number;
    } | null;
}

// RelayLogOverview 是请求状态流发送的完整进程内请求状态(SSE event: log)。
export interface RelayLogOverview {
    id: number; // 进程内请求 ID。
    status: RequestState;
    started_at: string;
    duration: number; // 纳秒。
    first_token_duration: number; // 纳秒。
    stream_duration: number; // 纳秒。
    response_duration: number; // 纳秒。
    model: string;
    reasoning_effort: string; // 生效的上游思考等级(含渠道 ParamOverride)。
    client_reasoning_effort?: string; // 客户端原始思考等级。
    protocol: number;
    group_id: number;
    api_key_name: string;
    usage: RelayUsage;
    cost: number;
    output_chars: number;
    round: number;
    round_started_at: string;
    target_channel_key: string;
    target_model: string;
    target_protocol: number;
    channel_id?: number;
    channel_name?: string;
    key_name?: string;
    client_ip?: string;
    client_type?: string;
    user_agent?: string;
    sending: boolean;
    error?: string;
    // received_at 是前端收到该快照的本地时间(毫秒), 供实时耗时展示使用。
    received_at?: number;
}

// RequestLogRecord 是持久化日志的一行, 与后端 model.RequestLog 对齐。
export interface RequestLogRecord {
    id: number; // 数据库主键。
    request_id: number; // 进程内请求 ID。
    status: RequestState;
    started_at: string;
    duration: number;
    first_token_duration: number;
    stream_duration: number;
    response_duration: number;
    model: string;
    reasoning_effort: string;
    client_reasoning_effort: string;
    protocol: number;
    group_id: number;
    api_key_id: number;
    api_key_name: string;
    prompt_tokens: number;
    completion_tokens: number;
    cached_tokens: number;
    write_cached_tokens: number;
    cost: number;
    output_chars: number;
    round: number;
    channel_id: number;
    channel_name: string;
    key_name: string;
    target_channel_key: string;
    target_model: string;
    target_protocol: number;
    client_ip?: string;
    client_type?: string;
    user_agent?: string;
    error: string;
}

// RequestLogDetail 是单条日志的完整内容, 额外带上请求体、响应体与实际出站/上游原始记录。
// 新增字段仅详情接口返回, 旧记录或未捕获时可能缺省或为空串。
export interface RequestLogDetail extends RequestLogRecord {
    request_body: string;
    response_body: string;
    effective_request_body?: string;
    effective_request_headers?: string;
    effective_request_url?: string;
    upstream_response_body?: string;
}

// LogEntry 是日志卡片消费的统一形状: 进程内实时记录与持久化记录归一为同一套字段。
// id 是列表内唯一标识: 持久化记录取数据库主键(正数), 实时记录取进程内请求 ID 的负数,
// 避免进程重启后 request_id 从 1 重新计数时与旧数据库主键冲突。
export interface LogEntry {
    id: number;
    request_id: number;
    log_id: number; // 持久化日志主键, 实时记录为 0。
    persisted: boolean;
    status: RequestState;
    started_at: string;
    duration: number; // 纳秒。
    first_token_duration: number;
    stream_duration: number;
    response_duration: number;
    model: string;
    reasoning_effort: string;
    client_reasoning_effort: string;
    protocol: number;
    group_id: number;
    api_key_id: number;
    api_key_name: string;
    usage: RelayUsage;
    cost: number;
    output_chars: number;
    round: number;
    round_started_at: string;
    channel_id: number;
    channel_name: string;
    key_name: string;
    target_channel_key: string;
    target_model: string;
    target_protocol: number;
    client_ip: string;
    client_type: string;
    user_agent: string;
    sending: boolean;
    error: string;
    received_at?: number;
}

// LogQuery 是列表与汇总共用的筛选条件, 空字段表示不限制。
export interface LogQuery {
    start_at?: number;
    end_at?: number;
    status?: string;
    model?: string;
    channel?: string;
    channel_ids?: number[];
    api_key_id?: number;
    keyword?: string;
    page?: number;
    page_size?: number;
}

// LogListResult 是日志列表的一页。
export interface LogListResult {
    items: RequestLogRecord[];
    total: number;
    page: number;
    page_size: number;
}

// LogBucket 是按模型或渠道聚合的一组调用数据。
export interface LogBucket {
    name: string;
    requests: number;
    success: number;
    failed: number;
    input: number;
    cached: number;
    output: number;
    cost: number;
    wait_time: number;
}

// LogDayPoint 是按天聚合的一个点。
export interface LogDayPoint {
    date: string; // YYYYMMDD
    requests: number;
    success: number;
    failed: number;
    input: number;
    output: number;
    cost: number;
    wait_time: number;
}

// LogSummary 是筛选条件下的调用数据汇总。
export interface LogSummary {
    requests: number;
    success: number;
    failed: number;
    canceled: number;
    input_token: number;
    cached_token: number;
    output_token: number;
    cost: number;
    wait_time: number;
    avg_wait_time: number;
    first_token_time: number;
    channel_count: number;
    model_count: number;
    first_started_at: number;
    last_started_at: number;
    by_model: LogBucket[];
    by_channel: LogBucket[];
    by_day: LogDayPoint[];
}

// LogStats 描述持久化日志的存量情况(供设置页展示与清理前确认)。
export interface LogStats {
    total: number;
    oldest_at: number;
    newest_at: number;
    retention: number;
}

// LogSiteActionTarget 是单次尝试对应的站点可操作目标(可选站点后端能力)。
export interface LogSiteActionTarget {
    site_id: number;
    site_name: string;
    account_id: number;
    account_name?: string;
    group_key: string;
    group_name?: string;
    model_name: string;
    model_disabled?: boolean;
    can_disable_model?: boolean;
    channel_id?: number;
    channel_name?: string;
}

// LogSiteActionTargets 是某条日志/渠道关联的站点操作元数据。
export interface LogSiteActionTargets {
    attempt_targets?: Array<LogSiteActionTarget | null> | null;
    legacy_error_target?: LogSiteActionTarget | null;
}

// SiteActionTargetsMap 把渠道 ID 映射到站点操作元数据。
export type SiteActionTargetsMap = Record<number, LogSiteActionTargets>;

// normalizeUsage 补齐实时状态流里可能缺失的用量字段。
export function normalizeUsage(usage?: Partial<RelayUsage> | null): RelayUsage {
    const promptTokens = Number(usage?.prompt_tokens) || 0;
    const completionTokens = Number(usage?.completion_tokens) || 0;
    const details = usage?.prompt_tokens_details;
    return {
        prompt_tokens: promptTokens,
        completion_tokens: completionTokens,
        total_tokens: Number(usage?.total_tokens) || promptTokens + completionTokens,
        prompt_tokens_details: details
            ? {
                cached_tokens: Number(details.cached_tokens) || 0,
                write_cached_tokens: Number(details.write_cached_tokens) || 0,
            }
            : null,
    };
}

// logEntryFromRecord 把持久化记录转换成卡片可直接渲染的统一形状。
export function logEntryFromRecord(record: RequestLogRecord): LogEntry {
    const promptTokens = Number(record.prompt_tokens) || 0;
    const completionTokens = Number(record.completion_tokens) || 0;
    return {
        id: record.id,
        request_id: record.request_id,
        log_id: record.id,
        persisted: true,
        status: record.status,
        started_at: record.started_at,
        duration: Number(record.duration) || 0,
        first_token_duration: Number(record.first_token_duration) || 0,
        stream_duration: Number(record.stream_duration) || 0,
        response_duration: Number(record.response_duration) || 0,
        model: record.model ?? '',
        reasoning_effort: record.reasoning_effort ?? '',
        client_reasoning_effort: record.client_reasoning_effort ?? '',
        protocol: Number(record.protocol) || 0,
        group_id: Number(record.group_id) || 0,
        api_key_id: Number(record.api_key_id) || 0,
        api_key_name: record.api_key_name ?? '',
        usage: {
            prompt_tokens: promptTokens,
            completion_tokens: completionTokens,
            total_tokens: promptTokens + completionTokens,
            prompt_tokens_details: {
                cached_tokens: Number(record.cached_tokens) || 0,
                write_cached_tokens: Number(record.write_cached_tokens) || 0,
            },
        },
        cost: Number(record.cost) || 0,
        output_chars: Number(record.output_chars) || 0,
        round: Number(record.round) || 0,
        round_started_at: record.started_at,
        channel_id: Number(record.channel_id) || 0,
        channel_name: record.channel_name ?? '',
        key_name: record.key_name ?? '',
        target_channel_key: record.target_channel_key ?? '',
        target_model: record.target_model ?? '',
        target_protocol: Number(record.target_protocol) || 0,
        client_ip: record.client_ip ?? '',
        client_type: record.client_type ?? '',
        user_agent: record.user_agent ?? '',
        sending: false,
        error: record.error ?? '',
    };
}

// logEntryFromLive 把状态流快照转换成统一形状; 未显示的字段补空值。
export function logEntryFromLive(state: RelayLogOverview): LogEntry {
    return {
        id: -state.id,
        request_id: state.id,
        log_id: 0,
        persisted: false,
        status: state.status,
        started_at: state.started_at,
        duration: Number(state.duration) || 0,
        first_token_duration: Number(state.first_token_duration) || 0,
        stream_duration: Number(state.stream_duration) || 0,
        response_duration: Number(state.response_duration) || 0,
        model: state.model ?? '',
        reasoning_effort: state.reasoning_effort ?? '',
        client_reasoning_effort: state.client_reasoning_effort ?? '',
        protocol: Number(state.protocol) || 0,
        group_id: Number(state.group_id) || 0,
        api_key_id: 0,
        api_key_name: state.api_key_name ?? '',
        usage: normalizeUsage(state.usage),
        cost: Number(state.cost) || 0,
        output_chars: Number(state.output_chars) || 0,
        round: Number(state.round) || 0,
        round_started_at: state.round_started_at ?? state.started_at,
        channel_id: Number(state.channel_id) || 0,
        channel_name: state.channel_name ?? '',
        key_name: state.key_name ?? '',
        target_channel_key: state.target_channel_key ?? '',
        target_model: state.target_model ?? '',
        target_protocol: Number(state.target_protocol) || 0,
        client_ip: state.client_ip ?? '',
        client_type: state.client_type ?? '',
        user_agent: state.user_agent ?? '',
        sending: !!state.sending,
        error: state.error ?? '',
        received_at: state.received_at,
    };
}

// parseChannelIds 解析逗号分隔的渠道 ID 多选字符串, 过滤非法与非正数。
export function parseChannelIds(raw: string | null | undefined): number[] {
    if (!raw) return [];
    const seen = new Set<number>();
    const ids: number[] = [];
    for (const part of raw.split(',')) {
        const id = Number(part.trim());
        if (!Number.isInteger(id) || id <= 0 || seen.has(id)) continue;
        seen.add(id);
        ids.push(id);
    }
    return ids;
}

// logQueryString 把筛选条件序列化为查询串, 空值不参与请求; channel_ids 用逗号拼接。
export function logQueryString(query: LogQuery): string {
    const params = new URLSearchParams();
    const setText = (key: string, value: string | undefined) => {
        const text = value?.trim();
        if (text) params.set(key, text);
    };
    if (query.start_at && query.start_at > 0) params.set('start_at', String(query.start_at));
    if (query.end_at && query.end_at > 0) params.set('end_at', String(query.end_at));
    setText('status', query.status);
    setText('model', query.model);
    setText('channel', query.channel);
    const channelIds = Array.from(new Set((query.channel_ids ?? []).filter((id) => Number.isInteger(id) && id > 0)))
        .sort((a, b) => a - b);
    if (channelIds.length > 0) params.set('channel_ids', channelIds.join(','));
    if (query.api_key_id && query.api_key_id > 0) params.set('api_key_id', String(query.api_key_id));
    setText('keyword', query.keyword);
    if (query.page && query.page > 0) params.set('page', String(query.page));
    if (query.page_size && query.page_size > 0) params.set('page_size', String(query.page_size));
    return params.toString();
}

// stripPaging 剔除只影响列表的页码参数, 供汇总与列表共用筛选条件。
function stripPaging(query: LogQuery): Omit<LogQuery, 'page' | 'page_size'> {
    const { page: _page, page_size: _pageSize, ...filters } = query;
    void _page;
    void _pageSize;
    return filters;
}

// logKeys 统一日志相关的查询键, 便于失效与缓存定位。
export const logKeys = {
    all: ['logs'] as const,
    infinite: (search: string, pageSize: number) => ['logs', 'list', 'infinite', search, pageSize] as const,
    summary: (search: string) => ['logs', 'summary', search] as const,
    stats: () => ['logs', 'stats'] as const,
    detail: (id: number | undefined) => ['logs', 'detail', id] as const,
    requestBody: (id: number | undefined, startedAt: string) => ['logs', 'request-body', id, startedAt] as const,
    responseBody: (id: number | undefined, startedAt: string) => ['logs', 'response-body', id, startedAt] as const,
    logResponseBody: (id: number | undefined) => ['logs', 'log-response-body', id] as const,
    siteActionTargets: (channelIds: number[]) => ['logs', 'site-action-targets', channelIds] as const,
};

// readSSEStream 解析 text/event-stream 响应体, 按空行切分事件并跳过注释心跳。
async function* readSSEStream(response: Response, signal: AbortSignal): AsyncGenerator<{ event: string; data: string }> {
    const reader = response.body?.getReader();
    if (!reader) return;
    const decoder = new TextDecoder();
    let buffer = '';
    try {
        while (!signal.aborted) {
            const { value, done } = await reader.read();
            if (done) break;
            buffer = (buffer + decoder.decode(value, { stream: true })).replace(/\r\n/g, '\n');
            let boundary = buffer.indexOf('\n\n');
            while (boundary >= 0) {
                const block = buffer.slice(0, boundary);
                buffer = buffer.slice(boundary + 2);
                boundary = buffer.indexOf('\n\n');
                let event = 'message';
                const dataLines: string[] = [];
                for (const line of block.split('\n')) {
                    if (!line || line.startsWith(':')) continue;
                    const colon = line.indexOf(':');
                    const field = colon >= 0 ? line.slice(0, colon) : line;
                    let fieldValue = colon >= 0 ? line.slice(colon + 1) : '';
                    if (fieldValue.startsWith(' ')) fieldValue = fieldValue.slice(1);
                    if (field === 'event') event = fieldValue;
                    else if (field === 'data') dataLines.push(fieldValue);
                }
                if (dataLines.length > 0) yield { event, data: dataLines.join('\n') };
            }
        }
    } finally {
        reader.releaseLock();
    }
}

// useLogs 订阅进程内日志概览(SSE event: log), 以进程内请求 ID 维护最新快照。
// 使用 fetch 流式读取以便识别 401 并触发登录失效事件, 断线后按指数退避自动重连。
export function useLogs() {
    const [liveMap, setLiveMap] = useState<Map<number, RelayLogOverview>>(() => new Map());
    const [isLoading, setIsLoading] = useState(true);
    const [isConnected, setIsConnected] = useState(false);
    const [error, setError] = useState<Error | null>(null);

    useEffect(() => {
        let cancelled = false;
        let controller: AbortController | null = null;
        let retryTimer: number | null = null;
        let retryAttempt = 0;
        // SSE 快照/增量可能连续到达(重连会一次性重放全部在途记录), 按 80ms 合并提交,
        // 避免每个事件都触发整页重渲染。
        let pendingSnapshots = new Map<number, RelayLogOverview>();
        let flushTimer: number | null = null;

        const clearPending = () => {
            pendingSnapshots = new Map();
            if (flushTimer !== null) {
                window.clearTimeout(flushTimer);
                flushTimer = null;
            }
        };

        const flushSnapshots = () => {
            flushTimer = null;
            if (cancelled || pendingSnapshots.size === 0) return;
            const batch = pendingSnapshots;
            pendingSnapshots = new Map();
            setLiveMap((current) => {
                const map = new Map(current);
                for (const [id, snapshot] of batch) map.set(id, snapshot);
                return map;
            });
        };

        const queueSnapshot = (snapshot: RelayLogOverview) => {
            pendingSnapshots.set(snapshot.id, snapshot);
            if (flushTimer === null) {
                flushTimer = window.setTimeout(flushSnapshots, 80);
            }
        };

        const scheduleReconnect = () => {
            if (cancelled) return;
            const delay = Math.min(30_000, 1000 * 2 ** retryAttempt);
            retryAttempt += 1;
            retryTimer = window.setTimeout(() => {
                retryTimer = null;
                void connect();
            }, delay);
        };

        const connect = async () => {
            if (cancelled) return;
            controller = new AbortController();
            try {
                const response = await fetch(new URL('./api/v1/log/overview/stream', document.baseURI), {
                    method: 'GET',
                    headers: { Accept: 'text/event-stream' },
                    credentials: 'include',
                    cache: 'no-store',
                    signal: controller.signal,
                });
                if (!response.ok) {
                    if (response.status === 401 && typeof window !== 'undefined') {
                        window.dispatchEvent(new Event(apiUnauthorizedEvent));
                    }
                    throw new ApiError(response.status, `Log stream failed: ${response.status}`);
                }
                if (!response.body) throw new Error('Log stream unavailable');
                if (cancelled) return;
                // 每次(重)连后服务端会先重放全量在途快照, 旧本地状态作废以避免残留幽灵记录。
                clearPending();
                setLiveMap(new Map());
                setIsConnected(true);
                setIsLoading(false);
                setError(null);
                retryAttempt = 0;

                for await (const event of readSSEStream(response, controller.signal)) {
                    if (cancelled) break;
                    if (event.event !== 'log') continue;
                    try {
                        const next = JSON.parse(event.data) as RelayLogOverview;
                        if (typeof next?.id !== 'number') continue;
                        const snapshot: RelayLogOverview = { ...next, received_at: Date.now() };
                        queueSnapshot(snapshot);
                    } catch {
                        setError(new Error('Invalid log update'));
                    }
                }
                throw new Error('Log stream disconnected');
            } catch (cause) {
                if (cancelled) return;
                if (controller?.signal.aborted) return;
                setIsConnected(false);
                setIsLoading(false);
                setError(cause instanceof Error ? cause : new Error('Log stream disconnected'));
                scheduleReconnect();
            }
        };

        void connect();

        return () => {
            cancelled = true;
            clearPending();
            if (retryTimer !== null) window.clearTimeout(retryTimer);
            controller?.abort();
            setIsConnected(false);
        };
    }, []);

    const logs = useMemo(
        () => Array.from(liveMap.values()).sort((a, b) => b.id - a.id),
        [liveMap]
    );

    return { logs, isLoading, error, isConnected };
}

// useRequestLogs 按条件无限分页查询持久化日志(不含正文), 供虚拟列表滚动加载。
export function useRequestLogs(query: Omit<LogQuery, 'page' | 'page_size'>, fast = false, pageSize = 20) {
    const filters = useMemo(() => stripPaging(query), [query]);
    const search = useMemo(() => logQueryString(filters), [filters]);
    return useInfiniteQuery({
        queryKey: logKeys.infinite(search, pageSize),
        initialPageParam: 1,
        queryFn: ({ pageParam }) => {
            const params = new URLSearchParams(search);
            params.set('page', String(pageParam));
            params.set('page_size', String(pageSize));
            return apiRequest<LogListResult>(`/api/v1/log/list?${params.toString()}`);
        },
        getNextPageParam: (lastPage) => {
            const loaded = lastPage.page * lastPage.page_size;
            return loaded < lastPage.total ? lastPage.page + 1 : undefined;
        },
        placeholderData: keepPreviousData,
        refetchInterval: fast ? 5000 : 20000,
        refetchOnMount: 'always',
    });
}

// useLogSummary 按与列表相同的条件汇总调用数据。
export function useLogSummary(query: Omit<LogQuery, 'page' | 'page_size'>, fast = false) {
    const filters = useMemo(() => stripPaging(query), [query]);
    const search = useMemo(() => logQueryString(filters), [filters]);
    return useQuery({
        queryKey: logKeys.summary(search),
        queryFn: () => apiRequest<LogSummary>(`/api/v1/log/summary?${search}`),
        placeholderData: keepPreviousData,
        refetchInterval: fast ? 5000 : 30000,
        refetchOnMount: 'always',
    });
}

// useLogStats 查询持久化日志的存量与当前保留天数。
export function useLogStats() {
    return useQuery({
        queryKey: logKeys.stats(),
        queryFn: () => apiRequest<LogStats>('/api/v1/log/stats'),
        refetchInterval: 60000,
        refetchOnMount: 'always',
    });
}

// useLogDetail 在调用方启用时获取指定持久化日志的完整内容(含正文、实际出站请求与上游原始响应)。
export function useLogDetail(id: number | undefined, enabled = true) {
    return useQuery({
        queryKey: logKeys.detail(id),
        queryFn: () => apiRequest<RequestLogDetail>(`/api/v1/log/detail/${id}`),
        enabled: enabled && id !== undefined && id > 0,
        staleTime: Infinity,
    });
}

// useLogRequestBody 在调用方启用时按进程内请求 ID 获取原始请求体(内存优先, 落库后自动回落)。
export function useLogRequestBody(id: number | undefined, startedAt: string, enabled = true) {
    return useQuery({
        queryKey: logKeys.requestBody(id, startedAt),
        queryFn: () => apiRequest<string>(`/api/v1/log/request-body/${id}`),
        enabled: enabled && id !== undefined && id > 0,
        staleTime: Infinity,
    });
}

// useLogResponseBody 在调用方启用时按进程内请求 ID 获取响应体。
export function useLogResponseBody(id: number | undefined, startedAt: string, enabled = true) {
    return useQuery({
        queryKey: logKeys.responseBody(id, startedAt),
        queryFn: () => apiRequest<string>(`/api/v1/log/response-body/${id}`),
        enabled: enabled && id !== undefined && id > 0,
        staleTime: Infinity,
    });
}

// useLogResponseBodyByLog 按持久化日志主键获取响应体, 避免为查看响应加载整份请求体。
export function useLogResponseBodyByLog(id: number | undefined, enabled = true) {
    return useQuery({
        queryKey: logKeys.logResponseBody(id),
        queryFn: () => apiRequest<string>(`/api/v1/log/log-response-body/${id}`),
        enabled: enabled && id !== undefined && id > 0,
        staleTime: Infinity,
    });
}

// useClearLogs 清空历史日志: 后端隐藏历史并释放正文, 统计信息保留。
export function useClearLogs() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () => apiRequest<{ deleted: number }>('/api/v1/log/clear', { method: 'DELETE' }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: logKeys.all });
        },
    });
}

// useCleanupLogs 按当前保留天数清理过期日志。
export function useCleanupLogs() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () => apiRequest<{ deleted: number; retention: number }>('/api/v1/log/cleanup', { method: 'POST' }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: logKeys.all });
        },
    });
}

// useStopRequest 按是否提供轮次参数, 中止单个轮次或整个请求。
export function useStopRequest() {
    return useMutation({
        mutationFn: ({ requestId, round }: { requestId: number; round?: number }) =>
            apiRequest<null>(`/api/v1/log/stop/${requestId}${round === undefined ? '' : `/${round}`}`, { method: 'POST' }),
    });
}

// siteActionTargetsSupported 记录可选站点操作接口是否可用; 404 后本会话不再重复探测。
let siteActionTargetsSupported = true;

function isTargetLike(value: unknown): value is LogSiteActionTarget {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return false;
    const record = value as Record<string, unknown>;
    return 'model_name' in record || 'site_id' in record || 'group_key' in record;
}

function normalizeSiteActionTarget(value: unknown): LogSiteActionTarget | null {
    if (!isTargetLike(value)) return null;
    const record = value as unknown as Record<string, unknown>;
    return {
        site_id: Number(record.site_id) || 0,
        site_name: typeof record.site_name === 'string' ? record.site_name : '',
        account_id: Number(record.account_id) || 0,
        account_name: typeof record.account_name === 'string' ? record.account_name : undefined,
        group_key: typeof record.group_key === 'string' ? record.group_key : '',
        group_name: typeof record.group_name === 'string' ? record.group_name : undefined,
        model_name: typeof record.model_name === 'string' ? record.model_name : '',
        model_disabled: record.model_disabled === true,
        can_disable_model: record.can_disable_model === true,
        channel_id: typeof record.channel_id === 'number' ? record.channel_id : Number(record.channel_id) || undefined,
        channel_name: typeof record.channel_name === 'string' ? record.channel_name : undefined,
    };
}

function normalizeSiteActionTargetsValue(value: unknown): LogSiteActionTargets | null {
    if (!value) return null;
    if (Array.isArray(value)) {
        const targets = value.map(normalizeSiteActionTarget);
        return targets.some(Boolean) ? { attempt_targets: targets, legacy_error_target: null } : null;
    }
    if (typeof value !== 'object') return null;
    const record = value as Record<string, unknown>;
    if ('attempt_targets' in record || 'legacy_error_target' in record || 'targets' in record) {
        const rawAttempts = Array.isArray(record.attempt_targets)
            ? record.attempt_targets
            : Array.isArray(record.targets)
                ? record.targets
                : [];
        const attemptTargets = rawAttempts.map(normalizeSiteActionTarget);
        const legacy = normalizeSiteActionTarget(record.legacy_error_target);
        if (!attemptTargets.some(Boolean) && !legacy) return null;
        return { attempt_targets: attemptTargets, legacy_error_target: legacy };
    }
    if (isTargetLike(value)) {
        const target = normalizeSiteActionTarget(value);
        return target ? { attempt_targets: [target], legacy_error_target: null } : null;
    }
    return null;
}

// parseSiteActionTargets 宽容解析站点操作元数据: 支持按渠道 ID / 日志 ID 索引的 record,
// 或直接返回 target 数组 / wrapper 数组。结果同时登记外层键与 target.channel_id。
export function parseSiteActionTargets(payload: unknown): SiteActionTargetsMap {
    const map: SiteActionTargetsMap = {};
    const register = (key: number | undefined, targets: LogSiteActionTargets | null) => {
        if (!targets) return;
        if (key !== undefined && key > 0) map[key] = targets;
        for (const candidate of [targets.legacy_error_target, ...(targets.attempt_targets ?? [])]) {
            const channelId = candidate?.channel_id;
            if (typeof channelId === 'number' && channelId > 0) map[channelId] = targets;
        }
    };

    if (Array.isArray(payload)) {
        for (const item of payload) {
            if (!item || typeof item !== 'object') continue;
            const record = item as Record<string, unknown>;
            const normalized = normalizeSiteActionTargetsValue(item);
            if (!normalized) continue;
            const numericKeys = [record.channel_id, record.log_id, record.request_id, record.id]
                .map((value) => Number(value))
                .filter((value) => Number.isInteger(value) && value > 0);
            if (numericKeys.length > 0) {
                for (const key of numericKeys) register(key, normalized);
            } else {
                register(undefined, normalized);
            }
        }
        return map;
    }

    if (payload && typeof payload === 'object') {
        for (const [rawKey, value] of Object.entries(payload as Record<string, unknown>)) {
            const key = Number(rawKey);
            register(Number.isInteger(key) && key > 0 ? key : undefined, normalizeSiteActionTargetsValue(value));
        }
    }
    return map;
}

// useLogSiteActionTargets 按渠道 ID 查询可选站点操作元数据。
// 后端未提供该接口(404/405/501)或网络错误时静默返回空表并隐藏禁用按钮, 不产生任何提示。
export function useLogSiteActionTargets(channelIds: number[], enabled = true) {
    const stableIds = useMemo(
        () => Array.from(new Set(channelIds.filter((id) => Number.isInteger(id) && id > 0))).sort((a, b) => a - b),
        [channelIds]
    );
    return useQuery({
        queryKey: logKeys.siteActionTargets(stableIds),
        queryFn: async (): Promise<SiteActionTargetsMap> => {
            if (!siteActionTargetsSupported || stableIds.length === 0) return {};
            const params = new URLSearchParams();
            params.set('channel_ids', stableIds.join(','));
            try {
                const payload = await apiRequest<unknown>(`/api/v1/log/site-action-targets?${params.toString()}`);
                return parseSiteActionTargets(payload);
            } catch (cause) {
                if (cause instanceof ApiError && [404, 405, 501].includes(cause.status)) {
                    siteActionTargetsSupported = false;
                }
                return {};
            }
        },
        enabled: enabled && stableIds.length > 0 && siteActionTargetsSupported,
        staleTime: 30000,
        retry: false,
        refetchOnWindowFocus: false,
    });
}

// useDisableSiteModel 调用可选站点接口禁用投影模型; 仅在站点元数据接口可用时才会被触发。
export function useDisableSiteModel() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (target: LogSiteActionTarget) =>
            apiRequest<unknown>(`/api/v1/site-channel/${target.site_id}/account/${target.account_id}/model-disabled`, {
                method: 'PUT',
                body: [{ group_key: target.group_key, model_name: target.model_name, disabled: true }],
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['logs', 'site-action-targets'] });
            void queryClient.invalidateQueries({ queryKey: ['channels'] });
        },
    });
}
