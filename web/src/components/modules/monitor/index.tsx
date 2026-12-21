import { useState } from 'react';
import {
    ChartLine,
    CircleAlert,
    FolderTree,
    KeyRound,
    Loader2,
    RefreshCw,
} from 'lucide-react';
import { useLocale, useTranslations } from 'use-intl';
import {
    useTokenMonitor,
    type TokenMonitorDays,
    type TokenMonitorDimension,
    type TokenMonitorSummary,
} from '@/api/monitor';
import { Button } from '@/components/ui/button';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';
import { SummaryCards } from './SummaryCards';
import { TokenDetailTable } from './TokenDetailTable';
import { TokenTrendChart } from './TokenTrendChart';
import { formatMonitorClock, toFiniteNumber } from './utils';

const PERIOD_OPTIONS: TokenMonitorDays[] = [7, 14, 30];

function isDimension(value: string): value is TokenMonitorDimension {
    return value === 'group' || value === 'key';
}

function isPeriod(value: number): value is TokenMonitorDays {
    return value === 7 || value === 14 || value === 30;
}

// hasSummaryActivity 判断区间内是否存在任何 Token/请求记录；全为 0 时页面展示友好空状态。
function hasSummaryActivity(summary: TokenMonitorSummary | undefined): boolean {
    if (!summary) return false;
    return (
        toFiniteNumber(summary.total_tokens) > 0 ||
        toFiniteNumber(summary.input_tokens) > 0 ||
        toFiniteNumber(summary.output_tokens) > 0 ||
        toFiniteNumber(summary.cached_tokens) > 0 ||
        toFiniteNumber(summary.requests) > 0 ||
        toFiniteNumber(summary.success) > 0 ||
        toFiniteNumber(summary.failed) > 0 ||
        toFiniteNumber(summary.cost) > 0
    );
}

// Monitor 渲染 Token 监控页：维度/时间范围切换、汇总指标、每日趋势折线图与明细表。
export function Monitor() {
    const t = useTranslations('monitor');
    const locale = useLocale();
    const [dimension, setDimension] = useState<TokenMonitorDimension>('group');
    const [days, setDays] = useState<TokenMonitorDays>(7);

    const {
        data,
        error,
        isError,
        isFetching,
        isPending,
        refetch,
        dataUpdatedAt,
    } = useTokenMonitor({ dimension, days });

    const errorMessage = error instanceof Error ? error.message : error ? String(error) : '';
    const updatedLabel = isPending ? '' : formatMonitorClock(dataUpdatedAt, locale);
    const hasActivity =
        hasSummaryActivity(data?.summary) ||
        (data?.series.some(
            (item) => toFiniteNumber(item.total_tokens) > 0 || toFiniteNumber(item.requests) > 0
        ) ??
            false);

    return (
        <div className="@container h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-4">
            <div className="space-y-4">
                <section className="rounded-3xl border border-border bg-card p-4 text-card-foreground sm:p-5">
                    <div className="flex flex-col gap-4 lg:flex-row lg:items-center lg:justify-between">
                        <div className="flex min-w-0 items-start gap-3">
                            <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl bg-primary/10 text-primary">
                                <ChartLine aria-hidden="true" className="size-5" />
                            </span>
                            <div className="min-w-0">
                                <h1 className="text-lg leading-tight font-semibold sm:text-xl">{t('title')}</h1>
                                <p className="mt-1 text-xs text-muted-foreground sm:text-sm">{t('subtitle')}</p>
                                {updatedLabel && (
                                    <p className="mt-1 text-[11px] tabular-nums text-muted-foreground/80">
                                        {t('updatedAt', { time: updatedLabel })}
                                    </p>
                                )}
                            </div>
                        </div>

                        <div className="flex flex-wrap items-center gap-2">
                            <Tabs
                                value={dimension}
                                onValueChange={(value) => {
                                    if (isDimension(value)) setDimension(value);
                                }}
                            >
                                <TabsList aria-label={t('dimension.label')}>
                                    <TabsTrigger value="group" className="gap-1.5 px-2.5 text-xs sm:text-sm">
                                        <FolderTree aria-hidden="true" className="size-3.5" />
                                        {t('dimension.group')}
                                    </TabsTrigger>
                                    <TabsTrigger value="key" className="gap-1.5 px-2.5 text-xs sm:text-sm">
                                        <KeyRound aria-hidden="true" className="size-3.5" />
                                        {t('dimension.key')}
                                    </TabsTrigger>
                                </TabsList>
                            </Tabs>

                            <Tabs
                                value={String(days)}
                                onValueChange={(value) => {
                                    const next = Number(value);
                                    if (isPeriod(next)) setDays(next);
                                }}
                            >
                                <TabsList aria-label={t('period.label')}>
                                    {PERIOD_OPTIONS.map((option) => (
                                        <TabsTrigger key={option} value={String(option)} className="px-2.5 text-xs sm:text-sm">
                                            {t('period.days', { days: option })}
                                        </TabsTrigger>
                                    ))}
                                </TabsList>
                            </Tabs>

                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                onClick={() => void refetch()}
                                disabled={isFetching}
                                className="h-9 rounded-xl px-3"
                                aria-label={t('refresh')}
                            >
                                <RefreshCw aria-hidden="true" className={cn('size-3.5', isFetching && 'animate-spin')} />
                                <span className="text-xs sm:text-sm">{t('refresh')}</span>
                            </Button>
                        </div>
                    </div>
                </section>

                {isPending ? (
                    <LoadingCard label={t('loading')} />
                ) : isError && !data ? (
                    <ErrorCard
                        title={t('error')}
                        message={errorMessage}
                        retryLabel={t('retry')}
                        onRetry={() => void refetch()}
                    />
                ) : data ? (
                    <>
                        {isError && (
                            <InlineError
                                title={t('error')}
                                message={errorMessage}
                                retryLabel={t('retry')}
                                onRetry={() => void refetch()}
                            />
                        )}
                        <SummaryCards
                            summary={data.summary}
                            startDate={data.start_date || data.days[0]?.date || ''}
                            endDate={data.end_date || data.days[data.days.length - 1]?.date || ''}
                        />
                        <TokenTrendChart data={data} dimension={dimension} />
                        <TokenDetailTable
                            series={data.series}
                            summary={data.summary}
                            dimension={dimension}
                            empty={data.series.length === 0 || !hasActivity}
                        />
                    </>
                ) : null}
            </div>
        </div>
    );
}

