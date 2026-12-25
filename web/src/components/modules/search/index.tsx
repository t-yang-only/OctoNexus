import { useMemo, useState } from 'react';
import { useTranslations } from 'use-intl';
import {
    AlertCircle,
    Braces,
    CheckCircle2,
    Clock3,
    ExternalLink,
    Eye,
    EyeOff,
    Gauge,
    Globe,
    KeyRound,
    Link2,
    ListOrdered,
    Loader2,
    Minus,
    PlugZap,
    Plus,
    Repeat2,
    RotateCcw,
    Search as SearchIcon,
    ShieldCheck,
    SlidersHorizontal,
    Sparkles,
    Terminal,
    type LucideIcon,
} from 'lucide-react';
import { toast } from 'sonner';
import { CopyIconButton } from '@/components/common/CopyButton';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { SettingKey, useSearchTest, useSetSetting, useSettingList, type SearchTestResult } from '@/api/setting';
import { cn } from '@/lib/utils';

const DEFAULT_BASE_URL = 'https://api.tavily.com/search';
const DEFAULT_TOOL_ALIASES =
    'web_search,web-search,websearch,web_search_preview,web_search_preview_2025_03_11,web_search_20250305,web_search_20260209,web_search_2025_08_26,web_search_tool,search_web,web_search_api,google_search,google_search_retrieval,googleSearch,internet_search,online_search,browse_web,web_browse,browser_search';

type SavedSearchSettings = {
    enabled: string;
    forceReplace: string;
    keys: string;
    baseUrl: string;
    maxResults: string;
    maxRounds: string;
    aliases: string;
};

const textareaClass = cn(
    'w-full resize-y rounded-xl border border-input bg-background/60 px-3 py-2.5 font-mono text-xs leading-5 shadow-2xs outline-none transition-[color,border-color,box-shadow,background-color] duration-200 placeholder:text-muted-foreground/75 hover:border-foreground/20 focus-visible:border-ring focus-visible:bg-background/90 focus-visible:ring-[3px] focus-visible:ring-ring/30 dark:bg-white/[0.04] dark:focus-visible:bg-white/[0.06]'
);

function parseList(raw: string): string[] {
    return raw
        .split(/[\n,]+/)
        .map((item) => item.trim())
        .filter(Boolean);
}

function maskApiKey(key: string): string {
    if (key.length <= 10) {
        return `${key.slice(0, Math.min(3, key.length))}••••`;
    }
    return `${key.slice(0, 6)}••••${key.slice(-4)}`;
}

function extractHost(url?: string): string | null {
    if (!url) return null;
    try {
        return new URL(url).hostname.replace(/^www\./i, '');
    } catch {
        return null;
    }
}

function SearchCodeBlock({ title, lang, code }: { title: string; lang: string; code: string }) {
    return (
        <div className="overflow-hidden rounded-2xl border border-white/10 bg-zinc-950/92 text-zinc-100 shadow-lg">
            <div className="flex items-center justify-between gap-2 border-b border-white/10 bg-white/[0.04] px-3.5 py-2">
                <div className="flex min-w-0 items-center gap-2.5">
                    <span aria-hidden="true" className="flex items-center gap-1.5">
                        <span className="size-2 rounded-full bg-rose-400/75" />
                        <span className="size-2 rounded-full bg-amber-400/75" />
                        <span className="size-2 rounded-full bg-emerald-400/75" />
                    </span>
                    <span className="truncate text-xs font-medium text-zinc-200">{title}</span>
                    <span className="rounded-md border border-white/10 bg-white/[0.06] px-1.5 py-0.5 font-mono text-[10px] text-zinc-400">
                        {lang}
                    </span>
                </div>
                <CopyIconButton
                    text={code}
                    className="flex size-7 shrink-0 items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/10 hover:text-white"
                    copyIconClassName="size-3.5"
                    checkIconClassName="size-3.5 text-emerald-400"
                />
            </div>
            <pre className="overflow-x-auto p-3.5 font-mono text-[11px] leading-relaxed text-zinc-200">
                <code>{code}</code>
            </pre>
        </div>
    );
}

