import { useState } from 'react';
import { useTranslations } from 'use-intl';
import {
    AlertCircle,
    Archive,
    CalendarCheck2,
    CheckCircle2,
    ChevronDown,
    ExternalLink,
    KeyRound,
    Layers3,
    Link2,
    Loader2,
    Pencil,
    Pin,
    Plus,
    RefreshCw,
    Trash2,
    TriangleAlert,
    Waypoints,
    XCircle,
} from 'lucide-react';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Switch } from '@/components/ui/switch';
import {
    useCheckinSiteAccount,
    useEnableSiteAccount,
    useSyncSiteAccount,
    type Site,
    type SiteAccount,
} from '@/api/site';
import { cn } from '@/lib/utils';
import { translateSiteMessage } from './site-message';
import {
    credentialLabelKey,
    formatCurrency,
    formatDateTime,
    getErrorMessage,
    platformLabelKey,
    sitePlatformSupportsCheckin,
    statusLabelKey,
} from './site-utils';

function statusToneClass(status: string): string {
    switch (status) {
        case 'success':
            return 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300';
        case 'partial':
            return 'border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300';
        case 'failed':
            return 'border-destructive/30 bg-destructive/10 text-destructive';
        default:
            return 'border-border bg-muted/40 text-muted-foreground';
    }
}

function StatusIcon({ status }: { status: string }) {
    switch (status) {
        case 'success':
            return <CheckCircle2 className="size-3" />;
        case 'partial':
            return <AlertCircle className="size-3" />;
        case 'failed':
            return <XCircle className="size-3" />;
        default:
            return null;
    }
}

function ExecutionLine({
    label,
    status,
    at,
    message,
    emptyMessage,
}: {
    label: string;
    status: string;
    at?: string | null;
    message: string;
    emptyMessage: string;
}) {
    const t = useTranslations('site');
    const translated = translateSiteMessage(t, message) || emptyMessage;
    return (
        <div className="min-w-0 space-y-1 text-xs">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <span className="font-medium text-foreground/80">{label}</span>
                <span
                    className={cn(
                        'inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium',
                        statusToneClass(status),
                    )}
                >
                    <StatusIcon status={status} />
                    {t(statusLabelKey(status))}
                </span>
                <span className="text-muted-foreground">
                    {formatDateTime(at, t('sync.never'))}
                </span>
            </div>
            <div className="break-words text-muted-foreground">{translated}</div>
        </div>
    );
}

function AccountMetric({ label, value }: { label: string; value: string }) {
    return (
        <div className="rounded-xl border border-border/60 bg-card/70 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">{label}</div>
            <div className="mt-0.5 truncate text-sm font-semibold">{value}</div>
        </div>
    );
}

type AccountItemProps = {
    site: Site;
    account: SiteAccount;
    onEdit: () => void;
    onDelete: () => void;
};

