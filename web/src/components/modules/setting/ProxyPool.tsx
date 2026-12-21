import { useEffect, useMemo, useState } from 'react';
import {
    AlertTriangle,
    CheckCircle2,
    ChevronDown,
    ChevronUp,
    Globe,
    Layers,
    Loader2,
    Pencil,
    Play,
    Plus,
    RefreshCw,
    RotateCcw,
    Search,
    Server,
    Terminal,
    Trash2,
    X,
} from 'lucide-react';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import {
    useCreateProxySubscription,
    useDeleteProxySubscription,
    useProxyEngineStatus,
    useProxyNodes,
    useProxySubscriptions,
    useRefreshProxySubscription,
    useRestartProxyEngine,
    useTestProxyNodes,
    useUpdateProxyEngineConfig,
    useUpdateProxySubscription,
    type ProxySubscription,
} from '@/api/proxy';
import { ConfirmDialog } from '@/components/common/ConfirmDialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';

const URLTEST_INTERVALS = ['5m', '10m', '15m', '30m', '60m'] as const;
const BATCH_TEST_CHUNK = 5;

function formatBytes(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let idx = 0;
    let val = bytes;
    while (val >= 1024 && idx < units.length - 1) {
        val /= 1024;
        idx++;
    }
    return `${val.toFixed(idx === 0 ? 0 : 1)} ${units[idx]}`;
}

function formatUnixDate(unixSec: number): string {
    if (!unixSec) return '--';
    const date = new Date(unixSec * 1000);
    if (Number.isNaN(date.getTime())) return '--';
    return date.toLocaleDateString();
}

