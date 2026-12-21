import { useState } from 'react';
import {
    CheckCircle2,
    ChevronRight,
    ChevronsDownUp,
    ChevronsUpDown,
    Eraser,
    FlaskConical,
    Loader2,
    Plus,
    RefreshCw,
    Trash2,
    XCircle,
    type LucideIcon,
} from 'lucide-react';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import {
    Protocol,
    useTestChannelModel,
    type ChannelModelMeta,
    type ChannelTestResult,
} from '@/api/channel';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import {
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
} from '@/components/ui/select';
import { IconButton } from '@/components/common/IconButton';
import { cn } from '@/lib/utils';
import { useModelProbe } from './probe';
import { grantKey, type ChannelFormState } from './state';

const AUTO_TEST_KEY = '__auto__';
const SUGGESTED_CAPABILITIES = ['reasoning', 'vision', 'image', 'audio', 'video', 'tools'] as const;
const MODEL_CAPABILITY_MAX_COUNT = 32;
const MODEL_CAPABILITY_MAX_LENGTH = 64;
const EMPTY_MODEL_META: ChannelModelMeta = {
    max_context_tokens: 0,
    max_output_tokens: 0,
    capabilities: [],
};

const PROTOCOL_NAMES: Record<number, string> = {
    [Protocol.OpenAIChatCompletion]: 'Chat',
    [Protocol.OpenAIResponse]: 'Responses',
    [Protocol.AnthropicMessage]: 'Anthropic',
    [Protocol.OpenAIImage]: 'Image',
};

function protocolName(protocol: number): string {
    return PROTOCOL_NAMES[protocol] ?? `#${protocol}`;
}

// parseTokenInput 把输入框文本转为非负整数；空串与非法值按 0 处理，表示未配置。
function parseTokenInput(raw: string): number {
    if (raw.trim() === '') return 0;
    const value = Number(raw);
    if (!Number.isFinite(value) || value <= 0) return 0;
    return Math.min(Math.floor(value), Number.MAX_SAFE_INTEGER);
}

type ModelTestEntry =
    | { kind: 'ok' | 'failed'; result: ChannelTestResult }
    | { kind: 'error'; message: string };

// ModelMetaEditor 编辑单个模型的上下文窗口、输出上限与能力标记。
function ModelMetaEditor({ meta, onTokenChange, onToggleCapability, onAddCapability }: {
    meta: ChannelModelMeta;
    onTokenChange: (field: 'max_context_tokens' | 'max_output_tokens', value: number) => void;
    onToggleCapability: (capability: string) => void;
    onAddCapability: (raw: string) => boolean;
}) {
    const t = useTranslations('channel.form');
    const [draft, setDraft] = useState('');
    const capabilities = meta.capabilities;
    const customCapabilities = capabilities.filter(
        (capability) => !(SUGGESTED_CAPABILITIES as readonly string[]).includes(capability),
    );
    const chips = [...SUGGESTED_CAPABILITIES, ...customCapabilities];

    const submitDraft = () => {
        if (onAddCapability(draft)) setDraft('');
    };

    return (
        <div className="space-y-2">
            <div className="flex items-center gap-2">
                <span className="shrink-0 text-[11px] font-medium text-muted-foreground">{t('modelMetaTitle')}</span>
                <span className="truncate text-[10px] text-muted-foreground">{t('modelMetaHint')}</span>
            </div>
            <div className="grid grid-cols-2 gap-2">
                {([
                    ['max_context_tokens', 'modelMetaContext', '128000'],
                    ['max_output_tokens', 'modelMetaOutput', '8192'],
                ] as const).map(([field, label, placeholder]) => (
                    <label key={field} className="space-y-1">
                        <span className="block text-[11px] text-muted-foreground">{t(label)}</span>
                        <Input
                            type="number"
                            min={0}
                            step={1}
                            inputMode="numeric"
                            placeholder={placeholder}
                            value={meta[field] > 0 ? String(meta[field]) : ''}
                            onChange={(e) => onTokenChange(field, parseTokenInput(e.target.value))}
                            className="h-8 rounded-lg text-xs md:text-xs"
                        />
                    </label>
                ))}
            </div>
            <div className="space-y-1">
                <span className="block text-[11px] text-muted-foreground">{t('modelMetaCapabilities')}</span>
                <div className="flex flex-wrap items-center gap-1">
                    {chips.map((capability) => {
                        const active = capabilities.includes(capability);
                        return (
                            <button
                                key={capability}
                                type="button"
                                aria-pressed={active}
                                onClick={() => onToggleCapability(capability)}
                                className={cn(
                                    'rounded-full border px-2 py-0.5 text-[11px] transition-colors',
                                    active
                                        ? 'border-primary bg-primary text-primary-foreground'
                                        : 'border-border text-muted-foreground hover:bg-muted/60 hover:text-foreground',
                                )}
                            >
                                {capability}
                            </button>
                        );
                    })}
                </div>
                <div className="flex items-center gap-1.5">
                    <Input
                        value={draft}
                        onChange={(e) => setDraft(e.target.value)}
                        onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                                e.preventDefault();
                                submitDraft();
                            }
                        }}
                        placeholder={t('modelMetaCapabilityPlaceholder')}
                        className="h-8 flex-1 rounded-lg text-xs md:text-xs"
                    />
                    <IconButton
                        onClick={submitDraft}
                        disabled={!draft.trim()}
                        className="size-8"
                        tip={t('modelMetaCapabilityAdd')}
                    >
                        <Plus className="size-3.5" />
                    </IconButton>
                </div>
            </div>
        </div>
    );
}

