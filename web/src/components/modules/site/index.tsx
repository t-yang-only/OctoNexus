import { useMemo, useState } from 'react';
import { useTranslations } from 'use-intl';
import {
    CalendarCheck2,
    CheckCircle2,
    CheckSquare,
    CircleAlert,
    DollarSign,
    Download,
    FilterX,
    Globe2,
    Layers3,
    Loader2,
    Plus,
    RefreshCw,
    Search,
    Square,
    TrendingUp,
    Wallet,
    Waypoints,
    X,
    XCircle,
} from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import {
    useArchiveSite,
    useArchivedSiteList,
    useCheckinAllSites,
    useDeleteSite,
    useDeleteSiteAccount,
    useEnableSite,
    useRestoreSite,
    useSiteBatchAction,
    useSiteLastCheckinTime,
    useSiteLastSyncTime,
    useSiteList,
    useSyncAllSites,
    useUpdateSite,
    type Site,
    type SiteAccount,
} from '@/api/site';
import { cn } from '@/lib/utils';
import { AccountDialog } from './AccountDialog';
import { BatchEditDialog } from './BatchEditDialog';
import { ConfirmDialog } from './ConfirmDialog';
import { ImportDialog } from './ImportDialog';
import { SiteDialog } from './SiteDialog';
import { ArchivedSiteCard, SiteCard } from './SiteCard';
import { translateSiteMessage } from './site-message';
import {
    deriveCheckinStatus,
    formatCurrency,
    formatDateTime,
    getErrorMessage,
    platformLabelKey,
} from './site-utils';

export type SiteManagementProps = {
    className?: string;
};

type SiteView = 'active' | 'archived';

type ConfirmState =
    | { kind: 'delete-site'; site: Site }
    | { kind: 'archive-site'; site: Site }
    | { kind: 'delete-account'; siteName: string; account: SiteAccount }
    | { kind: 'delete-sites'; count: number };

type VisibleSite = {
    site: Site;
    accounts: SiteAccount[];
};

function OverviewMetric({
    icon,
    label,
    value,
}: {
    icon: React.ReactNode;
    label: string;
    value: string;
}) {
    return (
        <div className="flex items-center gap-3 rounded-2xl border border-border/70 bg-muted/20 px-3 py-2.5">
            <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-background text-muted-foreground shadow-xs">
                {icon}
            </span>
            <div className="min-w-0">
                <div className="text-xs text-muted-foreground">{label}</div>
                <div className="truncate text-base font-semibold">{value}</div>
            </div>
        </div>
    );
}