export function AccountItem({ site, account, onEdit, onDelete }: AccountItemProps) {
    const t = useTranslations('site');
    const enableAccount = useEnableSiteAccount();
    const syncAccount = useSyncSiteAccount();
    const checkinAccount = useCheckinSiteAccount();
    const supportsCheckin = sitePlatformSupportsCheckin(site.platform);

    const suspendedGroups = account.user_groups.filter(
        (group) => group.projection_suspended || group.projection_disabled,
    );
    const suspendReasons = suspendedGroups
        .map((group) => group.projection_suspend_reason?.trim())
        .filter((reason): reason is string => !!reason);

    const handleToggle = (checked: boolean) => {
        enableAccount.mutate(
            { id: account.id, enabled: checked },
            {
                onSuccess: () =>
                    toast.success(
                        checked ? t('toast.accountEnabled') : t('toast.accountDisabled'),
                    ),
                onError: (error) =>
                    toast.error(
                        translateSiteMessage(t, getErrorMessage(error, t('errors.generic'))) ||
                            t('errors.generic'),
                    ),
            },
        );
    };

    const handleSync = async () => {
        try {
            const result = await syncAccount.mutateAsync(account.id);
            const message = translateSiteMessage(t, result.message) || t('account.syncDone');
            const details = t('account.syncSummary', {
                groups: result.group_count,
                tokens: result.token_count,
                models: result.model_count,
            });
            const summary = `${message} (${details})`;
            if (result.status === 'failed') toast.error(summary);
            else if (result.status === 'partial') toast.warning(summary);
            else toast.success(summary);
        } catch (error) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(error, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        }
    };

    const handleCheckin = async () => {
        try {
            const result = await checkinAccount.mutateAsync(account.id);
            const message = translateSiteMessage(t, result.message) || t('account.checkinDone');
            const summary = result.reward
                ? `${message} · ${t('account.reward', { reward: result.reward })}`
                : message;
            if (result.status === 'failed') toast.error(summary);
            else if (result.status === 'skipped') toast.warning(summary);
            else toast.success(summary);
        } catch (error) {
            toast.error(
                translateSiteMessage(t, getErrorMessage(error, t('errors.generic'))) ||
                    t('errors.generic'),
            );
        }
    };

    return (
        <article
            className={cn(
                'space-y-3 rounded-2xl border border-border/70 bg-background/60 p-3 md:p-4',
                !account.enabled && 'opacity-80',
            )}
        >
            <div className="flex flex-wrap items-start justify-between gap-2">
                <div className="min-w-0 flex-1 space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="break-all text-sm font-semibold">{account.name}</span>
                        <Badge variant="outline">
                            {t(credentialLabelKey(account.credential_type))}
                        </Badge>
                        <Badge
                            variant="outline"
                            className={
                                account.enabled
                                    ? 'border-emerald-500/30 text-emerald-700 dark:text-emerald-300'
                                    : 'text-muted-foreground'
                            }
                        >
                            {account.enabled ? t('card.enabled') : t('card.disabled')}
                        </Badge>
                    </div>
                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                        <span>
                            {account.auto_sync ? t('account.autoSyncOn') : t('account.autoSyncOff')}
                        </span>
                        <span>
                            {supportsCheckin
                                ? account.auto_checkin
                                    ? account.random_checkin
                                        ? t('account.randomCheckinOn')
                                        : t('account.autoCheckinOn')
                                    : t('account.autoCheckinOff')
                                : t('status.checkinUnsupported')}
                        </span>
                    </div>
                </div>

                <div className="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
                    <Switch
                        checked={account.enabled}
                        onCheckedChange={handleToggle}
                        disabled={enableAccount.isPending}
                        aria-label={account.enabled ? t('account.disable') : t('account.enable')}
                    />
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={handleSync}
                        disabled={syncAccount.isPending}
                        title={t('account.syncNow')}
                        aria-label={t('account.syncNow')}
                    >
                        {syncAccount.isPending ? (
                            <Loader2 className="size-4 animate-spin" />
                        ) : (
                            <RefreshCw className="size-4" />
                        )}
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={handleCheckin}
                        disabled={checkinAccount.isPending || !supportsCheckin}
                        title={
                            supportsCheckin ? t('account.checkinNow') : t('status.checkinUnsupported')
                        }
                        aria-label={t('account.checkinNow')}
                    >
                        {checkinAccount.isPending ? (
                            <Loader2 className="size-4 animate-spin" />
                        ) : (
                            <CalendarCheck2 className="size-4" />
                        )}
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={onEdit}
                        title={t('account.edit')}
                        aria-label={t('account.edit')}
                    >
                        <Pencil className="size-4" />
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg text-muted-foreground hover:border-destructive/40 hover:text-destructive"
                        onClick={onDelete}
                        title={t('account.delete')}
                        aria-label={t('account.delete')}
                    >
                        <Trash2 className="size-4" />
                    </Button>
                </div>
            </div>

            <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                <AccountMetric label={t('account.balance')} value={formatCurrency(account.balance)} />
                <AccountMetric label={t('account.used')} value={formatCurrency(account.balance_used)} />
                <AccountMetric
                    label={t('account.todayIncome')}
                    value={formatCurrency(account.today_income)}
                />
                <AccountMetric
                    label={t('card.projectedChannels')}
                    value={t('account.projectedSummary', {
                        count: account.channel_bindings.length,
                    })}
                />
            </div>

            <div className="flex flex-wrap items-center gap-1.5 text-xs">
                <Badge variant="secondary" className="gap-1 font-normal">
                    <KeyRound className="size-3" />
                    {t('account.tokens')} {account.tokens.length}
                </Badge>
                <Badge variant="secondary" className="gap-1 font-normal">
                    <Layers3 className="size-3" />
                    {t('account.groups')} {account.user_groups.length}
                </Badge>
                <Badge variant="secondary" className="gap-1 font-normal">
                    <Waypoints className="size-3" />
                    {t('account.models')} {account.models.length}
                </Badge>
                {account.channel_bindings.length > 0 ? (
                    <Badge
                        variant="outline"
                        className="gap-1 border-emerald-500/30 font-normal text-emerald-700 dark:text-emerald-300"
                    >
                        <Waypoints className="size-3" />
                        {t('account.projected')} ·{' '}
                        {t('account.projectedSummary', { count: account.channel_bindings.length })}
                    </Badge>
                ) : (
                    <Badge variant="outline" className="font-normal text-muted-foreground">
                        {t('account.notProjected')}
                    </Badge>
                )}
                {suspendedGroups.length > 0 ? (
                    <Badge
                        variant="outline"
                        className="gap-1 border-amber-500/30 font-normal text-amber-700 dark:text-amber-300"
                        title={suspendReasons.join('; ') || undefined}
                    >
                        <TriangleAlert className="size-3" />
                        {t('account.projectionSuspended', { count: suspendedGroups.length })}
                    </Badge>
                ) : null}
            </div>

            <div className="grid gap-2 md:grid-cols-2">
                <div className="rounded-xl border border-border/50 bg-muted/15 px-3 py-2">
                    <ExecutionLine
                        label={t('account.lastSync')}
                        status={account.last_sync_status}
                        at={account.last_sync_at}
                        message={account.last_sync_message}
                        emptyMessage={t('status.waitingSync')}
                    />
                </div>
                <div className="rounded-xl border border-border/50 bg-muted/15 px-3 py-2">
                    {supportsCheckin ? (
                        <>
                            <ExecutionLine
                                label={t('account.lastCheckin')}
                                status={account.last_checkin_status}
                                at={account.last_checkin_at}
                                message={account.last_checkin_message}
                                emptyMessage={t('status.waitingCheckin')}
                            />
                            {account.auto_checkin && account.random_checkin ? (
                                <div className="mt-1.5 flex flex-wrap gap-x-3 gap-y-0.5 text-[11px] text-muted-foreground">
                                    {account.next_auto_checkin_at ? (
                                        <span>
                                            {t('account.nextCheckin', {
                                                time: formatDateTime(
                                                    account.next_auto_checkin_at,
                                                    t('sync.never'),
                                                ),
                                            })}
                                        </span>
                                    ) : null}
                                    <span>
                                        {t('account.checkinSchedule', {
                                            hours: account.checkin_interval_hours,
                                            minutes: account.checkin_random_window_minutes,
                                        })}
                                    </span>
                                </div>
                            ) : null}
                        </>
                    ) : (
                        <div className="text-xs text-muted-foreground">
                            {t('status.checkinUnsupported')}
                        </div>
                    )}
                </div>
            </div>
        </article>
    );
}

