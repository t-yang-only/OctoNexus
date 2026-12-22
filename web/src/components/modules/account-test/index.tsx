import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
    AlertTriangle,
    CheckCircle2,
    Clock3,
    Fingerprint,
    History,
    ListChecks,
    Loader2,
    Plus,
    RefreshCw,
    Square,
    XCircle,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import {
    accountTestTargetsQueryOptions,
    clearFingerprintHistory,
    deleteFingerprintHistoryBatch,
    fingerprintHistoryQueryOptions,
    fingerprintStatusQueryOptions,
    refreshFingerprintData,
    runCapabilityProbe,
    runFingerprintTarget,
    type AccountTestTarget,
    type FingerprintHistory,
    type HistoryBatch,
} from '@/api/account-test';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Progress } from '@/components/ui/progress';
import { cn } from '@/lib/utils';
import { FailedCard, FingerprintCard, RunningCard } from './FingerprintCard';
import { HistoryView } from './HistoryView';
import { SetupView } from './SetupView';
import {
    accountKey,
    errorMessage,
    formatLatency,
    protocolBadges,
    targetKey,
    type RunItem,
    type TestMode,
} from './utils';

type View = 'setup' | 'results' | 'history';

function CapabilityCard({
    item,
    onRetry,
    retrying,
}: {
    item: RunItem;
    onRetry?: () => void;
    retrying?: boolean;
}) {
    const t = useTranslations('accountTest');
    if (!item.capability) {
        return <FailedCard item={item} t={t} onRetry={onRetry} retrying={retrying} />;
    }
    const result = item.capability;
    const ok = result.ok;
    const protocol = protocolBadges(result.protocol)[0]?.label ?? `#${result.protocol}`;
    return (
        <div className="rounded-3xl border border-border/70 bg-card/80 p-4 text-card-foreground shadow-2xs sm:p-5">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-sm font-semibold">{item.target.channel_name}</span>
                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[11px] font-normal">
                            {result.key_name || item.target.key_name}
                        </Badge>
                    </div>
                    <p className="mt-1 truncate text-xs text-muted-foreground">{result.model || item.target.model}</p>
                </div>
                <span
                    className={cn(
                        'inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-medium',
                        ok
                            ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-600 dark:text-emerald-300'
                            : 'border-rose-500/30 bg-rose-500/12 text-rose-600 dark:text-rose-300',
                    )}
                >
                    {ok ? <CheckCircle2 className="size-3" /> : <XCircle className="size-3" />}
                    {ok ? t('capability.ok') : t('capability.failed')}
                </span>
            </div>
            <div className="mt-4 grid grid-cols-2 gap-2 sm:grid-cols-4">
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="flex items-center gap-1 text-[10px] uppercase tracking-wide text-muted-foreground">
                        <Clock3 className="size-3" />
                        {t('capability.latency')}
                    </div>
                    <div className="mt-0.5 text-sm font-semibold tabular-nums">{formatLatency(result.latency_ms)}</div>
                </div>
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-muted-foreground">{t('capability.statusCode')}</div>
                    <div className="mt-0.5 text-sm font-semibold tabular-nums">{result.status_code || '—'}</div>
                </div>
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-muted-foreground">{t('capability.protocol')}</div>
                    <div className="mt-0.5 text-sm font-semibold">{protocol}</div>
                </div>
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-muted-foreground">{t('capability.checkedAt')}</div>
                    <div className="mt-0.5 text-xs font-medium tabular-nums">
                        {result.checked_at
                            ? new Date(result.checked_at).toLocaleTimeString(undefined, { hour12: false })
                            : '—'}
                    </div>
                </div>
            </div>
            {result.message ? (
                <p className="mt-3 break-words rounded-2xl bg-muted/40 px-3 py-2 text-xs leading-relaxed text-muted-foreground">
                    {result.message}
                </p>
            ) : null}
            {onRetry ? (
                <div className="mt-3">
                    <Button type="button" variant="outline" size="sm" onClick={onRetry} disabled={retrying}>
                        {retrying ? <Loader2 className="animate-spin" /> : <RefreshCw />}
                        {t('card.retry')}
                    </Button>
                </div>
            ) : null}
        </div>
    );
}

function createBatchId(): string {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
        return crypto.randomUUID();
    }
    return `${Date.now().toString(16)}-${Math.random().toString(16).slice(2, 10)}`;
}