export function SiteManagement({ className }: SiteManagementProps = {}) {
    const t = useTranslations('site');
    const { data: sites, isLoading, error, refetch, isFetching } = useSiteList();
    const [view, setView] = useState<SiteView>('active');
    const {
        data: archivedSites,
        isLoading: archivedLoading,
        error: archivedError,
        refetch: refetchArchived,
        isFetching: isFetchingArchived,
    } = useArchivedSiteList(true);

    const updateSite = useUpdateSite();
    const enableSite = useEnableSite();
    const deleteSite = useDeleteSite();
    const archiveSite = useArchiveSite();
    const restoreSite = useRestoreSite();
    const deleteSiteAccount = useDeleteSiteAccount();
    const batchAction = useSiteBatchAction();
    const syncAllSites = useSyncAllSites();
    const checkinAllSites = useCheckinAllSites();
    const { data: lastSyncTime } = useSiteLastSyncTime();
    const { data: lastCheckinTime } = useSiteLastCheckinTime();

    const [search, setSearch] = useState('');
    const [activeTags, setActiveTags] = useState<string[]>([]);
    const [selectedIds, setSelectedIds] = useState<number[]>([]);
    const [batchArchiving, setBatchArchiving] = useState(false);

    const [siteDialog, setSiteDialog] = useState<{ site: Site | null } | null>(null);
    const [accountDialog, setAccountDialog] = useState<{
        site: Site;
        account: SiteAccount | null;
    } | null>(null);
    const [importOpen, setImportOpen] = useState(false);
    const [batchEditOpen, setBatchEditOpen] = useState(false);
    const [confirm, setConfirm] = useState<ConfirmState | null>(null);

    const allTags = useMemo(() => {
        const counts = new Map<string, number>();
        for (const site of sites ?? []) {
            for (const tag of site.tags) {
                counts.set(tag, (counts.get(tag) ?? 0) + 1);
            }
        }
        return Array.from(counts, ([tag, count]) => ({ tag, count })).sort(
            (a, b) => b.count - a.count || a.tag.localeCompare(b.tag),
        );
    }, [sites]);
    const allTagNames = useMemo(() => allTags.map((item) => item.tag), [allTags]);

    const selectedSiteTags = useMemo(() => {
        const tags = new Set<string>();
        for (const site of sites ?? []) {
            if (!selectedIds.includes(site.id)) continue;
            for (const tag of site.tags) tags.add(tag);
        }
        return Array.from(tags);
    }, [sites, selectedIds]);

    const summary = useMemo(() => {
        let totalBalance = 0;
        let totalUsed = 0;
        let todayIncome = 0;
        let enabledAccounts = 0;
        let totalAccounts = 0;
        let projectedChannels = 0;
        const checkin = { success: 0, failed: 0, idle: 0, disabled: 0 };
        const now = new Date();

        for (const site of sites ?? []) {
            for (const account of site.accounts) {
                totalAccounts += 1;
                if (site.enabled && account.enabled) enabledAccounts += 1;
                totalBalance += account.balance || 0;
                totalUsed += account.balance_used || 0;
                todayIncome += account.today_income || 0;
                projectedChannels += account.channel_bindings.length;
                const status = deriveCheckinStatus(site, account, now);
                if (status) checkin[status] += 1;
            }
        }

        return {
            totalBalance,
            totalUsed,
            todayIncome,
            enabledAccounts,
            totalAccounts,
            projectedChannels,
            checkin,
        };
    }, [sites]);

    const normalizedQuery = search.trim().toLowerCase();

    const visibleSites = useMemo<VisibleSite[]>(() => {
        const query = normalizedQuery;
        return (sites ?? []).flatMap((site) => {
            if (activeTags.length > 0 && !site.tags.some((tag) => activeTags.includes(tag))) {
                return [];
            }
            if (!query) return [{ site, accounts: site.accounts }];

            const siteMatches =
                site.name.toLowerCase().includes(query) ||
                site.base_url.toLowerCase().includes(query) ||
                site.platform.toLowerCase().includes(query) ||
                t(platformLabelKey(site.platform)).toLowerCase().includes(query) ||
                site.tags.some((tag) => tag.toLowerCase().includes(query));
            if (siteMatches) return [{ site, accounts: site.accounts }];

            const matchedAccounts = site.accounts.filter(
                (account) =>
                    account.name.toLowerCase().includes(query) ||
                    (account.username ?? '').toLowerCase().includes(query),
            );
            return matchedAccounts.length > 0 ? [{ site, accounts: matchedAccounts }] : [];
        });
    }, [sites, normalizedQuery, activeTags, t]);

    const visibleArchivedSites = useMemo(() => {
        const query = normalizedQuery;
        return (archivedSites ?? []).filter((site) => {
            if (activeTags.length > 0 && !site.tags.some((tag) => activeTags.includes(tag))) {
                return false;
            }
            if (!query) return true;
            return (
                site.name.toLowerCase().includes(query) ||
                site.base_url.toLowerCase().includes(query) ||
                site.platform.toLowerCase().includes(query) ||
                t(platformLabelKey(site.platform)).toLowerCase().includes(query) ||
                site.tags.some((tag) => tag.toLowerCase().includes(query))
            );
        });
    }, [archivedSites, normalizedQuery, activeTags, t]);

    const visibleSiteIds = visibleSites.map((item) => item.site.id);
    const allVisibleSelected =
        visibleSiteIds.length > 0 && visibleSiteIds.every((id) => selectedIds.includes(id));
    const hasActiveFilters = normalizedQuery.length > 0 || activeTags.length > 0;
    const currentQuery = view === 'archived'
        ? { isLoading: archivedLoading, error: archivedError, refetch: refetchArchived, isFetching: isFetchingArchived }
        : { isLoading, error, refetch, isFetching };

    const clearFilters = () => {
        setSearch('');
        setActiveTags([]);
    };

    const changeView = (nextView: SiteView) => {
        setView(nextView);
        setSelectedIds([]);
    };

    const toggleTagFilter = (tag: string) => {
        setActiveTags((current) =>
            current.includes(tag)
                ? current.filter((item) => item !== tag)
                : [...current, tag],
        );
    };

    const toggleSelectSite = (siteId: number, selected: boolean) => {
        setSelectedIds((current) =>
            selected
                ? current.includes(siteId)
                    ? current
                    : [...current, siteId]
                : current.filter((id) => id !== siteId),
        );
    };

    const toggleSelectAllVisible = () => {
        if (allVisibleSelected) {
            setSelectedIds((current) =>
                current.filter((id) => !visibleSiteIds.includes(id)),
            );
            return;
        }
        setSelectedIds((current) => Array.from(new Set([...current, ...visibleSiteIds])));
    };

    const removeFromSelection = (id: number) => {
        setSelectedIds((current) => current.filter((item) => item !== id));
    };

    const handleToggleEnable = async (site: Site, enabled: boolean) => {
        try {
            await enableSite.mutateAsync({ id: site.id, enabled });
            toast.success(enabled ? t('toast.siteEnabled') : t('toast.siteDisabled'));
        } catch (err) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(err, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        }
    };

    const handleTogglePin = async (site: Site) => {
        try {
            await updateSite.mutateAsync({ id: site.id, is_pinned: !site.is_pinned });
            toast.success(site.is_pinned ? t('toast.siteUnpinned') : t('toast.sitePinned'));
        } catch (err) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(err, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        }
    };

    const handleSyncAll = async () => {
        try {
            await syncAllSites.mutateAsync();
            toast.success(t('sync.triggeredSync'));
        } catch (err) {
            const message = translateSiteMessage(
                t,
                getErrorMessage(err, t('sync.syncFailed')),
            );
            toast.error(message || t('sync.syncFailed'));
        }
    };

    const handleCheckinAll = async () => {
        try {
            await checkinAllSites.mutateAsync();
            toast.success(t('sync.triggeredCheckin'));
        } catch (err) {
            const message = translateSiteMessage(
                t,
                getErrorMessage(err, t('sync.checkinFailed')),
            );
            toast.error(message || t('sync.checkinFailed'));
        }
    };

    const handleBatchEnableDisable = async (action: 'enable' | 'disable') => {
        if (selectedIds.length === 0) {
            toast.error(t('batch.errorNoSelection'));
            return;
        }
        try {
            const result = await batchAction.mutateAsync({ ids: selectedIds, action });
            toast.success(
                t('toast.batchDone', {
                    success: result.success_ids.length,
                    failed: result.failed_items.length,
                }),
            );
        } catch (err) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(err, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        }
    };

    const handleBatchArchive = async () => {
        if (selectedIds.length === 0) {
            toast.error(t('batch.errorNoSelection'));
            return;
        }
        setBatchArchiving(true);
        try {
            const ids = [...selectedIds];
            const results = await Promise.allSettled(ids.map((id) => archiveSite.mutateAsync(id)));
            const succeeded = ids.filter((_, index) => results[index].status === 'fulfilled');
            const failed = ids.length - succeeded.length;
            toast.success(
                t('toast.batchArchived', { success: succeeded.length, failed }),
            );
            const succeededSet = new Set(succeeded);
            setSelectedIds((current) => current.filter((id) => !succeededSet.has(id)));
        } finally {
            setBatchArchiving(false);
        }
    };

    const handleRestoreSite = async (site: Site) => {
        try {
            await restoreSite.mutateAsync(site.id);
            toast.success(t('toast.siteRestored'));
        } catch (err) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(err, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        }
    };

    const confirmPending =
        deleteSite.isPending ||
        archiveSite.isPending ||
        deleteSiteAccount.isPending ||
        batchAction.isPending ||
        batchArchiving;

    const handleConfirm = async () => {
        if (!confirm) return;
        try {
            switch (confirm.kind) {
                case 'delete-site':
                    await deleteSite.mutateAsync(confirm.site.id);
                    toast.success(t('toast.siteDeleted'));
                    removeFromSelection(confirm.site.id);
                    break;
                case 'archive-site':
                    await archiveSite.mutateAsync(confirm.site.id);
                    toast.success(t('toast.siteArchived'));
                    removeFromSelection(confirm.site.id);
                    break;
                case 'delete-account':
                    await deleteSiteAccount.mutateAsync(confirm.account.id);
                    toast.success(t('toast.accountDeleted'));
                    break;
                case 'delete-sites': {
                    const result = await batchAction.mutateAsync({
                        ids: selectedIds,
                        action: 'delete',
                    });
                    toast.success(
                        t('toast.batchDone', {
                            success: result.success_ids.length,
                            failed: result.failed_items.length,
                        }),
                    );
                    setSelectedIds([]);
                    break;
                }
            }
        } catch (err) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(err, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        } finally {
            setConfirm(null);
        }
    };

    const confirmContent = (() => {
        if (!confirm) {
            return {
                title: '',
                message: '',
                confirmLabel: '',
                pendingLabel: '',
            };
        }
        switch (confirm.kind) {
            case 'delete-site':
                return {
                    title: t('confirm.deleteSiteTitle'),
                    message: t('confirm.deleteSiteMessage', { name: confirm.site.name }),
                    confirmLabel: t('confirm.deleteSiteButton'),
                    pendingLabel: t('confirm.deleting'),
                };
            case 'archive-site':
                return {
                    title: t('confirm.archiveSiteTitle'),
                    message: t('confirm.archiveSiteMessage', { name: confirm.site.name }),
                    confirmLabel: t('confirm.archiveButton'),
                    pendingLabel: t('confirm.archiving'),
                };
            case 'delete-account':
                return {
                    title: t('confirm.deleteAccountTitle'),
                    message: t('confirm.deleteAccountMessage', {
                        name: confirm.account.name,
                        site: confirm.siteName,
                    }),
                    confirmLabel: t('confirm.deleteAccountButton'),
                    pendingLabel: t('confirm.deleting'),
                };
            case 'delete-sites':
                return {
                    title: t('confirm.deleteSitesTitle'),
                    message: t('confirm.deleteSitesMessage', { count: confirm.count }),
                    confirmLabel: t('actions.delete'),
                    pendingLabel: t('confirm.deleting'),
                };
        }
    })();

    const batchBusy = batchAction.isPending || batchArchiving;

    return (
        <div
            className={cn(
                'flex h-full min-h-0 flex-col gap-4 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-4',
                className,
            )}
        >
            <section className="space-y-4 rounded-3xl border border-border bg-card p-4 text-card-foreground md:p-5">
                <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="flex min-w-0 items-start gap-3">
                        <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl bg-primary/10 text-primary">
                            <Globe2 className="size-5" />
                        </span>
                        <div className="min-w-0">
                            <h2 className="text-base font-bold md:text-lg">
                                {t('overview.title')}
                            </h2>
                            <p className="text-xs text-muted-foreground md:text-sm">
                                {t('overview.subtitle')}
                            </p>
                        </div>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                        <Button
                            type="button"
                            variant="outline"
                            className="rounded-xl"
                            onClick={() => setImportOpen(true)}
                        >
                            <Download className="size-4" />
                            {t('actions.import')}
                        </Button>
                        <Button
                            type="button"
                            className="rounded-xl"
                            onClick={() => setSiteDialog({ site: null })}
                        >
                            <Plus className="size-4" />
                            {t('actions.newSite')}
                        </Button>
                    </div>
                </div>

                <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-5">
                    <OverviewMetric
                        icon={<Wallet className="size-4" />}
                        label={t('overview.totalBalance')}
                        value={formatCurrency(summary.totalBalance)}
                    />
                    <OverviewMetric
                        icon={<TrendingUp className="size-4" />}
                        label={t('overview.totalUsed')}
                        value={formatCurrency(summary.totalUsed)}
                    />
                    <OverviewMetric
                        icon={<DollarSign className="size-4" />}
                        label={t('overview.todayIncome')}
                        value={formatCurrency(summary.todayIncome)}
                    />
                    <OverviewMetric
                        icon={<Layers3 className="size-4" />}
                        label={t('overview.enabledAccounts')}
                        value={`${summary.enabledAccounts} / ${summary.totalAccounts}`}
                    />
                    <OverviewMetric
                        icon={<Waypoints className="size-4" />}
                        label={t('overview.projectedChannels')}
                        value={String(summary.projectedChannels)}
                    />
                </div>

                <div className="flex flex-wrap items-center gap-2 text-xs">
                    <span className="flex items-center gap-1.5 font-medium text-muted-foreground">
                        <CalendarCheck2 className="size-3.5" />
                        {t('overview.checkinToday')}
                    </span>
                    <Badge
                        variant="outline"
                        className="gap-1 border-emerald-500/30 font-normal text-emerald-700 dark:text-emerald-300"
                    >
                        <CheckCircle2 className="size-3" />
                        {t('overview.checkinSuccess')} {summary.checkin.success}
                    </Badge>
                    <Badge
                        variant="outline"
                        className="gap-1 border-destructive/30 font-normal text-destructive"
                    >
                        <XCircle className="size-3" />
                        {t('overview.checkinFailed')} {summary.checkin.failed}
                    </Badge>
                    <Badge variant="outline" className="font-normal text-muted-foreground">
                        {t('overview.checkinIdle')} {summary.checkin.idle}
                    </Badge>
                    <Badge variant="outline" className="font-normal text-muted-foreground">
                        {t('overview.checkinDisabled')} {summary.checkin.disabled}
                    </Badge>
                </div>

                <div className="flex flex-col gap-3 border-t border-border/60 pt-4 lg:flex-row lg:items-center lg:justify-between">
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
                        <span>
                            {t('sync.lastSync', {
                                time: formatDateTime(lastSyncTime, t('sync.never')),
                            })}
                        </span>
                        <span>
                            {t('sync.lastCheckin', {
                                time: formatDateTime(lastCheckinTime, t('sync.never')),
                            })}
                        </span>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl"
                            onClick={handleSyncAll}
                            disabled={syncAllSites.isPending}
                        >
                            {syncAllSites.isPending ? (
                                <Loader2 className="size-4 animate-spin" />
                            ) : (
                                <RefreshCw className="size-4" />
                            )}
                            {syncAllSites.isPending
                                ? t('actions.syncingAll')
                                : t('actions.syncAll')}
                        </Button>
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl"
                            onClick={handleCheckinAll}
                            disabled={checkinAllSites.isPending}
                        >
                            {checkinAllSites.isPending ? (
                                <Loader2 className="size-4 animate-spin" />
                            ) : (
                                <CalendarCheck2 className="size-4" />
                            )}
                            {checkinAllSites.isPending
                                ? t('actions.checkingInAll')
                                : t('actions.checkinAll')}
                        </Button>
                    </div>
                </div>
            </section>

            <section className="space-y-3 rounded-3xl border border-border bg-card p-4 text-card-foreground">
                <div className="flex flex-wrap items-center gap-2">
                    <div className="inline-flex items-center rounded-xl border border-border bg-muted/30 p-1">
                        <button
                            type="button"
                            onClick={() => changeView('active')}
                            className={cn(
                                'rounded-lg px-3 py-1.5 text-sm font-medium transition-colors',
                                view === 'active'
                                    ? 'bg-background text-foreground shadow-xs'
                                    : 'text-muted-foreground hover:text-foreground',
                            )}
                        >
                            {t('view.active')}
                            {sites ? ` (${sites.length})` : ''}
                        </button>
                        <button
                            type="button"
                            onClick={() => changeView('archived')}
                            className={cn(
                                'rounded-lg px-3 py-1.5 text-sm font-medium transition-colors',
                                view === 'archived'
                                    ? 'bg-background text-foreground shadow-xs'
                                    : 'text-muted-foreground hover:text-foreground',
                            )}
                        >
                            {t('view.archived')}
                            {archivedSites ? ` (${archivedSites.length})` : ''}
                        </button>
                    </div>

                    <div className="relative min-w-48 flex-1">
                        <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
                        <Input
                            value={search}
                            onChange={(event) => setSearch(event.target.value)}
                            placeholder={t('view.searchPlaceholder')}
                            className="rounded-xl pl-9"
                            aria-label={t('view.searchPlaceholder')}
                        />
                        {search ? (
                            <button
                                type="button"
                                onClick={() => setSearch('')}
                                aria-label={t('actions.clear')}
                                className="absolute top-1/2 right-2 -translate-y-1/2 rounded-md p-1 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                            >
                                <X className="size-4" />
                            </button>
                        ) : null}
                    </div>

                    <Button
                        type="button"
                        variant="outline"
                        size="icon"
                        className="shrink-0 rounded-xl"
                        onClick={() => {
                            void refetch();
                            void refetchArchived();
                        }}
                        disabled={currentQuery.isFetching}
                        title={t('actions.refresh')}
                        aria-label={t('actions.refresh')}
                    >
                        <RefreshCw
                            className={cn('size-4', currentQuery.isFetching && 'animate-spin')}
                        />
                    </Button>
                </div>

                {allTags.length > 0 ? (
                    <div className="flex flex-wrap items-center gap-1.5">
                        <span className="mr-1 text-xs font-medium text-muted-foreground">
                            {t('view.tagFilter')}
                        </span>
                        {allTags.map(({ tag, count }) => {
                            const active = activeTags.includes(tag);
                            return (
                                <button
                                    key={tag}
                                    type="button"
                                    onClick={() => toggleTagFilter(tag)}
                                    className={cn(
                                        'inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-xs font-medium transition-colors',
                                        active
                                            ? 'border-primary/30 bg-primary text-primary-foreground'
                                            : 'border-border bg-background text-foreground hover:bg-muted/50',
                                    )}
                                >
                                    <span>{tag}</span>
                                    <span className="text-[10px] opacity-70">{count}</span>
                                </button>
                            );
                        })}
                        {hasActiveFilters ? (
                            <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                className="h-7 rounded-lg px-2 text-xs"
                                onClick={clearFilters}
                            >
                                <FilterX className="size-3.5" />
                                {t('view.clearFilters')}
                            </Button>
                        ) : null}
                    </div>
                ) : null}
            </section>

            {view === 'active' && selectedIds.length > 0 ? (
                <section className="flex flex-wrap items-center gap-2 rounded-2xl border border-primary/30 bg-card p-3 text-card-foreground shadow-xs">
                    <button
                        type="button"
                        onClick={toggleSelectAllVisible}
                        disabled={visibleSiteIds.length === 0}
                        className="inline-flex items-center gap-1.5 rounded-lg px-1.5 py-1 text-sm font-medium transition-colors hover:text-primary disabled:cursor-not-allowed disabled:opacity-50"
                    >
                        {allVisibleSelected ? (
                            <CheckSquare className="size-4 text-primary" />
                        ) : (
                            <Square className="size-4" />
                        )}
                        {t('actions.selectAll')}
                    </button>
                    <span className="text-sm font-medium">
                        {t('batch.selected', { count: selectedIds.length })}
                    </span>
                    <div className="flex flex-wrap items-center gap-1.5 sm:ml-auto">
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl"
                            onClick={() => void handleBatchEnableDisable('enable')}
                            disabled={batchBusy}
                        >
                            {t('batch.enable')}
                        </Button>
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl"
                            onClick={() => void handleBatchEnableDisable('disable')}
                            disabled={batchBusy}
                        >
                            {t('batch.disable')}
                        </Button>
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl"
                            onClick={() => setBatchEditOpen(true)}
                            disabled={batchBusy}
                        >
                            {t('batch.edit')}
                        </Button>
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="rounded-xl"
                            onClick={() => void handleBatchArchive()}
                            disabled={batchBusy}
                        >
                            {batchArchiving ? (
                                <Loader2 className="size-3.5 animate-spin" />
                            ) : null}
                            {t('batch.archive')}
                        </Button>
                        <Button
                            type="button"
                            variant="destructive"
                            size="sm"
                            className="rounded-xl"
                            onClick={() =>
                                setConfirm({
                                    kind: 'delete-sites',
                                    count: selectedIds.length,
                                })
                            }
                            disabled={batchBusy}
                        >
                            {t('batch.delete')}
                        </Button>
                        <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="rounded-xl"
                            onClick={() => setSelectedIds([])}
                            disabled={batchBusy}
                        >
                            {t('actions.clearSelection')}
                        </Button>
                    </div>
                </section>
            ) : null}

            {currentQuery.isLoading ? (
                <section className="flex items-center gap-3 rounded-3xl border border-border bg-card p-6 text-sm text-muted-foreground">
                    <Loader2 className="size-4 animate-spin" />
                    {view === 'archived' ? t('archivedLoading') : t('loading')}
                </section>
            ) : null}

            {!currentQuery.isLoading && currentQuery.error ? (
                <section className="flex flex-wrap items-center justify-between gap-3 rounded-3xl border border-destructive/30 bg-destructive/5 p-6 text-sm text-destructive">
                    <span className="break-words">
                        {view === 'archived'
                            ? t('archivedLoadFailed', {
                                  message:
                                      translateSiteMessage(
                                          t,
                                          getErrorMessage(currentQuery.error, t('errors.generic')),
                                      ) || t('errors.generic'),
                              })
                            : t('loadFailed', {
                                  message:
                                      translateSiteMessage(
                                          t,
                                          getErrorMessage(currentQuery.error, t('errors.generic')),
                                      ) || t('errors.generic'),
                              })}
                    </span>
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="rounded-xl"
                        onClick={() => void currentQuery.refetch()}
                    >
                        <RefreshCw className="size-3.5" />
                        {t('retry')}
                    </Button>
                </section>
            ) : null}

            {!currentQuery.isLoading && !currentQuery.error && view === 'active' && sites && sites.length === 0 ? (
                <section className="rounded-3xl border border-dashed border-border bg-card p-10 text-center">
                    <CircleAlert className="mx-auto size-8 text-muted-foreground" />
                    <div className="mt-4 text-lg font-semibold">{t('card.empty.title')}</div>
                    <p className="mx-auto mt-2 max-w-lg text-sm text-muted-foreground">
                        {t('card.empty.description')}
                    </p>
                    <Button
                        type="button"
                        className="mt-5 rounded-xl"
                        onClick={() => setSiteDialog({ site: null })}
                    >
                        <Plus className="size-4" />
                        {t('card.empty.create')}
                    </Button>
                </section>
            ) : null}

            {!currentQuery.isLoading && !currentQuery.error && view === 'active' && sites && sites.length > 0 && visibleSites.length === 0 ? (
                <section className="rounded-3xl border border-dashed border-border bg-card p-10 text-center">
                    <CircleAlert className="mx-auto size-8 text-muted-foreground" />
                    <div className="mt-4 text-lg font-semibold">{t('card.noMatch.title')}</div>
                    <p className="mt-2 text-sm text-muted-foreground">
                        {t('card.noMatch.description')}
                    </p>
                    <Button
                        type="button"
                        variant="outline"
                        className="mt-5 rounded-xl"
                        onClick={clearFilters}
                    >
                        <FilterX className="size-4" />
                        {t('card.noMatch.action')}
                    </Button>
                </section>
            ) : null}

            {!currentQuery.isLoading && !currentQuery.error && view === 'active' && visibleSites.length > 0 ? (
                <div className="space-y-4">
                    {visibleSites.map(({ site, accounts }) => (
                        <SiteCard
                            key={site.id}
                            site={site}
                            accounts={accounts}
                            totalAccountCount={site.accounts.length}
                            selected={selectedIds.includes(site.id)}
                            enablePending={enableSite.isPending}
                            pinPending={updateSite.isPending}
                            onSelectChange={(selected) => toggleSelectSite(site.id, selected)}
                            onToggleEnable={(target, enabled) =>
                                void handleToggleEnable(target, enabled)
                            }
                            onTogglePin={(target) => void handleTogglePin(target)}
                            onEditSite={(target) => setSiteDialog({ site: target })}
                            onArchiveSite={(target) =>
                                setConfirm({ kind: 'archive-site', site: target })
                            }
                            onDeleteSite={(target) =>
                                setConfirm({ kind: 'delete-site', site: target })
                            }
                            onAddAccount={(target) =>
                                setAccountDialog({ site: target, account: null })
                            }
                            onEditAccount={(target, account) =>
                                setAccountDialog({ site: target, account })
                            }
                            onDeleteAccount={(target, account) =>
                                setConfirm({
                                    kind: 'delete-account',
                                    siteName: target.name,
                                    account,
                                })
                            }
                        />
                    ))}
                </div>
            ) : null}

            {!currentQuery.isLoading && !currentQuery.error && view === 'archived' && archivedSites && archivedSites.length === 0 ? (
                <section className="rounded-3xl border border-dashed border-border bg-card p-10 text-center">
                    <CircleAlert className="mx-auto size-8 text-muted-foreground" />
                    <div className="mt-4 text-lg font-semibold">
                        {t('card.archivedEmpty.title')}
                    </div>
                    <p className="mt-2 text-sm text-muted-foreground">
                        {t('card.archivedEmpty.description')}
                    </p>
                </section>
            ) : null}

            {!currentQuery.isLoading && !currentQuery.error && view === 'archived' && archivedSites && archivedSites.length > 0 && visibleArchivedSites.length === 0 ? (
                <section className="rounded-3xl border border-dashed border-border bg-card p-10 text-center">
                    <CircleAlert className="mx-auto size-8 text-muted-foreground" />
                    <div className="mt-4 text-lg font-semibold">{t('card.noMatch.title')}</div>
                    <p className="mt-2 text-sm text-muted-foreground">
                        {t('card.noMatch.description')}
                    </p>
                    <Button
                        type="button"
                        variant="outline"
                        className="mt-5 rounded-xl"
                        onClick={clearFilters}
                    >
                        <FilterX className="size-4" />
                        {t('card.noMatch.action')}
                    </Button>
                </section>
            ) : null}

            {!currentQuery.isLoading && !currentQuery.error && view === 'archived' && visibleArchivedSites.length > 0 ? (
                <div className="space-y-4">
                    {visibleArchivedSites.map((site) => (
                        <ArchivedSiteCard
                            key={site.id}
                            site={site}
                            restorePending={restoreSite.isPending}
                            onRestore={(target) => void handleRestoreSite(target)}
                            onDelete={(target) =>
                                setConfirm({ kind: 'delete-site', site: target })
                            }
                        />
                    ))}
                </div>
            ) : null}

            {siteDialog ? (
                <SiteDialog
                    open
                    onOpenChange={(open) => {
                        if (!open) setSiteDialog(null);
                    }}
                    site={siteDialog.site}
                    allTags={allTagNames}
                />
            ) : null}

            {accountDialog ? (
                <AccountDialog
                    open
                    onOpenChange={(open) => {
                        if (!open) setAccountDialog(null);
                    }}
                    site={accountDialog.site}
                    account={accountDialog.account}
                />
            ) : null}

            {importOpen ? (
                <ImportDialog
                    open
                    onOpenChange={(open) => {
                        if (!open) setImportOpen(false);
                    }}
                />
            ) : null}

            {batchEditOpen ? (
                <BatchEditDialog
                    open
                    onOpenChange={(open) => {
                        if (!open) setBatchEditOpen(false);
                    }}
                    selectedSiteIds={selectedIds}
                    allTagNames={allTagNames}
                    selectedSiteTags={selectedSiteTags}
                />
            ) : null}

            <ConfirmDialog
                open={confirm !== null}
                onOpenChange={(open) => {
                    if (!open) setConfirm(null);
                }}
                title={confirmContent.title}
                message={confirmContent.message}
                confirmLabel={confirmContent.confirmLabel}
                pendingLabel={confirmContent.pendingLabel}
                isPending={confirmPending}
                onConfirm={() => void handleConfirm()}
            />
        </div>
    );
}