// SettingProxyPool 提供 sing-box 单端口分流引擎控制、Clash 订阅管理与节点/容灾组出口实测。
export function SettingProxyPool() {
    const t = useTranslations('proxy.pool');
    const { data: enginePayload, refetch: refetchEngine } = useProxyEngineStatus(true);
    const { data: subscriptions = [] } = useProxySubscriptions(true);
    const { data: poolData } = useProxyNodes(true);

    const updateEngine = useUpdateProxyEngineConfig();
    const restartEngine = useRestartProxyEngine();
    const createSub = useCreateProxySubscription();
    const updateSub = useUpdateProxySubscription();
    const deleteSub = useDeleteProxySubscription();
    const refreshSub = useRefreshProxySubscription();
    const testNodes = useTestProxyNodes();

    const status = enginePayload?.status;
    const [enabled, setEnabled] = useState(false);
    const [listenPort, setListenPort] = useState('10808');
    const [binaryPath, setBinaryPath] = useState('');
    const [interval, setInterval] = useState('5m');
    const [showLogs, setShowLogs] = useState(false);

    useEffect(() => {
        if (!enginePayload) return;
        setEnabled(enginePayload.status.enabled);
        setListenPort(String(enginePayload.status.listen_port || 10808));
        setBinaryPath(enginePayload.configured_path ?? '');
        setInterval(enginePayload.urltest_interval || '5m');
    }, [enginePayload]);

    // 订阅新增/编辑表单状态
    const [subFormOpen, setSubFormOpen] = useState(false);
    const [editingSub, setEditingSub] = useState<ProxySubscription | null>(null);
    const [subName, setSubName] = useState('');
    const [subUrl, setSubUrl] = useState('');
    const [subInterval, setSubInterval] = useState('360');
    const [subFetchProxy, setSubFetchProxy] = useState(false);
    const [subEnabled, setSubEnabled] = useState(true);
    const [refreshingId, setRefreshingId] = useState<number | null>(null);
    const [deletingSub, setDeletingSub] = useState<ProxySubscription | null>(null);

    // 节点浏览与批量测速状态
    const [nodeTab, setNodeTab] = useState<'groups' | 'nodes'>('nodes');
    const [regionFilter, setRegionFilter] = useState('ALL');
    const [nodeSearch, setNodeSearch] = useState('');
    const [testingTargets, setTestingTargets] = useState<Set<string>>(() => new Set());
    const [batchTesting, setBatchTesting] = useState(false);
    const [groupTestResults, setGroupTestResults] = useState<Record<string, { ok: boolean; ip?: string; ms: number; err?: string }>>({});

    const nodes = useMemo(() => poolData?.nodes ?? [], [poolData]);
    const groups = useMemo(() => poolData?.groups ?? [], [poolData]);

    const regions = useMemo(() => {
        const set = new Set<string>();
        for (const n of nodes) {
            if (n.region) set.add(n.region);
        }
        return ['ALL', ...Array.from(set).sort()];
    }, [nodes]);

    const filteredNodes = useMemo(() => {
        const q = nodeSearch.trim().toLowerCase();
        return nodes.filter((n) => {
            if (regionFilter !== 'ALL' && n.region !== regionFilter) return false;
            if (!q) return true;
            return `${n.name} ${n.subscription_name} ${n.region} ${n.protocol} ${n.last_exit_ip ?? ''}`
                .toLowerCase()
                .includes(q);
        });
    }, [nodes, regionFilter, nodeSearch]);

    const handleSaveEngine = async (overrideEnabled?: boolean) => {
        const portNum = Number(listenPort);
        if (!Number.isInteger(portNum) || portNum < 1024 || portNum > 65535) {
            toast.error(t('invalidPort'));
            return;
        }
        try {
            const res = await updateEngine.mutateAsync({
                enabled: overrideEnabled ?? enabled,
                listen_port: portNum,
                binary_path: binaryPath.trim(),
                urltest_interval: interval,
            });
            toast.success(t('engineSaved', { action: res.reload_action ?? 'ok' }));
        } catch (cause) {
            toast.error(t('engineSaveFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const handleRestartEngine = async () => {
        try {
            await restartEngine.mutateAsync();
            toast.success(t('engineRestarted'));
        } catch (cause) {
            toast.error(t('engineRestartFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const openAddSub = () => {
        setEditingSub(null);
        setSubName('');
        setSubUrl('');
        setSubInterval('360');
        setSubFetchProxy(false);
        setSubEnabled(true);
        setSubFormOpen(true);
    };

    const openEditSub = (sub: ProxySubscription) => {
        setEditingSub(sub);
        setSubName(sub.name);
        setSubUrl(''); // 编辑时默认留空以保留数据库原 URL，防止误覆盖
        setSubInterval(String(sub.update_interval_minutes ?? 360));
        setSubFetchProxy(sub.fetch_via_proxy);
        setSubEnabled(sub.enabled);
        setSubFormOpen(true);
    };

    const handleSubmitSub = async () => {
        const name = subName.trim();
        if (!name) {
            toast.error(t('subNameRequired'));
            return;
        }
        const mins = Math.max(0, Math.trunc(Number(subInterval) || 0));
        if (!editingSub) {
            if (!subUrl.trim()) {
                toast.error(t('subUrlRequired'));
                return;
            }
            try {
                const res = await createSub.mutateAsync({
                    name,
                    url: subUrl.trim(),
                    enabled: subEnabled,
                    fetch_via_proxy: subFetchProxy,
                    update_interval_minutes: mins,
                    refresh_now: true,
                });
                toast.success(t('subCreated', { count: res.parsed_count }));
                if (res.warning) toast.warning(res.warning);
                setSubFormOpen(false);
            } catch (cause) {
                toast.error(t('subSaveFailed'), { description: cause instanceof Error ? cause.message : undefined });
            }
        } else {
            try {
                await updateSub.mutateAsync({
                    id: editingSub.id,
                    data: {
                        name,
                        url: subUrl.trim() || undefined,
                        enabled: subEnabled,
                        fetch_via_proxy: subFetchProxy,
                        update_interval_minutes: mins,
                    },
                });
                toast.success(t('subUpdated'));
                setSubFormOpen(false);
            } catch (cause) {
                toast.error(t('subSaveFailed'), { description: cause instanceof Error ? cause.message : undefined });
            }
        }
    };

    const handleRefreshSub = async (sub: ProxySubscription) => {
        setRefreshingId(sub.id);
        try {
            const res = await refreshSub.mutateAsync(sub.id);
            toast.success(t('subRefreshed', { count: res.parsed_count, action: res.reload_action }));
            if (res.warning) toast.warning(res.warning);
        } catch (cause) {
            toast.error(t('subRefreshFailed'), { description: cause instanceof Error ? cause.message : undefined });
        } finally {
            setRefreshingId(null);
        }
    };

    const handleConfirmDeleteSub = async () => {
        if (!deletingSub) return;
        try {
            await deleteSub.mutateAsync(deletingSub.id);
            toast.success(t('subDeleted'));
            setDeletingSub(null);
        } catch (cause) {
            toast.error(t('subDeleteFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const runTargetBatch = async (targets: string[]) => {
        if (targets.length === 0) return;
        setTestingTargets((prev) => new Set([...prev, ...targets]));
        try {
            const res = await testNodes.mutateAsync(targets);
            for (const item of res.results) {
                const groupTarget = `group:${item.auth_user}`;
                if (targets.includes(groupTarget)) {
                    setGroupTestResults((prev) => ({
                        ...prev,
                        [groupTarget]: { ok: item.ok, ip: item.exit_ip, ms: item.latency_ms, err: item.error },
                    }));
                }
            }
        } catch (cause) {
            toast.error(t('testFailed'), { description: cause instanceof Error ? cause.message : undefined });
        } finally {
            setTestingTargets((prev) => {
                const next = new Set(prev);
                for (const tgt of targets) next.delete(tgt);
                return next;
            });
        }
    };

    // 批量测速按每批 5 个串行分批执行，避免反代超时并实时回填出口 IP 与延迟。
    const handleBatchTestVisible = async () => {
        if (batchTesting) return;
        const targets = nodeTab === 'groups'
            ? groups.map((g) => g.target)
            : filteredNodes.filter((n) => n.status === 'active').slice(0, 30).map((n) => n.target);
        if (targets.length === 0) return;
        setBatchTesting(true);
        try {
            for (let i = 0; i < targets.length; i += BATCH_TEST_CHUNK) {
                await runTargetBatch(targets.slice(i, i + BATCH_TEST_CHUNK));
            }
            toast.success(t('batchTestDone', { count: targets.length }));
        } finally {
            setBatchTesting(false);
        }
    };

    const engineBadge = !status?.binary_found
        ? { label: t('statusNoBinary'), cls: 'border-rose-500/30 bg-rose-500/12 text-rose-500 dark:text-rose-400' }
        : status.running
            ? { label: `${t('statusRunning')} · PID ${status.pid}`, cls: 'border-emerald-500/30 bg-emerald-500/12 text-emerald-500 dark:text-emerald-400' }
            : status.enabled && status.active_node_count === 0
                ? { label: t('statusStandby'), cls: 'border-amber-500/30 bg-amber-500/12 text-amber-500 dark:text-amber-300' }
                : { label: t('statusStopped'), cls: 'border-border bg-muted/60 text-muted-foreground' };

    return (
        <section className="rounded-3xl border border-border bg-card p-5 text-card-foreground space-y-5 sm:p-6">
            {/* 头部：标题 + 状态徽章 + 引擎启停 */}
            <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex items-start gap-3">
                    <span className="flex size-9 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary ring-1 ring-primary/20">
                        <Globe aria-hidden="true" className="size-4.5" />
                    </span>
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-2">
                            <h2 className="text-lg font-bold tracking-tight">{t('title')}</h2>
                            <span className={cn('inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium tabular-nums', engineBadge.cls)}>
                                {engineBadge.label}
                            </span>
                            {status?.version && (
                                <Badge variant="outline" className="h-5 font-mono text-[10px] text-muted-foreground">
                                    sing-box {status.version}
                                </Badge>
                            )}
                        </div>
                        <p className="mt-0.5 text-xs text-muted-foreground">{t('subtitle')}</p>
                    </div>
                </div>

                <div className="flex flex-wrap items-center gap-2">
                    <label className="flex items-center gap-2 rounded-xl border border-border/70 bg-muted/30 px-3 py-1.5 text-xs">
                        <span>{t('enableEngine')}</span>
                        <Switch
                            checked={enabled}
                            disabled={updateEngine.isPending}
                            onCheckedChange={(checked) => {
                                setEnabled(checked);
                                void handleSaveEngine(checked);
                            }}
                        />
                    </label>
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        disabled={restartEngine.isPending || !enabled}
                        onClick={() => void handleRestartEngine()}
                        className="h-8 rounded-xl px-3 text-xs"
                    >
                        {restartEngine.isPending ? <Loader2 className="size-3.5 animate-spin" /> : <RotateCcw className="size-3.5" />}
                        {t('restart')}
                    </Button>
                    <Button
                        type="button"
                        variant="ghost"
                        size="icon"
                        onClick={() => void refetchEngine()}
                        className="size-8 rounded-xl"
                        aria-label={t('refreshStatus')}
                    >
                        <RefreshCw className="size-3.5" />
                    </Button>
                </div>
            </div>

            {/* 引擎参数区 */}
            <div className="grid grid-cols-1 gap-3 rounded-2xl border border-border/70 bg-background/50 p-3.5 sm:grid-cols-2 lg:grid-cols-4 dark:bg-white/[0.02]">
                <div className="space-y-1">
                    <Label className="text-[11px] text-muted-foreground">{t('listenPort')}</Label>
                    <Input
                        type="number"
                        min={1024}
                        max={65535}
                        value={listenPort}
                        onChange={(e) => setListenPort(e.target.value)}
                        className="h-8 rounded-xl font-mono text-xs"
                    />
                </div>
                <div className="space-y-1">
                    <Label className="text-[11px] text-muted-foreground">{t('urltestInterval')}</Label>
                    <Select value={interval} onValueChange={setInterval}>
                        <SelectTrigger size="sm" className="h-8 w-full rounded-xl text-xs">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                            {URLTEST_INTERVALS.map((opt) => (
                                <SelectItem key={opt} value={opt} className="text-xs">{opt}</SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                </div>
                <div className="space-y-1">
                    <Label className="text-[11px] text-muted-foreground">{t('binaryPath')}</Label>
                    <Input
                        value={binaryPath}
                        onChange={(e) => setBinaryPath(e.target.value)}
                        placeholder={status?.binary_path || '/usr/local/bin/sing-box'}
                        className="h-8 rounded-xl font-mono text-xs"
                    />
                </div>
                <div className="flex items-end gap-2">
                    <Button
                        type="button"
                        size="sm"
                        disabled={updateEngine.isPending}
                        onClick={() => void handleSaveEngine()}
                        className="h-8 flex-1 rounded-xl text-xs"
                    >
                        {updateEngine.isPending && <Loader2 className="size-3.5 animate-spin" />}
                        {t('saveApply')}
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        onClick={() => setShowLogs((v) => !v)}
                        className="h-8 rounded-xl px-2.5 text-xs"
                    >
                        <Terminal className="size-3.5" />
                        {showLogs ? <ChevronUp className="size-3" /> : <ChevronDown className="size-3" />}
                    </Button>
                </div>
            </div>

            {status?.last_error && (
                <div className="flex items-start gap-2 rounded-2xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-600 dark:text-rose-300">
                    <AlertTriangle className="mt-0.5 size-4 shrink-0" />
                    <span className="break-words">{status.last_error}</span>
                </div>
            )}

            {showLogs && (
                <div className="rounded-2xl border border-border/70 bg-muted/40 p-3 font-mono text-[11px] leading-relaxed text-muted-foreground">
                    <div className="mb-1.5 flex items-center justify-between text-[10px] uppercase tracking-wider">
                        <span>{t('engineLogs')}</span>
                        <span>{status?.listen_addr || '--'} · {status?.active_node_count ?? 0} nodes · {status?.group_count ?? 0} groups</span>
                    </div>
                    {status?.recent_logs && status.recent_logs.length > 0 ? (
                        <pre className="max-h-40 overflow-y-auto whitespace-pre-wrap break-all">
                            {status.recent_logs.join('\n')}
                        </pre>
                    ) : (
                        <p className="italic opacity-70">{t('noLogs')}</p>
                    )}
                </div>
            )}

            {/* Clash 订阅列表 */}
            <div className="space-y-3 border-t border-border/60 pt-4">
                <div className="flex items-center justify-between gap-2">
                    <div>
                        <h3 className="text-sm font-semibold">{t('subscriptionsTitle')}</h3>
                        <p className="text-[11px] text-muted-foreground">{t('subscriptionsHint')}</p>
                    </div>
                    <Button type="button" size="sm" onClick={openAddSub} className="h-8 rounded-xl px-3 text-xs">
                        <Plus className="size-3.5" />
                        {t('addSubscription')}
                    </Button>
                </div>

                {subFormOpen && (
                    <div className="space-y-3 rounded-2xl border border-primary/30 bg-primary/5 p-3.5">
                        <div className="flex items-center justify-between">
                            <span className="text-xs font-semibold text-foreground">
                                {editingSub ? t('editSubscription') : t('addSubscription')}
                            </span>
                            <button type="button" onClick={() => setSubFormOpen(false)} className="text-muted-foreground hover:text-foreground">
                                <X className="size-4" />
                            </button>
                        </div>
                        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                            <div className="space-y-1">
                                <Label className="text-xs">{t('subName')}</Label>
                                <Input value={subName} onChange={(e) => setSubName(e.target.value)} placeholder="Airport A" className="h-8 rounded-xl text-xs" />
                            </div>
                            <div className="space-y-1">
                                <Label className="text-xs">{t('subInterval')}</Label>
                                <Input type="number" min={0} max={43200} value={subInterval} onChange={(e) => setSubInterval(e.target.value)} className="h-8 rounded-xl text-xs" />
                            </div>
                        </div>
                        <div className="space-y-1">
                            <Label className="text-xs">{t('subUrl')}</Label>
                            <Input
                                value={subUrl}
                                onChange={(e) => setSubUrl(e.target.value)}
                                placeholder={editingSub ? t('subUrlKeepHint') : 'https://example.com/subscribe?token=...'}
                                className="h-8 rounded-xl font-mono text-xs"
                            />
                        </div>
                        <div className="flex flex-wrap items-center justify-between gap-3">
                            <div className="flex flex-wrap items-center gap-4 text-xs">
                                <label className="flex items-center gap-1.5 cursor-pointer">
                                    <Switch checked={subEnabled} onCheckedChange={setSubEnabled} />
                                    <span>{t('subEnabled')}</span>
                                </label>
                                <label className="flex items-center gap-1.5 cursor-pointer">
                                    <Switch checked={subFetchProxy} onCheckedChange={setSubFetchProxy} />
                                    <span>{t('subFetchViaProxy')}</span>
                                </label>
                            </div>
                            <div className="flex items-center gap-2">
                                <Button type="button" variant="outline" size="sm" onClick={() => setSubFormOpen(false)} className="h-8 rounded-xl text-xs">
                                    {t('cancel')}
                                </Button>
                                <Button
                                    type="button"
                                    size="sm"
                                    disabled={createSub.isPending || updateSub.isPending}
                                    onClick={() => void handleSubmitSub()}
                                    className="h-8 rounded-xl text-xs"
                                >
                                    {(createSub.isPending || updateSub.isPending) && <Loader2 className="size-3.5 animate-spin" />}
                                    {editingSub ? t('save') : t('createAndRefresh')}
                                </Button>
                            </div>
                        </div>
                    </div>
                )}

                {subscriptions.length === 0 ? (
                    <div className="rounded-2xl border border-dashed border-border/70 px-4 py-6 text-center text-xs text-muted-foreground">
                        {t('emptySubscriptions')}
                    </div>
                ) : (
                    <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-2">
                        {subscriptions.map((sub) => {
                            const used = sub.upload_bytes + sub.download_bytes;
                            const pct = sub.total_bytes > 0 ? Math.min(100, (used / sub.total_bytes) * 100) : 0;
                            const isRefreshing = refreshingId === sub.id;
                            return (
                                <div key={sub.id} className="rounded-2xl border border-border/70 bg-background/50 p-3.5 space-y-2 dark:bg-white/[0.02]">
                                    <div className="flex flex-wrap items-start justify-between gap-2">
                                        <div className="min-w-0 space-y-0.5">
                                            <div className="flex flex-wrap items-center gap-1.5">
                                                <span className="text-sm font-semibold">{sub.name}</span>
                                                <Badge variant={sub.enabled ? 'secondary' : 'outline'} className="h-4 px-1.5 text-[10px]">
                                                    {sub.enabled ? t('active') : t('disabled')}
                                                </Badge>
                                                <Badge variant="outline" className="h-4 px-1.5 text-[10px] tabular-nums">
                                                    {t('nodeStats', { nodes: sub.node_count, skipped: sub.skipped_count })}
                                                </Badge>
                                                {(sub.referenced_channels > 0 || sub.referenced_keys > 0) && (
                                                    <Badge variant="outline" className="h-4 border-primary/30 bg-primary/10 px-1.5 text-[10px] text-primary">
                                                        {t('refCount', { channels: sub.referenced_channels, keys: sub.referenced_keys })}
                                                    </Badge>
                                                )}
                                            </div>
                                            <p className="truncate font-mono text-[11px] text-muted-foreground">{sub.masked_url}</p>
                                        </div>

                                        <div className="flex shrink-0 items-center gap-1">
                                            <Button
                                                type="button"
                                                variant="outline"
                                                size="sm"
                                                disabled={isRefreshing}
                                                onClick={() => void handleRefreshSub(sub)}
                                                className="h-7 rounded-lg px-2 text-xs"
                                            >
                                                <RefreshCw className={cn('size-3', isRefreshing && 'animate-spin')} />
                                                {t('refresh')}
                                            </Button>
                                            <Button type="button" variant="ghost" size="icon" onClick={() => openEditSub(sub)} className="size-7 rounded-lg">
                                                <Pencil className="size-3.5" />
                                            </Button>
                                            <Button type="button" variant="ghost" size="icon" onClick={() => setDeletingSub(sub)} className="size-7 rounded-lg hover:text-destructive">
                                                <Trash2 className="size-3.5" />
                                            </Button>
                                        </div>
                                    </div>

                                    {sub.total_bytes > 0 && (
                                        <div className="space-y-1">
                                            <div className="flex items-center justify-between text-[10px] tabular-nums text-muted-foreground">
                                                <span>{formatBytes(used)} / {formatBytes(sub.total_bytes)} ({pct.toFixed(1)}%)</span>
                                                {sub.expire_at > 0 && <span>{t('expireAt', { date: formatUnixDate(sub.expire_at) })}</span>}
                                            </div>
                                            <div className="h-1 w-full overflow-hidden rounded-full bg-muted">
                                                <div className="h-full rounded-full bg-primary/80" style={{ width: `${pct}%` }} />
                                            </div>
                                        </div>
                                    )}

                                    {sub.last_error && (
                                        <p className="rounded-lg bg-rose-500/10 px-2 py-1 text-[11px] text-rose-600 dark:text-rose-300">
                                            {sub.last_error}
                                        </p>
                                    )}
                                </div>
                            );
                        })}
                    </div>
                )}
            </div>

            {/* 节点与自动容灾组浏览 & 出口实测 */}
            {(nodes.length > 0 || groups.length > 0) && (
                <div className="space-y-3 border-t border-border/60 pt-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <Tabs value={nodeTab} onValueChange={(v) => setNodeTab(v as 'groups' | 'nodes')}>
                            <TabsList>
                                <TabsTrigger value="nodes" className="gap-1.5 px-2.5 text-xs">
                                    <Server className="size-3.5" />
                                    {t('nodesTab', { count: nodes.length })}
                                </TabsTrigger>
                                <TabsTrigger value="groups" className="gap-1.5 px-2.5 text-xs">
                                    <Layers className="size-3.5" />
                                    {t('groupsTab', { count: groups.length })}
                                </TabsTrigger>
                            </TabsList>
                        </Tabs>

                        <div className="flex flex-wrap items-center gap-2">
                            {nodeTab === 'nodes' && (
                                <>
                                    <Select value={regionFilter} onValueChange={setRegionFilter}>
                                        <SelectTrigger size="sm" className="h-8 w-24 rounded-xl text-xs">
                                            <SelectValue />
                                        </SelectTrigger>
                                        <SelectContent>
                                            {regions.map((r) => (
                                                <SelectItem key={r} value={r} className="text-xs">{r}</SelectItem>
                                            ))}
                                        </SelectContent>
                                    </Select>
                                    <div className="relative w-44">
                                        <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                                        <Input
                                            value={nodeSearch}
                                            onChange={(e) => setNodeSearch(e.target.value)}
                                            placeholder={t('searchNode')}
                                            className="h-8 rounded-xl pl-8 text-xs"
                                        />
                                    </div>
                                </>
                            )}
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                disabled={batchTesting || !status?.running}
                                onClick={() => void handleBatchTestVisible()}
                                className="h-8 rounded-xl px-3 text-xs"
                            >
                                {batchTesting ? <Loader2 className="size-3.5 animate-spin" /> : <Play className="size-3" />}
                                {t('batchTest')}
                            </Button>
                        </div>
                    </div>

                    {nodeTab === 'groups' ? (
                        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
                            {groups.map((grp) => {
                                const busy = testingTargets.has(grp.target);
                                const testRes = groupTestResults[grp.target];
                                return (
                                    <div key={grp.target} className="flex items-center justify-between gap-2 rounded-2xl border border-border/60 bg-background/50 px-3 py-2.5 text-xs dark:bg-white/[0.02]">
                                        <div className="min-w-0">
                                            <div className="flex items-center gap-1.5">
                                                <Layers className="size-3.5 shrink-0 text-primary" />
                                                <span className="truncate font-medium">{grp.name}</span>
                                                <Badge variant="outline" className="h-4 px-1 text-[10px] tabular-nums">{grp.node_count}</Badge>
                                            </div>
                                            <div className="mt-0.5 flex items-center gap-2 font-mono text-[10px] text-muted-foreground">
                                                <span>{grp.auth_user}</span>
                                                {testRes?.ok && (
                                                    <span className="text-emerald-500">{testRes.ip} · {testRes.ms}ms</span>
                                                )}
                                                {testRes && !testRes.ok && (
                                                    <span className="truncate text-rose-500">{testRes.err}</span>
                                                )}
                                            </div>
                                        </div>
                                        <Button
                                            type="button"
                                            variant="ghost"
                                            size="sm"
                                            disabled={busy || !status?.running}
                                            onClick={() => void runTargetBatch([grp.target])}
                                            className="h-7 shrink-0 rounded-lg px-2 text-xs"
                                        >
                                            {busy ? <Loader2 className="size-3 animate-spin" /> : <Play className="size-3" />}
                                        </Button>
                                    </div>
                                );
                            })}
                        </div>
                    ) : (
                        <div className="grid grid-cols-1 gap-2 lg:grid-cols-2">
                            {filteredNodes.map((node) => {
                                const busy = testingTargets.has(node.target);
                                const isMissing = node.status !== 'active';
                                return (
                                    <div
                                        key={node.target}
                                        className={cn(
                                            'flex items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs',
                                            isMissing
                                                ? 'border-amber-500/35 bg-amber-500/5'
                                                : 'border-border/60 bg-background/50 dark:bg-white/[0.02]',
                                        )}
                                    >
                                        <div className="min-w-0 flex-1">
                                            <div className="flex flex-wrap items-center gap-1.5">
                                                <Badge variant="outline" className="h-4 px-1 font-mono text-[9px]">{node.region}</Badge>
                                                <Badge variant="secondary" className="h-4 px-1 font-mono text-[9px] uppercase">{node.protocol}</Badge>
                                                <span className="truncate font-medium" title={node.name}>{node.name}</span>
                                                {isMissing && (
                                                    <Badge variant="outline" className="h-4 border-amber-500/40 bg-amber-500/15 px-1 text-[9px] text-amber-600 dark:text-amber-300">
                                                        {t('missing')}
                                                    </Badge>
                                                )}
                                            </div>
                                            <div className="mt-0.5 flex flex-wrap items-center gap-x-2 font-mono text-[10px] text-muted-foreground">
                                                <span>{node.subscription_name}</span>
                                                <span>·</span>
                                                <span>{node.node_key}</span>
                                                {node.last_exit_ip && (
                                                    <>
                                                        <span>·</span>
                                                        <span className="inline-flex items-center gap-0.5 text-emerald-500">
                                                            <CheckCircle2 className="size-2.5" />
                                                            {node.last_exit_ip}
                                                        </span>
                                                    </>
                                                )}
                                            </div>
                                        </div>

                                        <div className="flex shrink-0 items-center gap-2">
                                            <span className={cn(
                                                'font-mono text-[11px] tabular-nums',
                                                node.last_latency_ms > 0
                                                    ? 'text-emerald-500'
                                                    : node.last_latency_ms < 0
                                                        ? 'text-rose-500'
                                                        : 'text-muted-foreground',
                                            )}>
                                                {node.last_latency_ms > 0 ? `${node.last_latency_ms}ms` : node.last_latency_ms < 0 ? t('timeout') : '--'}
                                            </span>
                                            <Button
                                                type="button"
                                                variant="outline"
                                                size="sm"
                                                disabled={busy || isMissing || !status?.running}
                                                onClick={() => void runTargetBatch([node.target])}
                                                className="h-7 rounded-lg px-2 text-xs"
                                            >
                                                {busy ? <Loader2 className="size-3 animate-spin" /> : <Play className="size-3" />}
                                            </Button>
                                        </div>
                                    </div>
                                );
                            })}
                        </div>
                    )}
                </div>
            )}

            <ConfirmDialog
                open={Boolean(deletingSub)}
                onOpenChange={(open) => { if (!open && !deleteSub.isPending) setDeletingSub(null); }}
                title={t('confirmDeleteTitle')}
                description={deletingSub
                    ? (deletingSub.referenced_channels > 0 || deletingSub.referenced_keys > 0
                        ? t('confirmDeleteReferenced', {
                            name: deletingSub.name,
                            channels: deletingSub.referenced_channels,
                            keys: deletingSub.referenced_keys,
                        })
                        : t('confirmDeleteDesc', { name: deletingSub.name }))
                    : ''}
                confirmLabel={t('delete')}
                cancelLabel={t('cancel')}
                pending={deleteSub.isPending}
                onConfirm={() => void handleConfirmDeleteSub()}
            />
        </section>
    );
}
