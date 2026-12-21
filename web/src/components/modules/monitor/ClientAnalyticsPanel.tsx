import { useMemo, useState } from 'react';
import {
    Activity,
    AlertTriangle,
    Globe,
    Laptop,
    Loader2,
    RefreshCw,
    Search,
    Terminal,
    X,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import {
    useClientAnalyticsMonitor,
    type StatusMonitorDays,
} from '@/api/monitor';
import { CopyIconButton } from '@/components/common/CopyButton';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn, formatCount, formatMoney, formatTime } from '@/lib/utils';

const CLIENT_PERIODS: StatusMonitorDays[] = [1, 7, 15, 30];

function formatSeenAt(unixSec: number): string {
    if (!unixSec) return '--';
    const date = new Date(unixSec * 1000);
    if (Number.isNaN(date.getTime())) return '--';
    return date.toLocaleString(undefined, {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
    });
}

function clientBadgeColor(type: string): string {
    const lower = type.toLowerCase();
    if (lower.includes('claude')) return 'bg-amber-500/15 text-amber-600 dark:text-amber-300 border-amber-500/25';
    if (lower.includes('codex') || lower.includes('openai')) return 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-300 border-emerald-500/25';
    if (lower.includes('cursor') || lower.includes('windsurf') || lower.includes('cline') || lower.includes('roo')) {
        return 'bg-sky-500/15 text-sky-600 dark:text-sky-300 border-sky-500/25';
    }
    if (lower.includes('cherry') || lower.includes('lobe') || lower.includes('chat')) {
        return 'bg-violet-500/15 text-violet-600 dark:text-violet-300 border-violet-500/25';
    }
    if (lower.includes('curl') || lower.includes('python') || lower.includes('go') || lower.includes('node')) {
        return 'bg-cyan-500/15 text-cyan-600 dark:text-cyan-300 border-cyan-500/25';
    }
    return 'bg-muted/70 text-muted-foreground border-border/60';
}

