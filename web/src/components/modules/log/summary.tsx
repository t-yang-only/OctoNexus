import type { PointerEvent as ReactPointerEvent, ReactNode } from 'react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Activity, ChevronDown, ChevronLeft, ChevronRight, ChevronUp, Clock, DollarSign, Gauge, Layers, Timer, Zap } from 'lucide-react';
import { useTranslations } from 'use-intl';
import type { LogBucket, LogDayPoint, LogSummary } from '@/api/log';
import { formatCount, formatMoney, formatTime, cn } from '@/lib/utils';

// CountParts 是 formatCount/formatTime 的展示部分: 数字与单位分开渲染, 单位用弱化样式。
function CountParts({ metric }: { metric: ReturnType<typeof formatCount> }) {
    return (
        <>
            {metric.formatted.value}
            {metric.formatted.unit && <span className="ml-0.5 text-[0.85em] text-muted-foreground">{metric.formatted.unit}</span>}
        </>
    );
}

// percentParts 把百分比整成与 formatCount 同形的结构, 使统计卡片的渲染分支与计数项一致。
function percentParts(value: number) {
    return { raw: value, formatted: { value: value.toFixed(1), unit: '%' } };
}

// StatTile 是汇总区顶部的一格指标。
function StatTile({ label, value, Icon, iconClassName, title }: { label: string; value: ReactNode; Icon: typeof Activity; iconClassName: string; title?: string }) {
    return (
        <div title={title} className="flex min-w-0 items-center gap-2.5 rounded-2xl border border-border/60 bg-background/50 px-3 py-2 transition-colors hover:border-primary/30 dark:bg-white/[0.03]">
            <span className={cn('flex size-7 shrink-0 items-center justify-center rounded-xl', iconClassName)}>
                <Icon aria-hidden="true" className="size-3.5" />
            </span>
            <span className="flex min-w-0 flex-col">
                <span className="truncate text-[11px] text-muted-foreground">{label}</span>
                <span className="truncate text-sm font-semibold tabular-nums text-card-foreground">{value}</span>
            </span>
        </div>
    );
}

// formatDayLabel 把后端的 20261203 或 2026-12-03 统一成 MM-DD, 供柱状图下方标注日期。
function formatDayLabel(date: string) {
    const digits = date.replace(/-/g, '');
    if (digits.length !== 8) return date;
    return `${digits.slice(4, 6)}-${digits.slice(6, 8)}`;
}

// dayKey 把本地时间格式化成后端的 20261203 形态, 用于与聚合结果对齐。
function dayKey(date: Date) {
    return `${date.getFullYear()}${String(date.getMonth() + 1).padStart(2, '0')}${String(date.getDate()).padStart(2, '0')}`;
}

// fillMissingDays 把范围内没有请求的日期补成 0, 让柱状图是连续的时间轴。
// 范围超过 62 天时不做补齐, 否则会画出上百根几乎没有数据的柱子。
function fillMissingDays(points: LogDayPoint[], startAt?: number, endAt?: number): LogDayPoint[] {
    if (!startAt || !endAt || endAt <= startAt) return points;
    if ((endAt - startAt) / 86400 > 62) return points;

    const byDate = new Map(points.map((point) => [point.date.replace(/-/g, ''), point]));
    const filled: LogDayPoint[] = [];
    const cursor = new Date(startAt * 1000);
    cursor.setHours(0, 0, 0, 0);
    const end = new Date(endAt * 1000);
    while (cursor.getTime() <= end.getTime()) {
        const key = dayKey(cursor);
        filled.push(byDate.get(key) ?? {
            date: key,
            requests: 0,
            success: 0,
            failed: 0,
            input: 0,
            output: 0,
            cost: 0,
            wait_time: 0,
        });
        cursor.setDate(cursor.getDate() + 1);
    }
    return filled;
}

