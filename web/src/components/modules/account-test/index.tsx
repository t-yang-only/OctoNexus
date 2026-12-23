import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
    AlertTriangle,
    CheckCircle2,
    Fingerprint,
    History,
    ListChecks,
    Plus,
    Sparkles,
    Square,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import {
    accountTestTargetsQueryOptions,
    capabilityCatalogQueryOptions,
    capabilityHistoryQueryOptions,
    clearCapabilityHistory,
    clearFingerprintHistory,
    deleteCapabilityHistoryBatch,
    deleteFingerprintHistoryBatch,
    fingerprintHistoryQueryOptions,
    fingerprintStatusQueryOptions,
    refreshFingerprintData,
    runCapabilityBenchmark,
    runFingerprintTarget,
    type AccountTestTarget,
    type CapabilityCatalog,
    type CapabilityHistory,
    type CapabilityHistoryBatch,
    type FingerprintHistory,
    type HistoryBatch,
} from '@/api/account-test';
import { Button } from '@/components/ui/button';
import { Progress } from '@/components/ui/progress';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { CapabilityCard } from './CapabilityCard';
import { CapabilityHistoryView } from './CapabilityHistoryView';
import { FingerprintCard } from './FingerprintCard';
import { HistoryView } from './HistoryView';
import { SetupView } from './SetupView';
import {
    accountKey,
    errorMessage,
    formatPercent,
    matchesReferenceModel,
    targetKey,
    type RunItem,
    type TestMode,
} from './utils';

type View = 'setup' | 'results' | 'history';

const CAPABILITY_CASES_STORAGE_KEY = 'octonexus.account-test.capability.case-ids';
const CAPABILITY_PROMPT_STORAGE_KEY = 'octonexus.account-test.capability.custom-prompt';

function loadStoredCaseIds(catalog: CapabilityCatalog): string[] {
    if (typeof window === 'undefined') return [];
    try {
        const raw = window.localStorage.getItem(CAPABILITY_CASES_STORAGE_KEY);
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        if (!Array.isArray(parsed)) return [];
        const valid = new Set(catalog.cases.map((entry) => entry.id));
        return parsed.filter((id): id is string => typeof id === 'string' && valid.has(id));
    } catch {
        return [];
    }
}

