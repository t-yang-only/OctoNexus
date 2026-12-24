import { useMemo, useState } from 'react';
import {
    BookOpenCheck,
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
import type {
    AccountTestTarget,
    CapabilityCatalog,
    CapabilityCatalogCase,
    FingerprintStatus,
} from '@/api/account-test';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';
import {
    accountKey,
    CAPABILITY_SUITE_ORDER,
    capabilitySuiteTone,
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
    catalog,
    catalogLoading,
    selectedCases,
    onCaseSelectionChange,
    customPrompt,
    onCustomPromptChange,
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
    catalog?: CapabilityCatalog;
    catalogLoading: boolean;
    selectedCases: Set<string>;
    onCaseSelectionChange: (next: Set<string>) => void;
    customPrompt: string;
    onCustomPromptChange: (value: string) => void;
    onStart: () => void;
}) {
    const t = useTranslations('accountTest');
    const [search, setSearch] = useState('');
    const [activeSuite, setActiveSuite] = useState('IFEval');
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
    const catalogCases = catalog?.cases ?? [];
    const suites = useMemo(() => {
        const grouped = new Map<string, CapabilityCatalogCase[]>();
        for (const entry of catalogCases) {
            const list = grouped.get(entry.suite) ?? [];
            list.push(entry);
            grouped.set(entry.suite, list);
        }
        const order = new Map<string, number>(CAPABILITY_SUITE_ORDER.map((suite, index) => [suite, index]));
        return [...grouped.entries()].sort(
            ([a], [b]) => (order.get(a) ?? 99) - (order.get(b) ?? 99) || a.localeCompare(b),
        );
    }, [catalogCases]);
    const effectiveSuite = suites.some(([suite]) => suite === activeSuite) ? activeSuite : (suites[0]?.[0] ?? 'IFEval');
    const activeCases = suites.find(([suite]) => suite === effectiveSuite)?.[1] ?? [];
    const customCaseSelected = selectedCases.has('custom');
    const hasValidCases =
        mode === 'fingerprint'
            ? true
            : selectedCases.size > 0 && (!customCaseSelected || customPrompt.trim() !== '');
    const canStart = selectedCount > 0 && selectedModel.trim() !== '' && hasValidCases;
    const dateLabel = status?.built_at ? formatDateOnly(status.built_at) : '';

    const toggleCase = (id: string, checked: boolean) => {
        const next = new Set(selectedCases);
        if (checked) next.add(id);
        else next.delete(id);
        onCaseSelectionChange(next);
    };

    const toggleSuite = (cases: CapabilityCatalogCase[]) => {
        const ids = cases.map((entry) => entry.id);
        const allSuiteSelected = ids.length > 0 && ids.every((id) => selectedCases.has(id));
        const next = new Set(selectedCases);
        ids.forEach((id) => {
            if (allSuiteSelected) next.delete(id);
            else next.add(id);
        });
        onCaseSelectionChange(next);
    };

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
            ) : (
                <section className="space-y-3 rounded-3xl border border-border/70 bg-card/65 p-4 shadow-2xs">
                    <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between">
                        <div className="flex min-w-0 items-start gap-3">
                            <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary">
                                <BookOpenCheck className="size-5" />
                            </span>
                            <div className="min-w-0">
                                <div className="flex flex-wrap items-center gap-2">
                                    <h2 className="text-sm font-semibold">{t('capability.catalogTitle')}</h2>
                                    <span className="text-[11px] text-muted-foreground tabular-nums">
                                        {t('capability.selectedCount', {
                                            selected: selectedCases.size,
                                            total: catalogCases.length,
                                        })}
                                    </span>
                                </div>
                                <p className="mt-1 max-w-2xl text-[11px] leading-relaxed text-muted-foreground">
                                    {t('capability.catalogHint')}
                                </p>
                            </div>
                        </div>
                        <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                className="h-8 rounded-xl px-2.5 text-xs"
                                disabled={!catalog || catalogLoading}
                                onClick={() => onCaseSelectionChange(new Set(catalog?.default_case_ids ?? []))}
                            >
                                {t('capability.presetDefault')}
                            </Button>
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                className="h-8 rounded-xl px-2.5 text-xs"
                                disabled={!catalog || catalogLoading}
                                onClick={() => onCaseSelectionChange(new Set(catalog?.full_case_ids ?? []))}
                            >
                                {t('capability.presetFull')}
                            </Button>
                            <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                className="h-8 rounded-xl px-2.5 text-xs"
                                disabled={selectedCases.size === 0}
                                onClick={() => onCaseSelectionChange(new Set())}
                            >
                                {t('capability.presetClear')}
                            </Button>
                        </div>
                    </div>

                    {catalogLoading ? (
                        <div className="flex items-center justify-center gap-2 rounded-2xl border border-dashed border-border/70 py-10 text-sm text-muted-foreground">
                            <Loader2 className="size-4 animate-spin" />
                            {t('capability.catalogLoading')}
                        </div>
                    ) : catalogCases.length === 0 ? (
                        <div className="rounded-2xl border border-dashed border-border/70 px-4 py-8 text-center text-sm text-muted-foreground">
                            {t('capability.catalogUnavailable')}
                        </div>
                    ) : (
                        <>
                            <div className="flex flex-wrap gap-1.5">
                                {suites.map(([suite, cases]) => {
                                    const selectedInSuite = cases.filter((entry) => selectedCases.has(entry.id)).length;
                                    const active = suite === effectiveSuite;
                                    return (
                                        <button
                                            key={suite}
                                            type="button"
                                            onClick={() => setActiveSuite(suite)}
                                            className={cn(
                                                'inline-flex items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-medium transition-all',
                                                active
                                                    ? 'border-primary/45 bg-primary/10 text-foreground'
                                                    : 'border-border/65 bg-background/35 text-muted-foreground hover:border-primary/30 hover:text-foreground',
                                            )}
                                        >
                                            {t(`capability.suites.${suite}`)}
                                            <span className="text-[10px] tabular-nums opacity-75">
                                                {selectedInSuite}/{cases.length}
                                            </span>
                                        </button>
                                    );
                                })}
                            </div>

                            <div className="flex flex-wrap items-center justify-between gap-2">
                                <div className="flex items-center gap-2">
                                    <span className={cn('rounded-full border px-2 py-0.5 text-[10px] font-medium', capabilitySuiteTone(effectiveSuite))}>
                                        {t(`capability.suites.${effectiveSuite}`)}
                                    </span>
                                    <span className="text-[11px] text-muted-foreground">
                                        {t('capability.suiteHint')}
                                    </span>
                                </div>
                                <Button
                                    type="button"
                                    variant="outline"
                                    size="sm"
                                    className="h-7 rounded-lg px-2.5 text-[11px]"
                                    onClick={() => toggleSuite(activeCases)}
                                >
                                    {activeCases.length > 0 && activeCases.every((entry) => selectedCases.has(entry.id))
                                        ? t('capability.clearSuite')
                                        : t('capability.selectSuite')}
                                </Button>
                            </div>

                            <div className="grid gap-2 sm:grid-cols-2">
                                {activeCases.map((entry) => {
                                    const checked = selectedCases.has(entry.id);
                                    const isManual = entry.grader === 'manual' || entry.rules.length === 0;
                                    const ruleSummary = isManual
                                        ? t('capability.manualBadge')
                                        : entry.rules
                                              .map((rule) => t(`capability.gradeRules.${rule.kind}`, { count: rule.count ?? 0 }))
                                              .join(' · ');
                                    const licenseNotice =
                                        entry.suite !== 'Cockpit' && entry.suite !== 'Manual'
                                            ? catalog?.notices?.[entry.suite]
                                            : undefined;
                                    return (
                                        <div
                                            key={entry.id}
                                            className={cn(
                                                'rounded-2xl border transition-all',
                                                checked
                                                    ? 'border-primary/45 bg-primary/8 shadow-[0_0_0_1px_var(--primary-glow)]'
                                                    : 'border-border/70 bg-background/35 hover:border-primary/30',
                                            )}
                                        >
                                            <label className="flex cursor-pointer items-start gap-2.5 px-3 py-2.5">
                                                <Checkbox
                                                    checked={checked}
                                                    onCheckedChange={(value) => toggleCase(entry.id, value === true)}
                                                    className="mt-0.5"
                                                />
                                                <div className="min-w-0 flex-1">
                                                    <div className="flex flex-wrap items-center gap-1.5">
                                                        <span className="text-xs font-semibold">
                                                            {t(`capability.cases.${entry.id}`)}
                                                        </span>
                                                        {entry.legacy ? (
                                                            <span className="rounded-full border border-border/70 bg-muted/35 px-1.5 py-0.5 text-[9px] text-muted-foreground">
                                                                {t('capability.legacy')}
                                                            </span>
                                                        ) : null}
                                                        {isManual ? (
                                                            <span className="rounded-full border border-border/70 bg-muted/35 px-1.5 py-0.5 text-[9px] text-muted-foreground">
                                                                {t('capability.manualBadge')}
                                                            </span>
                                                        ) : null}
                                                    </div>
                                                    <div className="mt-0.5 text-[10px] text-muted-foreground">
                                                        {ruleSummary}
                                                    </div>
                                                </div>
                                            </label>
                                            {entry.custom ? (
                                                checked ? (
                                                    <div className="border-t border-border/50 px-3 py-2.5">
                                                        <textarea
                                                            value={customPrompt}
                                                            onChange={(event) => onCustomPromptChange(event.target.value)}
                                                            rows={3}
                                                            maxLength={100000}
                                                            placeholder={t('capability.customPlaceholder')}
                                                            className="w-full resize-y rounded-xl border border-input bg-background/60 px-2.5 py-2 text-xs outline-none transition-colors placeholder:text-muted-foreground/70 focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/25 dark:bg-white/[0.04]"
                                                        />
                                                        {customPrompt.trim() === '' ? (
                                                            <p className="mt-1 text-[10px] text-amber-600 dark:text-amber-300">
                                                                {t('capability.customRequired')}
                                                            </p>
                                                        ) : null}
                                                    </div>
                                                ) : null
                                            ) : (
                                                <details className="border-t border-border/50 px-3 py-2 text-[11px] text-muted-foreground">
                                                    <summary className="cursor-pointer select-none font-medium hover:text-foreground">
                                                        {t('capability.showDetails')}
                                                    </summary>
                                                    <div className="mt-2 space-y-2">
                                                        <div>
                                                            <div className="mb-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground/70">
                                                                {t('capability.promptLabel')}
                                                            </div>
                                                            <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-xl bg-muted/40 p-2 font-sans text-[11px] leading-relaxed text-foreground/80">
                                                                {entry.prompt}
                                                            </pre>
                                                        </div>
                                                        {entry.id === 'candy' ? (
                                                            <div>
                                                                <div className="mb-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground/70">
                                                                    {t('capability.referenceLabel')}
                                                                </div>
                                                                <p className="rounded-xl bg-muted/40 p-2 text-[11px] leading-relaxed">
                                                                    {t('capability.candyReference')}
                                                                </p>
                                                            </div>
                                                        ) : entry.reference ? (
                                                            <div>
                                                                <div className="mb-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground/70">
                                                                    {t('capability.referenceLabel')}
                                                                </div>
                                                                <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-xl bg-muted/40 p-2 font-sans text-[11px] leading-relaxed text-foreground/80">
                                                                    {entry.reference}
                                                                </pre>
                                                            </div>
                                                        ) : null}
                                                        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] text-muted-foreground/80">
                                                            <span>{entry.suite} · {entry.source_id || entry.id}</span>
                                                            <span>· {entry.release || '—'}</span>
                                                            <span>· {entry.grader_version}</span>
                                                        </div>
                                                        {licenseNotice ? (
                                                            <details className="rounded-xl border border-border/50 bg-muted/25 px-2.5 py-2">
                                                                <summary className="cursor-pointer select-none text-[10px] font-medium text-muted-foreground hover:text-foreground">
                                                                    {t('capability.licenseLabel')}
                                                                </summary>
                                                                <pre className="mt-1.5 max-h-40 overflow-auto whitespace-pre-wrap break-words font-sans text-[10px] leading-relaxed text-muted-foreground">
                                                                    {licenseNotice}
                                                                </pre>
                                                            </details>
                                                        ) : null}
                                                    </div>
                                                </details>
                                            )}
                                        </div>
                                    );
                                })}
                            </div>
                        </>
                    )}
                </section>
            )}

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
                    {mode === 'fingerprint'
                        ? t('start.summaryFingerprint', { count: selectedCount })
                        : t('start.summaryCapability', {
                              accounts: selectedCount,
                              cases: selectedCases.size,
                              requests: selectedCount * selectedCases.size,
                          })}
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