// DayBars 渲染按天消耗的总 Token: 柱高相对峰值等比缩放。
// 柱宽固定, 天数过多时横向滚动, 支持鼠标按住拖动与左右翻页按钮。
function DayBars({ points }: { points: LogDayPoint[] }) {
    const t = useTranslations('log.summary');
    const dayTokens = (point: LogDayPoint) => Math.max(0, point.input + point.output);
    const peak = points.reduce((max, point) => Math.max(max, dayTokens(point)), 0);
    const dense = points.length > 14;
    const labelStep = dense ? Math.ceil(points.length / 7) : 1;
    const scrollRef = useRef<HTMLDivElement>(null);
    // 依赖按日期集合取值, 轮询刷新不会把用户手动滚动的位置拽回去。
    const signature = `${points.length}:${points[0]?.date ?? ''}:${points[points.length - 1]?.date ?? ''}`;
    const [overflowing, setOverflowing] = useState(false);
    const [edge, setEdge] = useState({ start: true, end: true });

    const syncLayout = useCallback(() => {
        const element = scrollRef.current;
        if (!element) return;
        setOverflowing(element.scrollWidth - element.clientWidth > 1);
        const start = element.scrollLeft <= 1;
        const end = element.scrollLeft >= element.scrollWidth - element.clientWidth - 1;
        setEdge((prev) => (prev.start === start && prev.end === end ? prev : { start, end }));
    }, []);

    useEffect(() => {
        const element = scrollRef.current;
        if (!element) return;
        element.scrollLeft = element.scrollWidth;
        syncLayout();
        const observer = new ResizeObserver(syncLayout);
        observer.observe(element);
        return () => observer.disconnect();
        // signature 变化时柱子集合变了, 需要重新贴到最右并重新判断是否溢出。
    }, [signature, syncLayout]);

    // 桌面端全局隐藏了滚动条, 鼠标按住直接拖动即可左右查看; 触摸设备走原生惯性滚动。
    const dragRef = useRef<{ pointerId: number; startX: number; startLeft: number } | null>(null);
    const [dragging, setDragging] = useState(false);

    const handlePointerDown = (event: ReactPointerEvent<HTMLDivElement>) => {
        if (event.pointerType !== 'mouse' || event.button !== 0) return;
        const element = event.currentTarget;
        if (element.scrollWidth - element.clientWidth <= 1) return;
        dragRef.current = { pointerId: event.pointerId, startX: event.clientX, startLeft: element.scrollLeft };
        element.setPointerCapture(event.pointerId);
        setDragging(true);
    };

    const handlePointerMove = (event: ReactPointerEvent<HTMLDivElement>) => {
        const drag = dragRef.current;
        if (!drag || drag.pointerId !== event.pointerId) return;
        event.currentTarget.scrollLeft = drag.startLeft - (event.clientX - drag.startX);
    };

    const handlePointerEnd = (event: ReactPointerEvent<HTMLDivElement>) => {
        const drag = dragRef.current;
        if (!drag || drag.pointerId !== event.pointerId) return;
        dragRef.current = null;
        setDragging(false);
        const element = event.currentTarget;
        if (element.hasPointerCapture(event.pointerId)) element.releasePointerCapture(event.pointerId);
    };

    // 翻页按钮一次走 80% 可视宽度, 留下一点重叠便于对照。
    const scrollPage = (direction: 1 | -1) => {
        const element = scrollRef.current;
        if (!element) return;
        element.scrollBy({ left: direction * element.clientWidth * 0.8, behavior: 'smooth' });
    };

    if (peak === 0) {
        return (
            <div className="flex h-24 items-center justify-center rounded-2xl border border-dashed border-border/70 text-[11px] text-muted-foreground">
                {t('noDailyData')}
            </div>
        );
    }

    return (
        <div className="flex flex-col gap-2">
            <div
                ref={scrollRef}
                onPointerDown={handlePointerDown}
                onPointerMove={handlePointerMove}
                onPointerUp={handlePointerEnd}
                onPointerCancel={handlePointerEnd}
                onScroll={syncLayout}
                className={cn(
                    'day-scroll flex items-end gap-2 overflow-x-auto pb-1.5',
                    overflowing && (dragging ? 'cursor-grabbing select-none' : 'cursor-grab')
                )}
            >
                {points.map((point, index) => {
                    const tokens = dayTokens(point);
                    const height = peak > 0 ? (tokens / peak) * 100 : 0;
                    const showDate = index % labelStep === 0 || index === points.length - 1;
                    const label = formatCount(tokens).formatted;
                    return (
                        <div
                            key={point.date}
                            className="flex shrink-0 flex-col items-center gap-1"
                            title={t('dayTooltip', { date: point.date, tokens: tokens.toLocaleString(), requests: point.requests })}
                        >
                            <span className={cn('text-[9px] leading-none tabular-nums text-muted-foreground', (dense || tokens === 0) && 'invisible')}>
                                {label.value}{label.unit}
                            </span>
                            <div className="relative h-14 w-7 overflow-hidden rounded-md bg-muted/50 md:w-8">
                                {height > 0 && (
                                    <div
                                        className="absolute inset-x-0 bottom-0 rounded-t-sm bg-gradient-to-t from-primary/75 to-accent/90 transition-[height] duration-300"
                                        style={{ height: `${Math.max(2, height)}%` }}
                                    />
                                )}
                            </div>
                            <span className={cn('text-[10px] tabular-nums text-muted-foreground', !showDate && 'invisible')}>
                                {formatDayLabel(point.date)}
                            </span>
                        </div>
                    );
                })}
            </div>
            <div className="flex items-center gap-3 text-[10px] text-muted-foreground">
                <span className="flex items-center gap-1">
                    <span aria-hidden="true" className="size-2 rounded-sm bg-chart-2/75" />
                    {t('legendTokens')}
                </span>
                <span className="ml-auto tabular-nums">
                    {t('peakTokens', { value: `${formatCount(peak).formatted.value}${formatCount(peak).formatted.unit}` })}
                </span>
                {overflowing && (
                    <span className="flex items-center gap-0.5">
                        <button
                            type="button"
                            aria-label={t('scrollEarlier')}
                            title={t('scrollEarlier')}
                            disabled={edge.start}
                            onClick={() => scrollPage(-1)}
                            className="flex size-5 items-center justify-center rounded-md border border-border/70 bg-muted/20 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-40 disabled:hover:bg-muted/20 disabled:hover:text-muted-foreground"
                        >
                            <ChevronLeft aria-hidden="true" className="size-3" />
                        </button>
                        <button
                            type="button"
                            aria-label={t('scrollLater')}
                            title={t('scrollLater')}
                            disabled={edge.end}
                            onClick={() => scrollPage(1)}
                            className="flex size-5 items-center justify-center rounded-md border border-border/70 bg-muted/20 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-40 disabled:hover:bg-muted/20 disabled:hover:text-muted-foreground"
                        >
                            <ChevronRight aria-hidden="true" className="size-3" />
                        </button>
                    </span>
                )}
            </div>
        </div>
    );
}