type SiteCardProps = {
    site: Site;
    accounts: SiteAccount[];
    totalAccountCount: number;
    selected: boolean;
    enablePending: boolean;
    pinPending: boolean;
    onSelectChange: (selected: boolean) => void;
    onToggleEnable: (site: Site, enabled: boolean) => void;
    onTogglePin: (site: Site) => void;
    onEditSite: (site: Site) => void;
    onArchiveSite: (site: Site) => void;
    onDeleteSite: (site: Site) => void;
    onAddAccount: (site: Site) => void;
    onEditAccount: (site: Site, account: SiteAccount) => void;
    onDeleteAccount: (site: Site, account: SiteAccount) => void;
};

export function SiteCard({
    site,
    accounts,
    totalAccountCount,
    selected,
    enablePending,
    pinPending,
    onSelectChange,
    onToggleEnable,
    onTogglePin,
    onEditSite,
    onArchiveSite,
    onDeleteSite,
    onAddAccount,
    onEditAccount,
    onDeleteAccount,
}: SiteCardProps) {
    const t = useTranslations('site');
    const [expanded, setExpanded] = useState(true);

    const totalBalance = site.accounts.reduce((sum, account) => sum + (account.balance || 0), 0);
    const totalUsed = site.accounts.reduce((sum, account) => sum + (account.balance_used || 0), 0);
    const todayIncome = site.accounts.reduce((sum, account) => sum + (account.today_income || 0), 0);
    const projectedChannels = site.accounts.reduce(
        (sum, account) => sum + account.channel_bindings.length,
        0,
    );

    const isFiltered = accounts.length !== totalAccountCount;
    const effectiveExpanded = expanded || isFiltered;

    return (
        <article
            className={cn(
                'flex flex-col gap-4 rounded-3xl border border-border bg-card p-4 text-card-foreground md:p-5',
                selected && 'ring-2 ring-primary/35',
                !site.enabled && 'bg-card/80',
            )}
        >
            <header className="flex items-start gap-3">
                <Checkbox
                    checked={selected}
                    onCheckedChange={(checked) => onSelectChange(checked === true)}
                    aria-label={t('card.selectSite', { name: site.name })}
                    className="mt-1"
                />
                <div className="min-w-0 flex-1 space-y-2">
                    <div className="flex flex-wrap items-center gap-2">
                        {site.is_pinned ? (
                            <Pin
                                className="size-3.5 shrink-0 text-primary"
                                aria-label={t('card.pinned')}
                            />
                        ) : null}
                        <h3 className="min-w-0 truncate text-lg font-bold">{site.name}</h3>
                        <Badge variant="secondary">
                            {t(platformLabelKey(site.platform))}
                        </Badge>
                        <Badge
                            variant="outline"
                            className={
                                site.enabled
                                    ? 'border-emerald-500/30 text-emerald-700 dark:text-emerald-300'
                                    : 'text-muted-foreground'
                            }
                        >
                            {site.enabled ? t('card.enabled') : t('card.disabled')}
                        </Badge>
                        {site.default_route_type ? (
                            <Badge variant="outline" className="font-mono text-[11px]">
                                {site.default_route_type}
                            </Badge>
                        ) : null}
                        {site.tags.map((tag) => (
                            <Badge key={tag} variant="outline" className="font-normal">
                                {tag}
                            </Badge>
                        ))}
                    </div>

                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                        <a
                            href={site.base_url}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="inline-flex min-w-0 items-center gap-1 break-all hover:text-foreground"
                        >
                            <Link2 className="size-3 shrink-0" />
                            <span>{site.base_url}</span>
                        </a>
                        {site.external_checkin_url ? (
                            <a
                                href={site.external_checkin_url}
                                target="_blank"
                                rel="noopener noreferrer"
                                className="inline-flex items-center gap-1 text-primary hover:underline"
                            >
                                <CalendarCheck2 className="size-3" />
                                {t('card.manualCheckin')}
                                <ExternalLink className="size-3" />
                            </a>
                        ) : null}
                        {site.sort_order > 0 ? (
                            <span>{t('card.sortOrder', { order: site.sort_order })}</span>
                        ) : null}
                        {site.global_weight !== 1 ? (
                            <span>×{site.global_weight}</span>
                        ) : null}
                    </div>
                </div>

                <div className="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
                    <Switch
                        checked={site.enabled}
                        onCheckedChange={(checked) => onToggleEnable(site, checked)}
                        disabled={enablePending}
                        aria-label={
                            site.enabled ? t('toast.siteDisabled') : t('toast.siteEnabled')
                        }
                    />
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={() => onTogglePin(site)}
                        disabled={pinPending}
                        title={site.is_pinned ? t('toast.siteUnpinned') : t('toast.sitePinned')}
                        aria-label={site.is_pinned ? t('toast.siteUnpinned') : t('toast.sitePinned')}
                    >
                        <Pin className="size-4" />
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={() => onEditSite(site)}
                        title={t('actions.edit')}
                        aria-label={t('actions.edit')}
                    >
                        <Pencil className="size-4" />
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={() => onArchiveSite(site)}
                        title={t('actions.archive')}
                        aria-label={t('actions.archive')}
                    >
                        <Archive className="size-4" />
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="rounded-lg text-muted-foreground hover:border-destructive/40 hover:text-destructive"
                        onClick={() => onDeleteSite(site)}
                        title={t('actions.delete')}
                        aria-label={t('actions.delete')}
                    >
                        <Trash2 className="size-4" />
                    </Button>
                </div>
            </header>

            <dl className="grid grid-cols-2 gap-2 sm:grid-cols-5">
                <div className="rounded-2xl border border-border/70 bg-background/80 px-3 py-2">
                    <dt className="text-[11px] text-muted-foreground">{t('card.accountsLabel')}</dt>
                    <dd className="mt-0.5 truncate text-base font-bold">{totalAccountCount}</dd>
                </div>
                <div className="rounded-2xl border border-border/70 bg-background/80 px-3 py-2">
                    <dt className="text-[11px] text-muted-foreground">{t('overview.totalBalance')}</dt>
                    <dd className="mt-0.5 truncate text-base font-bold">{formatCurrency(totalBalance)}</dd>
                </div>
                <div className="rounded-2xl border border-border/70 bg-background/80 px-3 py-2">
                    <dt className="text-[11px] text-muted-foreground">{t('overview.totalUsed')}</dt>
                    <dd className="mt-0.5 truncate text-base font-bold">{formatCurrency(totalUsed)}</dd>
                </div>
                <div className="rounded-2xl border border-border/70 bg-background/80 px-3 py-2">
                    <dt className="text-[11px] text-muted-foreground">{t('overview.todayIncome')}</dt>
                    <dd className="mt-0.5 truncate text-base font-bold">{formatCurrency(todayIncome)}</dd>
                </div>
                <div className="rounded-2xl border border-border/70 bg-background/80 px-3 py-2">
                    <dt className="text-[11px] text-muted-foreground">{t('overview.projectedChannels')}</dt>
                    <dd className="mt-0.5 truncate text-base font-bold">{projectedChannels}</dd>
                </div>
            </dl>

            <div className="border-t border-border/60 pt-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <button
                        type="button"
                        onClick={() => setExpanded((current) => !current)}
                        disabled={isFiltered || totalAccountCount === 0}
                        className="inline-flex items-center gap-2 rounded-lg text-sm font-medium transition-colors hover:text-primary disabled:cursor-default disabled:hover:text-foreground"
                        aria-expanded={effectiveExpanded}
                    >
                        <ChevronDown
                            className={cn(
                                'size-4 text-muted-foreground transition-transform',
                                effectiveExpanded && 'rotate-180',
                            )}
                        />
                        {t('card.accounts', { count: totalAccountCount })}
                    </button>
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="rounded-xl"
                        onClick={() => onAddAccount(site)}
                    >
                        <Plus className="size-4" />
                        {t('card.addAccount')}
                    </Button>
                </div>

                {isFiltered ? (
                    <div className="mt-2 text-xs text-muted-foreground">
                        {t('card.showingAccounts', {
                            visible: accounts.length,
                            total: totalAccountCount,
                        })}
                    </div>
                ) : null}

                {effectiveExpanded ? (
                    <div className="mt-3 space-y-3">
                        {accounts.length === 0 ? (
                            <div className="rounded-2xl border border-dashed border-border/70 bg-muted/10 px-4 py-5 text-sm text-muted-foreground">
                                {t('card.noAccounts')}
                            </div>
                        ) : (
                            accounts.map((account) => (
                                <AccountItem
                                    key={account.id}
                                    site={site}
                                    account={account}
                                    onEdit={() => onEditAccount(site, account)}
                                    onDelete={() => onDeleteAccount(site, account)}
                                />
                            ))
                        )}
                    </div>
                ) : null}
            </div>
        </article>
    );
}

