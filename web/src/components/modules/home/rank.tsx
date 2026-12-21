import { TrendingUp } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useChannelStats } from '@/api/channel';
import { useHomeViewStore, type MetricKey } from './store';
import { MetricTabs } from './metric-tabs';
import type { StatsMetricsFormatted } from '@/api/stats';

// 榜单只展示这几项, 渠道可直接复用 api/channel 已算好的 formatted。
type RankMetrics = Pick<
    StatsMetricsFormatted,
    'total_cost' | 'total_token' | 'request_count' | 'request_success' | 'request_failed'
>;

// 榜单中的一个条目, 渠道和模型共用。
interface RankItem {
    id: string;
    name: string; // 渠道榜为渠道名, 模型榜为模型名。
    channelName?: string; // 仅模型榜有值; 有值则 name 是模型名, 模糊渠道名时只糊此项。
    formatted: RankMetrics;
}

// RankCard 渲染单个排行榜: 标题, 维度切换和榜单列表。
function RankCard({
    title,
    items,
    sortMode,
    onSortModeChange,
    hideChannelName,
}: {
    title: string;
    items: RankItem[];
    sortMode: MetricKey;
    onSortModeChange: (value: MetricKey) => void;
    hideChannelName?: boolean;
}) {
    const t = useTranslations('home.rank');
    const sortField = sortMode === 'cost' ? 'total_cost' : sortMode === 'count' ? 'request_count' : 'total_token';
    const ranked = [...items].sort((a, b) => b.formatted[sortField].raw - a.formatted[sortField].raw);

    const maxRaw = ranked[0]?.formatted[sortField].raw ?? 0;

    return (
        <div className="rounded-3xl border border-border bg-card px-5 pt-4 pb-3 text-card-foreground">
            <div className="mb-2 flex items-center justify-between border-b border-border/50 pb-2.5">
                <h3 className="text-base font-semibold tracking-tight">{title}</h3>
                <MetricTabs value={sortMode} onChange={onSortModeChange} />
            </div>

            {ranked.length === 0 ? (
                <div className="flex flex-col items-center justify-center py-10 text-muted-foreground">
                    <TrendingUp className="mb-3 size-11 opacity-25" />
                    <p className="text-sm">{t('noData')}</p>
                </div>
            ) : (
                <div className="max-h-[320px] space-y-1.5 overflow-y-auto pr-0.5">
                    {ranked.map((item, index) => {
                        const successCount = item.formatted.request_success.raw;
                        const totalCount = successCount + item.formatted.request_failed.raw;
                        const ratio = maxRaw > 0 ? Math.max(3, (item.formatted[sortField].raw / maxRaw) * 100) : 0;
                        const badgeClass =
                            index === 0
                                ? 'bg-amber-500/18 text-amber-600 ring-1 ring-amber-500/35 dark:bg-amber-400/18 dark:text-amber-300 dark:ring-amber-400/35'
                                : index === 1
                                    ? 'bg-slate-400/20 text-slate-600 ring-1 ring-slate-400/35 dark:bg-slate-300/15 dark:text-slate-200 dark:ring-slate-300/30'
                                    : index === 2
                                        ? 'bg-orange-500/15 text-orange-600 ring-1 ring-orange-500/30 dark:bg-orange-400/15 dark:text-orange-300 dark:ring-orange-400/30'
                                        : 'bg-muted/60 text-muted-foreground';

                        return (
                            <div
                                key={item.id}
                                className="group rounded-2xl px-2.5 py-2.5 transition-colors hover:bg-muted/45 dark:hover:bg-white/[0.04]"
                            >
                                <div className="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-3">
                                    <div className={`flex size-7 items-center justify-center rounded-xl text-xs font-bold tabular-nums ${badgeClass}`}>
                                        {index + 1}
                                    </div>

                                    <div className="min-w-0">
                                        <p className={`truncate text-sm font-medium ${hideChannelName && !item.channelName ? 'select-none blur-[3px]' : ''}`}>
                                            {item.name}
                                        </p>
                                        {item.channelName && (
                                            <p className={`mt-0.5 truncate text-xs text-muted-foreground ${hideChannelName ? 'select-none blur-[3px]' : ''}`}>
                                                {item.channelName}
                                            </p>
                                        )}
                                        {sortMode === 'count' && (
                                            <div className="mt-0.5 flex items-center gap-1 text-xs text-muted-foreground tabular-nums">
                                                <span>{t('successRate')}:</span>
                                                <span className="text-foreground/80">{(totalCount > 0 ? (successCount / totalCount) * 100 : 0).toFixed(1)}%</span>
                                            </div>
                                        )}
                                    </div>

                                    <div className="flex items-center gap-1 text-right tabular-nums">
                                        {sortMode === 'count' ? (
                                            <div className="flex items-center gap-1 text-sm font-medium">
                                                <span className="text-primary">
                                                    {item.formatted.request_success.formatted.value}
                                                    <span className="text-xs text-muted-foreground">
                                                        {item.formatted.request_success.formatted.unit}
                                                    </span>
                                                </span>
                                                <span className="font-light text-muted-foreground/40">/</span>
                                                <span className="text-destructive">
                                                    {item.formatted.request_failed.formatted.value}
                                                    <span className="text-xs text-muted-foreground">
                                                        {item.formatted.request_failed.formatted.unit}
                                                    </span>
                                                </span>
                                            </div>
                                        ) : (
                                            <span className="text-base font-semibold tracking-tight">
                                                {item.formatted[sortField].formatted.value}
                                                <span className="ml-0.5 text-xs font-normal text-muted-foreground">
                                                    {item.formatted[sortField].formatted.unit}
                                                </span>
                                            </span>
                                        )}
                                    </div>
                                </div>

                                <div className="mt-2 ml-10 h-1 overflow-hidden rounded-full bg-muted/60 dark:bg-white/[0.06]">
                                    <div
                                        className="h-full rounded-full bg-gradient-to-r from-primary/80 to-accent/80 transition-[width] duration-500"
                                        style={{ width: `${ratio}%` }}
                                    />
                                </div>
                            </div>
                        );
                    })}
                </div>
            )}
        </div>
    );
}