function loadStoredCustomPrompt(): string {
    if (typeof window === 'undefined') return '';
    try {
        return window.localStorage.getItem(CAPABILITY_PROMPT_STORAGE_KEY) ?? '';
    } catch {
        return '';
    }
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
    const [historyMode, setHistoryMode] = useState<TestMode>('fingerprint');
    const [selectedModel, setSelectedModel] = useState('');
    const [effort, setEffort] = useState('default');
    const [concurrency, setConcurrency] = useState('3');
    const [selectedAccounts, setSelectedAccounts] = useState<Set<string>>(new Set());
    const [selectedCases, setSelectedCases] = useState<Set<string>>(new Set());
    const [customPrompt, setCustomPrompt] = useState(loadStoredCustomPrompt);
    const [runItems, setRunItems] = useState<RunItem[]>([]);
    const [running, setRunning] = useState(false);
    const [refreshing, setRefreshing] = useState(false);
    const [deletingId, setDeletingId] = useState<string | null>(null);
    const abortRef = useRef<AbortController | null>(null);
    const catalogInitialized = useRef(false);

    const targetsQuery = useQuery(accountTestTargetsQueryOptions);
    const statusQuery = useQuery(fingerprintStatusQueryOptions);
    const catalogQuery = useQuery(capabilityCatalogQueryOptions);
    const fingerprintHistory = useQuery({
        ...fingerprintHistoryQueryOptions,
        enabled: view === 'history',
    });
    const capabilityHistory = useQuery({
        ...capabilityHistoryQueryOptions,
        enabled: view === 'history',
    });

    const accounts = useMemo(() => targetsQuery.data?.accounts ?? [], [targetsQuery.data]);
    const allModels = useMemo(() => targetsQuery.data?.models ?? [], [targetsQuery.data]);
    const referenceModels = useMemo(
        () => statusQuery.data?.reference_models ?? [],
        [statusQuery.data],
    );
    // 指纹模式只展示能归入 Dubias 参考库的模型（近似匹配），能力基准模式仍展示全部渠道模型。
    const models = useMemo(() => {
        if (mode !== 'fingerprint' || referenceModels.length === 0) return allModels;
        const matched = allModels.filter((model) => matchesReferenceModel(model, referenceModels));
        return matched.length > 0 ? matched : allModels;
    }, [allModels, mode, referenceModels]);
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

    useEffect(() => {
        if (catalogInitialized.current || !catalogQuery.data) return;
        catalogInitialized.current = true;
        const stored = loadStoredCaseIds(catalogQuery.data);
        setSelectedCases(new Set(stored.length > 0 ? stored : catalogQuery.data.default_case_ids));
    }, [catalogQuery.data]);

    useEffect(() => {
        if (!catalogInitialized.current || typeof window === 'undefined') return;
        try {
            if (selectedCases.size > 0) {
                window.localStorage.setItem(CAPABILITY_CASES_STORAGE_KEY, JSON.stringify([...selectedCases]));
            } else {
                window.localStorage.removeItem(CAPABILITY_CASES_STORAGE_KEY);
            }
        } catch {
            // Storage can be unavailable in private browsing; selection still works in memory.
        }
    }, [selectedCases]);

    useEffect(() => {
        if (typeof window === 'undefined') return;
        try {
            if (customPrompt) {
                window.localStorage.setItem(CAPABILITY_PROMPT_STORAGE_KEY, customPrompt);
            } else {
                window.localStorage.removeItem(CAPABILITY_PROMPT_STORAGE_KEY);
            }
        } catch {
            // Ignore storage failures.
        }
    }, [customPrompt]);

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
        batchId: string,
        capabilityOptions?: { caseIds: string[]; customPrompt: string },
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
                        const capabilityRun = await runCapabilityBenchmark(
                            {
                                batch_id: batchId,
                                channel_id: target.channel_id,
                                key_name: target.key_name,
                                model: target.model,
                                effort: effectiveEffort,
                                case_ids: capabilityOptions?.caseIds ?? [],
                                custom_prompt: capabilityOptions?.customPrompt || undefined,
                            },
                            controller.signal,
                        );
                        updateRunItem(index, {
                            status:
                                capabilityRun.status === 'completed'
                                    ? 'completed'
                                    : capabilityRun.status === 'cancelled'
                                        ? 'cancelled'
                                        : 'failed',
                            capabilityRun,
                            error: capabilityRun.error,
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
                if (!controller.signal.aborted) {
                    void queryClient.invalidateQueries({
                        queryKey:
                            currentMode === 'fingerprint'
                                ? ['account-test', 'history']
                                : ['account-test', 'capability', 'history'],
                    });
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
        } else {
            const caseIds = Array.from(selectedCases);
            if (caseIds.length === 0) return;
            if (caseIds.includes('custom') && customPrompt.trim() === '') return;
        }
        const batchId = createBatchId();
        await executeTargets(
            chosen,
            mode,
            batchId,
            mode === 'capability'
                ? { caseIds: Array.from(selectedCases), customPrompt: customPrompt.trim() }
                : undefined,
        );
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
            capabilityRun: undefined,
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
                const capabilityRun = await runCapabilityBenchmark(
                    {
                        batch_id: item.capabilityRun?.batch_id ?? createBatchId(),
                        channel_id: item.target.channel_id,
                        key_name: item.target.key_name,
                        model: item.target.model,
                        effort: effectiveEffort,
                        case_ids: item.capabilityRun?.case_ids ?? Array.from(selectedCases),
                        custom_prompt:
                            item.capabilityRun?.custom_prompt || customPrompt.trim() || undefined,
                    },
                    controller.signal,
                );
                updateRunItem(index, {
                    status: capabilityRun.status === 'completed' ? 'completed' : 'failed',
                    capabilityRun,
                    error: capabilityRun.error,
                    finishedAt: Date.now(),
                });
                void queryClient.invalidateQueries({
                    queryKey: ['account-test', 'capability', 'history'],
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

    const openCapabilityHistoryBatch = (batch: CapabilityHistoryBatch) => {
        setRunMode('capability');
        setRunItems(
            batch.items.map((item) => ({
                key: item.id,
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
                capabilityRun: item,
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

    const deleteCapabilityHistory = async (batchId: string) => {
        setDeletingId(batchId);
        try {
            await deleteCapabilityHistoryBatch(batchId);
            await queryClient.invalidateQueries({
                queryKey: ['account-test', 'capability', 'history'],
            });
        } catch (error) {
            toast.error(t('history.deleteFailed'), { description: errorMessage(error) });
        } finally {
            setDeletingId(null);
        }
    };

    const clearCapabilityHistoryAction = async () => {
        try {
            await clearCapabilityHistory();
            await queryClient.invalidateQueries({
                queryKey: ['account-test', 'capability', 'history'],
            });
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
    const capabilityScores = runItems
        .map((item) => item.capabilityRun?.aggregate.score)
        .filter((value): value is number => value != null && Number.isFinite(value));
    const capabilityAverage =
        capabilityScores.length > 0
            ? capabilityScores.reduce((total, value) => total + value, 0) / capabilityScores.length
            : null;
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
                            onClick={() => {
                                setHistoryMode(view === 'results' ? runMode : mode);
                                setView('history');
                            }}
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
                    catalog={catalogQuery.data}
                    catalogLoading={catalogQuery.isPending}
                    selectedCases={selectedCases}
                    onCaseSelectionChange={setSelectedCases}
                    customPrompt={customPrompt}
                    onCustomPromptChange={setCustomPrompt}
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
                                ) : capabilityAverage != null ? (
                                    <span className="inline-flex items-center gap-1 rounded-full border border-primary/25 bg-primary/10 px-2.5 py-1 font-medium text-primary">
                                        <Sparkles className="size-3" />
                                        {t('results.avgScore', { score: formatPercent(capabilityAverage) })}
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
                            ) : (
                                <CapabilityCard
                                    key={`${item.key}-${index}`}
                                    item={item}
                                    catalog={catalogQuery.data}
                                    onRetry={() => void retryItem(index)}
                                    retrying={running}
                                />
                            ),
                        )}
                    </div>
                </div>
            ) : null}

            {view === 'history' ? (
                <div className="space-y-3">
                    <Tabs
                        value={historyMode}
                        onValueChange={(value) => {
                            if (value === 'fingerprint' || value === 'capability') setHistoryMode(value);
                        }}
                    >
                        <TabsList className="h-10 rounded-2xl p-1">
                            <TabsTrigger value="fingerprint" className="h-8 gap-1.5 rounded-xl px-3.5 text-xs sm:text-sm">
                                <Fingerprint className="size-3.5" />
                                {t('history.tabFingerprint')}
                            </TabsTrigger>
                            <TabsTrigger value="capability" className="h-8 gap-1.5 rounded-xl px-3.5 text-xs sm:text-sm">
                                <ListChecks className="size-3.5" />
                                {t('history.tabCapability')}
                            </TabsTrigger>
                        </TabsList>
                    </Tabs>
                    {historyMode === 'fingerprint' ? (
                        <HistoryView
                            history={fingerprintHistory.data as FingerprintHistory | undefined}
                            loading={fingerprintHistory.isPending}
                            onOpenBatch={openHistoryBatch}
                            onDeleteBatch={(batchId) => void deleteHistoryBatch(batchId)}
                            onClear={() => void clearHistory()}
                            deletingId={deletingId}
                        />
                    ) : (
                        <CapabilityHistoryView
                            history={capabilityHistory.data as CapabilityHistory | undefined}
                            loading={capabilityHistory.isPending}
                            onOpenBatch={openCapabilityHistoryBatch}
                            onDeleteBatch={(batchId) => void deleteCapabilityHistory(batchId)}
                            onClear={() => void clearCapabilityHistoryAction()}
                            deletingId={deletingId}
                        />
                    )}
                </div>
            ) : null}
        </div>
    );
}
