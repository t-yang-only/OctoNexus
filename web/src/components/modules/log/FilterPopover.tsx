import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useTranslations } from 'use-intl';
import { Check, ChevronDown, Filter, Search, X } from 'lucide-react';
import { ApiError, apiRequest } from '@/api/client';
import { useChannelStats } from '@/api/channel';
import { Badge } from '@/components/ui/badge';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';

type ChannelEntry = {
    id: number;
    name: string;
};

type ChannelGroup = {
    key: string;
    label: string;
    channels: ChannelEntry[];
};

type SiteInfo = {
    siteId: number;
    siteName: string;
};

// siteChannelListAvailable 记录可选站点列表接口是否可用; 404 后本会话不再重复探测。
let siteChannelListAvailable = true;

function toPositiveInt(value: unknown): number | undefined {
    const num = Number(value);
    return Number.isInteger(num) && num > 0 ? num : undefined;
}

// collectSiteChannelMap 宽容解析 /api/v1/site-channel/list 的返回结构,
// 递归提取 site_id/site_name 下的 projected_channel_ids、projected_channels 与 channel_id。
function collectSiteChannelMap(payload: unknown): Map<number, SiteInfo> {
    const siteNames = new Map<number, string>();
    const collectNames = (node: unknown) => {
        if (Array.isArray(node)) {
            node.forEach(collectNames);
            return;
        }
        if (!node || typeof node !== 'object') return;
        const record = node as Record<string, unknown>;
        const siteId = toPositiveInt(record.site_id ?? record.siteId);
        const siteName = typeof record.site_name === 'string'
            ? record.site_name
            : typeof record.siteName === 'string'
                ? record.siteName
                : '';
        if (siteId && siteName) siteNames.set(siteId, siteName);
        Object.values(record).forEach(collectNames);
    };
    collectNames(payload);

    const map = new Map<number, SiteInfo>();
    const visit = (node: unknown, inheritedSiteId?: number) => {
        if (Array.isArray(node)) {
            node.forEach((item) => visit(item, inheritedSiteId));
            return;
        }
        if (!node || typeof node !== 'object') return;
        const record = node as Record<string, unknown>;
        const siteId = toPositiveInt(record.site_id ?? record.siteId) ?? inheritedSiteId;
        let siteName = inheritedSiteId && inheritedSiteId === siteId ? map.get(siteId)?.siteName ?? '' : '';
        if (siteId) {
            const ownName = typeof record.site_name === 'string'
                ? record.site_name
                : typeof record.siteName === 'string'
                    ? record.siteName
                    : '';
            siteName = ownName || siteNames.get(siteId) || siteName;
        }
        const siteInfo: SiteInfo | undefined = siteId ? { siteId, siteName: siteName || `#${siteId}` } : undefined;

        if (siteInfo) {
            for (const listKey of ['projected_channel_ids', 'channel_ids']) {
                const raw = record[listKey];
                if (!Array.isArray(raw)) continue;
                for (const item of raw) {
                    const channelId = toPositiveInt(item);
                    if (channelId) map.set(channelId, siteInfo);
                }
            }
            for (const listKey of ['projected_channels', 'channels']) {
                const raw = record[listKey];
                if (!Array.isArray(raw)) continue;
                for (const item of raw) {
                    if (!item || typeof item !== 'object') continue;
                    const channelRecord = item as Record<string, unknown>;
                    const channelId = toPositiveInt(channelRecord.channel_id ?? channelRecord.channelId ?? channelRecord.id);
                    if (channelId) map.set(channelId, siteInfo);
                }
            }
            const ownChannelId = toPositiveInt(record.channel_id ?? record.channelId);
            if (ownChannelId && !('accounts' in record) && !('groups' in record)) {
                map.set(ownChannelId, siteInfo);
            }
        }

        for (const [key, value] of Object.entries(record)) {
            // 这些字段已经按站点映射过, 继续递归也不会产生额外站点归属, 跳过可减少工作量。
            if (key === 'projected_channel_ids' || key === 'channel_ids') continue;
            if (value && typeof value === 'object') visit(value, siteId);
        }
    };
    visit(payload);
    return map;
}

// useOptionalSiteChannelMap 尝试读取站点投影渠道列表; 接口缺失或失败时返回空映射并按 Manual 兜底。
function useOptionalSiteChannelMap(enabled: boolean) {
    return useQuery({
        queryKey: ['logs', 'site-channel-map'] as const,
        queryFn: async (): Promise<Map<number, SiteInfo>> => {
            if (!siteChannelListAvailable) return new Map();
            try {
                const payload = await apiRequest<unknown>('/api/v1/site-channel/list?include_history=false');
                return collectSiteChannelMap(payload);
            } catch (cause) {
                if (cause instanceof ApiError && [404, 405, 501].includes(cause.status)) {
                    siteChannelListAvailable = false;
                }
                return new Map();
            }
        },
        enabled,
        staleTime: 60000,
        retry: false,
        refetchOnWindowFocus: false,
    });
}

