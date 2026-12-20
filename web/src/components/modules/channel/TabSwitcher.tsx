import { useMemo } from 'react';
import { motion } from 'motion/react';
import { useTranslations } from 'use-intl';
import { useChannelStats } from '@/api/channel';
import { useSiteChannelList } from '@/api/site-channel';
import { cn } from '@/lib/utils';
import { useChannelTabStore, type ChannelTab } from './tab-store';

const TABS: { value: ChannelTab; key: 'manual' | 'site' }[] = [
    { value: 'manual', key: 'manual' },
    { value: 'site', key: 'site' },
];

// useProjectedChannelIds 收集所有站点投影生成的托管渠道 ID，用于从普通渠道列表中排除。
export function useProjectedChannelIds(): Set<number> {
    const { data: siteChannels } = useSiteChannelList({ includeHistory: false });
    return useMemo(() => {
        const ids = new Set<number>();
        for (const card of siteChannels ?? []) {
            for (const account of card.accounts ?? []) {
                for (const group of account.groups ?? []) {
                    for (const channelId of group.projected_channel_ids ?? []) {
                        if (channelId > 0) ids.add(channelId);
                    }
                }
            }
        }
        return ids;
    }, [siteChannels]);
}

export function ChannelTabSwitcher({ className }: { className?: string }) {
    const t = useTranslations('channel.tabs');
    const activeTab = useChannelTabStore((state) => state.activeTab);
    const setActiveTab = useChannelTabStore((state) => state.setActiveTab);
    const { data: channels } = useChannelStats();
    const { data: siteChannels } = useSiteChannelList({ includeHistory: false });
    const projectedIds = useProjectedChannelIds();

    const counts = useMemo(() => {
        const manual = (channels ?? []).filter((channel) => !projectedIds.has(channel.channel_id)).length;
        const site = (siteChannels ?? []).filter((card) => card.account_count > 0).length;
        return { manual, site };
    }, [channels, projectedIds, siteChannels]);

    return (
        <div role="tablist" aria-label={t('label')} className={cn('flex items-baseline gap-5 px-1', className)}>
            {TABS.map(({ value, key }) => {
                const active = activeTab === value;
                return (
                    <button
                        key={value}
                        type="button"
                        role="tab"
                        aria-selected={active}
                        onClick={() => setActiveTab(value)}
                        className={cn(
                            'relative inline-flex items-baseline gap-1.5 pb-1 text-sm font-medium transition-colors',
                            active ? 'text-foreground' : 'text-muted-foreground hover:text-foreground',
                        )}
                    >
                        <span>{t(key)}</span>
                        <span
                            className={cn(
                                'text-xs tabular-nums transition-colors',
                                active ? 'text-primary font-semibold' : 'text-muted-foreground',
                            )}
                        >
                            {counts[value]}
                        </span>
                        {active && (
                            <motion.span
                                layoutId="channel-tab-underline"
                                className="absolute -bottom-px left-0 right-0 h-0.5 rounded-full bg-primary"
                                transition={{ type: 'spring', stiffness: 320, damping: 30, mass: 0.8 }}
                            />
                        )}
                    </button>
                );
            })}
        </div>
    );
}

export const TabSwitcher = ChannelTabSwitcher;