// SearchPage 是统一联网搜索页面：顶部状态总览 + 左侧路由/凭据配置 + 右侧实时连接测试与调用示例 + 底部协议格式矩阵。
export function SearchPage() {
    const t = useTranslations('setting.searchApi');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();

    const origin = useMemo(() => {
        if (typeof window === 'undefined') return 'https://your-gateway-domain';
        return window.location.origin.replace(/\/+$/, '');
    }, []);
    const searchEndpoint = `${origin}/v1/search`;

    // 服务器侧（已保存）的值直接从设置列表派生；后台轮询刷新只会更新它们。
    const valueOf = (key: string) => settings?.find((item) => item.key === key)?.value;
    const server: SavedSearchSettings = {
        enabled: valueOf(SettingKey.SearchAPIEnabled) ?? 'true',
        forceReplace: valueOf(SettingKey.SearchAPIFORCEReplace) ?? 'true',
        keys: valueOf(SettingKey.SearchAPIKeys) ?? '',
        baseUrl: valueOf(SettingKey.SearchAPIBaseURL) ?? DEFAULT_BASE_URL,
        maxResults: valueOf(SettingKey.SearchAPIMaxResults) ?? '5',
        maxRounds: valueOf(SettingKey.SearchAPIMaxRounds) ?? '6',
        aliases: valueOf(SettingKey.SearchAPIToolAliases) ?? DEFAULT_TOOL_ALIASES,
    };

    // draft 只放用户尚未保存的改动：显示值 = draft ?? server。
    // 这样每 30s 的设置轮询不会覆盖正在编辑的内容，也不需要 effect 同步。
    const [draft, setDraft] = useState<Partial<SavedSearchSettings>>({});
    const [savingField, setSavingField] = useState<string | null>(null);
    const [showKeys, setShowKeys] = useState(false);
    const [expandAliases, setExpandAliases] = useState(false);

    const [testQuery, setTestQuery] = useState('');
    const [testResult, setTestResult] = useState<SearchTestResult | null>(null);
    const [testLatencyMs, setTestLatencyMs] = useState<number | null>(null);
    const [testError, setTestError] = useState<string | null>(null);
    const searchTest = useSearchTest();

    const enabled = (draft.enabled ?? server.enabled) === 'true';
    const forceReplace = (draft.forceReplace ?? server.forceReplace) === 'true';
    const apiKeys = draft.keys ?? server.keys;
    const baseUrl = draft.baseUrl ?? server.baseUrl;
    const maxResults = draft.maxResults ?? server.maxResults;
    const maxRounds = draft.maxRounds ?? server.maxRounds;
    const aliases = draft.aliases ?? server.aliases;

    const savedKeysList = useMemo(() => parseList(server.keys), [server.keys]);
    const currentKeysList = useMemo(() => parseList(apiKeys), [apiKeys]);
    const aliasList = useMemo(() => parseList(aliases), [aliases]);
    const baseUrlHost = useMemo(() => extractHost(server.baseUrl) ?? 'api.tavily.com', [server.baseUrl]);

    const clearDraft = (field: keyof SavedSearchSettings) => {
        setDraft((current) => {
            if (!(field in current)) return current;
            const next = { ...current };
            delete next[field];
            return next;
        });
    };

    const setDraftField = (field: keyof SavedSearchSettings, value: string) => {
        setDraft((current) => ({ ...current, [field]: value }));
    };

    const showError = (cause: unknown) => {
        toast.error(t('saveFailed'), {
            description: cause instanceof Error ? cause.message : undefined,
        });
    };

    const saveSetting = (
        key: string,
        value: string,
        onSaved?: () => void,
        onFailed?: () => void
    ) => {
        setSavingField(key);
        setSetting.mutate(
            { key, value },
            {
                onSuccess: () => {
                    onSaved?.();
                    toast.success(t('saved'));
                },
                onError: (cause) => {
                    onFailed?.();
                    showError(cause);
                },
                onSettled: () => {
                    setSavingField((current) => (current === key ? null : current));
                },
            }
        );
    };

    const handleToggle = (key: string, field: 'enabled' | 'forceReplace', next: boolean) => {
        const value = next ? 'true' : 'false';
        setDraftField(field, value);
        saveSetting(
            key,
            value,
            () => clearDraft(field),
            () => clearDraft(field)
        );
    };

    const handleSaveKeys = () => {
        const normalized = apiKeys.trim();
        if (normalized === server.keys.trim()) return;
        saveSetting(SettingKey.SearchAPIKeys, normalized, () => clearDraft('keys'));
    };

    const handleSaveAliases = () => {
        const normalized = aliases.trim();
        if (normalized === server.aliases.trim()) return;
        saveSetting(SettingKey.SearchAPIToolAliases, normalized, () => clearDraft('aliases'));
    };

    const handleSaveBaseUrl = (overrideValue?: string) => {
        const normalized = (overrideValue ?? baseUrl).trim();
        if (normalized === server.baseUrl.trim()) {
            clearDraft('baseUrl');
            return;
        }
        if (!/^https?:\/\//i.test(normalized)) {
            toast.error(t('baseUrl.invalid'));
            clearDraft('baseUrl');
            return;
        }
        saveSetting(
            SettingKey.SearchAPIBaseURL,
            normalized,
            () => clearDraft('baseUrl'),
            () => clearDraft('baseUrl')
        );
    };

    const handleSaveNumber = (
        key: string,
        field: 'maxResults' | 'maxRounds',
        value: string,
        min: number,
        max: number
    ) => {
        const normalized = value.trim();
        if (normalized === server[field].trim()) {
            clearDraft(field);
            return;
        }
        const parsed = Number(normalized);
        if (!/^\d+$/.test(normalized) || !Number.isInteger(parsed) || parsed < min || parsed > max) {
            toast.error(t('numberInvalid', { min, max }));
            clearDraft(field);
            return;
        }
        saveSetting(
            key,
            normalized,
            () => clearDraft(field),
            () => clearDraft(field)
        );
    };

    const handleStepNumber = (
        key: string,
        field: 'maxResults' | 'maxRounds',
        currentValue: string,
        delta: number,
        min: number,
        max: number
    ) => {
        const base = Number.parseInt(currentValue, 10);
        const safeBase = Number.isFinite(base) ? base : min;
        const next = Math.min(max, Math.max(min, safeBase + delta));
        if (String(next) === currentValue.trim()) return;
        setDraftField(field, String(next));
        handleSaveNumber(key, field, String(next), min, max);
    };

    const savingKey = (key: string) => savingField === key;
    const keysChanged = apiKeys.trim() !== server.keys.trim();
    const baseUrlChanged = baseUrl.trim() !== server.baseUrl.trim();
    const aliasesChanged = aliases.trim() !== server.aliases.trim();
    const baseUrlSaving = savingKey(SettingKey.SearchAPIBaseURL);
    const maxResultsSaving = savingKey(SettingKey.SearchAPIMaxResults);
    const maxRoundsSaving = savingKey(SettingKey.SearchAPIMaxRounds);
    const hasUnsavedProviderEdits = keysChanged || baseUrlChanged;

    // 当已配置 Key 且用户尚未展开明文、且没有未保存编辑时，默认折叠明文以防录屏泄露。
    const isKeysMasked = !showKeys && savedKeysList.length > 0 && !keysChanged;

    const handleTestSearch = () => {
        const query = testQuery.trim();
        const startedAt = performance.now();
        setTestError(null);
        setTestResult(null);
        setTestLatencyMs(null);
        searchTest.mutate(query, {
            onSuccess: (result) => {
                setTestLatencyMs(Math.max(1, Math.round(performance.now() - startedAt)));
                setTestResult(result);
                const count = result.results?.length ?? 0;
                toast.success(t('test.success', { count }));
            },
            onError: (cause) => {
                setTestLatencyMs(Math.max(1, Math.round(performance.now() - startedAt)));
                const message = cause instanceof Error ? cause.message : String(cause);
                setTestError(message);
                toast.error(t('test.failed'), { description: message });
            },
        });
    };

    const curlPostExample = `curl -sS -X POST "${searchEndpoint}" \\
  -H "Authorization: Bearer sk-octopus-YOUR_API_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{
    "query": "latest Rust release notes",
    "max_results": ${server.maxResults || '5'}
  }'`;

    const curlGetExample = `curl -sS "${searchEndpoint}?q=latest+Rust+release&max_results=${server.maxResults || '5'}" \\
  -H "Authorization: Bearer sk-octopus-YOUR_API_KEY"`;

    const maxResultsNum = Number.parseInt(maxResults, 10);
    const maxRoundsNum = Number.parseInt(maxRounds, 10);
    const visibleAliases = expandAliases ? aliasList : aliasList.slice(0, 8);
    const hiddenAliasCount = Math.max(0, aliasList.length - visibleAliases.length);

    return (
        <div className="h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-6">
            <div className="space-y-4">
                {/* 顶部 Hero 状态总览 */}
                <section className="card-rim-accent relative overflow-hidden rounded-3xl border border-border bg-card p-5 text-card-foreground sm:p-6">
                    <div
                        aria-hidden="true"
                        className="pointer-events-none absolute -top-24 -right-12 size-64 rounded-full bg-emerald-500/14 blur-3xl"
                    />
                    <div
                        aria-hidden="true"
                        className="pointer-events-none absolute -bottom-24 left-1/3 size-56 rounded-full bg-sky-500/10 blur-3xl"
                    />

                    <div className="relative flex flex-col gap-5">
                        <div className="flex flex-wrap items-start justify-between gap-3">
                            <div className="flex items-start gap-3.5">
                                <span className="flex size-11 shrink-0 items-center justify-center rounded-2xl bg-gradient-to-br from-emerald-500/20 via-teal-500/15 to-sky-500/20 text-emerald-600 ring-1 ring-emerald-500/25 dark:text-emerald-300">
                                    <Globe className="size-5.5" />
                                </span>
                                <div className="min-w-0">
                                    <div className="flex flex-wrap items-center gap-2">
                                        <h2 className="text-lg font-bold tracking-tight sm:text-xl">{t('title')}</h2>
                                        <Badge
                                            variant="outline"
                                            className={cn(
                                                'gap-1.5 text-[11px] font-medium',
                                                enabled
                                                    ? 'border-emerald-500/30 bg-emerald-500/12 text-emerald-600 dark:text-emerald-300'
                                                    : 'border-border bg-muted/60 text-muted-foreground'
                                            )}
                                        >
                                            <span
                                                aria-hidden="true"
                                                className={cn(
                                                    'size-1.5 rounded-full',
                                                    enabled
                                                        ? 'bg-emerald-500 motion-safe:animate-pulse dark:bg-emerald-400'
                                                        : 'bg-muted-foreground/50'
                                                )}
                                            />
                                            {enabled ? t('status.active') : t('status.disabled')}
                                        </Badge>
                                    </div>
                                    <p className="mt-1 text-xs leading-relaxed text-muted-foreground sm:text-sm">
                                        {t('description')}
                                    </p>
                                </div>
                            </div>

                            <Badge
                                variant="outline"
                                className={cn(
                                    'text-[11px] font-medium',
                                    forceReplace
                                        ? 'border-sky-500/30 bg-sky-500/10 text-sky-600 dark:text-sky-300'
                                        : 'border-border bg-muted/50 text-muted-foreground'
                                )}
                            >
                                <Repeat2 className="size-3" />
                                {forceReplace ? t('status.forceReplaceOn') : t('status.forceReplaceOff')}
                            </Badge>
                        </div>

                        {/* 三栏实时摘要条 */}
                        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
                            <div className="surface-well space-y-1.5 rounded-2xl p-3.5">
                                <div className="flex items-center justify-between gap-2">
                                    <span className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                                        <Link2 className="size-3.5 text-emerald-500 dark:text-emerald-400" />
                                        {t('endpoint.label')}
                                    </span>
                                    <div className="flex items-center gap-1">
                                        <span className="rounded-md bg-emerald-500/12 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-600 dark:text-emerald-300">
                                            POST
                                        </span>
                                        <span className="rounded-md bg-sky-500/12 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-sky-600 dark:text-sky-300">
                                            GET
                                        </span>
                                    </div>
                                </div>
                                <div className="flex items-center gap-1.5">
                                    <code className="min-w-0 flex-1 truncate font-mono text-xs font-medium text-foreground">
                                        {searchEndpoint}
                                    </code>
                                    <CopyIconButton
                                        text={searchEndpoint}
                                        className="flex size-7 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary transition-colors hover:bg-primary hover:text-primary-foreground"
                                        copyIconClassName="size-3.5"
                                        checkIconClassName="size-3.5"
                                    />
                                </div>
                            </div>

                            <div className="surface-well space-y-1.5 rounded-2xl p-3.5">
                                <span className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                                    <KeyRound className="size-3.5 text-amber-500 dark:text-amber-400" />
                                    {t('keys.label')}
                                </span>
                                <div className="flex items-center justify-between gap-2">
                                    <span className="text-sm font-semibold tabular-nums text-foreground">
                                        {savedKeysList.length > 0
                                            ? t('status.keysCount', { count: savedKeysList.length })
                                            : t('status.keysEnv')}
                                    </span>
                                    <span className="truncate rounded-md border border-border/60 bg-background/60 px-2 py-0.5 font-mono text-[10px] text-muted-foreground dark:bg-white/[0.04]">
                                        {baseUrlHost}
                                    </span>
                                </div>
                            </div>

                            <div className="surface-well space-y-1.5 rounded-2xl p-3.5">
                                <span className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                                    <Gauge className="size-3.5 text-sky-500 dark:text-sky-400" />
                                    {t('status.limits')}
                                </span>
                                <div className="flex items-center justify-between gap-2">
                                    <span className="text-sm font-semibold tabular-nums text-foreground">
                                        {t('status.limitsValue', {
                                            results: server.maxResults || '5',
                                            rounds: server.maxRounds || '6',
                                        })}
                                    </span>
                                    <span className="rounded-md border border-border/60 bg-background/60 px-2 py-0.5 font-mono text-[10px] text-muted-foreground dark:bg-white/[0.04]">
                                        Tavily
                                    </span>
                                </div>
                            </div>
                        </div>
                    </div>
                </section>

                {/* 主工作区：左侧 7 列配置，右侧 5 列实时测试与调用示例 */}
                <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-12">
                    {/* 左列：策略与凭据 */}
                    <div className="space-y-4 xl:col-span-7">
                        {/* 卡片 1：路由与执行策略 */}
                        <section className="card-rim-accent space-y-4 overflow-hidden rounded-3xl border border-border bg-card p-5 sm:p-6">
                            <div className="flex items-start gap-3">
                                <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-emerald-500/12 text-emerald-600 ring-1 ring-emerald-500/20 dark:text-emerald-300">
                                    <SlidersHorizontal className="size-4.5" />
                                </span>
                                <div className="min-w-0">
                                    <h3 className="text-base font-semibold tracking-tight text-card-foreground">
                                        {t('sections.routing')}
                                    </h3>
                                    <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
                                        {t('sections.routingDesc')}
                                    </p>
                                </div>
                            </div>

                            {/* 两个核心开关 */}
                            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                                <label
                                    htmlFor="search-enabled-switch"
                                    className={cn(
                                        'group flex cursor-pointer items-start justify-between gap-3 rounded-2xl border p-4 transition-all duration-200',
                                        enabled
                                            ? 'border-emerald-500/35 bg-emerald-500/[0.06] shadow-[0_8px_24px_-14px_rgba(16,185,129,0.45)]'
                                            : 'surface-well surface-well-interactive'
                                    )}
                                >
                                    <div className="flex items-start gap-3">
                                        <span
                                            className={cn(
                                                'flex size-8.5 shrink-0 items-center justify-center rounded-xl ring-1 transition-colors',
                                                enabled
                                                    ? 'bg-emerald-500/15 text-emerald-600 ring-emerald-500/30 dark:text-emerald-300'
                                                    : 'bg-muted text-muted-foreground ring-border/70'
                                            )}
                                        >
                                            <ShieldCheck className="size-4" />
                                        </span>
                                        <div className="space-y-1">
                                            <div className="text-sm font-semibold text-card-foreground">
                                                {t('enabled.label')}
                                            </div>
                                            <p className="text-xs leading-4.5 text-muted-foreground">
                                                {t('enabled.hint')}
                                            </p>
                                        </div>
                                    </div>
                                    <Switch
                                        id="search-enabled-switch"
                                        checked={enabled}
                                        disabled={savingKey(SettingKey.SearchAPIEnabled)}
                                        onCheckedChange={(checked) =>
                                            handleToggle(SettingKey.SearchAPIEnabled, 'enabled', checked)
                                        }
                                        className="mt-0.5"
                                    />
                                </label>

                                <label
                                    htmlFor="search-force-replace-switch"
                                    className={cn(
                                        'group flex cursor-pointer items-start justify-between gap-3 rounded-2xl border p-4 transition-all duration-200',
                                        forceReplace
                                            ? 'border-sky-500/35 bg-sky-500/[0.06] shadow-[0_8px_24px_-14px_rgba(14,165,233,0.45)]'
                                            : 'surface-well surface-well-interactive'
                                    )}
                                >
                                    <div className="flex items-start gap-3">
                                        <span
                                            className={cn(
                                                'flex size-8.5 shrink-0 items-center justify-center rounded-xl ring-1 transition-colors',
                                                forceReplace
                                                    ? 'bg-sky-500/15 text-sky-600 ring-sky-500/30 dark:text-sky-300'
                                                    : 'bg-muted text-muted-foreground ring-border/70'
                                            )}
                                        >
                                            <Repeat2 className="size-4" />
                                        </span>
                                        <div className="space-y-1">
                                            <div className="text-sm font-semibold text-card-foreground">
                                                {t('forceReplace.label')}
                                            </div>
                                            <p className="text-xs leading-4.5 text-muted-foreground">
                                                {t('forceReplace.hint')}
                                            </p>
                                        </div>
                                    </div>
                                    <Switch
                                        id="search-force-replace-switch"
                                        checked={forceReplace}
                                        disabled={savingKey(SettingKey.SearchAPIFORCEReplace)}
                                        onCheckedChange={(checked) =>
                                            handleToggle(SettingKey.SearchAPIFORCEReplace, 'forceReplace', checked)
                                        }
                                        className="mt-0.5"
                                    />
                                </label>
                            </div>

                            {/* 结果数与轮次上限（带快捷步进按钮） */}
                            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                                <div className="surface-well space-y-2.5 rounded-2xl p-4">
                                    <div className="flex items-center justify-between gap-2">
                                        <label
                                            htmlFor="search-max-results"
                                            className="flex items-center gap-2 text-sm font-medium text-card-foreground"
                                        >
                                            <ListOrdered className="size-4 text-emerald-500 dark:text-emerald-400" />
                                            {t('maxResults.label')}
                                        </label>
                                        <span className="rounded-md bg-background/70 px-2 py-0.5 text-[11px] text-muted-foreground dark:bg-white/[0.05]">
                                            {t('maxResults.unit')}
                                        </span>
                                    </div>
                                    <div className="flex items-center gap-1.5">
                                        <Button
                                            type="button"
                                            variant="outline"
                                            size="icon-sm"
                                            aria-label="-1"
                                            disabled={maxResultsSaving || (Number.isFinite(maxResultsNum) && maxResultsNum <= 1)}
                                            onClick={() =>
                                                handleStepNumber(
                                                    SettingKey.SearchAPIMaxResults,
                                                    'maxResults',
                                                    maxResults,
                                                    -1,
                                                    1,
                                                    20
                                                )
                                            }
                                        >
                                            <Minus className="size-3.5" />
                                        </Button>
                                        <Input
                                            id="search-max-results"
                                            type="number"
                                            min={1}
                                            max={20}
                                            step={1}
                                            value={maxResults}
                                            disabled={maxResultsSaving}
                                            onChange={(event) => setDraftField('maxResults', event.target.value)}
                                            onBlur={() =>
                                                handleSaveNumber(
                                                    SettingKey.SearchAPIMaxResults,
                                                    'maxResults',
                                                    maxResults,
                                                    1,
                                                    20
                                                )
                                            }
                                            onKeyDown={(event) => {
                                                if (event.key === 'Enter') {
                                                    event.preventDefault();
                                                    event.currentTarget.blur();
                                                }
                                            }}
                                            className="h-8 text-center font-mono font-semibold tabular-nums"
                                        />
                                        <Button
                                            type="button"
                                            variant="outline"
                                            size="icon-sm"
                                            aria-label="+1"
                                            disabled={maxResultsSaving || (Number.isFinite(maxResultsNum) && maxResultsNum >= 20)}
                                            onClick={() =>
                                                handleStepNumber(
                                                    SettingKey.SearchAPIMaxResults,
                                                    'maxResults',
                                                    maxResults,
                                                    1,
                                                    1,
                                                    20
                                                )
                                            }
                                        >
                                            <Plus className="size-3.5" />
                                        </Button>
                                    </div>
                                    <p className="text-[11px] leading-4 text-muted-foreground">{t('maxResults.hint')}</p>
                                </div>

                                <div className="surface-well space-y-2.5 rounded-2xl p-4">
                                    <div className="flex items-center justify-between gap-2">
                                        <label
                                            htmlFor="search-max-rounds"
                                            className="flex items-center gap-2 text-sm font-medium text-card-foreground"
                                        >
                                            <Repeat2 className="size-4 text-sky-500 dark:text-sky-400" />
                                            {t('maxRounds.label')}
                                        </label>
                                        <span className="rounded-md bg-background/70 px-2 py-0.5 text-[11px] text-muted-foreground dark:bg-white/[0.05]">
                                            {t('maxRounds.unit')}
                                        </span>
                                    </div>
                                    <div className="flex items-center gap-1.5">
                                        <Button
                                            type="button"
                                            variant="outline"
                                            size="icon-sm"
                                            aria-label="-1"
                                            disabled={maxRoundsSaving || (Number.isFinite(maxRoundsNum) && maxRoundsNum <= 1)}
                                            onClick={() =>
                                                handleStepNumber(
                                                    SettingKey.SearchAPIMaxRounds,
                                                    'maxRounds',
                                                    maxRounds,
                                                    -1,
                                                    1,
                                                    12
                                                )
                                            }
                                        >
                                            <Minus className="size-3.5" />
                                        </Button>
                                        <Input
                                            id="search-max-rounds"
                                            type="number"
                                            min={1}
                                            max={12}
                                            step={1}
                                            value={maxRounds}
                                            disabled={maxRoundsSaving}
                                            onChange={(event) => setDraftField('maxRounds', event.target.value)}
                                            onBlur={() =>
                                                handleSaveNumber(
                                                    SettingKey.SearchAPIMaxRounds,
                                                    'maxRounds',
                                                    maxRounds,
                                                    1,
                                                    12
                                                )
                                            }
                                            onKeyDown={(event) => {
                                                if (event.key === 'Enter') {
                                                    event.preventDefault();
                                                    event.currentTarget.blur();
                                                }
                                            }}
                                            className="h-8 text-center font-mono font-semibold tabular-nums"
                                        />
                                        <Button
                                            type="button"
                                            variant="outline"
                                            size="icon-sm"
                                            aria-label="+1"
                                            disabled={maxRoundsSaving || (Number.isFinite(maxRoundsNum) && maxRoundsNum >= 12)}
                                            onClick={() =>
                                                handleStepNumber(
                                                    SettingKey.SearchAPIMaxRounds,
                                                    'maxRounds',
                                                    maxRounds,
                                                    1,
                                                    1,
                                                    12
                                                )
                                            }
                                        >
                                            <Plus className="size-3.5" />
                                        </Button>
                                    </div>
                                    <p className="text-[11px] leading-4 text-muted-foreground">{t('maxRounds.hint')}</p>
                                </div>
                            </div>
                        </section>

                        {/* 卡片 2：上游服务与凭据 */}
                        <section className="card-rim-accent space-y-5 overflow-hidden rounded-3xl border border-border bg-card p-5 sm:p-6">
                            <div className="flex items-start gap-3">
                                <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-amber-500/12 text-amber-600 ring-1 ring-amber-500/20 dark:text-amber-300">
                                    <KeyRound className="size-4.5" />
                                </span>
                                <div className="min-w-0">
                                    <h3 className="text-base font-semibold tracking-tight text-card-foreground">
                                        {t('sections.provider')}
                                    </h3>
                                    <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
                                        {t('sections.providerDesc')}
                                    </p>
                                </div>
                            </div>

                            {/* Tavily API Key 池 */}
                            <div className="surface-well space-y-3 rounded-2xl p-4">
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                    <div className="flex flex-wrap items-center gap-2">
                                        <label
                                            htmlFor="search-api-keys"
                                            className="text-sm font-semibold text-card-foreground"
                                        >
                                            {t('keys.label')}
                                        </label>
                                        <Badge
                                            variant="outline"
                                            className={cn(
                                                'text-[11px]',
                                                currentKeysList.length > 0
                                                    ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300'
                                                    : 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-300'
                                            )}
                                        >
                                            {currentKeysList.length > 0
                                                ? t('keys.poolBadge', { count: currentKeysList.length })
                                                : t('keys.envBadge')}
                                        </Badge>
                                        {keysChanged && (
                                            <Badge
                                                variant="outline"
                                                className="border-amber-500/35 bg-amber-500/12 text-[11px] text-amber-600 dark:text-amber-300"
                                            >
                                                {t('unsaved')}
                                            </Badge>
                                        )}
                                    </div>
                                    <div className="flex items-center gap-1.5">
                                        {savedKeysList.length > 0 && (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="xs"
                                                onClick={() => setShowKeys((v) => !v)}
                                                className="text-muted-foreground hover:text-foreground"
                                            >
                                                {isKeysMasked ? <Eye className="size-3.5" /> : <EyeOff className="size-3.5" />}
                                                {isKeysMasked ? t('keys.show') : t('keys.hide')}
                                            </Button>
                                        )}
                                        {keysChanged && (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="xs"
                                                onClick={() => clearDraft('keys')}
                                            >
                                                {t('revert')}
                                            </Button>
                                        )}
                                        <Button
                                            type="button"
                                            variant={keysChanged ? 'default' : 'secondary'}
                                            size="xs"
                                            onClick={handleSaveKeys}
                                            disabled={!keysChanged || savingKey(SettingKey.SearchAPIKeys)}
                                        >
                                            {savingKey(SettingKey.SearchAPIKeys) ? t('saving') : t('save')}
                                        </Button>
                                    </div>
                                </div>

                                {isKeysMasked ? (
                                    <button
                                        type="button"
                                        onClick={() => setShowKeys(true)}
                                        className="w-full cursor-pointer rounded-xl border border-dashed border-border/80 bg-background/55 p-3 text-left transition-colors hover:border-primary/40 hover:bg-background/80 dark:bg-white/[0.03]"
                                    >
                                        <div className="flex flex-wrap gap-1.5">
                                            {savedKeysList.map((key, idx) => (
                                                <span
                                                    key={`${idx}-${key.slice(-4)}`}
                                                    className="inline-flex items-center gap-1.5 rounded-lg border border-border/70 bg-card/80 px-2 py-1 font-mono text-[11px] text-card-foreground"
                                                >
                                                    <span className="text-[10px] text-muted-foreground">#{idx + 1}</span>
                                                    {maskApiKey(key)}
                                                </span>
                                            ))}
                                        </div>
                                        <p className="mt-2 text-[11px] text-muted-foreground">
                                            {t('keys.maskedHint', { count: savedKeysList.length })}
                                        </p>
                                    </button>
                                ) : (
                                    <textarea
                                        id="search-api-keys"
                                        value={apiKeys}
                                        onChange={(event) => setDraftField('keys', event.target.value)}
                                        placeholder={t('keys.placeholder')}
                                        rows={3}
                                        spellCheck={false}
                                        className={textareaClass}
                                    />
                                )}

                                <p className="text-xs leading-4.5 text-muted-foreground">{t('keys.hint')}</p>
                            </div>

                            {/* 搜索 API 地址（全宽清晰展示） */}
                            <div className="surface-well space-y-2.5 rounded-2xl p-4">
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                    <div className="flex flex-wrap items-center gap-2">
                                        <label
                                            htmlFor="search-base-url"
                                            className="flex items-center gap-2 text-sm font-semibold text-card-foreground"
                                        >
                                            <Link2 className="size-4 text-sky-500 dark:text-sky-400" />
                                            {t('baseUrl.label')}
                                        </label>
                                        {baseUrlChanged && (
                                            <Badge
                                                variant="outline"
                                                className="border-amber-500/35 bg-amber-500/12 text-[11px] text-amber-600 dark:text-amber-300"
                                            >
                                                {t('unsaved')}
                                            </Badge>
                                        )}
                                    </div>
                                    <div className="flex items-center gap-1.5">
                                        {baseUrl.trim() !== DEFAULT_BASE_URL && (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="xs"
                                                disabled={baseUrlSaving}
                                                onClick={() => {
                                                    setDraftField('baseUrl', DEFAULT_BASE_URL);
                                                    handleSaveBaseUrl(DEFAULT_BASE_URL);
                                                }}
                                                className="text-muted-foreground hover:text-foreground"
                                            >
                                                <RotateCcw className="size-3" />
                                                {t('resetDefault')}
                                            </Button>
                                        )}
                                        {baseUrlChanged && (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="xs"
                                                onClick={() => clearDraft('baseUrl')}
                                            >
                                                {t('revert')}
                                            </Button>
                                        )}
                                        <Button
                                            type="button"
                                            variant={baseUrlChanged ? 'default' : 'secondary'}
                                            size="xs"
                                            disabled={!baseUrlChanged || baseUrlSaving}
                                            onClick={() => handleSaveBaseUrl()}
                                        >
                                            {baseUrlSaving ? t('saving') : t('save')}
                                        </Button>
                                    </div>
                                </div>
                                <Input
                                    id="search-base-url"
                                    value={baseUrl}
                                    onChange={(event) => setDraftField('baseUrl', event.target.value)}
                                    disabled={baseUrlSaving}
                                    onBlur={() => handleSaveBaseUrl()}
                                    onKeyDown={(event) => {
                                        if (event.key === 'Enter') {
                                            event.preventDefault();
                                            event.currentTarget.blur();
                                        }
                                    }}
                                    placeholder={DEFAULT_BASE_URL}
                                    spellCheck={false}
                                    className="font-mono text-xs md:text-xs"
                                />
                                <p className="text-xs leading-4.5 text-muted-foreground">{t('baseUrl.hint')}</p>
                            </div>

                            {/* 额外搜索工具名别名 */}
                            <div className="surface-well space-y-3 rounded-2xl p-4">
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                    <div className="flex flex-wrap items-center gap-2">
                                        <label
                                            htmlFor="search-tool-aliases"
                                            className="flex items-center gap-2 text-sm font-semibold text-card-foreground"
                                        >
                                            <Braces className="size-4 text-violet-500 dark:text-violet-400" />
                                            {t('aliases.label')}
                                        </label>
                                        <Badge variant="secondary" className="text-[11px]">
                                            {t('aliases.countBadge', { count: aliasList.length })}
                                        </Badge>
                                        {aliasesChanged && (
                                            <Badge
                                                variant="outline"
                                                className="border-amber-500/35 bg-amber-500/12 text-[11px] text-amber-600 dark:text-amber-300"
                                            >
                                                {t('unsaved')}
                                            </Badge>
                                        )}
                                    </div>
                                    <div className="flex items-center gap-1.5">
                                        {aliases.trim() !== DEFAULT_TOOL_ALIASES && (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="xs"
                                                onClick={() => setDraftField('aliases', DEFAULT_TOOL_ALIASES)}
                                                className="text-muted-foreground hover:text-foreground"
                                            >
                                                <RotateCcw className="size-3" />
                                                {t('resetDefault')}
                                            </Button>
                                        )}
                                        {aliasesChanged && (
                                            <Button
                                                type="button"
                                                variant="ghost"
                                                size="xs"
                                                onClick={() => clearDraft('aliases')}
                                            >
                                                {t('revert')}
                                            </Button>
                                        )}
                                        <Button
                                            type="button"
                                            variant={aliasesChanged ? 'default' : 'secondary'}
                                            size="xs"
                                            onClick={handleSaveAliases}
                                            disabled={!aliasesChanged || savingKey(SettingKey.SearchAPIToolAliases)}
                                        >
                                            {savingKey(SettingKey.SearchAPIToolAliases) ? t('saving') : t('save')}
                                        </Button>
                                    </div>
                                </div>

                                {aliasList.length > 0 && (
                                    <div className="flex flex-wrap items-center gap-1.5">
                                        {visibleAliases.map((alias) => (
                                            <span
                                                key={alias}
                                                className="rounded-lg border border-border/65 bg-background/70 px-2 py-0.5 font-mono text-[11px] text-muted-foreground dark:bg-white/[0.04]"
                                            >
                                                {alias}
                                            </span>
                                        ))}
                                        {(hiddenAliasCount > 0 || expandAliases) && aliasList.length > 8 && (
                                            <button
                                                type="button"
                                                onClick={() => setExpandAliases((v) => !v)}
                                                className="cursor-pointer rounded-lg px-2 py-0.5 text-[11px] font-medium text-primary hover:bg-primary/10"
                                            >
                                                {expandAliases
                                                    ? t('aliases.collapse')
                                                    : `+${hiddenAliasCount} ${t('aliases.showAll')}`}
                                            </button>
                                        )}
                                    </div>
                                )}

                                <textarea
                                    id="search-tool-aliases"
                                    value={aliases}
                                    onChange={(event) => setDraftField('aliases', event.target.value)}
                                    placeholder={DEFAULT_TOOL_ALIASES}
                                    rows={2}
                                    spellCheck={false}
                                    className={textareaClass}
                                />
                                <p className="text-xs leading-4.5 text-muted-foreground">{t('aliases.hint')}</p>
                            </div>
                        </section>
                    </div>

                    {/* 右列：实时连接测试工作台 + 快速调用示例 */}
                    <div className="space-y-4 xl:col-span-5">
                        {/* 卡片 3：实时连接测试 */}
                        <section className="card-rim-accent space-y-4 overflow-hidden rounded-3xl border border-border bg-card p-5 sm:p-6">
                            <div className="flex items-start justify-between gap-3">
                                <div className="flex items-start gap-3">
                                    <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-primary/12 text-primary ring-1 ring-primary/25">
                                        <PlugZap className="size-4.5" />
                                    </span>
                                    <div className="min-w-0">
                                        <h3 className="text-base font-semibold tracking-tight text-card-foreground">
                                            {t('test.title')}
                                        </h3>
                                        <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
                                            {t('test.hint')}
                                        </p>
                                    </div>
                                </div>
                                {testLatencyMs !== null && (
                                    <Badge
                                        variant="outline"
                                        className="shrink-0 gap-1 border-border/70 bg-background/60 font-mono text-[11px] text-muted-foreground"
                                    >
                                        <Clock3 className="size-3" />
                                        {testLatencyMs} ms
                                    </Badge>
                                )}
                            </div>

                            {hasUnsavedProviderEdits && (
                                <div className="flex items-start gap-2 rounded-2xl border border-amber-500/30 bg-amber-500/8 px-3 py-2 text-xs leading-5 text-amber-700 dark:text-amber-300">
                                    <AlertCircle className="mt-0.5 size-3.5 shrink-0" />
                                    <span>{t('test.unsavedWarn')}</span>
                                </div>
                            )}

                            <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
                                <div className="relative min-w-0 flex-1">
                                    <SearchIcon
                                        aria-hidden="true"
                                        className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground"
                                    />
                                    <Input
                                        value={testQuery}
                                        onChange={(event) => setTestQuery(event.target.value)}
                                        onKeyDown={(event) => {
                                            if (event.key === 'Enter') {
                                                event.preventDefault();
                                                handleTestSearch();
                                            }
                                        }}
                                        placeholder={t('test.placeholder')}
                                        className="pl-9"
                                    />
                                </div>
                                <Button
                                    type="button"
                                    variant="default"
                                    size="default"
                                    onClick={handleTestSearch}
                                    disabled={searchTest.isPending}
                                    className="shrink-0"
                                >
                                    {searchTest.isPending ? (
                                        <Loader2 className="size-4 animate-spin" />
                                    ) : (
                                        <Sparkles className="size-4" />
                                    )}
                                    {searchTest.isPending ? t('test.testing') : t('test.run')}
                                </Button>
                            </div>

                            {testError && (
                                <div className="flex items-start gap-2.5 rounded-2xl border border-destructive/35 bg-destructive/8 p-3.5 text-xs leading-5 text-destructive">
                                    <AlertCircle className="mt-0.5 size-4 shrink-0" />
                                    <p className="min-w-0 break-words">{testError}</p>
                                </div>
                            )}

                            {!testResult && !testError && (
                                <div className="flex flex-col items-center justify-center rounded-2xl border border-dashed border-border/80 bg-background/35 px-4 py-8 text-center dark:bg-white/[0.02]">
                                    <span className="flex size-10 items-center justify-center rounded-2xl bg-primary/10 text-primary ring-1 ring-primary/20">
                                        {searchTest.isPending ? (
                                            <Loader2 className="size-5 animate-spin" />
                                        ) : (
                                            <SearchIcon className="size-5" />
                                        )}
                                    </span>
                                    <div className="mt-3 text-sm font-medium text-card-foreground">
                                        {searchTest.isPending ? t('test.testing') : t('test.emptyTitle')}
                                    </div>
                                    <p className="mt-1 max-w-xs text-xs leading-5 text-muted-foreground">
                                        {t('test.emptyHint')}
                                    </p>
                                </div>
                            )}

                            {testResult && (
                                <div className="space-y-3">
                                    <div className="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-emerald-500/25 bg-emerald-500/8 px-3.5 py-2">
                                        <div className="flex items-center gap-1.5 text-xs font-semibold text-emerald-700 dark:text-emerald-300">
                                            <CheckCircle2 className="size-4" />
                                            {t('test.resultCount', { count: testResult.results?.length ?? 0 })}
                                        </div>
                                        {testResult.provider && (
                                            <Badge
                                                variant="outline"
                                                className="border-emerald-500/30 bg-background/60 font-mono text-[10px] uppercase text-emerald-700 dark:text-emerald-300"
                                            >
                                                {testResult.provider}
                                            </Badge>
                                        )}
                                    </div>

                                    {testResult.answer && (
                                        <div className="rounded-2xl border border-primary/20 bg-primary/6 p-3.5">
                                            <div className="mb-1 flex items-center gap-1.5 text-[11px] font-semibold text-primary">
                                                <Sparkles className="size-3.5" />
                                                {t('test.answerLabel')}
                                            </div>
                                            <p className="text-xs leading-5 text-card-foreground">
                                                {testResult.answer}
                                            </p>
                                        </div>
                                    )}

                                    <ul className="space-y-2">
                                        {(testResult.results ?? []).slice(0, 5).map((item, index) => {
                                            const host = extractHost(item.url);
                                            return (
                                                <li
                                                    key={`${item.url ?? index}-${index}`}
                                                    className="surface-well surface-well-interactive rounded-2xl p-3"
                                                >
                                                    <div className="flex items-start gap-2.5">
                                                        <span className="mt-0.5 flex size-5 shrink-0 items-center justify-center rounded-md bg-primary/12 font-mono text-[10px] font-bold tabular-nums text-primary">
                                                            {String(index + 1).padStart(2, '0')}
                                                        </span>
                                                        <div className="min-w-0 flex-1 space-y-1">
                                                            <div className="flex items-start justify-between gap-2">
                                                                {item.url ? (
                                                                    <a
                                                                        href={item.url}
                                                                        target="_blank"
                                                                        rel="noreferrer"
                                                                        className="line-clamp-1 text-xs font-semibold text-card-foreground transition-colors hover:text-primary"
                                                                    >
                                                                        {item.title || item.url}
                                                                    </a>
                                                                ) : (
                                                                    <span className="line-clamp-1 text-xs font-semibold text-card-foreground">
                                                                        {item.title || t('test.untitled')}
                                                                    </span>
                                                                )}
                                                                {item.url && (
                                                                    <a
                                                                        href={item.url}
                                                                        target="_blank"
                                                                        rel="noreferrer"
                                                                        aria-label={item.title || item.url}
                                                                        className="shrink-0 text-muted-foreground transition-colors hover:text-primary"
                                                                    >
                                                                        <ExternalLink className="size-3.5" />
                                                                    </a>
                                                                )}
                                                            </div>
                                                            {item.content && (
                                                                <p className="line-clamp-2 text-[11px] leading-4.5 text-muted-foreground">
                                                                    {item.content}
                                                                </p>
                                                            )}
                                                            <div className="flex items-center gap-2 pt-0.5">
                                                                {host && (
                                                                    <span className="shrink-0 rounded-md bg-muted/75 px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground dark:bg-white/[0.06]">
                                                                        {host}
                                                                    </span>
                                                                )}
                                                                {item.url && (
                                                                    <span className="min-w-0 truncate font-mono text-[10px] text-muted-foreground/80">
                                                                        {item.url}
                                                                    </span>
                                                                )}
                                                            </div>
                                                        </div>
                                                    </div>
                                                </li>
                                            );
                                        })}
                                    </ul>
                                </div>
                            )}
                        </section>

                        {/* 卡片 4：快速调用示例 */}
                        <section className="card-rim-accent space-y-3.5 overflow-hidden rounded-3xl border border-border bg-card p-5 sm:p-6">
                            <div className="flex items-start gap-3">
                                <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-sky-500/12 text-sky-600 ring-1 ring-sky-500/20 dark:text-sky-300">
                                    <Terminal className="size-4.5" />
                                </span>
                                <div className="min-w-0">
                                    <h3 className="text-base font-semibold tracking-tight text-card-foreground">
                                        {t('sections.quickCall')}
                                    </h3>
                                    <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
                                        {t('sections.quickCallDesc')}
                                    </p>
                                </div>
                            </div>

                            <Tabs defaultValue="post" className="gap-3">
                                <TabsList className="h-auto w-fit rounded-xl p-1">
                                    <TabsTrigger value="post" className="px-3 py-1 font-mono text-xs">
                                        POST /v1/search
                                    </TabsTrigger>
                                    <TabsTrigger value="get" className="px-3 py-1 font-mono text-xs">
                                        GET /v1/search
                                    </TabsTrigger>
                                </TabsList>
                                <TabsContent value="post">
                                    <SearchCodeBlock
                                        title="Unified Search (JSON Body)"
                                        lang="bash"
                                        code={curlPostExample}
                                    />
                                </TabsContent>
                                <TabsContent value="get">
                                    <SearchCodeBlock
                                        title="Unified Search (Query String)"
                                        lang="bash"
                                        code={curlGetExample}
                                    />
                                </TabsContent>
                            </Tabs>
                        </section>
                    </div>
                </div>

                {/* 底部全宽：协议识别与格式转换矩阵 */}
                <SearchFormatsCard />
            </div>
        </div>
    );
}

