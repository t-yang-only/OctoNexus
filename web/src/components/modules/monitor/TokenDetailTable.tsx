import { useMemo, useState } from 'react';
import { Search, X } from 'lucide-react';
import { useLocale, useTranslations } from 'use-intl';
import type { TokenMonitorDimension, TokenMonitorSeries, TokenMonitorSummary } from '@/api/monitor';
import { Input } from '@/components/ui/input';
import {
    formatCompactNumber,
    formatCost,
    formatFullCost,
    formatInteger,
    formatSharePercent,
    formatSuccessRate,
    getSeriesColor,
    sortSeriesByTokens,
    toFiniteNumber,
} from './utils';

type TokenDetailTableProps = {
    series: TokenMonitorSeries[];
    summary: TokenMonitorSummary;
    dimension: TokenMonitorDimension;
    empty: boolean;
};

const TOKEN_CELL_TITLE_SUFFIX = ' tokens';

// primaryName 在 Key 维度下把 Key 名作为主标题（渠道名放在副标题），让同名 Key 更容易区分。
function primaryName(item: TokenMonitorSeries, dimension: TokenMonitorDimension): string {
    if (dimension === 'key' && item.key_name) return item.key_name;
    return item.name || item.key_name || item.channel_name || item.id;
}

function secondaryName(item: TokenMonitorSeries, dimension: TokenMonitorDimension, primary: string): string | null {
    if (dimension !== 'key') return null;
    if (!item.channel_name || item.channel_name === primary) return null;
    return item.channel_name;
}

