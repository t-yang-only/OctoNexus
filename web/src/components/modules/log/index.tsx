import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AlertCircle, ChevronDown, ChevronUp, Layers, Loader2, Logs, WifiOff } from 'lucide-react';
import { useTranslations } from 'use-intl';
import {
    isPendingStatus,
    logEntryFromLive,
    logEntryFromRecord,
    useLogSiteActionTargets,
    useLogSummary,
    useLogs,
    useRequestLogs,
    type LogEntry,
    type LogQuery,
} from '@/api/log';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { LogCard } from './Item';
import { LogFilters } from './filters';
import { LogSummaryPanel } from './summary';
import { groupLogRows, logRowKey } from './stack';
import {
    createDefaultLogFilter,
    isLogFilterActive,
    toLogQuery,
    useLogFilterState,
    type LogFilterState,
} from './filter-state';

// PAGE_SIZE 固定每页条数, 供无限滚动加载更多历史日志。
const PAGE_SIZE = 20;
// SETTLE_WINDOW_MS 是已结束但可能尚未落库的请求继续展示的时长。
// 日志落库是攒批异步写入, 结束后立刻查列表时常还查不到, 这段时间用实时数据补位, 避免列表出现空档。
const SETTLE_WINDOW_MS = 10_000;

// useDebouncedValue 在指定延迟后才提交新值, 避免关键字输入逐字触发查询。
function useDebouncedValue<T>(value: T, delay: number) {
    const [debounced, setDebounced] = useState(value);
    useEffect(() => {
        const timer = window.setTimeout(() => setDebounced(value), delay);
        return () => window.clearTimeout(timer);
    }, [value, delay]);
    return debounced;
}

// startedAtMs 把 RFC3339 时间转换为毫秒时间戳, 非法时间按 0 处理。
function startedAtMs(entry: LogEntry) {
    const value = new Date(entry.started_at).getTime();
    return Number.isFinite(value) ? value : 0;
}

// matchesActiveFilters 让未落库的实时/补位记录也遵循与持久化查询相同的筛选条件。
function matchesActiveFilters(entry: LogEntry, query: Omit<LogQuery, 'page' | 'page_size'>) {
    const startedAt = startedAtMs(entry);
    if (query.start_at && startedAt > 0 && startedAt < query.start_at * 1000) return false;
    if (query.end_at && startedAt > 0 && startedAt > query.end_at * 1000) return false;
    if (query.status && entry.status !== query.status) return false;
    if (query.model && entry.model !== query.model) return false;
    if (query.api_key_id && entry.api_key_id !== query.api_key_id) return false;
    if (query.channel_ids && query.channel_ids.length > 0 && !query.channel_ids.includes(entry.channel_id)) return false;
    const keyword = query.keyword?.trim().toLowerCase();
    if (keyword) {
        const haystack = [
            entry.model,
            entry.target_model,
            entry.channel_name,
            entry.target_channel_key,
            entry.key_name,
            entry.api_key_name,
            entry.error,
        ].filter(Boolean).join(' ').toLowerCase();
        if (!haystack.includes(keyword)) return false;
    }
    return true;
}

