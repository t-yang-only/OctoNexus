import { useMemo, useState } from 'react';
import {
    Check,
    Database,
    Fingerprint,
    Loader2,
    RefreshCw,
    Search,
    Sparkles,
    X,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import type { AccountTestTarget, FingerprintStatus } from '@/api/account-test';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';
import {
    accountKey,
    formatDateOnly,
    protocolBadges,
    type TestMode,
} from './utils';

const EFFORT_OPTIONS = ['default', 'minimal', 'low', 'medium', 'high', 'xhigh', 'none'] as const;

export function SetupView({
    mode,
    onModeChange,
    targets,
    targetsLoading,
    models,
    selectedModel,
    onModelChange,
    effort,
    onEffortChange,
    concurrency,
    onConcurrencyChange,
    selectedAccounts,
    onToggleAccount,
    onSelectAll,
    eligibleAccounts,
    status,
    statusLoading,
    refreshing,
    onRefreshStatus,
    onStart,
}: {
    mode: TestMode;
    onModeChange: (mode: TestMode) => void;
    targets: AccountTestTarget[];
    targetsLoading: boolean;
    models: string[];
    selectedModel: string;
    onModelChange: (model: string) => void;
    effort: string;
    onEffortChange: (effort: string) => void;
    concurrency: string;
    onConcurrencyChange: (value: string) => void;
    selectedAccounts: Set<string>;
    onToggleAccount: (key: string) => void;
    onSelectAll: () => void;
    eligibleAccounts: AccountTestTarget[];
    status?: FingerprintStatus;
    statusLoading: boolean;
    refreshing: boolean;
    onRefreshStatus: () => void;
    onStart: () => void;
}) {
    const t = useTranslations('accountTest');
    const [search, setSearch] = useState('');
    const availableEligible = useMemo(
        () => eligibleAccounts.filter((account) => account.available),
        [eligibleAccounts],
    );
    const query = search.trim().toLowerCase();
    const filteredAccounts = useMemo(
        () =>
            eligibleAccounts.filter((account) =>
                query === ''
                    ? true
                    : `${account.channel_name} ${account.key_name} ${account.model}`.toLowerCase().includes(query),
            ),
        [eligibleAccounts, query],
    );
    const selectedCount = availableEligible.filter((account) => selectedAccounts.has(accountKey(account))).length;
    const allSelected = availableEligible.length > 0 && selectedCount === availableEligible.length;
    const canStart = selectedCount > 0 && selectedModel.trim() !== '';
    const dateLabel = status?.built_at ? formatDateOnly(status.built_at) : '';

    return (
        <div className="space-y-4">
            <div className="flex flex-wrap items-center gap-2">
                <Tabs
                    value={mode}
                    onValueChange={(value) => {
                        if (value === 'capability' || value === 'fingerprint') onModeChange(value);
                    }}
                >
                    <TabsList className="h-10 rounded-2xl p-1">
                        <TabsTrigger value="capability" className="h-8 gap-1.5 rounded-xl px-3.5 text-xs sm:text-sm">
                            <Sparkles className="size-3.5" />
                            {t('mode.capability')}
                        </TabsTrigger>
                        <TabsTrigger value="fingerprint" className="h-8 gap-1.5 rounded-xl px-3.5 text-xs sm:text-sm">
                            <Fingerprint className="size-3.5" />
                            {t('mode.fingerprint')}
                        </TabsTrigger>
                    </TabsList>
                </Tabs>
            </div>

            <p className="max-w-3xl text-sm leading-relaxed text-muted-foreground">
                {mode === 'fingerprint' ? t('description.fingerprint') : t('description.capability')}
            </p>

            {mode === 'fingerprint' ? (
                <section className="flex flex-col gap-3 rounded-3xl border border-border/70 bg-card/75 p-4 shadow-2xs sm:flex-row sm:items-center sm:justify-between">
                    <div className="flex min-w-0 items-start gap-3">
                        <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary">
                            <Database className="size-5" />
                        </span>
                        <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                                <h2 className="text-sm font-semibold">{t('reference.title')}</h2>
                                {status?.stale && status.ready ? (
                                    <Badge variant="outline" className="border-amber-500/30 bg-amber-500/10 text-[10px] font-normal text-amber-600 dark:text-amber-300">
                                        {t('reference.stale')}
                                    </Badge>
                                ) : null}
                            </div>
                            <p className="mt-1 text-xs text-muted-foreground">
                                {statusLoading
                                    ? t('reference.loading')
                                    : status?.ready
                                        ? t('reference.ready', {
                                            models: status.model_count ?? 0,
                                            date: dateLabel,
                                        })
                                        : t('reference.missing')}
                            </p>
                            {status?.error ? (
                                <p className="mt-1.5 break-words text-[11px] leading-relaxed text-rose-600 dark:text-rose-300">
                                    {status.error}
                                </p>
                            ) : null}
                        </div>
                    </div>
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="shrink-0 self-start rounded-xl sm:self-center"
                        onClick={onRefreshStatus}
                        disabled={refreshing || statusLoading}
                    >
                        {refreshing ? <Loader2 className="animate-spin" /> : <RefreshCw />}
                        {status?.ready ? t('reference.refresh') : t('reference.download')}
                    </Button>
                </section>
            ) : null}

            <section className="grid gap-3 rounded-3xl border border-border/70 bg-card/65 p-4 shadow-2xs md:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)_minmax(0,0.7fr)]">
                <div className="space-y-1.5">
                    <label className="text-xs font-medium text-muted-foreground" htmlFor="account-test-model">
                        {t('form.model')}
                    </label>
                    <Select
                        value={selectedModel}
                        onValueChange={onModelChange}
                        disabled={targetsLoading || models.length === 0}
                    >
                        <SelectTrigger id="account-test-model" className="h-11 w-full rounded-2xl px-3.5 text-sm">
                            <SelectValue placeholder={targetsLoading ? t('form.loadingModels') : t('form.modelPlaceholder')} />
                        </SelectTrigger>
                        <SelectContent className="max-h-80 rounded-2xl">
                            {models.map((model) => (
                                <SelectItem key={model} value={model} className="rounded-xl">
                                    {model}
                                </SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                </div>
                <div className="space-y-1.5">
                    <label className="text-xs font-medium text-muted-foreground" htmlFor="account-test-effort">
                        {t('form.effort')}
                    </label>
                    <Select value={effort} onValueChange={onEffortChange}>
                        <SelectTrigger id="account-test-effort" className="h-11 w-full rounded-2xl px-3.5 text-sm">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent className="rounded-2xl">
                            {EFFORT_OPTIONS.map((value) => (
                                <SelectItem key={value} value={value} className="rounded-xl">
                                    {t(`effort.${value}`)}
                                </SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                </div>
                <div className="space-y-1.5">
                    <label className="text-xs font-medium text-muted-foreground" htmlFor="account-test-concurrency">
                        {t('form.concurrency')}
                    </label>
                    <Input
                        id="account-test-concurrency"
                        type="number"
                        min={1}
                        max={12}
                        step={1}
                        value={concurrency}
                        onChange={(event) => {
                            const raw = event.target.value;
                            if (raw === '') {
                                onConcurrencyChange('');
                                return;
                            }
                            const parsed = Number.parseInt(raw, 10);
                            if (Number.isFinite(parsed)) {
                                onConcurrencyChange(String(Math.max(1, Math.min(12, parsed))));
                            }
                        }}
                        className="h-11 rounded-2xl px-3.5 text-sm tabular-nums"
                    />
                </div>
            </section>

            <section className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-baseline gap-2">
                        <h2 className="text-sm font-semibold">
                            {t('accounts.title')}{' '}
                            <span className="font-normal text-muted-foreground tabular-nums">
                                ({selectedCount}/{availableEligible.length})
                            </span>
                        </h2>
                        <span className="hidden text-[11px] text-muted-foreground sm:inline">
                            {t('accounts.hint')}
                        </span>
                    </div>
                    <div className="flex items-center gap-2">
                        <div className="relative">
                            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground/70" />
                            <Input
                                value={search}
                                onChange={(event) => setSearch(event.target.value)}
                                placeholder={t('accounts.searchPlaceholder')}
                                className="h-8 w-40 rounded-xl pl-8 text-xs sm:w-48"
                            />
                            {search ? (
                                <button
                                    type="button"
                                    aria-label={t('accounts.clearSearch')}
                                    onClick={() => setSearch('')}
                                    className="absolute right-2 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                                >
                                    <X className="size-3.5" />
                                </button>
                            ) : null}
                        </div>
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="h-8 rounded-xl px-3 text-xs"
                            onClick={onSelectAll}
                            disabled={availableEligible.length === 0}
                        >
                            {allSelected ? t('accounts.unselectAll') : t('accounts.selectAll')}
                        </Button>
                    </div>
                </div>

                {targetsLoading ? (
                    <div className="flex items-center justify-center gap-2 rounded-3xl border border-dashed border-border/70 py-12 text-sm text-muted-foreground">
                        <Loader2 className="size-4 animate-spin" />
                        {t('accounts.loading')}
                    </div>
                ) : filteredAccounts.length === 0 ? (
                    <div className="rounded-3xl border border-dashed border-border/70 px-4 py-10 text-center text-sm text-muted-foreground">
                        {selectedModel ? t('accounts.empty') : t('accounts.noModel')}
                    </div>
                ) : (
                    <div className="grid gap-2 sm:grid-cols-2">
                        {filteredAccounts.map((account) => {
                            const key = accountKey(account);
                            const checked = selectedAccounts.has(key);
                            const badges = protocolBadges(account.protocols);
                            return (
                                <label
                                    key={key}
                                    className={cn(
                                        'group flex cursor-pointer items-start gap-3 rounded-2xl border px-3.5 py-3 transition-all',
                                        account.available
                                            ? checked
                                                ? 'border-primary/45 bg-primary/8 shadow-[0_0_0_1px_var(--primary-glow)]'
                                                : 'border-border/70 bg-card/65 hover:border-primary/30 hover:bg-card'
                                            : 'cursor-not-allowed border-border/50 bg-muted/25 opacity-60',
                                    )}
                                >
                                    <Checkbox
                                        checked={checked}
                                        disabled={!account.available}
                                        onCheckedChange={() => {
                                            if (account.available) onToggleAccount(key);
                                        }}
                                        className="mt-0.5"
                                    />
                                    <div className="min-w-0 flex-1">
                                        <div className="flex items-center justify-between gap-2">
                                            <span className="truncate text-sm font-semibold">{account.channel_name}</span>
                                            {checked ? (
                                                <span className="flex size-4 shrink-0 items-center justify-center rounded-full bg-primary text-primary-foreground">
                                                    <Check className="size-2.5" />
                                                </span>
                                            ) : null}
                                        </div>
                                        <div className="mt-1 flex flex-wrap items-center gap-1.5">
                                            <Badge variant="outline" className="border-border/70 bg-muted/40 text-[10px] font-normal">
                                                {account.key_name}
                                            </Badge>
                                            {badges.map((badge) => (
                                                <span
                                                    key={badge.key}
                                                    className={cn('rounded-full border px-1.5 py-0.5 text-[9px] font-medium leading-none', badge.className)}
                                                >
                                                    {badge.label}
                                                </span>
                                            ))}
                                            {!account.available ? (
                                                <span className="rounded-full border border-border/60 px-1.5 py-0.5 text-[9px] text-muted-foreground">
                                                    {t('accounts.unavailable')}
                                                </span>
                                            ) : null}
                                        </div>
                                    </div>
                                </label>
                            );
                        })}
                    </div>
                )}
            </section>

            <div className="sticky bottom-0 z-10 -mx-1 flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-border/70 bg-card/90 px-4 py-3 shadow-lg backdrop-blur-xl">
                <div className="text-xs text-muted-foreground">
                    {mode === 'fingerprint' ? t('start.summaryFingerprint', { count: selectedCount }) : t('start.summaryCapability', { count: selectedCount })}
                </div>
                <Button
                    type="button"
                    size="lg"
                    className="min-w-36 rounded-2xl"
                    disabled={!canStart}
                    onClick={onStart}
                >
                    {mode === 'fingerprint' ? <Fingerprint /> : <Sparkles />}
                    {mode === 'fingerprint' ? t('start.fingerprint') : t('start.capability')}
                </Button>
            </div>
        </div>
    );
}
