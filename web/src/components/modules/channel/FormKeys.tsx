import { useEffect, useMemo, useRef, useState } from 'react';
import {
    AlertCircle,
    AlertTriangle,
    Check,
    ChevronDown,
    Gauge,
    Globe,
    Loader2,
    Pencil,
    Plus,
    RefreshCw,
    Search,
    Sparkles,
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
import { useProxyNodes } from '@/api/proxy';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Switch } from '@/components/ui/switch';
import { IconButton } from '@/components/common/IconButton';
import { cn } from '@/lib/utils';
import { ChannelBalancePanel } from './ChannelBalancePanel';
import { ProxySelector, resolveProxyTargetSummary } from './ProxySelector';
import { useModelProbe } from './probe';
import { grantKey, toChannelConfig, type ChannelFormState } from './state';

const PROBE_BURST_OPTIONS = [5, 10, 16, 32] as const;
const NON_IMAGE_PROTOCOL_MASK =
    Protocol.OpenAIChatCompletion | Protocol.OpenAIResponse | Protocol.AnthropicMessage;

const NON_CHAT_MODEL_KEYWORDS = [
    'dall-e', 'dalle', 'gpt-image', 'flux', 'midjourney', 'imagen', 'ideogram',
    'stable-diffusion', 'sdxl', 'sd3', 'cogview', 'wanx', 'kolors', 'recraft',
    'seedream', 'jimeng', 'kandinsky', 'playground-v', '-image', '_image', '/image', 'image-',
    'sora', 'veo', 'kling', 'runway', 'luma', 'vidu', 'seedance', 'cogvideo', 'hailuo', 'video',
    'whisper', 'tts', 'transcribe', 'speech', 'audio', 'realtime', 'sensevoice', 'cosyvoice',
    'embedding', 'embed', 'bge-', 'rerank', 'moderation', 'ocr',
] as const;

const CHEAP_CHAT_KEYWORDS = [
    'flash-lite', 'flash', 'nano', 'mini', 'haiku', 'turbo', 'lite', 'air', 'fast',
    'qwen-turbo', 'qwen-plus', 'glm-4-flash', 'glm-4.5-air', 'doubao-lite', 'kimi-k2', 'minimax',
] as const;

const SMALL_PARAM_KEYWORDS = ['-3b', '-4b', '-7b', '-8b', '-9b', '-14b'] as const;
const PRICEY_CHAT_KEYWORDS = ['opus', 'o1', 'o3', 'ultra', 'max', 'thinking', 'reasoner', '-r1', 'pro-preview', '405b', 'codex'] as const;

// maskKey 显示凭据尾部, 其余以点替代。
function maskKey(key: string) {
    return key.length <= 8 ? key : `${key.slice(0, 3)}••••${key.slice(-4)}`;
}

// isNonChatModelName 判断模型名称是否属于图片、视频、音频、向量或重排等非对话模型。
function isNonChatModelName(name: string): boolean {
    const lower = name.trim().toLowerCase();
    if (!lower) return true;
    return NON_CHAT_MODEL_KEYWORDS.some((kw) => lower.includes(kw));
}

// scoreCheapChatModel 对候选模型评分: 优先 DeepSeek 等低价稳定对话模型, 严格排除图片/音频/视频/向量模型。
function scoreCheapChatModel(name: string): number {
    const lower = name.trim().toLowerCase();
    if (isNonChatModelName(lower)) return -1000;
    let score = 100;
    if (lower.includes('deepseek')) {
        if (lower.includes('chat') || lower.includes('v3') || lower.includes('v2')) score += 90;
        else if (!lower.includes('r1') && !lower.includes('reasoner')) score += 70;
        else score += 15;
    }
    if (CHEAP_CHAT_KEYWORDS.some((kw) => lower.includes(kw))) score += 55;
    if (SMALL_PARAM_KEYWORDS.some((kw) => lower.includes(kw))) score += 30;
    if (PRICEY_CHAT_KEYWORDS.some((kw) => lower.includes(kw))) score -= 45;
    return score;
}

function selectPreferredChatModel(models: string[]): string | null {
    let best: string | null = null;
    let bestScore = -1;
    for (const modelName of models) {
        const score = scoreCheapChatModel(modelName);
        if (score > bestScore) {
            bestScore = score;
            best = modelName;
        }
    }
    return best;
}