// GrantCells 渲染一行右侧固定的五格: chat, response, message, image 四个协议勾选和一个删除。
// 表头, 模型行, 凭据子行的差别只是这一行覆盖的 (模型 × 凭据) 范围与删除动作, 勾选,
// 三态和写入是同一套逻辑, 故三级共用此段, 列宽与对齐也因此天然一致。
// 三个协议列固定, 凭据作为模型的子行, 故列数不随凭据数变化。
function GrantCells({ state, setState, models, keyNames, remove, icon: Icon, tip }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
    models: string[]; // 本行覆盖的模型名。
    keyNames: string[]; // 本行覆盖的凭据名。
    remove?: () => void; // 为空表示本行没有删除动作, 末格仍占位以保持列对齐。
    icon: LucideIcon; // 删除格的图标, 表头用橡皮, 模型与凭据行用垃圾桶。
    tip: string; // 删除格的提示, 三级的删除语义不同。
}) {
    // cell 渲染一个协议格: 覆盖范围内全部组合都开为 true, 全关为 false, 其余为半选。
    const cell = (bit: number) => {
        let on = 0;
        for (const modelName of models) {
            for (const keyName of keyNames) {
                if ((state.grants.get(grantKey(modelName, keyName)) ?? 0) & bit) on += 1;
            }
        }
        const total = models.length * keyNames.length;
        const value = total === 0 || on === 0 ? false : on === total ? true : 'indeterminate';
        return (
            <span className="w-7 flex justify-center">
                <Checkbox
                    checked={value}
                    disabled={total === 0}
                    onCheckedChange={() => {
                        // 已全开则整片取消, 否则整片打开; 协议位清空即该条授权不存在, 直接从 Map 移除。
                        const grants = new Map(state.grants);
                        for (const modelName of models) {
                            for (const keyName of keyNames) {
                                const mapKey = grantKey(modelName, keyName);
                                const current = grants.get(mapKey) ?? 0;
                                const protocols = value === true ? current & ~bit : current | bit;
                                if (protocols === 0) grants.delete(mapKey);
                                else grants.set(mapKey, protocols);
                            }
                        }
                        setState({ ...state, grants });
                    }}
                />
            </span>
        );
    };

    return (
        <>
            {cell(Protocol.OpenAIChatCompletion)}
            {cell(Protocol.OpenAIResponse)}
            {cell(Protocol.AnthropicMessage)}
            {cell(Protocol.OpenAIImage)}
            <span className="w-7 flex justify-center">
                {remove && (
                    <IconButton
                        onClick={remove}
                        disabled={models.length === 0}
                        className="size-7 hover:text-destructive"
                        tip={tip}
                    >
                        <Icon className="size-3.5" />
                    </IconButton>
                )}
            </span>
        </>
    );
}