// BucketList 渲染按渠道或模型聚合的调用排行, 进度条取该组词元占首位的比例。
function BucketList({ title, buckets }: { title: string; buckets: LogBucket[] }) {
    const t = useTranslations('log.summary');
    const peak = buckets.reduce((max, bucket) => Math.max(max, bucket.input + bucket.output), 0);

    return (
        <div className="flex min-w-0 flex-col gap-1.5">
            <span className="text-[11px] font-medium text-muted-foreground">{title}</span>
            {buckets.length === 0 ? (
                <span className="py-2 text-[11px] text-muted-foreground/70">{t('noData')}</span>
            ) : (
                buckets.map((bucket) => {
                    const tokens = bucket.input + bucket.output;
                    const successRate = bucket.requests > 0 ? (bucket.success / bucket.requests) * 100 : 0;
                    return (
                        <div key={bucket.name} className="flex min-w-0 flex-col gap-1">
                            <div className="flex min-w-0 items-center gap-2 text-[11px]">
                                <span className="min-w-0 flex-1 truncate text-card-foreground" title={bucket.name}>{bucket.name || '-'}</span>
                                <span className="shrink-0 tabular-nums text-muted-foreground">{t('bucketRequests', { count: bucket.requests })}</span>
                                <span className={cn('shrink-0 tabular-nums', successRate >= 99 ? 'text-muted-foreground' : 'text-amber-600 dark:text-amber-400')}>
                                    {successRate.toFixed(0)}%
                                </span>
                                <span className="w-14 shrink-0 text-right tabular-nums text-muted-foreground"><CountParts metric={formatCount(tokens)} /></span>
                            </div>
                            <div className="h-1 w-full overflow-hidden rounded-full bg-muted/60">
                                <div
                                    className="h-full rounded-full bg-gradient-to-r from-primary/80 to-accent/85"
                                    style={{ width: `${peak > 0 ? Math.max(2, (tokens / peak) * 100) : 0}%` }}
                                />
                            </div>
                        </div>
                    );
                })
            )}
        </div>
    );
}

