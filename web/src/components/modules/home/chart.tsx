import { useId, useMemo } from 'react';
import { Area, AreaChart, CartesianGrid, XAxis, YAxis } from 'recharts';
import { useTranslations } from 'use-intl';
import dayjs from 'dayjs';
import { useStatsDaily, useStatsHourly, useStatsTotal, type StatsMetricsFormatted } from '@/api/stats';
import { ChartContainer, ChartTooltip, ChartTooltipContent } from '@/components/ui/chart';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { AnimatedNumber } from '@/components/common/AnimatedNumber';
import { formatCount, formatMoney, formatTime } from '@/lib/utils';
import { useHomeViewStore, type ChartPeriod } from './store';

type Formatted = { value: string; unit: string };

// 顺序兼顾 2 / 4 / 7 列三种折行: 相邻两项、前四后三都是成组的。
const METRIC_KEYS = ['requests', 'tokens', 'inputTokens', 'outputTokens', 'cacheHit', 'cacheHitRate', 'waitTime'] as const;

type SummaryMetricKey = (typeof METRIC_KEYS)[number];

type MetricsRow = Record<SummaryMetricKey, Formatted | undefined>;

type HeroValue = {
    value: string | undefined;
    unit: string;
};

type ChartPoint = { date: string; total_cost: number };

const PERIOD_KEY: Record<ChartPeriod, 'today' | 'last7Days' | 'last30Days' | 'allTime'> = {
    '1': 'today',
    '7': 'last7Days',
    '30': 'last30Days',
    all: 'allTime',
};