function LoadingCard({ label }: { label: string }) {
    return (
        <section className="flex min-h-[260px] flex-col items-center justify-center gap-3 rounded-3xl border border-border bg-card px-6 py-12 text-center text-card-foreground">
            <Loader2 aria-hidden="true" className="size-6 animate-spin text-primary" />
            <p className="text-sm text-muted-foreground">{label}</p>
        </section>
    );
}

type ErrorCardProps = {
    title: string;
    message: string;
    retryLabel: string;
    onRetry: () => void;
};

function RetryButton({ label, onRetry }: { label: string; onRetry: () => void }) {
    return (
        <Button type="button" variant="outline" size="sm" onClick={onRetry} className="rounded-xl">
            <RefreshCw aria-hidden="true" className="size-3.5" />
            {label}
        </Button>
    );
}

function ErrorCard({ title, message, retryLabel, onRetry }: ErrorCardProps) {
    return (
        <section className="flex flex-col items-center justify-center gap-3 rounded-3xl border border-destructive/30 bg-card px-6 py-12 text-center text-card-foreground">
            <span className="flex size-11 items-center justify-center rounded-2xl bg-destructive/10 text-destructive">
                <CircleAlert aria-hidden="true" className="size-5" />
            </span>
            <div className="min-w-0">
                <p className="text-sm font-medium">{title}</p>
                {message && <p className="mt-1 max-w-md text-xs break-words text-muted-foreground">{message}</p>}
            </div>
            <RetryButton label={retryLabel} onRetry={onRetry} />
        </section>
    );
}

function InlineError({
    title,
    message,
    retryLabel,
    onRetry,
}: {
    title: string;
    message: string;
    retryLabel: string;
    onRetry: () => void;
}) {
    return (
        <section className="flex flex-col gap-2 rounded-2xl border border-destructive/30 bg-destructive/5 px-4 py-3 text-xs text-destructive sm:flex-row sm:items-center sm:justify-between">
            <span className="flex min-w-0 items-center gap-2">
                <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
                <span className="min-w-0 break-words">
                    {title}
                    {message ? `: ${message}` : ''}
                </span>
            </span>
            <RetryButton label={retryLabel} onRetry={onRetry} />
        </section>
    );
}
