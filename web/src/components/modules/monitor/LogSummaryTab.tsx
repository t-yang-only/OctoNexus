import { useMemo, useState } from 'react';
import { RefreshCw, Timer } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useLogSummary } from '@/api/log';
import { LogSummaryPanel } from '@/components/modules/log/summary';
import { Button } from '@/components/ui/button';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';

type SummaryRange = '1h' | '24h' | '7d' | '30d' | 'all';

const RANGE_SECONDS: Record<Exclude<SummaryRange, 'all'>, number> = {
    '1h': 3600,
    '24h': 86400,
    '7d': 7 * 86400,
    '30d': 30 * 86400,
};

const RANGE_OPTIONS: SummaryRange[] = ['1h', '24h', '7d', '30d', 'all'];

// LogSummaryTab 在监控页承载从日志页迁移过来的「调用汇总」面板，完整展开不截断。
export function LogSummaryTab() {
    const t = useTranslations('monitor.logSummary');
    const tRange = useTranslations('log.filters.range');
    const [range, setRange] = useState<SummaryRange>('24h');
    const [anchorSec, setAnchorSec] = useState(() => Math.floor(Date.now() / 1000));

    const query = useMemo(() => {
        if (range === 'all') return {};
        return { start_at: anchorSec - RANGE_SECONDS[range], end_at: anchorSec };
    }, [range, anchorSec]);

    const { data, isFetching, refetch } = useLogSummary(query, false);

    const handleRefresh = () => {
        setAnchorSec(Math.floor(Date.now() / 1000));
        void refetch();
    };

    return (
        <div className="space-y-4">
            <section className="rounded-3xl border border-border bg-card px-4 py-3.5 text-card-foreground sm:px-5">
                <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                    <div className="flex min-w-0 items-center gap-3">
                        <span className="flex size-9 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary">
                            <Timer aria-hidden="true" className="size-4.5" />
                        </span>
                        <div className="min-w-0">
                            <h2 className="text-base font-semibold tracking-tight sm:text-lg">{t('title')}</h2>
                            <p className="mt-0.5 text-xs text-muted-foreground">{t('subtitle')}</p>
                        </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                        <Tabs
                            value={range}
                            onValueChange={(value) => {
                                if (RANGE_OPTIONS.includes(value as SummaryRange)) {
                                    setRange(value as SummaryRange);
                                    setAnchorSec(Math.floor(Date.now() / 1000));
                                }
                            }}
                        >
                            <TabsList>
                                {RANGE_OPTIONS.map((option) => (
                                    <TabsTrigger key={option} value={option} className="px-2.5 text-xs">
                                        {tRange(option)}
                                    </TabsTrigger>
                                ))}
                            </TabsList>
                        </Tabs>

                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            onClick={handleRefresh}
                            disabled={isFetching}
                            className="h-9 rounded-xl px-3 text-xs"
                        >
                            <RefreshCw aria-hidden="true" className={cn('size-3.5', isFetching && 'animate-spin')} />
                            {t('refresh')}
                        </Button>
                    </div>
                </div>
            </section>

            <LogSummaryPanel
                summary={data}
                loading={isFetching}
                range={{ start_at: query.start_at, end_at: query.end_at ?? anchorSec }}
                collapsed={false}
                fullHeight
            />
        </div>
    );
}