// StatsChart 展示选定周期内的花费趋势、主花费数字以及 7 项汇总指标。
export function StatsChart() {
    const t = useTranslations('home.summary');

    const { data: statsTotal } = useStatsTotal();
    const { data: statsDaily } = useStatsDaily();
    const { data: statsHourly } = useStatsHourly();

    const period = useHomeViewStore((state) => state.chartPeriod);
    const setChartPeriod = useHomeViewStore((state) => state.setChartPeriod);
    // 屏内图表与分享舞台副本同时渲染时, 渐变 id 必须唯一, 避免 url(#id) 指向另一份 defs。
    const gradientId = `fillCost-${useId().replace(/[^a-zA-Z0-9]/g, '')}`;

    const sortedDaily = useMemo(() => {
        if (!statsDaily) return [];
        return [...statsDaily].sort((a, b) => a.date.localeCompare(b.date));
    }, [statsDaily]);

    const sortedHourly = useMemo(() => {
        if (!statsHourly) return undefined;
        return [...statsHourly].sort((a, b) => a.hour - b.hour);
    }, [statsHourly]);

    const { hero, metrics, chartData } = useMemo<{
        hero: HeroValue;
        metrics: MetricsRow;
        chartData: ChartPoint[];
    }>(() => {
        // rows: 当前时间档要求和的统计行; undefined 表示还没有数据, hero 显示「—」。
        let rows: StatsMetricsFormatted[] | undefined;
        let chartData: ChartPoint[];
        if (period === '1') {
            // 今日档: 聚合 statsHourly
            rows = sortedHourly;
            chartData = (sortedHourly ?? []).map((stat) => ({
                date: `${stat.hour}:00`,
                total_cost: stat.total_cost.raw,
            }));
        } else {
            // 7 / 30 天聚合 statsDaily; 累计档优先用 statsTotal, 否则 fallback 到 statsDaily 全量
            const daily = period === 'all' ? sortedDaily : sortedDaily.slice(-Number(period));
            chartData = daily.map((stat) => ({
                date: dayjs(stat.date).format('MM/DD'),
                total_cost: stat.total_cost.raw,
            }));
            if (period === 'all' && statsTotal) rows = [statsTotal];
            else if (daily.length > 0) rows = daily;
        }

        const sum = (key: keyof StatsMetricsFormatted) => (rows ?? []).reduce((acc, row) => acc + (row[key]?.raw ?? 0), 0);
        const input = sum('input_token');
        const cacheRead = sum('cache_read_token');
        return {
            hero: rows ? formatMoney(sum('total_cost')).formatted : { value: undefined, unit: '' },
            metrics: {
                requests: formatCount(sum('request_count')).formatted,
                tokens: formatCount(sum('total_token')).formatted,
                inputTokens: formatCount(input).formatted,
                outputTokens: formatCount(sum('output_token')).formatted,
                cacheHit: formatCount(cacheRead).formatted,
                // 命中率必须用求和后的值算, 不能对各行的比率取平均
                cacheHitRate: input > 0 ? { value: ((cacheRead / input) * 100).toFixed(2), unit: '%' } : undefined,
                waitTime: formatTime(sum('wait_time')).formatted,
            },
            chartData,
        };
    }, [period, statsTotal, sortedHourly, sortedDaily]);

    const chartConfig = useMemo(
        () => ({
            total_cost: { label: t('cost') },
        }),
        [t]
    );

    // hero unit 处理: formatMoney 返回 unit 形如 '$' / 'K$' / 'M$' / 'B$'
    // 展示时 $ 前置、其余单位 (K/M/B) 后置。
    const heroUnitSuffix = hero.unit === '$' ? '' : hero.unit.replace(/\$$/, '');

    return (
        <section className="relative overflow-hidden rounded-3xl border border-border bg-card text-card-foreground">
            <div
                aria-hidden="true"
                className="pointer-events-none absolute -top-20 -left-16 h-48 w-72 rounded-full bg-primary/10 blur-3xl"
            />
            {/* Header: hero + period tabs */}
            <header className="relative flex flex-col gap-4 px-5 pt-5 pb-4 md:flex-row md:items-start md:justify-between">
                <div>
                    <p className="text-xs font-medium tracking-wide text-muted-foreground">{t(`headline.${PERIOD_KEY[period]}`)}</p>
                    <p className="mt-1.5 text-4xl font-bold tracking-tight tabular-nums md:text-5xl">
                        {hero.value === undefined ? (
                            <span className="text-muted-foreground">—</span>
                        ) : (
                            <>
                                <span className="mr-1 text-2xl font-medium text-primary/80">$</span>
                                <AnimatedNumber value={hero.value} />
                                {heroUnitSuffix && (
                                    <span className="ml-1 text-xl font-medium text-muted-foreground">{heroUnitSuffix}</span>
                                )}
                            </>
                        )}
                    </p>
                </div>
                <Tabs value={period} onValueChange={(value) => setChartPeriod(value as ChartPeriod)}>
                    <TabsList>
                        <TabsTrigger value="1">{t('periods.today')}</TabsTrigger>
                        <TabsTrigger value="7">{t('periods.last7Days')}</TabsTrigger>
                        <TabsTrigger value="30">{t('periods.last30Days')}</TabsTrigger>
                        <TabsTrigger value="all">{t('periods.allTime')}</TabsTrigger>
                    </TabsList>
                </Tabs>
            </header>

            {/* Metrics: 等宽网格，标签在上、数值在下。列数跟卡片宽度走 (容器查询)。 */}
            <div className="@container mx-5 border-t border-border/60 py-3.5">
                <div className="grid grid-cols-2 gap-x-4 gap-y-3 tabular-nums @md:grid-cols-4 @3xl:grid-cols-7">
                    {METRIC_KEYS.map((key) => (
                        <StatItem key={key} label={t(`metrics.${key}`)} value={metrics[key]} />
                    ))}
                </div>
            </div>

            {/* Area chart — only total_cost */}
            <div className="px-2 pb-3">
                <ChartContainer config={chartConfig} className="h-44 w-full">
                    <AreaChart accessibilityLayer data={chartData} margin={{ top: 10, right: 14, left: 0, bottom: 0 }}>
                        <defs>
                            <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
                                <stop offset="0%" stopColor="var(--chart-1)" stopOpacity={0.42} />
                                <stop offset="55%" stopColor="var(--chart-1)" stopOpacity={0.12} />
                                <stop offset="100%" stopColor="var(--chart-1)" stopOpacity={0.0} />
                            </linearGradient>
                        </defs>
                        <CartesianGrid strokeDasharray="3 3" vertical={false} strokeOpacity={0.35} />
                        <XAxis dataKey="date" tickLine={false} axisLine={false} tickMargin={8} />
                        <YAxis
                            tickLine={false}
                            axisLine={false}
                            tickMargin={6}
                            tickFormatter={(value) => {
                                const formatted = formatMoney(value);
                                return `${formatted.formatted.value}${formatted.formatted.unit}`;
                            }}
                        />
                        <ChartTooltip
                            cursor={{ stroke: 'var(--primary)', strokeOpacity: 0.35, strokeDasharray: '4 4' }}
                            content={<ChartTooltipContent indicator="line" />}
                        />
                        <Area
                            type="monotone"
                            dataKey="total_cost"
                            stroke="var(--chart-1)"
                            strokeWidth={2.5}
                            activeDot={{ r: 5, fill: 'var(--chart-1)', stroke: 'var(--card)', strokeWidth: 2 }}
                            fill={`url(#${gradientId})`}
                        />
                    </AreaChart>
                </ChartContainer>
            </div>
        </section>
    );
}

function StatItem({ label, value }: { label: string; value: Formatted | undefined }) {
    return (
        <div className="flex flex-col gap-0.5">
            <span className="text-xs text-muted-foreground">{label}</span>
            <span className="text-base font-medium">
                {value ? (
                    <>
                        <AnimatedNumber value={value.value} />
                        {value.unit && (
                            <span className="ml-0.5 text-xs text-muted-foreground">{value.unit}</span>
                        )}
                    </>
                ) : (
                    <span className="text-muted-foreground">—</span>
                )}
            </span>
        </div>
    );
}
