import type { ReactNode } from 'react';
import {
    Activity,
    ArrowDownToLine,
    ArrowUpFromLine,
    CircleCheck,
    CircleDollarSign,
    Coins,
    Database,
    type LucideIcon,
} from 'lucide-react';
import { useLocale, useTranslations } from 'use-intl';
import type { TokenMonitorSummary } from '@/api/monitor';
import { cn } from '@/lib/utils';
import {
    formatCompactNumber,
    formatCost,
    formatDateRange,
    formatFullCost,
    formatInteger,
    formatPercentValue,
    toFiniteNumber,
} from './utils';

type SummaryCardsProps = {
    summary: TokenMonitorSummary;
    startDate: string;
    endDate: string;
};

// SummaryCards 展示所选区间的 7 项汇总指标：总 Token 作为主卡片，其余 6 项为等宽指标格。
export function SummaryCards({ summary, startDate, endDate }: SummaryCardsProps) {
    const t = useTranslations('monitor.summary');
    const locale = useLocale();

    const total = toFiniteNumber(summary.total_tokens);
    const input = toFiniteNumber(summary.input_tokens);
    const output = toFiniteNumber(summary.output_tokens);
    const cached = toFiniteNumber(summary.cached_tokens);
    const requests = toFiniteNumber(summary.requests);
    const success = toFiniteNumber(summary.success);
    const failed = toFiniteNumber(summary.failed);
    const cost = toFiniteNumber(summary.cost);

    const totalCompact = formatCompactNumber(total, locale);
    const inputCompact = formatCompactNumber(input, locale);
    const outputCompact = formatCompactNumber(output, locale);
    const cachedCompact = formatCompactNumber(cached, locale);
    const requestsCompact = formatCompactNumber(requests, locale);
    const successCompact = formatCompactNumber(success, locale).text;
    const failedCompact = formatCompactNumber(failed, locale).text;

    const range = formatDateRange(startDate, endDate, locale);
    const requestDenominator = requests > 0 ? requests : success + failed;
    const rateValue = requestDenominator > 0 ? (success / requestDenominator) * 100 : null;
    const rateText = rateValue === null ? t('noData') : formatPercentValue(rateValue, 2).replace(/%$/, '');
    const rateUnit = rateValue === null ? '' : '%';

    const shareOfTotal = (part: number): string => {
        if (total <= 0) return t('noData');
        return t('ofTotal', { percent: formatPercentValue((part / total) * 100, 1).replace(/%$/, '') });
    };

    const requestsSub = t('requestsSub', { success: successCompact, failed: failedCompact });
    const successSub =
        requestDenominator > 0
            ? t('successSub', {
                  success: formatCompactNumber(success, locale).text,
                  total: formatCompactNumber(requestDenominator, locale).text,
              })
            : t('noRequests');
    const costSub = requests > 0 ? t('perRequest', { cost: formatCost(cost / requests) }) : t('noData');

    return (
        <section
            aria-label={t('title')}
            className="@container rounded-3xl border border-border bg-card p-4 text-card-foreground sm:p-5"
        >
            <div className="grid grid-cols-2 gap-3 @3xl:grid-cols-4">
                <div
                    className="relative col-span-2 flex min-w-0 flex-col justify-between gap-4 overflow-hidden rounded-2xl border border-primary/25 bg-gradient-to-br from-primary/10 via-card/60 to-accent/5 p-4 transition-colors hover:border-primary/40"
                    title={`${formatInteger(total, locale)} tokens`}
                >
                    <div
                        aria-hidden="true"
                        className="pointer-events-none absolute -top-10 -right-10 size-32 rounded-full bg-primary/15 blur-2xl"
                    />
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="flex items-center gap-2 text-xs font-medium text-muted-foreground">
                            <span className="flex size-7 shrink-0 items-center justify-center rounded-xl bg-primary/10 text-primary">
                                <Coins aria-hidden="true" className="size-3.5" />
                            </span>
                            {t('totalTokens')}
                        </span>
                        {range && <span className="text-[11px] tabular-nums text-muted-foreground">{range}</span>}
                    </div>
                    <div className="min-w-0">
                        <p className="flex items-baseline gap-1 text-3xl font-semibold tracking-tight tabular-nums sm:text-4xl">
                            <span className="truncate">{totalCompact.value}</span>
                            {totalCompact.unit && (
                                <span className="shrink-0 text-lg font-medium text-muted-foreground sm:text-xl">{totalCompact.unit}</span>
                            )}
                        </p>
                        <p className="mt-1 truncate text-[11px] tabular-nums text-muted-foreground">
                            {formatInteger(total, locale)} tokens
                        </p>
                    </div>
                </div>

                <MetricTile
                    label={t('inputTokens')}
                    icon={ArrowDownToLine}
                    iconClassName="bg-sky-500/10 text-sky-600 dark:text-sky-400"
                    value={inputCompact.value}
                    unit={inputCompact.unit}
                    sub={shareOfTotal(input)}
                    title={`${formatInteger(input, locale)} tokens`}
                />
                <MetricTile
                    label={t('outputTokens')}
                    icon={ArrowUpFromLine}
                    iconClassName="bg-violet-500/10 text-violet-600 dark:text-violet-400"
                    value={outputCompact.value}
                    unit={outputCompact.unit}
                    sub={shareOfTotal(output)}
                    title={`${formatInteger(output, locale)} tokens`}
                />
                <MetricTile
                    label={t('cachedTokens')}
                    icon={Database}
                    iconClassName="bg-amber-500/10 text-amber-600 dark:text-amber-400"
                    value={cachedCompact.value}
                    unit={cachedCompact.unit}
                    sub={shareOfTotal(cached)}
                    title={`${formatInteger(cached, locale)} tokens`}
                />
                <MetricTile
                    label={t('requests')}
                    icon={Activity}
                    iconClassName="bg-emerald-500/10 text-emerald-600 dark:text-emerald-400"
                    value={requestsCompact.value}
                    unit={requestsCompact.unit}
                    sub={requestsSub}
                    title={`${formatInteger(requests, locale)} · ${requestsSub}`}
                />
                <MetricTile
                    label={t('successRate')}
                    icon={CircleCheck}
                    iconClassName="bg-teal-500/10 text-teal-600 dark:text-teal-400"
                    value={rateText}
                    unit={rateUnit}
                    sub={successSub}
                    title={successSub}
                />
                <MetricTile
                    label={t('cost')}
                    icon={CircleDollarSign}
                    iconClassName="bg-rose-500/10 text-rose-600 dark:text-rose-400"
                    value={formatCost(cost)}
                    sub={costSub}
                    title={formatFullCost(cost)}
                />
            </div>
        </section>
    );
}