// Rank 并列渠道榜和模型榜, 两榜各自独立排序。
export function Rank() {
    const { data: channelStats } = useChannelStats();
    const t = useTranslations('home.rank');
    const channelSortMode = useHomeViewStore((state) => state.channelRankSortMode);
    const setChannelSortMode = useHomeViewStore((state) => state.setChannelRankSortMode);
    const modelSortMode = useHomeViewStore((state) => state.modelRankSortMode);
    const setModelSortMode = useHomeViewStore((state) => state.setModelRankSortMode);
    const isChannelNameHidden = useHomeViewStore((state) => state.isChannelNameHidden);

    const channelItems: RankItem[] = (channelStats ?? []).map((channel) => ({
        id: `channel-${channel.channel_id}`,
        name: channel.channel_name,
        formatted: channel.formatted,
    }));

    const modelItems: RankItem[] = (channelStats ?? []).flatMap((channel) =>
        channel.models.map((channelModel) => ({
            id: `model-${channelModel.model_id}`,
            name: channelModel.model_name,
            channelName: channel.channel_name,
            formatted: channelModel.formatted,
        }))
    );

    return (
        <div className="grid grid-cols-1 @3xl/home:grid-cols-2 gap-4">
            <RankCard
                title={t('channel')}
                items={channelItems}
                sortMode={channelSortMode}
                onSortModeChange={setChannelSortMode}
                hideChannelName={isChannelNameHidden}
            />
            <RankCard
                title={t('model')}
                items={modelItems}
                sortMode={modelSortMode}
                onSortModeChange={setModelSortMode}
                hideChannelName={isChannelNameHidden}
            />
        </div>
    );
}
