import { useMemo, useState } from 'react';
import { ArrowUpAZ } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useChannelStats } from '@/api/channel';
import { PageActions, usePageActionsStore } from '@/components/common/PageActions';
import { Button } from '@/components/ui/button';
import { MorphingDialogDescription } from '@/components/ui/morphing-dialog';
import { SiteChannelSection } from '@/components/modules/site-channel';
import { SiteManagement } from '@/components/modules/site';
import { Card } from './Card';
import { ChannelForm } from './Form';
import { ChannelTabSwitcher, useProjectedChannelIds } from './TabSwitcher';
import { useChannelTabStore } from './tab-store';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';

// ChannelActions 向稳定顶栏提供渠道页面的搜索、视图选项和创建入口。
export function ChannelActions() {
    const t = useTranslations('toolbar');
    const activeTab = useChannelTabStore((state) => state.activeTab);
    const searchTerm = usePageActionsStore((state) => state.searchTerms.channel || '');
    const layout = usePageActionsStore((state) => state.layouts.channel || 'grid');
    const sortOrder = usePageActionsStore((state) => state.sortOrders.channel === 'desc' ? 'desc' : 'asc');
    const filter = usePageActionsStore((state) => state.channelFilter);
    const setSearchTerm = usePageActionsStore((state) => state.setSearchTerm);
    const setLayout = usePageActionsStore((state) => state.setLayout);
    const setSort = usePageActionsStore((state) => state.setSort);
    const setFilter = usePageActionsStore((state) => state.setChannelFilter);

    return (
        <PageActions
            searchTerm={searchTerm}
            onSearchTermChange={(value) => setSearchTerm('channel', value)}
            layout={layout}
            onLayoutChange={(value) => setLayout('channel', value)}
            sortOptions={[
                { value: 'asc', label: t('popover.nameAsc'), icon: ArrowUpAZ },
                { value: 'desc', label: t('popover.nameDesc'), icon: ArrowUpAZ },
            ]}
            sortValue={sortOrder}
            onSortChange={(value) => {
                if (value === 'asc' || value === 'desc') setSort('channel', value);
            }}
            filterOptions={[
                { value: 'all', label: t('popover.filter.channel.all') },
                { value: 'enabled', label: t('popover.filter.channel.enabled') },
                { value: 'disabled', label: t('popover.filter.channel.disabled') },
            ]}
            filterValue={filter}
            onFilterChange={(value) => {
                if (value === 'all' || value === 'enabled' || value === 'disabled') setFilter(value);
            }}
        >
            {activeTab === 'manual' ? (
                <div className="w-screen max-w-full md:max-w-3xl flex flex-col">
                    <MorphingDialogDescription disableLayoutAnimation>
                        <ChannelForm />
                    </MorphingDialogDescription>
                </div>
            ) : null}
        </PageActions>
    );
}

// Channel 渲染渠道列表正文；Manual 标签展示普通渠道，Site 标签展示站点投影视图。
export function Channel() {
    const t = useTranslations('channel.list');
    const tTabs = useTranslations('channel.tabs');
    const { data: statsData, isLoading } = useChannelStats();
    const activeTab = useChannelTabStore((state) => state.activeTab);
    const setActiveTab = useChannelTabStore((state) => state.setActiveTab);
    const [siteView, setSiteView] = useState<'projections' | 'sites'>('projections');
    const projectedIds = useProjectedChannelIds();
    const searchTerm = usePageActionsStore((state) => state.searchTerms.channel || '');
    const layout = usePageActionsStore((state) => state.layouts.channel || 'grid');
    const sortOrder = usePageActionsStore((state) => state.sortOrders.channel === 'desc' ? 'desc' : 'asc');
    const filter = usePageActionsStore((state) => state.channelFilter);

    const manualChannels = useMemo(
        () => (statsData ?? []).filter((channel) => !projectedIds.has(channel.channel_id)),
        [statsData, projectedIds],
    );

    // 先排除托管渠道，再按搜索词和启用状态过滤，最后按名称排序
    const visibleChannels = useMemo(() => {
        const term = searchTerm.toLowerCase().trim();
        const matched = manualChannels.filter((channel) => {
            if (term && !channel.channel_name.toLowerCase().includes(term)) return false;
            if (filter === 'enabled') return channel.enabled;
            if (filter === 'disabled') return !channel.enabled;
            return true;
        });

        return matched.sort((a, b) =>
            sortOrder === 'asc'
                ? a.channel_name.localeCompare(b.channel_name)
                : b.channel_name.localeCompare(a.channel_name)
        );
    }, [manualChannels, searchTerm, filter, sortOrder]);

    const allManaged = !!statsData && statsData.length > 0 && manualChannels.length === 0;

    return (
        <div className="flex h-full min-h-0 flex-col">
            <ChannelTabSwitcher className="shrink-0 pb-3" />
            <div className="relative min-h-0 flex-1">
                {activeTab === 'site' ? (
                    <div className="flex h-full min-h-0 flex-col">
                        <div className="mb-2 inline-flex w-fit shrink-0 items-center gap-1 rounded-xl border border-border/60 bg-muted/60 p-1 backdrop-blur-sm dark:bg-white/[0.04]">
                            {(['projections', 'sites'] as const).map((view) => (
                                <button
                                    key={view}
                                    type="button"
                                    onClick={() => setSiteView(view)}
                                    className={
                                        siteView === view
                                            ? 'rounded-lg bg-primary px-3 py-1 text-xs font-medium text-primary-foreground shadow-[0_4px_12px_-4px_var(--primary-glow)] transition-all'
                                            : 'rounded-lg px-3 py-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground'
                                    }
                                >
                                    {tTabs(view)}
                                </button>
                            ))}
                        </div>
                        <div className="relative min-h-0 flex-1">
                            {siteView === 'projections'
                                ? <SiteChannelSection searchTerm={searchTerm} />
                                : <SiteManagement />}
                        </div>
                    </div>
                ) : visibleChannels.length === 0 ? (
                    isLoading ? null : (
                        <div className="flex h-full items-center justify-center">
                            <div className="flex max-w-md flex-col items-center gap-3 rounded-3xl border border-border/70 bg-card/70 px-6 py-8 text-center">
                                <p className="text-sm font-medium text-foreground">
                                    {allManaged ? t('allManaged') : t('empty')}
                                </p>
                                {allManaged && (
                                    <>
                                        <p className="text-xs text-muted-foreground">{t('allManagedHint')}</p>
                                        <Button
                                            type="button"
                                            size="sm"
                                            variant="secondary"
                                            className="rounded-xl"
                                            onClick={() => setActiveTab('site')}
                                        >
                                            {t('openSiteTab')}
                                        </Button>
                                    </>
                                )}
                            </div>
                        </div>
                    )
                ) : (
                    <VirtualizedGrid
                        items={visibleChannels}
                        layout={layout}
                        columns={{ default: 1, sm: 2, md: 3, lg: 4, xl: 5, '2xl': 6 }}
                        estimateItemHeight={232}
                        getItemKey={(channel) => `channel-${channel.channel_id}`}
                        renderItem={(channel) => (
                            <Card channel={channel} />
                        )}
                    />
                )}
            </div>
        </div>
    );
}