type MetricTileProps = {
    label: string;
    icon: LucideIcon;
    iconClassName: string;
    value: string;
    unit?: string;
    sub: ReactNode;
    title?: string;
};

function MetricTile({ label, icon: Icon, iconClassName, value, unit, sub, title }: MetricTileProps) {
    return (
        <div
            className="flex min-w-0 flex-col justify-between gap-2 rounded-2xl border border-border/60 bg-background/45 p-3.5 transition-all duration-200 hover:border-primary/30 hover:bg-background/70 dark:bg-white/[0.03] dark:hover:bg-white/[0.055]"
            title={title}
        >
            <span className="flex min-w-0 items-center gap-2 text-xs text-muted-foreground">
                <span className={cn('flex size-6 shrink-0 items-center justify-center rounded-lg', iconClassName)}>
                    <Icon aria-hidden="true" className="size-3.5" />
                </span>
                <span className="truncate">{label}</span>
            </span>
            <span className="flex min-w-0 flex-col">
                <span className="flex items-baseline gap-0.5 truncate text-xl font-semibold tabular-nums tracking-tight text-card-foreground">
                    <span className="truncate">{value}</span>
                    {unit && <span className="shrink-0 text-sm font-medium text-muted-foreground">{unit}</span>}
                </span>
                <span className="truncate text-[11px] tabular-nums text-muted-foreground">{sub}</span>
            </span>
        </div>
    );
}
