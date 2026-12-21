import { useEffect, useRef, useState } from 'react';
import {
    AlertCircle,
    Check,
    Gauge,
    Loader2,
    Pencil,
    Plus,
    RefreshCw,
    Trash2,
    X,
} from 'lucide-react';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import {
    Protocol,
    probeChannelKeyConcurrency,
    type ChannelConcurrencyProbeResult,
} from '@/api/channel';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { IconButton } from '@/components/common/IconButton';
import { cn } from '@/lib/utils';
import { ChannelBalancePanel } from './ChannelBalancePanel';
import { useModelProbe } from './probe';
import { grantKey, toChannelConfig, type ChannelFormState } from './state';

const PROBE_CEILING_OPTIONS = [8, 16, 32] as const;
const NON_IMAGE_PROTOCOL_MASK =
    Protocol.OpenAIChatCompletion | Protocol.OpenAIResponse | Protocol.AnthropicMessage;

// maskKey 显示凭据尾部, 其余以点替代。
function maskKey(key: string) {
    return key.length <= 8 ? key : `${key.slice(0, 3)}••••${key.slice(-4)}`;
}

// pickProbeTarget 为指定凭据挑选用于并发探测的首个非图片模型与协议。
function pickProbeTarget(state: ChannelFormState, keyName: string): { model: string; protocol: number } | null {
    for (const modelName of state.models) {
        const protocols = state.grants.get(grantKey(modelName, keyName)) ?? 0;
        const chatProtocols = protocols & NON_IMAGE_PROTOCOL_MASK;
        if (chatProtocols !== 0) {
            return { model: modelName, protocol: 0 };
        }
    }
    if (state.models.length > 0) {
        return { model: state.models[0], protocol: 0 };
    }
    return null;
}