// Log 展示实时进行中的请求、刚结束待落库的补位记录与分页持久化日志, 并提供筛选与汇总。
export function Log() {
    const t = useTranslations('log');
    const [filter, setFilter] = useLogFilterState();
    // 调用汇总默认折叠为单行指标条, 把主视口空间留给日志流; 点击即可展开每日趋势与渠道/模型排行。
    const [summaryCollapsed, setSummaryCollapsed] = useState(true);
    const [manualRefreshing, setManualRefreshing] = useState(false);
    const { logs: liveStates, error: liveError, isLoading: liveLoading } = useLogs();

    // 关键字延迟提交, 其余筛选条件即时生效。
    const debouncedKeyword = useDebouncedValue(filter.keyword, 350);
    const {
        range,
        startDate,
        endDate,
        status,
        model,
        apiKeyID,
        channelIds,
    } = filter;
    const baseQuery = useMemo(
        () => toLogQuery({
            range,
            startDate,
            endDate,
            status,
            model,
            apiKeyID,
            keyword: debouncedKeyword,
            channelIds,
        }),
        [range, startDate, endDate, status, model, apiKeyID, channelIds, debouncedKeyword],
    );

    // 只有进行中的请求由实时区展示, 已结束的记录交由补位与持久化日志处理。
    const liveLogs = useMemo<LogEntry[]>(
        () => liveStates
            .filter((state) => isPendingStatus(state.status))
            .map(logEntryFromLive),
        [liveStates],
    );

    // 已结束但可能还没出现在历史列表里的实时记录: 补在历史列表前面, 等落库后由真实记录接管。
    const [settling, setSettling] = useState<LogEntry[]>([]);
    const [pruneTick, setPruneTick] = useState(0);
    const finishedAt = useRef(new Map<number, number>());
    const settlingKey = useRef('');
    // 有进行中或补位记录时说明列表可能还没跟上, 用更短的轮询间隔继续对齐。
    const polling = liveLogs.length > 0 || settling.length > 0;

    // 柱状图要补齐到今天, 需要一个"当前时间"; 每分钟刷新一次, 跨零点时时间轴自然延长。
    const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
    useEffect(() => {
        const timer = window.setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 60_000);
        return () => window.clearInterval(timer);
    }, []);

    const {
        data: listData,
        isLoading: listLoading,
        isFetching: listFetching,
        error: listError,
        refetch: refetchList,
        hasNextPage,
        fetchNextPage,
        isFetchingNextPage,
    } = useRequestLogs(baseQuery, polling, PAGE_SIZE);
    const {
        data: summary,
        isFetching: summaryFetching,
        refetch: refetchSummary,
    } = useLogSummary(baseQuery, polling);

    // refetch 可能随查询重建, 用 ref 持有以免补位衔接逻辑反复触发。
    const refetchListRef = useRef(refetchList);
    const refetchSummaryRef = useRef(refetchSummary);
    const settleRetry = useRef<number | null>(null);
    useEffect(() => {
        refetchListRef.current = refetchList;
        refetchSummaryRef.current = refetchSummary;
    }, [refetchList, refetchSummary]);
    useEffect(() => () => {
        if (settleRetry.current !== null) window.clearTimeout(settleRetry.current);
    }, []);

    useEffect(() => {
        const now = Date.now();
        const next: LogEntry[] = [];
        let justFinished = false;
        let earliest = Number.POSITIVE_INFINITY;

        // 实时流重连后快照可能被重置, 清理已不在快照中的完成时间记录。
        const liveIds = new Set(liveStates.map((state) => state.id));
        for (const id of Array.from(finishedAt.current.keys())) {
            if (!liveIds.has(id)) finishedAt.current.delete(id);
        }

        for (const state of liveStates) {
            // 仍在进行的请求由实时区展示, 不在此补位。
            if (isPendingStatus(state.status)) {
                finishedAt.current.delete(state.id);
                continue;
            }
            let stoppedAt = finishedAt.current.get(state.id);
            if (stoppedAt === undefined) {
                stoppedAt = now;
                finishedAt.current.set(state.id, stoppedAt);
                justFinished = true;
            }
            if (now - stoppedAt < SETTLE_WINDOW_MS) {
                next.push(logEntryFromLive(state));
                earliest = Math.min(earliest, stoppedAt);
            }
        }

        // 刚结束就立即取一次列表与汇总, 不必等轮询; 汇总同样刷新, 否则总量与每日柱状图会滞后。
        // 日志落库是攒批异步写入, 第一次刷新常还没写到库里, 因此 1.5 秒后再补一次。
        if (justFinished) {
            const refresh = () => {
                void refetchListRef.current();
                void refetchSummaryRef.current();
            };
            refresh();
            if (settleRetry.current !== null) window.clearTimeout(settleRetry.current);
            settleRetry.current = window.setTimeout(refresh, 1500);
        }

        // 只在补位集合发生变化时更新状态, 避免流式过程中的每个事件都触发列表重渲染。
        const key = next.map((entry) => entry.id).join(',');
        if (key !== settlingKey.current) {
            settlingKey.current = key;
            setSettling(next);
        }

        if (next.length === 0 || !Number.isFinite(earliest)) return;
        // 到最早一条的展示窗口结束时再算一次, 把过期补位清掉。
        const timer = window.setTimeout(() => setPruneTick((tick) => tick + 1), Math.max(500, earliest + SETTLE_WINDOW_MS - now));
        return () => window.clearTimeout(timer);
    }, [liveStates, pruneTick]);

    const pages = useMemo(() => listData?.pages ?? [], [listData]);
    const persistedItems = useMemo<LogEntry[]>(() => {
        const seen = new Set<number>();
        const items: LogEntry[] = [];
        for (const page of pages) {
            for (const record of page.items ?? []) {
                if (seen.has(record.id)) continue;
                seen.add(record.id);
                items.push(logEntryFromRecord(record));
            }
        }
        return items;
    }, [pages]);

    const total = listData?.pages[0]?.total ?? 0;

    // 进行中、刚结束未落库、已落库三者放在同一个列表里渲染:
    // 按 started_at DESC, id DESC 排序; 实时/补位记录与同一次请求的持久化记录按 request_id + started_at 去重。
    const mergedItems = useMemo(() => {
        const persistedByRequest = new Map<number, LogEntry[]>();
        for (const item of persistedItems) {
            const bucket = persistedByRequest.get(item.request_id) ?? [];
            bucket.push(item);
            persistedByRequest.set(item.request_id, bucket);
        }
        const matchesPersisted = (entry: LogEntry) => {
            const candidates = persistedByRequest.get(entry.request_id);
            if (!candidates || candidates.length === 0) return false;
            const entryTime = startedAtMs(entry);
            return candidates.some((candidate) => {
                const candidateTime = startedAtMs(candidate);
                return entryTime === 0 || candidateTime === 0 || Math.abs(candidateTime - entryTime) <= 5000;
            });
        };
        const live = liveLogs.filter((entry) => matchesActiveFilters(entry, baseQuery) && !matchesPersisted(entry));
        const pending = settling.filter((entry) => matchesActiveFilters(entry, baseQuery) && !matchesPersisted(entry));
        return [...live, ...pending, ...persistedItems].sort((a, b) => {
            const delta = startedAtMs(b) - startedAtMs(a);
            return delta !== 0 ? delta : b.id - a.id;
        });
    }, [liveLogs, settling, persistedItems, baseQuery]);

    // 进行中的请求还没落库, 按渠道 ID 查询站点操作元数据; 结束后集合变化会重新查询。
    const channelIdsForTargets = useMemo(() => {
        const ids = new Set<number>();
        for (const entry of mergedItems) {
            if (Number.isInteger(entry.channel_id) && entry.channel_id > 0) ids.add(entry.channel_id);
        }
        return Array.from(ids).sort((a, b) => a - b);
    }, [mergedItems]);
    const siteTargetsQuery = useLogSiteActionTargets(channelIdsForTargets, channelIdsForTargets.length > 0);
    const siteTargetsMap = siteTargetsQuery.data;

    const [expandedIds, setExpandedIds] = useState<ReadonlySet<number>>(() => new Set());
    const toggleStack = useCallback((ids: number[], expand: boolean) => {
        setExpandedIds((previous) => {
            const next = new Set(previous);
            for (const id of ids) {
                if (expand) next.add(id);
                else next.delete(id);
            }
            return next;
        });
    }, []);
    const rows = useMemo(() => groupLogRows(mergedItems, expandedIds), [mergedItems, expandedIds]);

    // 并入展开叠层的新成员也记为已展开, 否则原成员被分页挤出后整叠会自己收起。
    useEffect(() => {
        const missing = rows.flatMap((row) => (row.stack?.expanded && row.stack.head ? row.stack.ids : []))
            .filter((id) => !expandedIds.has(id));
        if (missing.length > 0) toggleStack(missing, true);
    }, [rows, expandedIds, toggleStack]);

    const handleFilterChange = (next: LogFilterState) => setFilter(next);
    const filtered = isLogFilterActive(filter);

    // 刷新同时重取列表与汇总, 保持两处口径一致; 轮询刷新不驱动按钮转圈。
    const handleRefresh = useCallback(async () => {
        setManualRefreshing(true);
        try {
            await Promise.all([refetchListRef.current(), refetchSummaryRef.current()]);
        } finally {
            setManualRefreshing(false);
        }
    }, []);

    const canLoadMore = Boolean(hasNextPage) && !listLoading && !isFetchingNextPage && rows.length > 0;
    const handleReachEnd = useCallback(() => {
        if (!canLoadMore) return;
        void fetchNextPage();
    }, [canLoadMore, fetchNextPage]);

    const footer = useMemo(() => {
        if (rows.length === 0) return null;
        if (hasNextPage) {
            return (
                <div className="flex justify-center py-4">
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="rounded-xl"
                        onClick={() => void fetchNextPage()}
                        disabled={isFetchingNextPage}
                    >
                        {isFetchingNextPage ? (
                            <>
                                <Loader2 aria-hidden="true" className="size-3.5 animate-spin" />
                                {t('list.loadingMore')}
                            </>
                        ) : t('list.loadMore')}
                    </Button>
                </div>
            );
        }
        return (
            <div className="flex justify-center py-4">
                <span className="text-xs text-muted-foreground">{t('list.noMore')}</span>
            </div>
        );
    }, [rows.length, hasNextPage, isFetchingNextPage, fetchNextPage, t]);

    return (
        <div className="flex h-full min-h-0 flex-col gap-3">
            <div className="shrink-0">
                <LogFilters
                    value={filter}
                    onChange={handleFilterChange}
                    onRefresh={() => void handleRefresh()}
                    refreshing={manualRefreshing}
                    total={total}
                />
            </div>

            <div className="shrink-0">
                <LogSummaryPanel
                    summary={summary}
                    loading={summaryFetching}
                    range={{ start_at: baseQuery.start_at, end_at: baseQuery.end_at ?? nowSec }}
                    collapsed={summaryCollapsed}
                    onToggle={() => setSummaryCollapsed((value) => !value)}
                />
            </div>

            <section className="flex min-h-0 flex-1 flex-col gap-2">
                <h2 className="flex shrink-0 items-center gap-2 px-1 text-xs font-medium text-muted-foreground">
                    <Logs aria-hidden="true" className="size-3.5" />
                    {t('list.history')}
                    {liveLogs.length > 0 ? (
                        <span className="flex items-center gap-1 rounded-full bg-primary/10 px-1.5 py-0.5 text-[10px] font-normal text-primary">
                            <Loader2 aria-hidden="true" className="size-2.5 animate-spin" />
                            {t('list.live', { count: liveLogs.length })}
                        </span>
                    ) : null}
                    {listFetching && !isFetchingNextPage ? <Loader2 aria-hidden="true" className="size-3 animate-spin" /> : null}
                </h2>

                {liveError && !liveLoading ? (
                    <div className="flex shrink-0 items-center gap-2 rounded-2xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
                        <WifiOff aria-hidden="true" className="size-3.5 shrink-0" />
                        <span>{t('list.disconnected')}</span>
                    </div>
                ) : null}

                {listError && rows.length > 0 ? (
                    <div className="flex shrink-0 items-center justify-between gap-2 rounded-2xl border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
                        <span className="truncate">
                            {t('list.failed')}
                            {listError instanceof Error && listError.message ? `: ${listError.message}` : ''}
                        </span>
                        <button type="button" onClick={() => void handleRefresh()} className="shrink-0 underline underline-offset-2">
                            {t('list.retry')}
                        </button>
                    </div>
                ) : null}

                {listError && rows.length === 0 ? (
                    <div className="flex flex-1 flex-col items-center justify-center gap-2 rounded-3xl border border-border bg-card py-12 text-sm text-destructive">
                        <AlertCircle aria-hidden="true" className="size-6" />
                        <span>{t('list.failed')}</span>
                        {listError instanceof Error && listError.message ? (
                            <span className="px-4 text-center text-xs text-muted-foreground">{listError.message}</span>
                        ) : null}
                        <Button type="button" variant="outline" size="sm" className="mt-1 rounded-xl" onClick={() => void handleRefresh()}>
                            {t('list.retry')}
                        </Button>
                    </div>
                ) : listLoading && rows.length === 0 ? (
                    <div className="flex flex-1 items-center justify-center rounded-3xl border border-border bg-card">
                        <Loader2 aria-hidden="true" className="size-6 animate-spin text-muted-foreground" />
                    </div>
                ) : rows.length === 0 ? (
                    <div className="flex flex-1 flex-col items-center justify-center gap-2 rounded-3xl border border-border bg-card py-12 text-sm text-muted-foreground">
                        <Logs aria-hidden="true" className="size-6" />
                        <span>{filtered ? t('list.noMatching') : t('list.empty')}</span>
                        {filtered ? (
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                className="mt-1 rounded-xl"
                                onClick={() => setFilter(createDefaultLogFilter())}
                            >
                                {t('list.clearFilters')}
                            </Button>
                        ) : null}
                    </div>
                ) : (
                    <div className="relative min-h-0 flex-1">
                        <VirtualizedGrid
                            items={rows}
                            layout="list"
                            columns={{ default: 1 }}
                            estimateItemHeight={108}
                            gap={10}
                            overscan={8}
                            getItemKey={logRowKey}
                            renderItem={(row) => {
                                const { log, stack } = row;
                                const collapsed = Boolean(stack && !stack.expanded);
                                const fresh = !log.persisted && log.received_at !== undefined && Date.now() - log.received_at < 3000;
                                const label = stack ? t('list.stackedFailures', { count: stack.ids.length }) : '';
                                return (
                                    <div className={cn(stack?.expanded && 'flex flex-col gap-2 pl-4', fresh && 'animate-in fade-in duration-300')}>
                                        {stack?.expanded && stack.head ? (
                                            <button
                                                type="button"
                                                onClick={() => toggleStack(stack.ids, false)}
                                                className="flex items-center gap-1.5 self-start text-xs text-muted-foreground transition-colors hover:text-foreground"
                                            >
                                                <Layers aria-hidden="true" className="size-3.5" />
                                                <span className="tabular-nums">{label} · {t('list.collapse')}</span>
                                                <ChevronUp aria-hidden="true" className="size-3.5" />
                                            </button>
                                        ) : null}
                                        <div className={cn('relative', collapsed && 'z-20')}>
                                            {stack?.expanded ? (
                                                <div aria-hidden="true" className="absolute inset-y-0 -left-2.5 w-0.5 rounded-full bg-destructive/30" />
                                            ) : null}
                                            <LogCard key={log.id} log={log} siteTargets={siteTargetsMap?.[log.channel_id] ?? null} />
                                        </div>
                                        {collapsed && stack ? (
                                            <>
                                                <button
                                                    type="button"
                                                    onClick={() => toggleStack(stack.ids, true)}
                                                    className="relative z-10 mx-3 -mt-6 flex w-[calc(100%-1.5rem)] items-center justify-center gap-1.5 rounded-b-3xl border border-destructive/30 bg-card pt-7 pb-1.5 text-xs text-muted-foreground transition-colors hover:text-foreground"
                                                >
                                                    <Layers aria-hidden="true" className="size-3.5" />
                                                    <span className="tabular-nums">{label} · {t('list.expand')}</span>
                                                    <ChevronDown aria-hidden="true" className="size-3.5" />
                                                </button>
                                                <div aria-hidden="true" className="mx-6 -mt-5 h-7 rounded-b-3xl border border-destructive/20 bg-card" />
                                            </>
                                        ) : null}
                                    </div>
                                );
                            }}
                            footer={footer}
                            onReachEnd={handleReachEnd}
                            reachEndEnabled={canLoadMore}
                            reachEndOffset={2}
                        />
                    </div>
                )}
            </section>
        </div>
    );
}