// pickProbeModel 为指定凭据确定测试模型: 手动指定优先; 自动模式优先从该凭据授权中挑最便宜的对话模型, 再回退渠道模型。
function pickProbeModel(state: ChannelFormState, keyName: string, manualModel: string): string | null {
    if (manualModel && state.models.includes(manualModel)) {
        return manualModel;
    }
    const grantedChatModels = state.models.filter((modelName) => {
        const protocols = state.grants.get(grantKey(modelName, keyName)) ?? 0;
        return (protocols & NON_IMAGE_PROTOCOL_MASK) !== 0 && !isNonChatModelName(modelName);
    });
    const bestGranted = selectPreferredChatModel(grantedChatModels);
    if (bestGranted) return bestGranted;

    return selectPreferredChatModel(state.models);
}

// FormKeys 渠道凭据的增删改、模型拉取与一键自动测并发。
// 凭据改名后其授权要跟着改名, 否则授权会指向已不存在的凭据; 删除凭据同时删掉它的全部授权。
export function FormKeys({ state, setState, channelId }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
    channelId?: number; // 仅编辑已保存渠道时传入，新建态不查询余额。
}) {
    const t = useTranslations('channel.form');
    const tProxy = useTranslations('proxy.selector');
    const { data: proxyPool } = useProxyNodes(true);
    const { probe, pendingKey } = useModelProbe();
    const [editing, setEditing] = useState<number | null>(null);
    const [draft, setDraft] = useState({
        name: '',
        key: '',
        max_concurrency: '0',
        proxy_mode: 'inherit',
        proxy_url: '',
        proxy_target: '',
        proxy_fallback: 'inherit',
    });
    const [maxProbe, setMaxProbe] = useState<number>(10);
    const [selectedModel, setSelectedModel] = useState<string>(''); // 空串表示自动优先选便宜对话模型。
    const [modelPickerOpen, setModelPickerOpen] = useState(false);
    const [modelSearch, setModelSearch] = useState('');
    const [probingConcurrency, setProbingConcurrency] = useState<{ keyName: string; model: string } | null>(null);
    const [probeResults, setProbeResults] = useState<Record<string, ChannelConcurrencyProbeResult>>({});
    const abortRef = useRef<AbortController | null>(null);

    useEffect(() => () => {
        abortRef.current?.abort();
    }, []);

    // 若已手动选中的模型被从渠道移除, 自动回退到自动推荐。
    const effectiveManualModel = selectedModel && state.models.includes(selectedModel) ? selectedModel : '';
    const defaultRecommendedModel = useMemo(
        () => selectPreferredChatModel(state.models),
        [state.models],
    );

    // 模型选择器列表: 低价对话模型排最前, 非对话（图片/视频/音频/向量）排到末尾并标记。
    const sortedPickerModels = useMemo(() => {
        const term = modelSearch.trim().toLowerCase();
        const filtered = term
            ? state.models.filter((m) => m.toLowerCase().includes(term))
            : state.models;
        return [...filtered].sort((a, b) => {
            const diff = scoreCheapChatModel(b) - scoreCheapChatModel(a);
            return diff !== 0 ? diff : a.localeCompare(b);
        });
    }, [state.models, modelSearch]);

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
                ? {
                    ...k,
                    name,
                    key: draft.key.trim(),
                    max_concurrency: Math.max(0, Math.trunc(Number(draft.max_concurrency) || 0)),
                    proxy_mode: draft.proxy_mode || 'inherit',
                    proxy_url: draft.proxy_url.trim(),
                    proxy_target: draft.proxy_target.trim(),
                    proxy_fallback: draft.proxy_fallback || 'inherit',
                }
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
        setState({
            ...state,
            keys: [
                ...state.keys,
                {
                    name: `key-${n}`,
                    key: '',
                    enabled: true,
                    max_concurrency: 0,
                    proxy_mode: 'inherit',
                    proxy_url: '',
                    proxy_target: '',
                    proxy_fallback: 'inherit',
                },
            ],
        });
        setDraft({
            name: `key-${n}`,
            key: '',
            max_concurrency: '0',
            proxy_mode: 'inherit',
            proxy_url: '',
            proxy_target: '',
            proxy_fallback: 'inherit',
        });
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
        const targetModel = pickProbeModel(state, keyName, effectiveManualModel);
        if (!targetModel) {
            toast.warning(
                state.models.length === 0
                    ? t('concurrencyProbeNeedModel')
                    : t('concurrencyProbeNoChatModel'),
            );
            return;
        }

        abortRef.current?.abort();
        const controller = new AbortController();
        abortRef.current = controller;
        setProbingConcurrency({ keyName, model: targetModel });

        try {
            const result = await probeChannelKeyConcurrency(
                {
                    channel_id: channelId ?? 0,
                    channel: toChannelConfig(state),
                    key: trimmedKey,
                    key_name: keyName,
                    model: targetModel,
                    protocol: 0,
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

    const waveStageLabel = (waveIndex: number) => {
        if (waveIndex === 0) return t('concurrencyProbeWaveBaseline');
        if (waveIndex === 1) return t('concurrencyProbeWaveBurst');
        return t('concurrencyProbeWaveConfirm');
    };

    return (
        // 撑满步骤区高度, 凭据列表内部滚动。
        <div className="flex h-full min-h-0 flex-col gap-2.5">
            <div className="flex shrink-0 items-center justify-between gap-2">
                <span className="text-sm font-medium">{t('keys')} ({state.keys.length})</span>
                <IconButton onClick={add} className="size-9" tip={t('keyAdd')}>
                    <Plus className="size-4" />
                </IconButton>
            </div>

            {/* 并发探测配置条：手动/自动选择测试模型 + 一次性突发并发数 */}
            <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 rounded-2xl border border-border/70 bg-muted/35 px-2.5 py-1.5 text-xs dark:bg-white/[0.03]">
                <div className="flex min-w-0 flex-1 items-center gap-1.5">
                    <Gauge className="size-3.5 shrink-0 text-primary" />
                    <span className="shrink-0 text-[11px] text-muted-foreground">{t('concurrencyProbeModel')}</span>
                    <Popover
                        open={modelPickerOpen}
                        onOpenChange={(open) => {
                            setModelPickerOpen(open);
                            if (!open) setModelSearch('');
                        }}
                    >
                        <PopoverTrigger asChild>
                            <button
                                type="button"
                                disabled={probingConcurrency !== null || state.models.length === 0}
                                className="inline-flex h-7 min-w-0 max-w-56 items-center gap-1.5 rounded-lg border border-border/70 bg-background/60 px-2 text-xs font-medium transition-colors hover:border-primary/40 hover:text-foreground disabled:opacity-50 dark:bg-white/[0.04]"
                                title={effectiveManualModel || defaultRecommendedModel || t('concurrencyProbeModelAuto')}
                            >
                                {!effectiveManualModel && (
                                    <span className="shrink-0 rounded bg-primary/15 px-1 py-px text-[10px] font-semibold text-primary">
                                        {t('concurrencyProbeAutoTag')}
                                    </span>
                                )}
                                <span className="min-w-0 truncate font-mono text-[11px]">
                                    {effectiveManualModel || defaultRecommendedModel || t('modelNoSelected')}
                                </span>
                                <ChevronDown className="size-3 shrink-0 opacity-60" />
                            </button>
                        </PopoverTrigger>
                        <PopoverContent
                            align="start"
                            side="bottom"
                            sideOffset={6}
                            className="w-72 rounded-2xl border border-border/80 bg-popover p-2 shadow-2xl backdrop-blur-2xl"
                        >
                            <div className="relative mb-2">
                                <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                                <Input
                                    value={modelSearch}
                                    onChange={(e) => setModelSearch(e.target.value)}
                                    placeholder={t('concurrencyProbeModelSearch')}
                                    className="h-8 rounded-xl pr-7 pl-8 text-xs md:text-xs"
                                />
                                {modelSearch && (
                                    <button
                                        type="button"
                                        onClick={() => setModelSearch('')}
                                        className="absolute top-1/2 right-2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                                    >
                                        <X className="size-3.5" />
                                    </button>
                                )}
                            </div>
                            <div className="max-h-56 space-y-0.5 overflow-y-auto overscroll-contain">
                                <button
                                    type="button"
                                    onClick={() => {
                                        setSelectedModel('');
                                        setModelPickerOpen(false);
                                    }}
                                    className={cn(
                                        'flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-left text-xs transition-colors',
                                        !effectiveManualModel
                                            ? 'bg-primary/15 font-medium text-primary'
                                            : 'text-foreground hover:bg-muted/60',
                                    )}
                                >
                                    <span className="flex min-w-0 items-center gap-1.5">
                                        <Sparkles className="size-3.5 shrink-0 text-primary" />
                                        <span className="truncate">
                                            {t('concurrencyProbeModelAuto')}
                                            {defaultRecommendedModel ? ` (${defaultRecommendedModel})` : ''}
                                        </span>
                                    </span>
                                    {!effectiveManualModel && <Check className="size-3.5 shrink-0" />}
                                </button>
                                {sortedPickerModels.map((modelName) => {
                                    const active = effectiveManualModel === modelName;
                                    const nonChat = isNonChatModelName(modelName);
                                    return (
                                        <button
                                            key={modelName}
                                            type="button"
                                            onClick={() => {
                                                setSelectedModel(modelName);
                                                setModelPickerOpen(false);
                                            }}
                                            className={cn(
                                                'flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-left text-xs transition-colors',
                                                active
                                                    ? 'bg-primary/15 font-medium text-primary'
                                                    : nonChat
                                                        ? 'text-muted-foreground/70 hover:bg-muted/50 hover:text-foreground'
                                                        : 'text-foreground hover:bg-muted/60',
                                            )}
                                        >
                                            <span className="min-w-0 truncate font-mono text-[11px]">{modelName}</span>
                                            <span className="flex shrink-0 items-center gap-1">
                                                {nonChat && (
                                                    <span className="rounded bg-muted px-1 py-px text-[10px] text-muted-foreground">
                                                        {t('concurrencyProbeNonChatTag')}
                                                    </span>
                                                )}
                                                {active && <Check className="size-3.5 text-primary" />}
                                            </span>
                                        </button>
                                    );
                                })}
                            </div>
                        </PopoverContent>
                    </Popover>
                </div>

                <div
                    className="inline-flex shrink-0 items-center gap-1 rounded-xl border border-border/60 bg-background/50 px-1.5 py-0.5 text-[11px] dark:bg-white/[0.04]"
                    title={t('concurrencyProbeCeilingHint')}
                >
                    <span className="hidden text-muted-foreground sm:inline">{t('concurrencyProbeMax')}</span>
                    {PROBE_BURST_OPTIONS.map((option) => (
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
                            <div key={index} className="space-y-2 rounded-2xl border border-primary/35 bg-muted/20 p-2.5">
                                <div className="flex items-center gap-2">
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
                                <ProxySelector
                                    level="key"
                                    compact
                                    mode={draft.proxy_mode}
                                    manualUrl={draft.proxy_url}
                                    target={draft.proxy_target}
                                    fallback={draft.proxy_fallback}
                                    onChange={(patch) => setDraft((prev) => ({
                                        ...prev,
                                        proxy_mode: patch.proxy_mode ?? prev.proxy_mode,
                                        proxy_url: patch.proxy_url ?? prev.proxy_url,
                                        proxy_target: patch.proxy_target ?? prev.proxy_target,
                                        proxy_fallback: patch.proxy_fallback ?? prev.proxy_fallback,
                                    }))}
                                />
                            </div>
                        );
                    }

                    const keyProxyMode = channelKey.proxy_mode || 'inherit';
                    const keyProxySummary = keyProxyMode === 'node'
                        ? resolveProxyTargetSummary(channelKey.proxy_target, proxyPool?.nodes ?? [], proxyPool?.groups ?? [])
                        : null;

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
                                            proxy_mode: channelKey.proxy_mode || 'inherit',
                                            proxy_url: channelKey.proxy_url || '',
                                            proxy_target: channelKey.proxy_target || '',
                                            proxy_fallback: channelKey.proxy_fallback || 'inherit',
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

                            {keyProxyMode !== 'inherit' && (
                                <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                                    {keyProxySummary?.missing ? (
                                        <Badge
                                            variant="outline"
                                            className="h-5 gap-1 border-amber-500/40 bg-amber-500/15 px-1.5 text-[10px] text-amber-600 dark:text-amber-300"
                                        >
                                            <AlertTriangle className="size-3" />
                                            {tProxy('missingBadge')}: {keyProxySummary.label}
                                        </Badge>
                                    ) : (
                                        <Badge
                                            variant="outline"
                                            className="h-5 gap-1 border-border/70 bg-muted/40 px-1.5 text-[10px] text-muted-foreground"
                                        >
                                            <Globe className="size-3 text-primary" />
                                            {keyProxyMode === 'node'
                                                ? (keyProxySummary?.label || channelKey.proxy_target || tProxy('mode.node'))
                                                : keyProxyMode === 'manual'
                                                    ? (channelKey.proxy_url || tProxy('mode.manual'))
                                                    : tProxy(`mode.${keyProxyMode}`)}
                                        </Badge>
                                    )}
                                </div>
                            )}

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
                                                const stage = waveStageLabel(waveIndex);
                                                const tooltip = [
                                                    `${stage} ×${wave.concurrency}: ${wave.succeeded}/${wave.concurrency}`,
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
                                                        <span className="opacity-75">{stage}</span>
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