export function AccountTest() {
    const t = useTranslations('accountTest');
    const queryClient = useQueryClient();
    const [view, setView] = useState<View>('setup');
    const [mode, setMode] = useState<TestMode>('fingerprint');
    const [runMode, setRunMode] = useState<TestMode>('fingerprint');
    const [selectedModel, setSelectedModel] = useState('');
    const [effort, setEffort] = useState('default');
    const [concurrency, setConcurrency] = useState('3');
    const [selectedAccounts, setSelectedAccounts] = useState<Set<string>>(new Set());
    const [runItems, setRunItems] = useState<RunItem[]>([]);
    const [running, setRunning] = useState(false);
    const [refreshing, setRefreshing] = useState(false);
    const [deletingId, setDeletingId] = useState<string | null>(null);
    const abortRef = useRef<AbortController | null>(null);

    const targetsQuery = useQuery(accountTestTargetsQueryOptions);
    const statusQuery = useQuery(fingerprintStatusQueryOptions);
    const historyQuery = useQuery({
        ...fingerprintHistoryQueryOptions,
        enabled: view === 'history',
    });

    const accounts = useMemo(() => targetsQuery.data?.accounts ?? [], [targetsQuery.data]);
    const models = useMemo(() => targetsQuery.data?.models ?? [], [targetsQuery.data]);
    const eligibleAccounts = useMemo(
        () => accounts.filter((account) => account.model === selectedModel),
        [accounts, selectedModel],
    );
    const availableEligible = useMemo(
        () => eligibleAccounts.filter((account) => account.available),
        [eligibleAccounts],
    );

    useEffect(() => {
        if (models.length === 0) {
            if (selectedModel) setSelectedModel('');
            return;
        }
        if (!selectedModel || !models.includes(selectedModel)) {
            setSelectedModel(models[0]);
        }
    }, [models, selectedModel]);

    useEffect(() => {
        const allowed = new Set(availableEligible.map(accountKey));
        setSelectedAccounts((previous) => {
            let changed = false;
            const next = new Set<string>();
            previous.forEach((key) => {
                if (allowed.has(key)) {
                    next.add(key);
                } else {
                    changed = true;
                }
            });
            return changed ? next : previous;
        });
    }, [availableEligible]);

    useEffect(() => () => abortRef.current?.abort(), []);

    const toggleAccount = (key: string) => {
        setSelectedAccounts((previous) => {
            const next = new Set(previous);
            if (next.has(key)) next.delete(key);
            else next.add(key);
            return next;
        });
    };

    const selectAll = () => {
        const keys = availableEligible.map(accountKey);
        setSelectedAccounts((previous) => {
            const allSelected = keys.length > 0 && keys.every((key) => previous.has(key));
            const next = new Set(previous);
            keys.forEach((key) => {
                if (allSelected) next.delete(key);
                else next.add(key);
            });
            return next;
        });
    };

    const handleRefreshStatus = async () => {
        if (refreshing) return;
        setRefreshing(true);
        try {
            const next = await refreshFingerprintData();
            queryClient.setQueryData(fingerprintStatusQueryOptions.queryKey, next);
            if (next.error && !next.ready) {
                toast.error(t('reference.downloadFailed'), { description: next.error });
            } else if (next.error) {
                toast.warning(t('reference.refreshWarning'), { description: next.error });
            } else {
                toast.success(t('reference.refreshed'));
            }
        } catch (error) {
            toast.error(t('reference.downloadFailed'), { description: errorMessage(error) });
        } finally {
            setRefreshing(false);
        }
    };

    const ensureReferenceBank = async (): Promise<boolean> => {
        if (statusQuery.data?.ready) return true;
        setRefreshing(true);
        try {
            const next = await refreshFingerprintData();
            queryClient.setQueryData(fingerprintStatusQueryOptions.queryKey, next);
            if (!next.ready) {
                toast.error(t('reference.downloadFailed'), { description: next.error });
                return false;
            }
            return true;
        } catch (error) {
            toast.error(t('reference.downloadFailed'), { description: errorMessage(error) });
            return false;
        } finally {
            setRefreshing(false);
        }
    };

    const updateRunItem = (index: number, patch: Partial<RunItem>) => {
        setRunItems((previous) =>
            previous.map((item, itemIndex) => (itemIndex === index ? { ...item, ...patch } : item)),
        );
    };

    const concurrencyLimit = (() => {
        const parsed = Number.parseInt(concurrency, 10);
        if (!Number.isFinite(parsed)) return 3;
        return Math.max(1, Math.min(12, parsed));
    })();
    const effectiveEffort = effort === 'default' ? '' : effort;

    const executeTargets = async (
        targets: AccountTestTarget[],
        currentMode: TestMode,
        batchId?: string,
    ) => {
        const items: RunItem[] = targets.map((target) => ({
            key: targetKey(target),
            target,
            status: 'queued',
        }));
        const controller = new AbortController();
        abortRef.current = controller;
        setRunMode(currentMode);
        setRunItems(items);
        setRunning(true);
        setView('results');
        let cursor = 0;

        const worker = async () => {
            while (!controller.signal.aborted) {
                const index = cursor;
                cursor += 1;
                if (index >= items.length) return;
                const target = items[index].target;
                updateRunItem(index, { status: 'running', startedAt: Date.now() });
                try {
                    if (currentMode === 'fingerprint') {
                        const result = await runFingerprintTarget(
                            {
                                batch_id: batchId,
                                channel_id: target.channel_id,
                                key_name: target.key_name,
                                model: target.model,
                                effort: effectiveEffort,
                            },
                            controller.signal,
                        );
                        updateRunItem(index, {
                            status:
                                result.status === 'completed'
                                    ? 'completed'
                                    : result.status === 'cancelled'
                                        ? 'cancelled'
                                        : 'failed',
                            result,
                            error: result.error,
                            finishedAt: Date.now(),
                        });
                    } else {
                        const capability = await runCapabilityProbe(
                            {
                                channel_id: target.channel_id,
                                key_name: target.key_name,
                                model: target.model,
                            },
                            controller.signal,
                        );
                        updateRunItem(index, {
                            status: capability.ok ? 'completed' : 'failed',
                            capability,
                            error: capability.ok ? undefined : capability.message,
                            finishedAt: Date.now(),
                        });
                    }
                } catch (error) {
                    const aborted =
                        controller.signal.aborted ||
                        (error instanceof DOMException && error.name === 'AbortError');
                    updateRunItem(index, {
                        status: aborted ? 'cancelled' : 'failed',
                        error: aborted ? undefined : errorMessage(error),
                        finishedAt: Date.now(),
                    });
                }
                if (currentMode === 'fingerprint' && !controller.signal.aborted) {
                    void queryClient.invalidateQueries({ queryKey: ['account-test', 'history'] });
                }
            }
        };

        await Promise.all(
            Array.from({ length: Math.min(concurrencyLimit, Math.max(items.length, 1)) }, () => worker()),
        );
        if (controller.signal.aborted) {
            setRunItems((previous) =>
                previous.map((item) =>
                    item.status === 'queued' ? { ...item, status: 'cancelled' } : item,
                ),
            );
        }
        if (abortRef.current === controller) abortRef.current = null;
        setRunning(false);
    };

    const handleStart = async () => {
        if (running) return;
        const chosen = availableEligible.filter((account) =>
            selectedAccounts.has(accountKey(account)),
        );
        if (chosen.length === 0 || !selectedModel) return;
        if (mode === 'fingerprint') {
            const ready = await ensureReferenceBank();
            if (!ready) return;
        }
        const batchId = mode === 'fingerprint' ? createBatchId() : undefined;
        await executeTargets(chosen, mode, batchId);
    };

    const retryItem = async (index: number) => {
        if (running) return;
        const item = runItems[index];
        if (!item) return;
        const controller = new AbortController();
        abortRef.current = controller;
        setRunning(true);
        const currentMode = runMode;
        updateRunItem(index, {
            status: 'running',
            startedAt: Date.now(),
            finishedAt: undefined,
            error: undefined,
            result: undefined,
            capability: undefined,
        });
        try {
            if (currentMode === 'fingerprint') {
                const result = await runFingerprintTarget(
                    {
                        batch_id: item.result?.batch_id ?? createBatchId(),
                        channel_id: item.target.channel_id,
                        key_name: item.target.key_name,
                        model: item.target.model,
                        effort: effectiveEffort,
                    },
                    controller.signal,
                );
                updateRunItem(index, {
                    status: result.status === 'completed' ? 'completed' : 'failed',
                    result,
                    error: result.error,
                    finishedAt: Date.now(),
                });
                void queryClient.invalidateQueries({ queryKey: ['account-test', 'history'] });
            } else {
                const capability = await runCapabilityProbe(
                    {
                        channel_id: item.target.channel_id,
                        key_name: item.target.key_name,
                        model: item.target.model,
                    },
                    controller.signal,
                );
                updateRunItem(index, {
                    status: capability.ok ? 'completed' : 'failed',
                    capability,
                    error: capability.ok ? undefined : capability.message,
                    finishedAt: Date.now(),
                });
            }
        } catch (error) {
            const aborted =
                controller.signal.aborted ||
                (error instanceof DOMException && error.name === 'AbortError');
            updateRunItem(index, {
                status: aborted ? 'cancelled' : 'failed',
                error: aborted ? undefined : errorMessage(error),
                finishedAt: Date.now(),
            });
        } finally {
            if (abortRef.current === controller) abortRef.current = null;
            setRunning(false);
        }
    };

    const cancelRun = () => {
        abortRef.current?.abort();
    };

    const goNewTest = () => {
        if (running) return;
        setView('setup');
        setRunItems([]);
    };

    const openHistoryBatch = (batch: HistoryBatch) => {
        setRunMode('fingerprint');
        setRunItems(
            batch.items.map((item) => ({
                key: `${item.id}::${item.model}`,
                target: {
                    channel_id: item.channel_id,
                    channel_name: item.channel_name,
                    key_name: item.key_name,
                    model: item.model,
                    protocols: 0,
                    available: true,
                },
                status:
                    item.status === 'completed'
                        ? 'completed'
                        : item.status === 'cancelled'
                            ? 'cancelled'
                            : 'failed',
                result: item,
                error: item.error,
                startedAt: item.started_at ? new Date(item.started_at).getTime() : undefined,
                finishedAt: item.finished_at ? new Date(item.finished_at).getTime() : undefined,
            })),
        );
        setView('results');
    };

    const deleteHistoryBatch = async (batchId: string) => {
        setDeletingId(batchId);
        try {
            await deleteFingerprintHistoryBatch(batchId);
            await queryClient.invalidateQueries({ queryKey: ['account-test', 'history'] });
        } catch (error) {
            toast.error(t('history.deleteFailed'), { description: errorMessage(error) });
        } finally {
            setDeletingId(null);
        }
    };

    const clearHistory = async () => {
        try {
            await clearFingerprintHistory();
            await queryClient.invalidateQueries({ queryKey: ['account-test', 'history'] });
            toast.success(t('history.cleared'));
        } catch (error) {
            toast.error(t('history.clearFailed'), { description: errorMessage(error) });
        }
    };

    const completedCount = runItems.filter((item) => item.status === 'completed').length;
    const failedCount = runItems.filter((item) => item.status === 'failed').length;
    const cancelledCount = runItems.filter((item) => item.status === 'cancelled').length;
    const matchCount = runItems.filter(
        (item) => item.result?.status === 'completed' && item.result.match_verdict === 'match',
    ).length;
    const finishedCount = completedCount + failedCount + cancelledCount;
    const runProgress = runItems.length > 0 ? Math.round((finishedCount / runItems.length) * 100) : 0;

    return (
        <div className="flex h-full min-h-0 flex-col gap-3 overflow-y-auto pr-1 pb-6">
            <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-xs text-muted-foreground">
                    {view === 'setup' ? (
                        <>
                            <Fingerprint className="size-3.5 text-primary" />
                            {mode === 'fingerprint' ? t('header.fingerprintSetup') : t('header.capabilitySetup')}
                        </>
                    ) : view === 'history' ? (
                        <>
                            <History className="size-3.5 text-primary" />
                            {t('header.history')}
                        </>
                    ) : (
                        <>
                            <ListChecks className="size-3.5 text-primary" />
                            {runMode === 'fingerprint' ? t('results.titleFingerprint') : t('results.titleCapability')}
                        </>
                    )}
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                    {view === 'results' && running ? (
                        <Button type="button" variant="outline" size="sm" className="h-8 rounded-xl px-3 text-xs" onClick={cancelRun}>
                            <Square className="fill-current" />
                            {t('actions.cancel')}
                        </Button>
                    ) : null}
                    {view !== 'setup' ? (
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="h-8 rounded-xl px-3 text-xs"
                            onClick={goNewTest}
                            disabled={running}
                        >
                            <Plus />
                            {t('actions.newTest')}
                        </Button>
                    ) : null}
                    {view !== 'history' ? (
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="h-8 rounded-xl px-3 text-xs"
                            onClick={() => setView('history')}
                            disabled={running}
                        >
                            <History />
                            {t('actions.history')}
                        </Button>
                    ) : null}
                </div>
            </div>

            {view === 'setup' ? (
                <SetupView
                    mode={mode}
                    onModeChange={setMode}
                    targets={accounts}
                    targetsLoading={targetsQuery.isPending}
                    models={models}
                    selectedModel={selectedModel}
                    onModelChange={setSelectedModel}
                    effort={effort}
                    onEffortChange={setEffort}
                    concurrency={concurrency}
                    onConcurrencyChange={setConcurrency}
                    selectedAccounts={selectedAccounts}
                    onToggleAccount={toggleAccount}
                    onSelectAll={selectAll}
                    eligibleAccounts={eligibleAccounts}
                    status={statusQuery.data}
                    statusLoading={statusQuery.isPending}
                    refreshing={refreshing}
                    onRefreshStatus={handleRefreshStatus}
                    onStart={handleStart}
                />
            ) : null}

            {view === 'results' ? (
                <div className="space-y-3">
                    <div className="rounded-3xl border border-border/70 bg-card/70 p-4 shadow-2xs">
                        <div className="flex flex-wrap items-center justify-between gap-3">
                            <div>
                                <h2 className="text-sm font-semibold">
                                    {runMode === 'fingerprint' ? t('results.titleFingerprint') : t('results.titleCapability')}
                                </h2>
                                <p className="mt-0.5 text-xs text-muted-foreground">
                                    {running
                                        ? t('results.progress', { done: finishedCount, total: runItems.length })
                                        : t('results.summary', {
                                            total: runItems.length,
                                            completed: completedCount,
                                            failed: failedCount,
                                        })}
                                </p>
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                                {runMode === 'fingerprint' ? (
                                    <span className="inline-flex items-center gap-1 rounded-full border border-emerald-500/25 bg-emerald-500/10 px-2.5 py-1 font-medium text-emerald-600 dark:text-emerald-300">
                                        <CheckCircle2 className="size-3" />
                                        {t('results.matched', { count: matchCount })}
                                    </span>
                                ) : null}
                                {failedCount > 0 ? (
                                    <span className="inline-flex items-center gap-1 rounded-full border border-rose-500/25 bg-rose-500/10 px-2.5 py-1 font-medium text-rose-600 dark:text-rose-300">
                                        <AlertTriangle className="size-3" />
                                        {t('results.failedCount', { count: failedCount })}
                                    </span>
                                ) : null}
                                {cancelledCount > 0 ? (
                                    <span className="rounded-full border border-border/70 bg-muted/40 px-2.5 py-1 text-muted-foreground">
                                        {t('results.cancelledCount', { count: cancelledCount })}
                                    </span>
                                ) : null}
                            </div>
                        </div>
                        {running ? (
                            <div className="mt-3">
                                <Progress value={runProgress} className="h-1.5" />
                            </div>
                        ) : null}
                        {runMode === 'capability' ? (
                            <p className="mt-2 text-[11px] text-muted-foreground">{t('results.capabilityHint')}</p>
                        ) : null}
                    </div>

                    <div className="space-y-2.5">
                        {runItems.map((item, index) =>
                            runMode === 'fingerprint' ? (
                                <FingerprintCard
                                    key={`${item.key}-${index}`}
                                    item={item}
                                    onRetry={() => void retryItem(index)}
                                    retrying={running}
                                />
                            ) : item.status === 'queued' || item.status === 'running' ? (
                                <RunningCard key={`${item.key}-${index}`} item={item} t={t} />
                            ) : (
                                <CapabilityCard
                                    key={`${item.key}-${index}`}
                                    item={item}
                                    onRetry={() => void retryItem(index)}
                                    retrying={running}
                                />
                            ),
                        )}
                    </div>
                </div>
            ) : null}

            {view === 'history' ? (
                <HistoryView
                    history={historyQuery.data as FingerprintHistory | undefined}
                    loading={historyQuery.isPending}
                    onOpenBatch={openHistoryBatch}
                    onDeleteBatch={(batchId) => void deleteHistoryBatch(batchId)}
                    onClear={() => void clearHistory()}
                    deletingId={deletingId}
                />
            ) : null}
        </div>
    );
}