function SearchFormatsCard() {
    const t = useTranslations('setting.searchApi.formats');
    const rows: {
        title: string;
        tokens: string[];
        body: string;
        icon: LucideIcon;
        iconClass: string;
        chipClass: string;
    }[] = [
        {
            title: t('chatTitle'),
            tokens: ['web_search_options', 'web_search', 'web_search_preview', 'google_search'],
            body: t('chatBody'),
            icon: Sparkles,
            iconClass: 'bg-emerald-500/12 text-emerald-600 ring-emerald-500/25 dark:text-emerald-300',
            chipClass: 'border-emerald-500/20 bg-emerald-500/8 text-emerald-700 dark:text-emerald-300',
        },
        {
            title: t('responsesTitle'),
            tokens: ['web_search*', 'function_call', 'web_search_call'],
            body: t('responsesBody'),
            icon: Braces,
            iconClass: 'bg-sky-500/12 text-sky-600 ring-sky-500/25 dark:text-sky-300',
            chipClass: 'border-sky-500/20 bg-sky-500/8 text-sky-700 dark:text-sky-300',
        },
        {
            title: t('anthropicTitle'),
            tokens: ['web_search_20250305', 'server_tool_use', 'web_search_tool_result'],
            body: t('anthropicBody'),
            icon: Globe,
            iconClass: 'bg-violet-500/12 text-violet-600 ring-violet-500/25 dark:text-violet-300',
            chipClass: 'border-violet-500/20 bg-violet-500/8 text-violet-700 dark:text-violet-300',
        },
        {
            title: t('weirdTitle'),
            tokens: ['web-search', 'WebSearch', 'search_web', '{google_search:{}}'],
            body: t('weirdBody'),
            icon: Repeat2,
            iconClass: 'bg-amber-500/12 text-amber-600 ring-amber-500/25 dark:text-amber-300',
            chipClass: 'border-amber-500/20 bg-amber-500/8 text-amber-700 dark:text-amber-300',
        },
        {
            title: t('endpointTitle'),
            tokens: ['query', 'q', 'input', 'messages', 'name+input', 'plain text'],
            body: t('endpointBody'),
            icon: Link2,
            iconClass: 'bg-cyan-500/12 text-cyan-600 ring-cyan-500/25 dark:text-cyan-300',
            chipClass: 'border-cyan-500/20 bg-cyan-500/8 text-cyan-700 dark:text-cyan-300',
        },
        {
            title: t('streamTitle'),
            tokens: ['Chat SSE', 'Anthropic SSE', 'Responses SSE', 'domains / days'],
            body: t('streamBody'),
            icon: ShieldCheck,
            iconClass: 'bg-teal-500/12 text-teal-600 ring-teal-500/25 dark:text-teal-300',
            chipClass: 'border-teal-500/20 bg-teal-500/8 text-teal-700 dark:text-teal-300',
        },
    ];

    return (
        <section className="card-rim-accent space-y-4 overflow-hidden rounded-3xl border border-border bg-card p-5 sm:p-6">
            <div className="flex items-start gap-3">
                <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-sky-500/12 text-sky-600 ring-1 ring-sky-500/20 dark:text-sky-300">
                    <Braces className="size-4.5" />
                </span>
                <div className="min-w-0">
                    <h3 className="text-base font-semibold tracking-tight text-card-foreground">{t('title')}</h3>
                    <p className="mt-0.5 text-xs leading-5 text-muted-foreground">{t('description')}</p>
                </div>
            </div>

            <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3">
                {rows.map((row) => {
                    const Icon = row.icon;
                    return (
                        <div
                            key={row.title}
                            className="surface-well surface-well-interactive flex flex-col gap-2.5 rounded-2xl p-4"
                        >
                            <div className="flex items-center gap-2.5 text-sm font-semibold text-card-foreground">
                                <span
                                    className={cn(
                                        'flex size-7 shrink-0 items-center justify-center rounded-lg ring-1',
                                        row.iconClass
                                    )}
                                >
                                    <Icon className="size-3.5" />
                                </span>
                                <span className="truncate">{row.title}</span>
                            </div>

                            <div className="flex flex-wrap gap-1.5">
                                {row.tokens.map((token) => (
                                    <span
                                        key={token}
                                        className={cn(
                                            'rounded-md border px-1.5 py-0.5 font-mono text-[10.5px] leading-4',
                                            row.chipClass
                                        )}
                                    >
                                        {token}
                                    </span>
                                ))}
                            </div>

                            <p className="text-xs leading-5 text-muted-foreground">{row.body}</p>
                        </div>
                    );
                })}
            </div>
        </section>
    );
}
