import { useMemo, useState } from 'react';
import { CartesianGrid, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { ChartNoAxesCombined } from 'lucide-react';
import { useLocale, useTranslations } from 'use-intl';
import type { TokenMonitorDimension, TokenMonitorResponse } from '@/api/monitor';
import { cn } from '@/lib/utils';
import {
    buildTokenChartModel,
    formatCompactNumber,
    formatDateRange,
    formatInteger,
    formatMonitorDate,
    toFiniteNumber,
    type ChartRow,
    type PlottedSeries,
} from './utils';

const EMPTY_HIDDEN: ReadonlySet<string> = new Set();

type TokenTrendChartProps = {
    data: TokenMonitorResponse;
    dimension: TokenMonitorDimension;
};

// TokenTrendChart 渲染每日 Token 趋势折线图：顶部图例可点击切换系列，悬停时展示深色自定义 tooltip。
export function TokenTrendChart({ data, dimension }: TokenTrendChartProps) {
    const t = useTranslations('monitor.chart');
    const locale = useLocale();
    // 切换维度或时间范围时自动清空隐藏状态，无需额外 effect 同步。
    const resetKey = `${dimension}:${data.start_date}:${data.end_date}`;
    const [hiddenState, setHiddenState] = useState<{ key: string; ids: ReadonlySet<string> }>({
        key: resetKey,
        ids: EMPTY_HIDDEN,
    });
    const hiddenIds = hiddenState.key === resetKey ? hiddenState.ids : EMPTY_HIDDEN;

    const model = useMemo(
        () => buildTokenChartModel(data.series, data.days, locale, t('other')),
        [data.series, data.days, locale, t]
    );

    const visiblePlotted = useMemo(
        () => model.plotted.filter((item) => !hiddenIds.has(item.id)),
        [model.plotted, hiddenIds]
    );

    const toggleSeries = (id: string) => {
        setHiddenState((previous) => {
            const base = previous.key === resetKey ? previous.ids : EMPTY_HIDDEN;
            const next = new Set(base);
            if (next.has(id)) next.delete(id);
            else next.add(id);
            return { key: resetKey, ids: next };
        });
    };

    const rangeLabel = formatDateRange(data.start_date, data.end_date, locale);
    const isEmpty = !model.hasData;
    const allHidden = !isEmpty && visiblePlotted.length === 0;

    return (
        <section className="rounded-3xl border border-border bg-card p-5 text-card-foreground sm:p-6">
            <header className="flex flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-base font-semibold">{t('title')}</h2>
                    {!isEmpty && (
                        <span className="rounded-full bg-muted px-2 py-0.5 text-[11px] tabular-nums text-muted-foreground">
                            {t('series', { count: data.series.length })}
                        </span>
                    )}
                </div>
                <p className="text-xs text-muted-foreground">
                    {rangeLabel}
                    {!isEmpty && rangeLabel ? ' · ' : ''}
                    {!isEmpty && t('legendHint')}
                </p>
            </header>

            {!isEmpty && (
                <div className="mt-4 flex flex-wrap items-center gap-2" role="group" aria-label={t('legendLabel')}>
                    {model.plotted.map((item) => {
                        const hidden = hiddenIds.has(item.id);
                        const label = item.isOther ? `${item.name} (${item.mergedCount})` : item.name;
                        return (
                            <button
                                key={item.id}
                                type="button"
                                aria-pressed={!hidden}
                                onClick={() => toggleSeries(item.id)}
                                title={item.isOther ? t('otherHint', { count: item.mergedCount }) : item.name}
                                className={cn(
                                    'flex min-w-0 items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs transition-all focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring',
                                    hidden
                                        ? 'border-border/40 bg-transparent opacity-45 hover:opacity-75'
                                        : 'border-border/70 bg-background/55 hover:border-primary/35 dark:bg-white/[0.04]',
                                )}
                            >
                                <span
                                    aria-hidden="true"
                                    className="size-2 shrink-0 rounded-full transition-all"
                                    style={{
                                        backgroundColor: hidden ? 'var(--muted-foreground)' : item.color,
                                        boxShadow: hidden ? undefined : `0 0 8px ${item.color}88`,
                                    }}
                                />
                                <span className={cn('max-w-[150px] truncate sm:max-w-[180px]', hidden && 'line-through')}>
                                    {label}
                                </span>
                            </button>
                        );
                    })}
                </div>
            )}

            {isEmpty ? (
                <div className="mt-4 flex min-h-[300px] flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-border/70 px-4 py-10 text-center sm:min-h-[340px]">
                    <span className="flex size-11 items-center justify-center rounded-2xl bg-muted text-muted-foreground">
                        <ChartNoAxesCombined aria-hidden="true" className="size-5" />
                    </span>
                    <p className="text-sm font-medium">{t('emptyTitle')}</p>
                    <p className="max-w-sm text-xs leading-relaxed text-muted-foreground">{t('emptyDescription')}</p>
                </div>
            ) : (
                <div className="relative mt-2 h-[340px] w-full sm:h-[370px]" role="img" aria-label={t('title')}>
                    <ResponsiveContainer width="100%" height="100%">
                        <LineChart data={model.rows} margin={{ top: 12, right: 8, left: 0, bottom: 0 }}>
                            <CartesianGrid strokeDasharray="3 3" vertical={false} stroke="var(--border)" strokeOpacity={0.6} />
                            <XAxis
                                dataKey="label"
                                tickLine={false}
                                axisLine={false}
                                tickMargin={10}
                                minTickGap={24}
                                interval="preserveStartEnd"
                                tick={{ fill: 'var(--muted-foreground)', fontSize: 11 }}
                            />
                            <YAxis
                                width={58}
                                tickLine={false}
                                axisLine={false}
                                tickMargin={6}
                                tickCount={5}
                                allowDecimals={false}
                                domain={[0, 'auto']}
                                tick={{ fill: 'var(--muted-foreground)', fontSize: 11 }}
                                tickFormatter={(value: number) => formatCompactNumber(value, locale).text}
                            />
                            <Tooltip
                                isAnimationActive={false}
                                cursor={{ stroke: 'var(--muted-foreground)', strokeOpacity: 0.35, strokeDasharray: '4 4', strokeWidth: 1 }}
                                wrapperStyle={{ outline: 'none', zIndex: 20 }}
                                content={<TokenTooltip series={visiblePlotted} rows={model.rows} />}
                            />
                            {visiblePlotted.map((item) => (
                                <Line
                                    key={item.id}
                                    type="monotone"
                                    dataKey={item.key}
                                    name={item.name}
                                    stroke={item.color}
                                    strokeWidth={2.5}
                                    strokeLinecap="round"
                                    strokeLinejoin="round"
                                    dot={false}
                                    activeDot={{ r: 5, strokeWidth: 2, stroke: 'var(--card)' }}
                                    isAnimationActive
                                    animationDuration={600}
                                    animationEasing="ease-out"
                                />
                            ))}
                        </LineChart>
                    </ResponsiveContainer>

                    {allHidden && (
                        <div className="pointer-events-none absolute inset-0 flex items-center justify-center px-4">
                            <span className="rounded-xl border border-border/70 bg-card/90 px-3 py-1.5 text-center text-xs text-muted-foreground shadow-sm backdrop-blur-sm">
                                {t('allHidden')}
                            </span>
                        </div>
                    )}
                </div>
            )}
        </section>
    );
}

type TokenTooltipProps = {
    active?: boolean;
    payload?: ReadonlyArray<{ payload?: unknown }>;
    label?: string | number;
    series: PlottedSeries[];
    rows: ChartRow[];
};

function isChartRow(value: unknown): value is ChartRow {
    if (typeof value !== 'object' || value === null) return false;
    const row = value as Partial<ChartRow>;
    return typeof row.date === 'string' && typeof row.label === 'string';
}

// TokenTooltip 是始终深色的自定义 tooltip：标题显示日期与可见系列合计，下面按 Token 降序列出各系列。
function TokenTooltip({ active, payload, label, series, rows }: TokenTooltipProps) {
    const t = useTranslations('monitor.chart');
    const locale = useLocale();

    if (!active) return null;

    const payloadRow = payload?.[0]?.payload;
    const row = isChartRow(payloadRow) ? payloadRow : rows.find((item) => item.label === label);
    if (!row) return null;

    const items = series
        .map((item) => ({
            id: item.id,
            name: item.name,
            color: item.color,
            value: toFiniteNumber(row[item.key]),
        }))
        .sort((a, b) => b.value - a.value);
    const total = items.reduce((sum, item) => sum + item.value, 0);
    const totalText = formatCompactNumber(total, locale).text;
    const dateLabel = formatMonitorDate(row.date, locale);

    return (
        <div className="pointer-events-none min-w-[200px] max-w-[300px] rounded-2xl border border-white/12 bg-zinc-950/92 px-3.5 py-3 text-xs text-zinc-100 shadow-2xl backdrop-blur-xl">
            <div
                className="mb-2 border-b border-white/10 pb-2 font-semibold text-white"
                title={`${formatInteger(total, locale)} tokens`}
            >
                {t('tooltipTitle', { date: dateLabel, tokens: totalText })}
            </div>
            {items.length === 0 ? (
                <div className="text-zinc-400">{t('allHidden')}</div>
            ) : (
                <div className="flex flex-col gap-1.5">
                    {items.map((item) => {
                        const compact = formatCompactNumber(item.value, locale).text;
                        const zero = item.value === 0;
                        return (
                            <div key={item.id} className="flex items-center justify-between gap-4">
                                <span className="flex min-w-0 items-center gap-2">
                                    <span
                                        aria-hidden="true"
                                        className="size-2 shrink-0 rounded-full"
                                        style={{ backgroundColor: item.color }}
                                    />
                                    <span className={cn('truncate', zero ? 'text-zinc-500' : 'text-zinc-300')} title={item.name}>
                                        {item.name}
                                    </span>
                                </span>
                                <span
                                    className={cn('shrink-0 tabular-nums', zero ? 'text-zinc-500' : 'font-medium text-white')}
                                    title={`${formatInteger(item.value, locale)} tokens`}
                                >
                                    {compact}
                                </span>
                            </div>
                        );
                    })}
                </div>
            )}
        </div>
    );
}