// FormKeys 渠道凭据的增删改、模型拉取与一键自动测并发。
// 凭据改名后其授权要跟着改名, 否则授权会指向已不存在的凭据; 删除凭据同时删掉它的全部授权。
export function FormKeys({ state, setState, channelId }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
    channelId?: number; // 仅编辑已保存渠道时传入，新建态不查询余额。
}) {
    const t = useTranslations('channel.form');
    const { probe, pendingKey } = useModelProbe();
    const [editing, setEditing] = useState<number | null>(null);
    const [draft, setDraft] = useState({ name: '', key: '', max_concurrency: '0' });
    const [maxProbe, setMaxProbe] = useState<number>(16);
    const [probingConcurrency, setProbingConcurrency] = useState<{ keyName: string; model: string } | null>(null);
    const [probeResults, setProbeResults] = useState<Record<string, ChannelConcurrencyProbeResult>>({});
    const abortRef = useRef<AbortController | null>(null);

    useEffect(() => () => {
        abortRef.current?.abort();
    }, []);

    const renameGrants = (from: string, to: string) => {
        const grants = new Map(state.grants);
        for (const modelName of state.models) {
            const old = grantKey(modelName, from);
            const grant = grants.get(old);
            if (grant === undefined) continue;
            grants.delete(old);
            grants.set(grantKey(modelName, to), grant);
        }
        return grants;
    };

    const commit = (index: number) => {
        const name = draft.name.trim();
        if (!name || state.keys.some((k, i) => i !== index && k.name === name)) return;
        const previous = state.keys[index].name;
        setState({
            ...state,
            keys: state.keys.map((k, i) => (i === index
                ? { ...k, name, key: draft.key.trim(), max_concurrency: Math.max(0, Math.trunc(Number(draft.max_concurrency) || 0)) }
                : k)),
            grants: name === previous ? state.grants : renameGrants(previous, name),
        });
        if (name !== previous) {
            setProbeResults((prev) => {
                if (!(previous in prev)) return prev;
                const next = { ...prev, [name]: prev[previous] };
                delete next[previous];
                return next;
            });
        }
        setEditing(null);
    };

    const remove = (index: number) => {
        const removed = state.keys[index].name;
        const grants = new Map(state.grants);
        for (const modelName of state.models) grants.delete(grantKey(modelName, removed));
        setState({ ...state, keys: state.keys.filter((_, i) => i !== index), grants });
        setProbeResults((prev) => {
            if (!(removed in prev)) return prev;
            const next = { ...prev };
            delete next[removed];
            return next;
        });
    };

    const grantCount = (keyName: string) =>
        state.models.filter((m) => (state.grants.get(grantKey(m, keyName)) ?? 0) !== 0).length;

    const add = () => {
        // 名称在渠道内唯一, 递增取一个未占用的默认名。
        let n = state.keys.length + 1;
        while (state.keys.some((k) => k.name === `key-${n}`)) n += 1;
        setState({ ...state, keys: [...state.keys, { name: `key-${n}`, key: '', enabled: true, max_concurrency: 0 }] });
        setDraft({ name: `key-${n}`, key: '', max_concurrency: '0' });
        setEditing(state.keys.length);
    };

    const cancelConcurrencyProbe = () => {
        abortRef.current?.abort();
        abortRef.current = null;
        setProbingConcurrency(null);
    };

    const runConcurrencyProbe = async (keyName: string, rawKey: string) => {
        const trimmedKey = rawKey.trim();
        if (!trimmedKey || !state.base_url.trim()) return;
        const target = pickProbeTarget(state, keyName);
        if (!target) {
            toast.warning(t('concurrencyProbeNeedModel'));
            return;
        }

        abortRef.current?.abort();
        const controller = new AbortController();
        abortRef.current = controller;
        setProbingConcurrency({ keyName, model: target.model });

        try {
            const result = await probeChannelKeyConcurrency(
                {
                    channel_id: channelId ?? 0,
                    channel: toChannelConfig(state),
                    key: trimmedKey,
                    key_name: keyName,
                    model: target.model,
                    protocol: target.protocol,
                    max_probe: maxProbe,
                },
                controller.signal,
            );
            setProbeResults((prev) => ({ ...prev, [keyName]: result }));
            if (result.ok) {
                toast.success(
                    result.reached_ceiling
                        ? t('concurrencyProbeCeilingToast', { count: result.recommended_concurrency })
                        : t('concurrencyProbeSuccessToast', { count: result.recommended_concurrency }),
                );
            } else {
                toast.error(t('concurrencyProbeFailed'), { description: result.message || undefined });
            }
        } catch (error) {
            if (error instanceof DOMException && error.name === 'AbortError') {
                return;
            }
            const message = error instanceof Error ? error.message : String(error);
            toast.error(t('concurrencyProbeFailed'), { description: message });
        } finally {
            if (abortRef.current === controller) {
                abortRef.current = null;
                setProbingConcurrency(null);
            }
        }
    };

    const applyRecommendedConcurrency = (index: number, value: number) => {
        const clamped = Math.max(0, Math.trunc(value));
        setState({
            ...state,
            keys: state.keys.map((k, i) => (i === index ? { ...k, max_concurrency: clamped } : k)),
        });
        toast.success(t('concurrencyProbeApplied', { count: clamped }));
    };

    return (
        // 撑满步骤区高度, 凭据列表内部滚动。
        <div className="flex h-full min-h-0 flex-col gap-3">
            <div className="flex shrink-0 flex-wrap items-center justify-between gap-2">
                <span className="text-sm font-medium">{t('keys')} ({state.keys.length})</span>
                <div className="flex items-center gap-2">
                    <div
                        className="inline-flex items-center gap-1 rounded-xl border border-border/70 bg-muted/45 px-1.5 py-0.5 text-[11px] dark:bg-white/[0.04]"
                        title={t('concurrencyProbeCeilingHint')}
                    >
                        <Gauge className="size-3 text-primary" />
                        <span className="hidden text-muted-foreground sm:inline">{t('concurrencyProbeMax')}</span>
                        {PROBE_CEILING_OPTIONS.map((option) => (
                            <button
                                key={option}
                                type="button"
                                disabled={probingConcurrency !== null}
                                onClick={() => setMaxProbe(option)}
                                className={cn(
                                    'rounded-lg px-1.5 py-0.5 font-medium tabular-nums transition-colors disabled:opacity-50',
                                    maxProbe === option
                                        ? 'bg-primary text-primary-foreground'
                                        : 'text-muted-foreground hover:text-foreground',
                                )}
                            >
                                ×{option}
                            </button>
                        ))}
                    </div>
                    <IconButton onClick={add} className="size-9" tip={t('keyAdd')}>
                        <Plus className="size-4" />
                    </IconButton>
                </div>
            </div>

            <div className="min-h-0 flex-1 space-y-2 overflow-y-auto overscroll-contain">
                {state.keys.map((channelKey, index) => {
                    const isProbingThis = probingConcurrency?.keyName === channelKey.name;
                    const probeResult = probeResults[channelKey.name];
                    const isApplied = Boolean(
                        probeResult?.ok &&
                        probeResult.recommended_concurrency > 0 &&
                        channelKey.max_concurrency === probeResult.recommended_concurrency,
                    );

                    if (editing === index) {
                        return (
                            <div key={index} className="flex items-center gap-2 rounded-xl border border-border p-2">
                                <Input
                                    value={draft.name}
                                    onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                                    placeholder={t('keyName')}
                                    className="h-9 w-32 rounded-lg"
                                />
                                <Input
                                    value={draft.key}
                                    onChange={(e) => setDraft({ ...draft, key: e.target.value })}
                                    placeholder={t('apiKey')}
                                    className="h-9 min-w-28 flex-1 rounded-lg"
                                />
                                <Input
                                    type="number"
                                    min={0}
                                    value={draft.max_concurrency}
                                    onChange={(e) => setDraft({ ...draft, max_concurrency: e.target.value })}
                                    placeholder={t('keyMaxConcurrencyPlaceholder')}
                                    title={t('keyMaxConcurrency')}
                                    className="h-9 w-24 rounded-lg"
                                />
                                <IconButton
                                    onClick={() => commit(index)}
                                    disabled={!draft.name.trim()}
                                    className="size-9"
                                    tip={t('save')}
                                >
                                    <Check className="size-4" />
                                </IconButton>
                            </div>
                        );
                    }

                    return (
                        <div key={index} className="space-y-1.5 rounded-2xl border border-border/80 bg-background/35 px-3 py-2 dark:bg-white/[0.02]">
                            <div className="flex items-center gap-2.5">
                                <span className="w-28 shrink-0 truncate text-sm font-medium">{channelKey.name}</span>
                                <span className="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground">
                                    {channelKey.key ? maskKey(channelKey.key) : t('keyEmpty')}
                                </span>
                                {/* 只显示该凭据自己的授权数, 模型集合是渠道级共享的, 总数对每条凭据都一样, 摆出来会被误读成它已获取的模型数。 */}
                                <span className="text-xs tabular-nums text-muted-foreground">
                                    {grantCount(channelKey.name)}
                                </span>
                                <span
                                    className={cn(
                                        'w-12 text-right text-xs font-medium tabular-nums',
                                        channelKey.max_concurrency > 0 ? 'text-primary' : 'text-muted-foreground',
                                    )}
                                    title={t('keyMaxConcurrency')}
                                >
                                    {channelKey.max_concurrency > 0 ? `×${channelKey.max_concurrency}` : '∞'}
                                </span>
                                <Switch
                                    checked={channelKey.enabled}
                                    onCheckedChange={(checked) => setState({
                                        ...state,
                                        keys: state.keys.map((k, i) => (i === index ? { ...k, enabled: checked } : k)),
                                    })}
                                />
                                {/* 一键自动探测该凭据并发上限 */}
                                <IconButton
                                    onClick={() => void runConcurrencyProbe(channelKey.name, channelKey.key)}
                                    disabled={
                                        probingConcurrency !== null ||
                                        pendingKey !== null ||
                                        !channelKey.key.trim() ||
                                        !state.base_url.trim()
                                    }
                                    className={cn('size-8', isProbingThis ? 'text-primary' : 'hover:text-primary')}
                                    tip={t('concurrencyProbeAction')}
                                >
                                    {isProbingThis ? (
                                        <Loader2 className="size-4 animate-spin" />
                                    ) : (
                                        <Gauge className="size-4" />
                                    )}
                                </IconButton>
                                {/* 逐条凭据探测: 各凭据在上游被授权的模型不同, 需按凭据分别取回。 */}
                                <IconButton
                                    onClick={() => probe(state, setState, channelKey.name)}
                                    disabled={
                                        pendingKey !== null ||
                                        probingConcurrency !== null ||
                                        !channelKey.key.trim() ||
                                        !state.base_url.trim()
                                    }
                                    className="size-8"
                                    tip={t('modelRefresh')}
                                >
                                    <RefreshCw className={`size-4 ${pendingKey === channelKey.name ? 'animate-spin' : ''}`} />
                                </IconButton>
                                <IconButton
                                    onClick={() => {
                                        setDraft({
                                            name: channelKey.name,
                                            key: channelKey.key,
                                            max_concurrency: String(channelKey.max_concurrency ?? 0),
                                        });
                                        setEditing(index);
                                    }}
                                    className="size-8"
                                    tip={t('edit')}
                                >
                                    <Pencil className="size-4" />
                                </IconButton>
                                <IconButton
                                    onClick={() => remove(index)}
                                    className="size-8 hover:text-destructive"
                                    tip={t('delete')}
                                >
                                    <Trash2 className="size-4" />
                                </IconButton>
                            </div>

                            {isProbingThis && (
                                <div className="flex items-center justify-between gap-2 rounded-xl border border-primary/25 bg-primary/8 px-3 py-2 text-xs">
                                    <div className="flex min-w-0 items-center gap-2 text-primary">
                                        <Loader2 className="size-3.5 shrink-0 animate-spin" />
                                        <span className="truncate">
                                            {t('concurrencyProbeRunning', {
                                                model: probingConcurrency.model,
                                                max: maxProbe,
                                            })}
                                        </span>
                                    </div>
                                    <button
                                        type="button"
                                        onClick={cancelConcurrencyProbe}
                                        className="shrink-0 rounded-lg px-2 py-0.5 text-xs font-medium text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                                    >
                                        {t('cancel')}
                                    </button>
                                </div>
                            )}

                            {!isProbingThis && probeResult && (
                                <div
                                    className={cn(
                                        'space-y-2 rounded-xl border px-3 py-2 text-xs',
                                        probeResult.ok
                                            ? 'border-primary/25 bg-primary/6'
                                            : 'border-destructive/30 bg-destructive/8',
                                    )}
                                >
                                    <div className="flex flex-wrap items-center justify-between gap-2">
                                        <div className="flex min-w-0 flex-wrap items-center gap-2">
                                            {probeResult.ok ? (
                                                <span className="inline-flex items-center gap-1 rounded-full bg-primary/15 px-2 py-0.5 font-semibold tabular-nums text-primary">
                                                    <Gauge className="size-3" />
                                                    {probeResult.reached_ceiling
                                                        ? t('concurrencyProbeCeilingBadge', { count: probeResult.recommended_concurrency })
                                                        : t('concurrencyProbeLimitBadge', { count: probeResult.recommended_concurrency })}
                                                </span>
                                            ) : (
                                                <span className="inline-flex items-center gap-1 font-medium text-destructive">
                                                    <AlertCircle className="size-3.5 shrink-0" />
                                                    {t('concurrencyProbeFailed')}
                                                </span>
                                            )}
                                            <span className="truncate text-[11px] tabular-nums text-muted-foreground">
                                                {probeResult.model} · {(probeResult.elapsed_ms / 1000).toFixed(1)}s
                                            </span>
                                        </div>

                                        <div className="flex shrink-0 items-center gap-1.5">
                                            {probeResult.ok && probeResult.recommended_concurrency > 0 && (
                                                <Button
                                                    type="button"
                                                    size="xs"
                                                    variant={isApplied ? 'secondary' : 'default'}
                                                    disabled={isApplied}
                                                    onClick={() => applyRecommendedConcurrency(index, probeResult.recommended_concurrency)}
                                                    className="h-6 rounded-lg px-2 text-[11px]"
                                                >
                                                    {isApplied ? (
                                                        <>
                                                            <Check className="size-3" />
                                                            {t('concurrencyProbeAppliedShort')}
                                                        </>
                                                    ) : (
                                                        t('concurrencyProbeApply', { count: probeResult.recommended_concurrency })
                                                    )}
                                                </Button>
                                            )}
                                            <button
                                                type="button"
                                                onClick={() => setProbeResults((prev) => {
                                                    const next = { ...prev };
                                                    delete next[channelKey.name];
                                                    return next;
                                                })}
                                                aria-label={t('cancel')}
                                                className="flex size-6 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted/70 hover:text-foreground"
                                            >
                                                <X className="size-3.5" />
                                            </button>
                                        </div>
                                    </div>

                                    {probeResult.waves.length > 0 && (
                                        <div className="flex flex-wrap items-center gap-1.5">
                                            {probeResult.waves.map((wave, waveIndex) => {
                                                const passed = wave.succeeded === wave.concurrency;
                                                const limited = !passed && wave.rate_limited > 0;
                                                const tooltip = [
                                                    `×${wave.concurrency}: ${wave.succeeded}/${wave.concurrency}`,
                                                    wave.avg_latency_ms > 0 ? `${wave.avg_latency_ms}ms` : '',
                                                    wave.sample_error || '',
                                                ].filter(Boolean).join(' · ');
                                                return (
                                                    <span
                                                        key={`${wave.concurrency}-${waveIndex}`}
                                                        title={tooltip}
                                                        className={cn(
                                                            'inline-flex items-center gap-1 rounded-lg border px-1.5 py-0.5 text-[11px] font-medium tabular-nums',
                                                            passed
                                                                ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-600 dark:text-emerald-300'
                                                                : limited
                                                                    ? 'border-amber-500/35 bg-amber-500/12 text-amber-600 dark:text-amber-300'
                                                                    : 'border-destructive/30 bg-destructive/12 text-destructive',
                                                        )}
                                                    >
                                                        <span>×{wave.concurrency}</span>
                                                        <span>{passed ? '✓' : `${wave.succeeded}/${wave.concurrency}`}</span>
                                                    </span>
                                                );
                                            })}
                                        </div>
                                    )}

                                    {!probeResult.ok && probeResult.message && (
                                        <p className="break-words text-[11px] leading-relaxed text-destructive/90">
                                            {probeResult.message}
                                        </p>
                                    )}
                                </div>
                            )}
                        </div>
                    );
                })}
            </div>

            {channelId !== undefined && (
                <ChannelBalancePanel channelId={channelId} baseUrl={state.base_url} />
            )}
        </div>
    );
}