// TokenDetailTable 展示全部系列的明细（不受图表 Top 10 合并影响），支持按名称/渠道/Key 搜索。
export function TokenDetailTable({ series, summary, dimension, empty }: TokenDetailTableProps) {
    const t = useTranslations('monitor.table');
    const locale = useLocale();
    const [searchState, setSearchState] = useState<{ dimension: TokenMonitorDimension; query: string }>({
        dimension,
        query: '',
    });
    const query = searchState.dimension === dimension ? searchState.query : '';
    const setQuery = (value: string) => setSearchState({ dimension, query: value });

    const sortedSeries = useMemo(() => sortSeriesByTokens(series), [series]);

    // 颜色与折线图一致：按 total_tokens 降序的下标取调色板。
    const colorById = useMemo(
        () => new Map(sortedSeries.map((item, index) => [item.id, getSeriesColor(index)])),
        [sortedSeries]
    );

    const grandTotal = useMemo(() => {
        const seriesTotal = sortedSeries.reduce((sum, item) => sum + toFiniteNumber(item.total_tokens), 0);
        return seriesTotal > 0 ? seriesTotal : toFiniteNumber(summary.total_tokens);
    }, [sortedSeries, summary.total_tokens]);

    const normalizedQuery = query.trim().toLowerCase();
    const filteredSeries = useMemo(() => {
        if (!normalizedQuery) return sortedSeries;
        return sortedSeries.filter((item) =>
            [item.name, item.channel_name, item.key_name].some(
                (value) => typeof value === 'string' && value.toLowerCase().includes(normalizedQuery)
            )
        );
    }, [sortedSeries, normalizedQuery]);

    const hasRows = !empty && sortedSeries.length > 0;
    const nameHeader = dimension === 'key' ? t('nameKey') : t('nameGroup');

    const summaryRate = formatSuccessRate(summary.success, summary.requests) ?? t('noData');
    const summaryShare = toFiniteNumber(summary.total_tokens) > 0 ? '100%' : '0%';

    return (
        <section className="rounded-3xl border border-border bg-card text-card-foreground">
            <header className="flex flex-col gap-3 px-5 pt-5 pb-4 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0">
                    <h2 className="text-base font-semibold">{t('title')}</h2>
                    <p className="mt-0.5 text-xs text-muted-foreground">{t('subtitle', { count: sortedSeries.length })}</p>
                </div>
                {hasRows && (
                    <div className="relative w-full sm:w-64">
                        <Search
                            aria-hidden="true"
                            className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
                        />
                        <Input
                            type="text"
                            value={query}
                            onChange={(event) => setQuery(event.target.value)}
                            placeholder={t('searchPlaceholder')}
                            aria-label={t('searchLabel')}
                            className="h-8 rounded-xl pr-8 pl-8 text-xs md:text-xs"
                        />
                        {query && (
                            <button
                                type="button"
                                onClick={() => setQuery('')}
                                aria-label={t('clearSearch')}
                                title={t('clearSearch')}
                                className="absolute top-1/2 right-2 flex size-5 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                            >
                                <X aria-hidden="true" className="size-3.5" />
                            </button>
                        )}
                    </div>
                )}
            </header>

            {!hasRows ? (
                <div className="mx-5 mb-5 flex flex-col items-center justify-center gap-1 rounded-2xl border border-dashed border-border/70 px-4 py-10 text-center">
                    <p className="text-sm font-medium">{t('empty')}</p>
                    <p className="max-w-sm text-xs text-muted-foreground">{t('emptyHint')}</p>
                </div>
            ) : filteredSeries.length === 0 ? (
                <div className="mx-5 mb-5 flex flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-border/70 px-4 py-10 text-center">
                    <p className="text-sm font-medium">{t('noMatch')}</p>
                    <button
                        type="button"
                        onClick={() => setQuery('')}
                        className="text-xs font-medium text-primary underline-offset-4 hover:underline"
                    >
                        {t('clearSearch')}
                    </button>
                </div>
            ) : (
                <div className="overflow-x-auto px-2 pb-2 sm:px-3">
                    <table className="w-full min-w-[880px] border-collapse text-sm">
                        <thead>
                            <tr className="border-b border-border/60 bg-muted/30 text-xs text-muted-foreground dark:bg-white/[0.03]">
                                <th scope="col" className="px-3 py-2.5 text-left font-medium">
                                    {nameHeader}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('totalTokens')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('input')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('output')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('cached')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('requests')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('successRate')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('cost')}
                                </th>
                                <th scope="col" className="px-3 py-2.5 text-right font-medium">
                                    {t('share')}
                                </th>
                            </tr>
                        </thead>
                        <tbody>
                            {filteredSeries.map((item) => {
                                const color = colorById.get(item.id) ?? getSeriesColor(0);
                                const primary = primaryName(item, dimension);
                                const secondary = secondaryName(item, dimension, primary);
                                const totalTokens = toFiniteNumber(item.total_tokens);
                                const sharePercent = Number(
                                    (grandTotal > 0 ? Math.min(100, Math.max(0, (totalTokens / grandTotal) * 100)) : 0).toFixed(2)
                                );
                                const shareText = formatSharePercent(totalTokens, grandTotal, 1) ?? '0%';
                                const rateText = formatSuccessRate(item.success, item.requests) ?? t('noData');
                                const requestsText = formatCompactNumber(item.requests, locale);

                                return (
                                    <tr
                                        key={item.id}
                                        className="border-b border-border/40 transition-colors last:border-0 hover:bg-muted/35 dark:hover:bg-white/[0.035]"
                                    >
                                        <td className="px-3 py-2.5">
                                            <div className="flex items-center gap-2.5">
                                                <span
                                                    aria-hidden="true"
                                                    className="size-2.5 shrink-0 rounded-full"
                                                    style={{ backgroundColor: color }}
                                                />
                                                <div className="min-w-0">
                                                    <p
                                                        className="max-w-[240px] truncate font-medium text-card-foreground"
                                                        title={item.name || primary}
                                                    >
                                                        {primary}
                                                    </p>
                                                    {secondary && (
                                                        <p
                                                            className="max-w-[240px] truncate text-[11px] text-muted-foreground"
                                                            title={`${t('channel')}: ${item.channel_name}${item.key_name ? ` · ${t('key')}: ${item.key_name}` : ''}`}
                                                        >
                                                            {t('channel')}: {secondary}
                                                        </p>
                                                    )}
                                                </div>
                                            </div>
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right font-medium whitespace-nowrap tabular-nums"
                                            title={`${formatInteger(totalTokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                        >
                                            {formatCompactNumber(totalTokens, locale).text}
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right whitespace-nowrap tabular-nums text-card-foreground/85"
                                            title={`${formatInteger(item.input_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                        >
                                            {formatCompactNumber(item.input_tokens, locale).text}
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right whitespace-nowrap tabular-nums text-card-foreground/85"
                                            title={`${formatInteger(item.output_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                        >
                                            {formatCompactNumber(item.output_tokens, locale).text}
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right whitespace-nowrap tabular-nums text-card-foreground/85"
                                            title={`${formatInteger(item.cached_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                        >
                                            {formatCompactNumber(item.cached_tokens, locale).text}
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right whitespace-nowrap tabular-nums"
                                            title={formatInteger(item.requests, locale)}
                                        >
                                            {requestsText.text}
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right whitespace-nowrap tabular-nums"
                                            title={`${formatInteger(item.success, locale)} / ${formatInteger(item.requests, locale)}`}
                                        >
                                            {rateText}
                                        </td>
                                        <td
                                            className="px-3 py-2.5 text-right whitespace-nowrap tabular-nums"
                                            title={formatFullCost(item.cost)}
                                        >
                                            {formatCost(item.cost)}
                                        </td>
                                        <td className="px-3 py-2.5">
                                            <div className="flex items-center justify-end gap-2">
                                                <span className="w-11 text-right text-xs whitespace-nowrap tabular-nums text-muted-foreground">
                                                    {shareText}
                                                </span>
                                                <span className="h-1.5 w-14 shrink-0 overflow-hidden rounded-full bg-muted">
                                                    <span
                                                        className="block h-full rounded-full transition-[width] duration-300"
                                                        style={{ width: `${sharePercent}%`, backgroundColor: color }}
                                                    />
                                                </span>
                                            </div>
                                        </td>
                                    </tr>
                                );
                            })}
                        </tbody>
                        <tfoot>
                            <tr className="border-t border-border/70 text-xs font-semibold sm:text-sm">
                                <td className="px-3 py-3 text-left">{t('total')}</td>
                                <td
                                    className="px-3 py-3 text-right whitespace-nowrap tabular-nums"
                                    title={`${formatInteger(summary.total_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                >
                                    {formatCompactNumber(summary.total_tokens, locale).text}
                                </td>
                                <td
                                    className="px-3 py-3 text-right whitespace-nowrap tabular-nums"
                                    title={`${formatInteger(summary.input_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                >
                                    {formatCompactNumber(summary.input_tokens, locale).text}
                                </td>
                                <td
                                    className="px-3 py-3 text-right whitespace-nowrap tabular-nums"
                                    title={`${formatInteger(summary.output_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                >
                                    {formatCompactNumber(summary.output_tokens, locale).text}
                                </td>
                                <td
                                    className="px-3 py-3 text-right whitespace-nowrap tabular-nums"
                                    title={`${formatInteger(summary.cached_tokens, locale)}${TOKEN_CELL_TITLE_SUFFIX}`}
                                >
                                    {formatCompactNumber(summary.cached_tokens, locale).text}
                                </td>
                                <td
                                    className="px-3 py-3 text-right whitespace-nowrap tabular-nums"
                                    title={formatInteger(summary.requests, locale)}
                                >
                                    {formatCompactNumber(summary.requests, locale).text}
                                </td>
                                <td
                                    className="px-3 py-3 text-right whitespace-nowrap tabular-nums"
                                    title={`${formatInteger(summary.success, locale)} / ${formatInteger(summary.requests, locale)}`}
                                >
                                    {summaryRate}
                                </td>
                                <td className="px-3 py-3 text-right whitespace-nowrap tabular-nums" title={formatFullCost(summary.cost)}>
                                    {formatCost(summary.cost)}
                                </td>
                                <td className="px-3 py-3 text-right text-xs tabular-nums text-muted-foreground">{summaryShare}</td>
                            </tr>
                        </tfoot>
                    </table>
                </div>
            )}
        </section>
    );
}
