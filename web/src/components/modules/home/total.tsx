import {
    Activity,
    MessageSquare,
    Clock,
    ArrowDownToLine,
    ChartColumnBig,
    Bot,
    ArrowUpFromLine,
    Rewind,
    DollarSign,
    FastForward
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useStatsTotal } from '@/api/stats';
import { AnimatedNumber } from '@/components/common/AnimatedNumber';

// Total 展示累计的请求, 总量, 输入和输出四组指标卡片。
export function Total() {
    const { data: stats } = useStatsTotal();
    const t = useTranslations('home.total');

    const cards = [
        {
            title: t('requestStats'),
            headerIcon: Activity,
            accentClass: 'text-emerald-500 dark:text-emerald-400',
            items: [
                {
                    label: t('requestCount'),
                    metric: stats?.request_count,
                    icon: MessageSquare,
                    iconClass: 'bg-emerald-500/12 text-emerald-600 ring-emerald-500/20 dark:bg-emerald-400/12 dark:text-emerald-300 dark:ring-emerald-400/20',
                },
                {
                    label: t('timeConsumed'),
                    metric: stats?.wait_time,
                    icon: Clock,
                    iconClass: 'bg-cyan-500/12 text-cyan-600 ring-cyan-500/20 dark:bg-cyan-400/12 dark:text-cyan-300 dark:ring-cyan-400/20',
                },
            ],
        },
        {
            title: t('totalStats'),
            headerIcon: ChartColumnBig,
            accentClass: 'text-sky-500 dark:text-sky-400',
            items: [
                {
                    label: t('totalToken'),
                    metric: stats?.total_token,
                    icon: Bot,
                    iconClass: 'bg-sky-500/12 text-sky-600 ring-sky-500/20 dark:bg-sky-400/12 dark:text-sky-300 dark:ring-sky-400/20',
                },
                {
                    label: t('totalCost'),
                    metric: stats?.total_cost,
                    icon: DollarSign,
                    iconClass: 'bg-teal-500/12 text-teal-600 ring-teal-500/20 dark:bg-teal-400/12 dark:text-teal-300 dark:ring-teal-400/20',
                },
            ],
        },
        {
            title: t('inputStats'),
            headerIcon: ArrowDownToLine,
            accentClass: 'text-violet-500 dark:text-violet-400',
            items: [
                {
                    label: t('inputTokens'),
                    metric: stats?.input_token,
                    icon: Rewind,
                    iconClass: 'bg-violet-500/12 text-violet-600 ring-violet-500/20 dark:bg-violet-400/12 dark:text-violet-300 dark:ring-violet-400/20',
                },
                {
                    label: t('inputCost'),
                    metric: stats?.input_cost,
                    icon: DollarSign,
                    iconClass: 'bg-indigo-500/12 text-indigo-600 ring-indigo-500/20 dark:bg-indigo-400/12 dark:text-indigo-300 dark:ring-indigo-400/20',
                },
            ],
        },
        {
            title: t('outputStats'),
            headerIcon: ArrowUpFromLine,
            accentClass: 'text-amber-500 dark:text-amber-400',
            items: [
                {
                    label: t('outputTokens'),
                    metric: stats?.output_token,
                    icon: FastForward,
                    iconClass: 'bg-amber-500/12 text-amber-600 ring-amber-500/20 dark:bg-amber-400/12 dark:text-amber-300 dark:ring-amber-400/20',
                },
                {
                    label: t('outputCost'),
                    metric: stats?.output_cost,
                    icon: DollarSign,
                    iconClass: 'bg-rose-500/12 text-rose-600 ring-rose-500/20 dark:bg-rose-400/12 dark:text-rose-300 dark:ring-rose-400/20',
                },
            ],
        },
    ];

    return (
        <div className="grid grid-cols-1 gap-4 @xl/home:grid-cols-2 @3xl/home:grid-cols-4">
            {cards.map((card) => (
                <section
                    key={card.title}
                    className="glass-card-interactive relative flex flex-row items-center gap-4 overflow-hidden rounded-3xl border border-border bg-card p-5 text-card-foreground"
                >
                    <div className="flex flex-col items-center justify-center gap-2.5 self-stretch border-r border-border/60 py-1 pr-3.5">
                        <card.headerIcon className={`size-4 ${card.accentClass}`} />
                        <h3 className="text-xs font-semibold tracking-wider text-muted-foreground [writing-mode:vertical-lr]">
                            {card.title}
                        </h3>
                    </div>

                    <div className="flex min-w-0 flex-1 flex-col gap-3.5">
                        {card.items.map((item) => (
                            <div key={item.label} className="flex items-center gap-3">
                                <div className={`flex size-10 shrink-0 items-center justify-center rounded-xl ring-1 ${item.iconClass}`}>
                                    <item.icon className="size-4.5" />
                                </div>
                                <div className="flex min-w-0 flex-col">
                                    <span className="truncate text-xs text-muted-foreground">{item.label}</span>
                                    <div className="flex items-baseline gap-1 tabular-nums">
                                        <span className="text-xl font-semibold tracking-tight">
                                            <AnimatedNumber value={item.metric?.formatted.value} />
                                        </span>
                                        {/* 计数在千位以下 unit 为空串, 空 span 仍是 flex 项, 会多出 gap-1 的间距。 */}
                                        {item.metric?.formatted.unit && (
                                            <span className="text-xs font-medium text-muted-foreground">{item.metric.formatted.unit}</span>
                                        )}
                                    </div>
                                </div>
                            </div>
                        ))}
                    </div>
                </section>
            ))}
        </div>
    );
}