interface LogSummaryPanelProps {
    summary?: LogSummary;
    loading: boolean;
    range?: { start_at?: number; end_at?: number };
    collapsed?: boolean;
    onToggle?: () => void;
    fullHeight?: boolean;
}

// LogSummaryPanel 渲染当前筛选条件下的调用数据汇总: 6 项指标卡, 按天趋势与渠道/模型排行。
export function LogSummaryPanel({ summary, loading, range, collapsed = false, onToggle, fullHeight = false }: LogSummaryPanelProps) {
    const t = useTranslations('log.summary');

    if (!summary) {
        return (
            <div className={cn('rounded-3xl border border-border bg-card p-4', loading && 'animate-pulse')}>
                <div className="h-4 w-28 rounded bg-muted/60" />
                <div className="mt-3 grid grid-cols-2 gap-2 md:grid-cols-3 lg:grid-cols-6">
                    {Array.from({ length: 6 }).map((_, index) => (
                        <div key={index} className="h-12 rounded-2xl bg-muted/40" />
                    ))}
                </div>
            </div>
        );
    }

    const successRate = summary.requests > 0 ? (summary.success / summary.requests) * 100 : 0;
    const totalTokens = summary.input_token + summary.output_token;
    const cacheRate = summary.input_token > 0 ? (summary.cached_token / summary.input_token) * 100 : 0;
    const stats = [
        { key: 'requests', label: t('requests'), value: formatCount(summary.requests), Icon: Activity, iconClassName: 'bg-primary/10 text-primary' },
        { key: 'successRate', label: t('successRate'), value: percentParts(successRate), Icon: Gauge, iconClassName: 'bg-chart-2/10 text-chart-2' },
        { key: 'tokens', label: t('tokens'), value: formatCount(totalTokens), Icon: Layers, iconClassName: 'bg-chart-3/10 text-chart-3', title: t('tokensBreakdown', { input: summary.input_token.toLocaleString(), output: summary.output_token.toLocaleString(), cached: summary.cached_token.toLocaleString() }) },
        { key: 'cost', label: t('cost'), value: formatMoney(summary.cost), Icon: DollarSign, iconClassName: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400' },
        { key: 'avgWaitTime', label: t('avgWaitTime'), value: formatTime(summary.avg_wait_time), Icon: Clock, iconClassName: 'bg-primary/10 text-primary' },
        { key: 'firstTokenTime', label: t('firstTokenTime'), value: formatTime(summary.first_token_time), Icon: Zap, iconClassName: 'bg-amber-500/10 text-amber-600 dark:text-amber-400' },
    ];

    const titleButton = (
        <button
            type="button"
            onClick={onToggle}
            disabled={!onToggle}
            aria-expanded={!collapsed}
            className={cn('flex items-center gap-1.5 text-sm font-semibold', onToggle && 'transition-colors hover:text-primary')}
        >
            <Timer aria-hidden="true" className="size-4 text-muted-foreground" />
            {t('title')}
            {onToggle && (collapsed ? <ChevronDown aria-hidden="true" className="size-3.5 text-muted-foreground" /> : <ChevronUp aria-hidden="true" className="size-3.5 text-muted-foreground" />)}
        </button>
    );

    return (
        <div className="overflow-hidden rounded-3xl border border-border bg-card text-card-foreground">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 px-4 py-2.5">
                {titleButton}
                <span className="text-[11px] text-muted-foreground">
                    {summary.requests === 0
                        ? t('noData')
                        : t('scope', { channels: summary.channel_count, models: summary.model_count })}
                </span>
                {collapsed ? (
                    <div className="ml-auto flex flex-wrap items-center gap-x-3 gap-y-1 text-xs tabular-nums">
                        <span className="inline-flex items-center gap-1 text-muted-foreground">
                            <Activity aria-hidden="true" className="size-3 text-primary" />
                            <span className="font-semibold text-card-foreground"><CountParts metric={formatCount(summary.requests)} /></span>
                        </span>
                        <span className="inline-flex items-center gap-1 text-muted-foreground">
                            <Gauge aria-hidden="true" className="size-3 text-chart-2" />
                            <span className="font-semibold text-card-foreground"><CountParts metric={percentParts(successRate)} /></span>
                        </span>
                        <span className="inline-flex items-center gap-1 text-muted-foreground">
                            <Layers aria-hidden="true" className="size-3 text-chart-3" />
                            <span className="font-semibold text-card-foreground"><CountParts metric={formatCount(totalTokens)} /></span>
                        </span>
                        <span className="inline-flex items-center gap-1 text-muted-foreground">
                            <DollarSign aria-hidden="true" className="size-3 text-emerald-500" />
                            <span className="font-semibold text-emerald-600 dark:text-emerald-400"><CountParts metric={formatMoney(summary.cost)} /></span>
                        </span>
                        <span className="hidden items-center gap-1 text-muted-foreground sm:inline-flex">
                            <Clock aria-hidden="true" className="size-3 text-primary" />
                            <span className="font-semibold text-card-foreground"><CountParts metric={formatTime(summary.avg_wait_time)} /></span>
                        </span>
                    </div>
                ) : (
                    <span className="ml-auto flex items-center gap-1 text-[11px] text-muted-foreground">
                        <Zap aria-hidden="true" className="size-3.5" />
                        {t('cacheRate')}
                        <span className="tabular-nums text-card-foreground">{cacheRate.toFixed(0)}%</span>
                    </span>
                )}
            </div>

            {!collapsed && (
                <div className={cn('border-t border-border/50 px-4 pt-3 pb-4', !fullHeight && 'max-h-[38vh] overflow-y-auto overscroll-contain')}>
                    <div className="grid grid-cols-2 gap-2 md:grid-cols-3 lg:grid-cols-6">
                        {stats.map((stat) => (
                            <StatTile
                                key={stat.key}
                                label={stat.label}
                                Icon={stat.Icon}
                                iconClassName={stat.iconClassName}
                                title={stat.title}
                                value={<CountParts metric={stat.value} />}
                            />
                        ))}
                    </div>

                    {summary.by_day.length > 0 && (
                        <div className="mt-3 flex flex-col gap-1.5">
                            <span className="text-[11px] font-medium text-muted-foreground">{t('dailyTrend')}</span>
                            <DayBars
                                points={fillMissingDays(
                                    summary.by_day,
                                    range?.start_at ?? summary.first_started_at,
                                    range?.end_at ?? summary.last_started_at,
                                )}
                            />
                        </div>
                    )}

                    <div className="mt-3 grid grid-cols-1 gap-4 border-t border-border/60 pt-3 md:grid-cols-2">
                        <BucketList title={t('byChannel')} buckets={summary.by_channel.slice(0, fullHeight ? 15 : 5)} />
                        <BucketList title={t('byModel')} buckets={summary.by_model.slice(0, fullHeight ? 15 : 5)} />
                    </div>
                </div>
            )}
        </div>
    );
}