type ArchivedSiteCardProps = {
    site: Site;
    restorePending: boolean;
    onRestore: (site: Site) => void;
    onDelete: (site: Site) => void;
};

export function ArchivedSiteCard({
    site,
    restorePending,
    onRestore,
    onDelete,
}: ArchivedSiteCardProps) {
    const t = useTranslations('site');
    const accountCount = site.accounts.length;
    const projectedChannels = site.accounts.reduce(
        (sum, account) => sum + account.channel_bindings.length,
        0,
    );

    return (
        <article className="flex flex-col gap-3 rounded-3xl border border-border bg-card p-4 text-card-foreground md:p-5">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0 flex-1 space-y-2">
                    <div className="flex flex-wrap items-center gap-2">
                        <h3 className="min-w-0 truncate text-lg font-bold">{site.name}</h3>
                        <Badge variant="secondary">{t(platformLabelKey(site.platform))}</Badge>
                        <Badge variant="outline" className="text-muted-foreground">
                            {t('card.archivedAt', {
                                time: formatDateTime(site.archived_at, t('sync.never')),
                            })}
                        </Badge>
                        {site.tags.map((tag) => (
                            <Badge key={tag} variant="outline" className="font-normal">
                                {tag}
                            </Badge>
                        ))}
                    </div>
                    <a
                        href={site.base_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="inline-flex min-w-0 items-center gap-1 break-all text-xs text-muted-foreground hover:text-foreground"
                    >
                        <Link2 className="size-3 shrink-0" />
                        <span>{site.base_url}</span>
                    </a>
                </div>
                <div className="flex shrink-0 items-center gap-2">
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="rounded-xl"
                        onClick={() => onRestore(site)}
                        disabled={restorePending}
                    >
                        {restorePending ? <Loader2 className="size-4 animate-spin" /> : null}
                        {t('actions.restore')}
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="rounded-xl text-muted-foreground hover:border-destructive/40 hover:text-destructive"
                        onClick={() => onDelete(site)}
                    >
                        <Trash2 className="size-4" />
                        {t('actions.delete')}
                    </Button>
                </div>
            </div>
            <div className="flex flex-wrap gap-2 text-xs">
                <Badge variant="secondary" className="font-normal">
                    {t('card.accounts', { count: accountCount })}
                </Badge>
                <Badge variant="secondary" className="font-normal">
                    {t('account.projectedSummary', { count: projectedChannels })}
                </Badge>
            </div>
        </article>
    );
}