// FormGrants 模型集合与授权矩阵。
// 模型行的复选框一键设置该模型下所有凭据, 凭据子行只改自己那一条授权;
// 协议位全为空即该授权不存在, 提交时被丢弃。
export function FormGrants({ state, setState, channelId }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
    channelId?: number; // 仅已保存渠道可发起模型探测，新建态按钮禁用并提示先保存。
}) {
    const t = useTranslations('channel.form');
    const { probe, pendingKey } = useModelProbe();
    const testChannelModel = useTestChannelModel();
    const [expanded, setExpanded] = useState<Set<string>>(new Set()); // 已展开的模型名, 支持同时展开多个。
    const [adding, setAdding] = useState('');
    const [selectedKey, setSelectedKey] = useState('');
    const [testKey, setTestKey] = useState(AUTO_TEST_KEY);
    const [testingModel, setTestingModel] = useState<string | null>(null);
    const [testResults, setTestResults] = useState<Record<string, ModelTestEntry>>({});

    const keyNames = state.keys.map((k) => k.name);
    const activeKey = selectedKey || keyNames[0] || '';
    const activeTestKey = testKey === AUTO_TEST_KEY || keyNames.includes(testKey) ? testKey : AUTO_TEST_KEY;
    const allExpanded = state.models.length > 0 && state.models.every((m) => expanded.has(m));

    const modelMetaOf = (modelName: string): ChannelModelMeta =>
        state.model_meta[modelName] ?? EMPTY_MODEL_META;

    const updateModelMeta = (modelName: string, updater: (current: ChannelModelMeta) => ChannelModelMeta) => {
        setState({
            ...state,
            model_meta: {
                ...state.model_meta,
                [modelName]: updater(modelMetaOf(modelName)),
            },
        });
    };

    const addCapability = (modelName: string, raw: string): boolean => {
        const capability = raw.trim().toLowerCase();
        if (!capability) return false;
        if (Array.from(capability).length > MODEL_CAPABILITY_MAX_LENGTH) {
            toast.error(t('modelMetaCapabilityTooLong', { max: MODEL_CAPABILITY_MAX_LENGTH }));
            return false;
        }
        const current = modelMetaOf(modelName);
        if (current.capabilities.includes(capability)) return true;
        if (current.capabilities.length >= MODEL_CAPABILITY_MAX_COUNT) {
            toast.error(t('modelMetaCapabilityTooMany', { max: MODEL_CAPABILITY_MAX_COUNT }));
            return false;
        }
        updateModelMeta(modelName, (meta) => ({
            ...meta,
            capabilities: meta.capabilities.includes(capability)
                ? meta.capabilities
                : [...meta.capabilities, capability],
        }));
        return true;
    };

    const toggleCapability = (modelName: string, capability: string) => {
        const current = modelMetaOf(modelName);
        if (current.capabilities.includes(capability)) {
            updateModelMeta(modelName, (meta) => ({
                ...meta,
                capabilities: meta.capabilities.filter((item) => item !== capability),
            }));
            return;
        }
        addCapability(modelName, capability);
    };

    const runTest = async (modelName: string) => {
        if (channelId === undefined || testingModel !== null) return;
        if (!state.models.includes(modelName)) return;
        setTestingModel(modelName);
        try {
            const result = await testChannelModel.mutateAsync({
                channel_id: channelId,
                model: modelName,
                key_name: activeTestKey === AUTO_TEST_KEY ? undefined : activeTestKey,
            });
            setTestResults((prev) => ({
                ...prev,
                [modelName]: { kind: result.ok ? 'ok' : 'failed', result },
            }));
            const summary = result.status_code > 0
                ? t('modelTestHttp', { status: result.status_code, latency: result.latency_ms })
                : t('modelTestNoResponse', { latency: result.latency_ms });
            const description = [
                summary,
                result.key_name,
                result.protocol ? protocolName(result.protocol) : '',
                result.message,
            ].filter(Boolean).join(' · ');
            if (result.ok) {
                toast.success(`${t('modelTestSuccess')} · ${modelName}`, { description });
            } else {
                toast.error(`${t('modelTestFailed')} · ${modelName}`, { description });
            }
        } catch (error) {
            const message = error instanceof Error ? error.message : String(error);
            setTestResults((prev) => ({ ...prev, [modelName]: { kind: 'error', message } }));
            toast.error(`${t('modelTestError')} · ${modelName}`, { description: message });
        } finally {
            setTestingModel(null);
        }
    };

    // removeGrant 移除该模型在指定凭据上的授权, 模型与凭据本身保留。
    const removeGrant = (modelName: string, keyName: string) => {
        const grants = new Map(state.grants);
        grants.delete(grantKey(modelName, keyName));
        setState({ ...state, grants });
    };

    const removeModel = (modelName: string) => {
        const grants = new Map(state.grants);
        for (const keyName of keyNames) grants.delete(grantKey(modelName, keyName));
        // 元数据按模型名称索引，模型移除时一并丢弃，避免提交时把旧元数据挂到同名新模型上。
        const model_meta = { ...state.model_meta };
        delete model_meta[modelName];
        setState({ ...state, models: state.models.filter((m) => m !== modelName), grants, model_meta });
        setExpanded((prev) => {
            if (!prev.has(modelName)) return prev;
            const next = new Set(prev);
            next.delete(modelName);
            return next;
        });
        setTestResults((prev) => {
            if (!(modelName in prev)) return prev;
            const next = { ...prev };
            delete next[modelName];
            return next;
        });
    };

    const clearAllModels = () => {
        setState({ ...state, models: [], grants: new Map(), model_meta: {} });
        setExpanded(new Set());
        setTestResults({});
    };

    // 自定义模型直接授权给当前选中的凭据, 协议位沿用该凭据在其他模型上已有的并集。
    // 并集来自此前刷新探测出的结果, 即该凭据确实讲得通的协议; 该凭据尚无任何授权时退回 Responses,
    // 与探测的默认一致: Chat Completions 已被官方标记弃用, 需要它的渠道由用户手动勾选 Chat 列。
    const addModel = () => {
        const name = adding.trim();
        if (!name || state.models.includes(name)) return;
        let protocols = 0;
        for (const modelName of state.models) {
            protocols |= state.grants.get(grantKey(modelName, activeKey)) ?? 0;
        }
        const grants = new Map(state.grants);
        if (activeKey) grants.set(grantKey(name, activeKey), protocols || Protocol.OpenAIResponse);
        setState({ ...state, models: [...state.models, name], grants });
        setAdding('');
    };

    const renderTestButton = (modelName: string) => (
        <button
            type="button"
            onClick={() => runTest(modelName)}
            disabled={channelId === undefined || testingModel !== null}
            title={channelId === undefined ? t('modelTestSavedOnly') : t('modelTest')}
            aria-label={t('modelTest')}
            className="inline-flex h-7 shrink-0 items-center gap-1 rounded-lg border border-border px-2 text-xs text-muted-foreground transition-colors hover:bg-muted/50 hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
        >
            {testingModel === modelName
                ? <Loader2 className="size-3.5 animate-spin" />
                : <FlaskConical className="size-3.5" />}
            <span className="hidden sm:inline">{t('modelTest')}</span>
        </button>
    );

    const renderTestResult = (modelName: string) => {
        if (testingModel === modelName) {
            return (
                <span className="flex items-center gap-1 text-[11px] text-muted-foreground">
                    <Loader2 className="size-3.5 animate-spin" />
                    {t('modelTestPending')}
                </span>
            );
        }
        const entry = testResults[modelName];
        if (!entry) return null;
        if (entry.kind === 'error') {
            return (
                <span className="flex items-start gap-1 text-[11px] break-all text-destructive">
                    <XCircle className="mt-px size-3.5 shrink-0" />
                    <span>{t('modelTestError')} · {entry.message}</span>
                </span>
            );
        }
        const { result } = entry;
        const ok = entry.kind === 'ok';
        const summary = result.status_code > 0
            ? t('modelTestHttp', { status: result.status_code, latency: result.latency_ms })
            : t('modelTestNoResponse', { latency: result.latency_ms });
        return (
            <span className={cn(
                'flex items-start gap-1 text-[11px] break-all',
                ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive',
            )}>
                {ok
                    ? <CheckCircle2 className="mt-px size-3.5 shrink-0" />
                    : <XCircle className="mt-px size-3.5 shrink-0" />}
                <span>
                    {ok ? t('modelTestSuccess') : t('modelTestFailed')} · {summary}
                    {result.key_name ? ` · ${result.key_name}` : ''}
                    {result.protocol ? ` · ${protocolName(result.protocol)}` : ''}
                    {result.message ? ` · ${result.message}` : ''}
                </span>
            </span>
        );
    };

    if (state.keys.length === 0) {
        return <p className="flex h-full items-center justify-center text-sm text-muted-foreground">{t('keysRequiredFirst')}</p>;
    }

    return (
        // 撑满步骤区高度, 模型列表内部滚动, 避免与步骤区形成两层滚动容器。
        <div className="flex flex-col gap-3 h-full min-h-0">
            {/* 凭据选择同时作用于自定义添加与刷新, 使新增模型与它所属的凭据在同一行里对应清楚。 */}
            <div className="flex items-center gap-2 shrink-0">
                <Select value={activeKey} onValueChange={setSelectedKey}>
                    <SelectTrigger className="rounded-xl h-9 w-32"><SelectValue /></SelectTrigger>
                    <SelectContent className="rounded-xl">
                        {state.keys.map((k) => (
                            <SelectItem key={k.name} value={k.name} className="rounded-lg">{k.name}</SelectItem>
                        ))}
                    </SelectContent>
                </Select>
                <Input
                    value={adding}
                    onChange={(e) => setAdding(e.target.value)}
                    onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addModel(); } }}
                    placeholder={t('modelCustomPlaceholder')}
                    className="rounded-xl h-9 flex-1"
                />
                <IconButton
                    onClick={addModel}
                    disabled={!adding.trim() || state.models.includes(adding.trim())}
                    className="size-9"
                    tip={t('modelAdd')}
                >
                    <Plus className="size-4" />
                </IconButton>
                <IconButton
                    onClick={() => probe(state, setState, activeKey)}
                    disabled={pendingKey !== null || !state.base_url.trim()}
                    className="size-9"
                    tip={t('modelRefresh')}
                >
                    <RefreshCw className={`size-4 ${pendingKey !== null ? 'animate-spin' : ''}`} />
                </IconButton>
            </div>

            <div className="flex-1 min-h-0 flex flex-col rounded-xl border border-border overflow-hidden">
                {/* 展开折叠在最左, 与下面模型行的箭头同侧; 协议标签, 三个批量勾选和清空靠右成组。
                    标签用 ml-auto 顶到右侧, 紧挨复选框, 才能读作这三列的表头。 */}
                <div className="flex items-center gap-1 px-3 py-2 border-b border-border bg-muted/30 shrink-0">
                    {/* 全部展开与全部折叠共用一个按钮: 已全展开时折叠, 否则展开全部。 */}
                    <IconButton
                        onClick={() => setExpanded(allExpanded ? new Set() : new Set(state.models))}
                        disabled={state.models.length === 0}
                        className="size-5"
                        tip={allExpanded ? t('grantCollapseAll') : t('grantExpandAll')}
                    >
                        {allExpanded ? <ChevronsDownUp className="size-3.5" /> : <ChevronsUpDown className="size-3.5" />}
                    </IconButton>
                    <span className="ml-auto min-w-0 truncate text-xs text-muted-foreground">
                        {t('grantProtocols')}
                    </span>
                    {/* 表头覆盖全部模型全部凭据, 故勾选即批量, 删除即清空全部模型及其授权。 */}
                    <GrantCells
                        state={state} setState={setState}
                        models={state.models} keyNames={keyNames}
                        remove={clearAllModels}
                        icon={Eraser}
                        tip={t('grantClearAll')}
                    />
                </div>

                <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain">
                    {state.models.length === 0 ? (
                        <p className="px-3 py-6 text-center text-sm text-muted-foreground">{t('modelNoSelected')}</p>
                    ) : state.models.map((modelName) => {
                        const isOpen = expanded.has(modelName);
                        const granted = keyNames.filter(
                            (keyName) => (state.grants.get(grantKey(modelName, keyName)) ?? 0) !== 0
                        ).length;
                        return (
                            <div key={modelName} className="border-b border-border last:border-0">
                                <div className="flex items-center gap-1 px-3 py-2">
                                    <button
                                        type="button"
                                        onClick={() => setExpanded((prev) => {
                                            const next = new Set(prev);
                                            if (!next.delete(modelName)) next.add(modelName);
                                            return next;
                                        })}
                                        className="flex items-center gap-1.5 flex-1 min-w-0 text-left"
                                    >
                                        <ChevronRight className={`size-3.5 shrink-0 text-muted-foreground transition-transform ${isOpen ? 'rotate-90' : ''}`} />
                                        <span className="text-sm truncate">{modelName}</span>
                                        <span className="text-xs text-muted-foreground tabular-nums shrink-0">
                                            {granted}/{keyNames.length}
                                        </span>
                                    </button>
                                    {renderTestButton(modelName)}
                                    <GrantCells
                                        state={state} setState={setState}
                                        models={[modelName]} keyNames={keyNames}
                                        remove={() => removeModel(modelName)}
                                        icon={Trash2}
                                        tip={t('modelRemove')}
                                    />
                                </div>

                                {isOpen && (
                                    <>
                                        {/* 展开区先编辑该模型的上下文/输出上限与能力标记，再显示各凭据授权行。 */}
                                        <div className="space-y-2.5 border-t border-border/60 bg-muted/10 px-3 py-2.5 pl-9">
                                            <ModelMetaEditor
                                                meta={modelMetaOf(modelName)}
                                                onTokenChange={(field, value) => updateModelMeta(
                                                    modelName,
                                                    (meta) => ({ ...meta, [field]: value }),
                                                )}
                                                onToggleCapability={(capability) => toggleCapability(modelName, capability)}
                                                onAddCapability={(raw) => addCapability(modelName, raw)}
                                            />
                                            <div className="space-y-1.5 border-t border-border/60 pt-2">
                                                <div className="flex flex-wrap items-center gap-2">
                                                    {keyNames.length > 0 && (
                                                        <>
                                                            <span className="text-[11px] text-muted-foreground">
                                                                {t('modelTestKey')}
                                                            </span>
                                                            <Select value={activeTestKey} onValueChange={setTestKey}>
                                                                <SelectTrigger className="h-8 w-44 rounded-lg text-xs">
                                                                    <SelectValue />
                                                                </SelectTrigger>
                                                                <SelectContent className="rounded-xl">
                                                                    <SelectItem value={AUTO_TEST_KEY} className="rounded-lg text-xs">
                                                                        {t('modelTestAutoKey')}
                                                                    </SelectItem>
                                                                    {keyNames.map((name) => (
                                                                        <SelectItem key={name} value={name} className="rounded-lg text-xs">
                                                                            {name}
                                                                        </SelectItem>
                                                                    ))}
                                                                </SelectContent>
                                                            </Select>
                                                        </>
                                                    )}
                                                    {renderTestButton(modelName)}
                                                    {channelId === undefined && (
                                                        <span className="text-[10px] text-muted-foreground">
                                                            {t('modelTestSavedOnly')}
                                                        </span>
                                                    )}
                                                </div>
                                                {renderTestResult(modelName)}
                                            </div>
                                        </div>

                                        {/* 未授权的凭据也要列出, 否则没有入口给它打勾; 压暗以区分于已授权的凭据。 */}
                                        {state.keys.map((channelKey) => {
                                            const protocols = state.grants.get(grantKey(modelName, channelKey.name)) ?? 0;
                                            return (
                                                <div
                                                    key={channelKey.name}
                                                    className={`flex items-center gap-1 pl-9 pr-3 py-1.5 bg-muted/20 ${protocols === 0 ? 'opacity-45' : ''}`}
                                                >
                                                    <span className="flex-1 text-xs text-muted-foreground truncate">{channelKey.name}</span>
                                                    <GrantCells
                                                        state={state} setState={setState}
                                                        models={[modelName]} keyNames={[channelKey.name]}
                                                        remove={protocols !== 0 ? () => removeGrant(modelName, channelKey.name) : undefined}
                                                        icon={Trash2}
                                                        tip={t('grantRemove')}
                                                    />
                                                </div>
                                            );
                                        })}
                                    </>
                                )}
                            </div>
                        );
                    })}
                </div>
            </div>
        </div>
    );
}