// ClientAnalyticsPanel 展示调用 IP 与客户端类型的聚合统计与检索明细。
export function ClientAnalyticsPanel() {
    const t = useTranslations('monitor.clients');
    const [days, setDays] = useState<StatusMonitorDays>(7);
    const [search, setSearch] = useState('');

    const { data, isPending, isFetching, isError, error, refetch } = useClientAnalyticsMonitor(days);

    const filteredIPs = useMemo(() => {
        const list = data?.by_client_ip ?? [];
        const q = search.trim().toLowerCase();
        if (!q) return list;
        return list.filter((row) =>
            [row.client_ip, row.top_client_type, row.top_model, row.top_api_key, ...(row.client_types ?? [])]
                .filter(Boolean)
                .join(' ')
                .toLowerCase()
                .includes(q),
        );
    }, [data, search]);

    const summary = data?.summary;
    const avgLatencyFmt = formatTime(summary?.avg_latency_ms ?? 0).formatted;
    const costFmt = formatMoney(summary?.cost ?? 0).formatted;

    return (
        <div className="space-y-4">
            {/* 头部控制栏 */}
            <section className="rounded-3xl border border-border bg-card px-4 py-3.5 text-card-foreground sm:px-5">
                <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                    <div className="flex min-w-0 items-center gap-3">
                        <span className="flex size-9 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary">
                            <Globe aria-hidden="true" className="size-4.5" />
                        </span>
                        <div className="min-w-0">
                            <h2 className="text-base font-semibold tracking-tight sm:text-lg">{t('title')}</h2>
                            <p className="mt-0.5 text-xs text-muted-foreground">{t('subtitle')}</p>
                        </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                        <Tabs
                            value={String(days)}
                            onValueChange={(value) => {
                                const next = Number(value) as StatusMonitorDays;
                                if (CLIENT_PERIODS.includes(next)) setDays(next);
                            }}
                        >
                            <TabsList>
                                {CLIENT_PERIODS.map((d) => (
                                    <TabsTrigger key={d} value={String(d)} className="px-2.5 text-xs">
                                        {d === 1 ? t('period24h') : t('periodDays', { days: d })}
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
                            className="h-9 rounded-xl px-3 text-xs"
                        >
                            <RefreshCw aria-hidden="true" className={cn('size-3.5', isFetching && 'animate-spin')} />
                            {t('refresh')}
                        </Button>
                    </div>
                </div>
            </section>

            {isPending ? (
                <div className="flex min-h-[240px] flex-col items-center justify-center gap-2 rounded-3xl border border-border bg-card py-12 text-sm text-muted-foreground">
                    <Loader2 aria-hidden="true" className="size-6 animate-spin text-primary" />
                    <span>{t('loading')}</span>
                </div>
            ) : isError && !data ? (
                <div className="flex flex-col items-center justify-center gap-2 rounded-3xl border border-destructive/30 bg-card px-6 py-12 text-center text-sm text-destructive">
                    <span>{t('error')}</span>
                    <span className="text-xs text-muted-foreground">{error instanceof Error ? error.message : ''}</span>
                    <Button type="button" variant="outline" size="sm" onClick={() => void refetch()} className="mt-1 rounded-xl">
                        {t('retry')}
                    </Button>
                </div>
            ) : data && summary ? (
                <>
                    {/* 4 格汇总指标 */}
                    <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
                        <div className="rounded-3xl border border-border bg-card p-4">
                            <div className="flex items-center gap-2 text-xs text-muted-foreground">
                                <Activity aria-hidden="true" className="size-3.5 text-primary" />
                                <span>{t('kpi.totalRequests')}</span>
                            </div>
                            <div className="mt-2 text-2xl font-bold tabular-nums text-card-foreground">
                                {summary.total_requests.toLocaleString()}
                            </div>
                            <div className="mt-1 text-[11px] tabular-nums text-muted-foreground">
                                {t('kpi.requestsSub', { success: summary.success, failed: summary.failed + summary.canceled })}
                            </div>
                        </div>

                        <div className="rounded-3xl border border-border bg-card p-4">
                            <div className="flex items-center gap-2 text-xs text-muted-foreground">
                                <Globe aria-hidden="true" className="size-3.5 text-sky-400" />
                                <span>{t('kpi.uniqueIps')}</span>
                            </div>
                            <div className="mt-2 text-2xl font-bold tabular-nums text-card-foreground">
                                {summary.unique_ips.toLocaleString()}
                            </div>
                            <div className="mt-1 text-[11px] tabular-nums text-muted-foreground">
                                {t('kpi.ipsSub', { rows: data.by_client_ip.length })}
                            </div>
                        </div>

                        <div className="rounded-3xl border border-border bg-card p-4">
                            <div className="flex items-center gap-2 text-xs text-muted-foreground">
                                <Laptop aria-hidden="true" className="size-3.5 text-violet-400" />
                                <span>{t('kpi.clientTypes')}</span>
                            </div>
                            <div className="mt-2 text-2xl font-bold tabular-nums text-card-foreground">
                                {summary.unique_client_types.toLocaleString()}
                            </div>
                            <div className="mt-1 truncate text-[11px] text-muted-foreground">
                                {data.by_client_type[0]
                                    ? t('kpi.topClient', { name: data.by_client_type[0].client_type, share: data.by_client_type[0].share.toFixed(1) })
                                    : t('noData')}
                            </div>
                        </div>

                        <div className="rounded-3xl border border-border bg-card p-4">
                            <div className="flex items-center gap-2 text-xs text-muted-foreground">
                                <AlertTriangle aria-hidden="true" className="size-3.5 text-amber-400" />
                                <span>{t('kpi.errorRate')}</span>
                            </div>
                            <div className={cn(
                                'mt-2 text-2xl font-bold tabular-nums',
                                summary.error_rate === 0
                                    ? 'text-emerald-500 dark:text-emerald-400'
                                    : summary.error_rate < 5
                                        ? 'text-amber-500 dark:text-amber-400'
                                        : 'text-rose-500 dark:text-rose-400',
                            )}>
                                {summary.total_requests > 0 ? `${summary.error_rate.toFixed(2)}%` : '--'}
                            </div>
                            <div className="mt-1 text-[11px] tabular-nums text-muted-foreground">
                                {t('kpi.latencyAndCost', {
                                    latency: `${avgLatencyFmt.value}${avgLatencyFmt.unit}`,
                                    cost: `${costFmt.unit}${costFmt.value}`,
                                })}
                            </div>
                        </div>
                    </div>

                    {/* 客户端类型分布 */}
                    <section className="rounded-3xl border border-border bg-card p-4 text-card-foreground sm:p-5">
                        <div className="mb-3 flex items-center justify-between gap-2">
                            <div className="flex items-center gap-2">
                                <Terminal aria-hidden="true" className="size-4 text-primary" />
                                <h3 className="text-sm font-semibold sm:text-base">{t('types.title')}</h3>
                            </div>
                            <span className="text-xs text-muted-foreground">
                                {t('types.count', { count: data.by_client_type.length })}
                            </span>
                        </div>

                        {data.by_client_type.length === 0 ? (
                            <div className="rounded-2xl border border-dashed border-border/70 py-8 text-center text-xs text-muted-foreground">
                                {t('empty')}
                            </div>
                        ) : (
                            <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3">
                                {data.by_client_type.map((item) => {
                                    const tok = formatCount(item.total_tokens).formatted;
                                    const c = formatMoney(item.cost).formatted;
                                    const lat = formatTime(item.avg_latency_ms).formatted;
                                    return (
                                        <div
                                            key={item.client_type}
                                            className="flex flex-col gap-2.5 rounded-2xl border border-border/60 bg-background/50 p-3.5 transition-colors hover:border-primary/35 dark:bg-white/[0.025]"
                                        >
                                            <div className="flex items-center justify-between gap-2">
                                                <span className={cn('inline-flex items-center rounded-lg border px-2 py-0.5 text-xs font-semibold', clientBadgeColor(item.client_type))}>
                                                    {item.client_type}
                                                </span>
                                                <span className="text-xs font-semibold tabular-nums text-card-foreground">
                                                    {item.requests.toLocaleString()} {t('reqUnit')}
                                                    <span className="ml-1.5 font-normal text-muted-foreground">
                                                        ({item.share.toFixed(1)}%)
                                                    </span>
                                                </span>
                                            </div>

                                            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted/60">
                                                <div
                                                    className="h-full rounded-full bg-gradient-to-r from-primary/80 to-accent/85"
                                                    style={{ width: `${Math.max(2, Math.min(100, item.share))}%` }}
                                                />
                                            </div>

                                            <div className="grid grid-cols-3 gap-2 text-[11px] tabular-nums text-muted-foreground">
                                                <div>
                                                    <div className="text-[10px] opacity-75">{t('col.errorRate')}</div>
                                                    <div className={cn(
                                                        'font-medium',
                                                        item.error_rate === 0
                                                            ? 'text-emerald-500 dark:text-emerald-400'
                                                            : item.error_rate < 5
                                                                ? 'text-amber-500 dark:text-amber-400'
                                                                : 'text-rose-500 dark:text-rose-400',
                                                    )}>
                                                        {item.error_rate.toFixed(1)}%
                                                    </div>
                                                </div>
                                                <div>
                                                    <div className="text-[10px] opacity-75">{t('col.avgLatency')}</div>
                                                    <div className="font-medium text-foreground">{lat.value}{lat.unit}</div>
                                                </div>
                                                <div>
                                                    <div className="text-[10px] opacity-75">{t('col.speed')}</div>
                                                    <div className="font-medium text-foreground">
                                                        {item.avg_tps > 0 ? `${item.avg_tps.toFixed(1)} t/s` : '--'}
                                                    </div>
                                                </div>
                                            </div>

                                            <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 border-t border-border/50 pt-2 text-[11px] text-muted-foreground">
                                                <span className="truncate" title={item.top_model}>
                                                    {t('types.topModel')}: <span className="font-mono text-foreground">{item.top_model || '--'}</span>
                                                </span>
                                                <span className="shrink-0 tabular-nums">
                                                    {item.unique_ips} IP · {tok.value}{tok.unit} · {c.unit}{c.value}
                                                </span>
                                            </div>
                                        </div>
                                    );
                                })}
                            </div>
                        )}
                    </section>

                    {/* 调用 IP 统计明细表 */}
                    <section className="rounded-3xl border border-border bg-card p-4 text-card-foreground sm:p-5">
                        <div className="mb-3 flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
                            <div>
                                <h3 className="text-sm font-semibold sm:text-base">{t('ips.title')}</h3>
                                <p className="text-xs text-muted-foreground">
                                    {t('ips.subtitle', { count: filteredIPs.length })}
                                </p>
                            </div>
                            <div className="relative w-full sm:w-64">
                                <Search aria-hidden="true" className="pointer-events-none absolute left-3 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                                <Input
                                    value={search}
                                    onChange={(e) => setSearch(e.target.value)}
                                    placeholder={t('ips.searchPlaceholder')}
                                    className="h-9 rounded-xl pl-8 pr-8 text-xs"
                                />
                                {search && (
                                    <button
                                        type="button"
                                        onClick={() => setSearch('')}
                                        className="absolute right-2.5 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                                    >
                                        <X aria-hidden="true" className="size-3.5" />
                                    </button>
                                )}
                            </div>
                        </div>

                        {filteredIPs.length === 0 ? (
                            <div className="rounded-2xl border border-dashed border-border/70 py-10 text-center text-xs text-muted-foreground">
                                {search ? t('ips.noMatch') : t('empty')}
                            </div>
                        ) : (
                            <div className="overflow-x-auto">
                                <table className="w-full min-w-[780px] border-collapse text-left text-xs">
                                    <thead>
                                        <tr className="border-b border-border/70 text-[11px] font-medium text-muted-foreground">
                                            <th className="py-2.5 pr-3">{t('col.ip')}</th>
                                            <th className="px-3 py-2.5">{t('col.clientType')}</th>
                                            <th className="px-3 py-2.5">{t('col.topModel')}</th>
                                            <th className="px-3 py-2.5 text-right">{t('col.requests')}</th>
                                            <th className="px-3 py-2.5 text-right">{t('col.errorRate')}</th>
                                            <th className="px-3 py-2.5 text-right">{t('col.avgLatency')}</th>
                                            <th className="px-3 py-2.5 text-right">{t('col.tokens')}</th>
                                            <th className="px-3 py-2.5 text-right">{t('col.cost')}</th>
                                            <th className="py-2.5 pl-3 text-right">{t('col.lastSeen')}</th>
                                        </tr>
                                    </thead>
                                    <tbody className="divide-y divide-border/50">
                                        {filteredIPs.map((row) => {
                                            const tok = formatCount(row.total_tokens).formatted;
                                            const cost = formatMoney(row.cost).formatted;
                                            const lat = formatTime(row.avg_latency_ms).formatted;
                                            const extraTypes = Math.max(0, (row.client_types?.length ?? 0) - 1);
                                            return (
                                                <tr key={row.client_ip} className="transition-colors hover:bg-muted/35">
                                                    <td className="py-2.5 pr-3">
                                                        <div className="flex items-center gap-1.5">
                                                            <span className="font-mono font-medium tabular-nums text-foreground">
                                                                {row.client_ip}
                                                            </span>
                                                            {row.client_ip !== 'Unknown' && (
                                                                <CopyIconButton
                                                                    text={row.client_ip}
                                                                    className="rounded p-0.5 text-muted-foreground/60 hover:bg-muted hover:text-foreground"
                                                                    copyIconClassName="size-3"
                                                                    checkIconClassName="size-3"
                                                                />
                                                            )}
                                                        </div>
                                                        {row.top_api_key && (
                                                            <div className="mt-0.5 text-[10px] text-muted-foreground">
                                                                Key: {row.top_api_key}
                                                            </div>
                                                        )}
                                                    </td>
                                                    <td className="px-3 py-2.5">
                                                        <div className="flex flex-wrap items-center gap-1">
                                                            <span className={cn('inline-flex items-center rounded-md border px-1.5 py-0 text-[11px] font-medium', clientBadgeColor(row.top_client_type || 'Unknown'))}>
                                                                {row.top_client_type || 'Unknown'}
                                                            </span>
                                                            {extraTypes > 0 && (
                                                                <Badge variant="outline" className="h-4 px-1 text-[10px] text-muted-foreground" title={row.client_types.join(', ')}>
                                                                    +{extraTypes}
                                                                </Badge>
                                                            )}
                                                        </div>
                                                    </td>
                                                    <td className="max-w-44 truncate px-3 py-2.5 font-mono text-[11px] text-muted-foreground" title={row.top_model}>
                                                        {row.top_model || '--'}
                                                    </td>
                                                    <td className="px-3 py-2.5 text-right tabular-nums">
                                                        <div className="font-semibold text-foreground">{row.requests.toLocaleString()}</div>
                                                        <div className="text-[10px] text-muted-foreground">{row.share.toFixed(1)}%</div>
                                                    </td>
                                                    <td className={cn(
                                                        'px-3 py-2.5 text-right font-medium tabular-nums',
                                                        row.error_rate === 0
                                                            ? 'text-emerald-500 dark:text-emerald-400'
                                                            : row.error_rate < 5
                                                                ? 'text-amber-500 dark:text-amber-400'
                                                                : 'text-rose-500 dark:text-rose-400',
                                                    )}>
                                                        {row.error_rate.toFixed(1)}%
                                                    </td>
                                                    <td className="px-3 py-2.5 text-right tabular-nums text-muted-foreground">
                                                        {lat.value}{lat.unit}
                                                    </td>
                                                    <td className="px-3 py-2.5 text-right tabular-nums text-muted-foreground">
                                                        {tok.value}{tok.unit}
                                                    </td>
                                                    <td className="px-3 py-2.5 text-right tabular-nums text-emerald-600 dark:text-emerald-400">
                                                        {cost.unit}{cost.value}
                                                    </td>
                                                    <td className="py-2.5 pl-3 text-right font-mono text-[11px] tabular-nums text-muted-foreground">
                                                        {formatSeenAt(row.last_seen_at)}
                                                    </td>
                                                </tr>
                                            );
                                        })}
                                    </tbody>
                                </table>
                            </div>
                        )}
                    </section>
                </>
            ) : null}
        </div>
    );
}