interface FilterPopoverProps {
    value: number[];
    onChange: (next: number[]) => void;
}

// FilterPopover 渲染按站点/手动分组的渠道多选浮层, 选中结果以 channel_ids 传给后端。
export function FilterPopover({ value, onChange }: FilterPopoverProps) {
    const t = useTranslations('log.filters.channel');
    const { data: channels } = useChannelStats();
    const { data: siteChannelMap } = useOptionalSiteChannelMap(true);
    const [search, setSearch] = useState('');
    const [collapsed, setCollapsed] = useState<Set<string>>(new Set());

    const groups = useMemo<ChannelGroup[]>(() => {
        const channelList = channels ?? [];
        const siteBuckets = new Map<number, { info: SiteInfo; channels: ChannelEntry[] }>();
        const manualBucket: ChannelEntry[] = [];
        const seen = new Set<number>();

        for (const channel of channelList) {
            if (!channel.channel_id || seen.has(channel.channel_id)) continue;
            seen.add(channel.channel_id);
            const entry: ChannelEntry = { id: channel.channel_id, name: channel.channel_name || `#${channel.channel_id}` };
            const site = siteChannelMap?.get(channel.channel_id);
            if (site) {
                const bucket = siteBuckets.get(site.siteId) ?? { info: site, channels: [] };
                bucket.channels.push(entry);
                siteBuckets.set(site.siteId, bucket);
            } else {
                manualBucket.push(entry);
            }
        }

        const result: ChannelGroup[] = [];
        for (const [siteId, bucket] of siteBuckets) {
            bucket.channels.sort((a, b) => a.name.localeCompare(b.name));
            result.push({
                key: `site:${siteId}`,
                label: bucket.info.siteName || t('siteFallback', { id: siteId }),
                channels: bucket.channels,
            });
        }
        result.sort((a, b) => a.label.localeCompare(b.label));
        if (manualBucket.length > 0) {
            manualBucket.sort((a, b) => a.name.localeCompare(b.name));
            result.push({ key: '__manual__', label: t('manual'), channels: manualBucket });
        }
        return result;
    }, [channels, siteChannelMap, t]);

    const filteredGroups = useMemo(() => {
        const term = search.trim().toLowerCase();
        if (!term) return groups;
        return groups
            .map((group) => {
                const groupMatches = group.label.toLowerCase().includes(term);
                const matchedChannels = groupMatches
                    ? group.channels
                    : group.channels.filter((channel) => channel.name.toLowerCase().includes(term));
                return { ...group, channels: matchedChannels };
            })
            .filter((group) => group.channels.length > 0);
    }, [groups, search]);

    const selectedSet = useMemo(() => new Set(value), [value]);

    const toggleChannel = (id: number) => {
        const next = new Set(selectedSet);
        if (next.has(id)) next.delete(id);
        else next.add(id);
        onChange(Array.from(next).sort((a, b) => a - b));
    };

    const toggleGroup = (group: ChannelGroup) => {
        const ids = group.channels.map((channel) => channel.id);
        const allSelected = ids.every((id) => selectedSet.has(id));
        const next = new Set(selectedSet);
        if (allSelected) ids.forEach((id) => next.delete(id));
        else ids.forEach((id) => next.add(id));
        onChange(Array.from(next).sort((a, b) => a - b));
    };

    const toggleCollapsed = (key: string) => {
        setCollapsed((current) => {
            const next = new Set(current);
            if (next.has(key)) next.delete(key);
            else next.add(key);
            return next;
        });
    };

    const triggerLabel = value.length === 0
        ? t('all')
        : value.length === 1
            ? (channels ?? []).find((channel) => channel.channel_id === value[0])?.channel_name ?? t('selectedCount', { count: 1 })
            : t('selectedCount', { count: value.length });

    return (
        <Popover>
            <PopoverTrigger asChild>
                <button
                    type="button"
                    aria-label={t('title')}
                    className={cn(
                        'flex h-8 max-w-44 shrink-0 items-center gap-1.5 rounded-xl border border-border/70 bg-muted/20 px-2.5 text-xs transition-colors hover:bg-muted/40',
                        value.length > 0 ? 'text-foreground' : 'text-muted-foreground'
                    )}
                >
                    <Filter aria-hidden="true" className="size-3.5 shrink-0 opacity-70" />
                    <span className="truncate">{triggerLabel}</span>
                    {value.length > 0 && (
                        <Badge variant="secondary" className="h-4 px-1 text-[10px] tabular-nums">
                            {value.length}
                        </Badge>
                    )}
                    <ChevronDown aria-hidden="true" className="size-3.5 shrink-0 opacity-50" />
                </button>
            </PopoverTrigger>
            <PopoverContent
                align="start"
                sideOffset={6}
                className="w-80 rounded-2xl border border-border/60 bg-card p-3 shadow-xl"
            >
                <div className="flex flex-col gap-2.5">
                    <div className="flex items-center justify-between gap-2">
                        <p className="text-xs font-semibold text-card-foreground">{t('title')}</p>
                        {value.length > 0 ? (
                            <button
                                type="button"
                                onClick={() => onChange([])}
                                className="flex items-center gap-1 text-[11px] text-muted-foreground transition-colors hover:text-foreground"
                            >
                                <X aria-hidden="true" className="size-3" />
                                {t('clear')}
                            </button>
                        ) : null}
                    </div>
                    <div className="flex h-8 items-center gap-2 rounded-lg border border-border bg-muted/20 px-2">
                        <Search aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
                        <input
                            type="text"
                            value={search}
                            onChange={(event) => setSearch(event.target.value)}
                            placeholder={t('searchPlaceholder')}
                            className="w-full bg-transparent text-xs outline-none placeholder:text-muted-foreground"
                        />
                    </div>
                    <div className="max-h-64 overflow-auto rounded-lg border border-border/60">
                        {filteredGroups.length === 0 ? (
                            <p className="px-3 py-4 text-center text-xs text-muted-foreground">{t('empty')}</p>
                        ) : (
                            filteredGroups.map((group) => {
                                const ids = group.channels.map((channel) => channel.id);
                                const selectedInGroup = ids.filter((id) => selectedSet.has(id)).length;
                                const allSelected = ids.length > 0 && selectedInGroup === ids.length;
                                const partiallySelected = selectedInGroup > 0 && !allSelected;
                                const isCollapsed = !search.trim() && collapsed.has(group.key);
                                const isManual = group.key === '__manual__';
                                return (
                                    <div key={group.key} className="border-b border-border/40 last:border-b-0">
                                        <div className="flex items-center gap-1 px-2 py-1.5 hover:bg-muted/30">
                                            <button
                                                type="button"
                                                onClick={() => toggleCollapsed(group.key)}
                                                aria-expanded={!isCollapsed}
                                                aria-label={group.label}
                                                className="flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground hover:text-foreground"
                                            >
                                                <ChevronDown
                                                    className={cn('size-3.5 transition-transform', isCollapsed && '-rotate-90')}
                                                />
                                            </button>
                                            <button
                                                type="button"
                                                onClick={() => toggleGroup(group)}
                                                className="flex min-w-0 flex-1 items-center gap-2 text-left"
                                            >
                                                <span
                                                    className={cn(
                                                        'flex size-3.5 shrink-0 items-center justify-center rounded border transition-colors',
                                                        allSelected
                                                            ? 'border-primary bg-primary text-primary-foreground'
                                                            : partiallySelected
                                                                ? 'border-primary/60 bg-primary/30'
                                                                : 'border-border'
                                                    )}
                                                >
                                                    {allSelected ? (
                                                        <Check className="size-2.5" />
                                                    ) : partiallySelected ? (
                                                        <span className="size-1.5 rounded-sm bg-primary" />
                                                    ) : null}
                                                </span>
                                                <span className="min-w-0 flex-1 truncate text-xs font-semibold text-foreground">
                                                    {group.label}
                                                </span>
                                                {isManual ? (
                                                    <span className="shrink-0 text-[10px] text-muted-foreground">
                                                        {t('manualHint')}
                                                    </span>
                                                ) : null}
                                                <span className="shrink-0 text-[10px] tabular-nums text-muted-foreground">
                                                    {selectedInGroup}/{ids.length}
                                                </span>
                                            </button>
                                        </div>
                                        {!isCollapsed ? (
                                            <div className="flex flex-col">
                                                {group.channels.map((channel) => {
                                                    const checked = selectedSet.has(channel.id);
                                                    return (
                                                        <button
                                                            key={channel.id}
                                                            type="button"
                                                            onClick={() => toggleChannel(channel.id)}
                                                            className="flex items-center gap-2 px-2 py-1.5 pl-8 text-left hover:bg-muted/40"
                                                        >
                                                            <span
                                                                className={cn(
                                                                    'flex size-3.5 shrink-0 items-center justify-center rounded border transition-colors',
                                                                    checked
                                                                        ? 'border-primary bg-primary text-primary-foreground'
                                                                        : 'border-border'
                                                                )}
                                                            >
                                                                {checked ? <Check className="size-2.5" /> : null}
                                                            </span>
                                                            <span className="min-w-0 flex-1 truncate text-xs text-foreground">
                                                                {channel.name}
                                                            </span>
                                                        </button>
                                                    );
                                                })}
                                            </div>
                                        ) : null}
                                    </div>
                                );
                            })
                        )}
                    </div>
                </div>
            </PopoverContent>
        </Popover>
    );
}
