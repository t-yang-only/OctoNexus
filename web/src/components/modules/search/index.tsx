import { useState } from 'react';
import { useTranslations } from 'use-intl';
import {
    Braces,
    CheckCircle2,
    Globe,
    KeyRound,
    Link2,
    ListOrdered,
    Loader2,
    PlugZap,
    Repeat2,
    Search as SearchIcon,
    ShieldCheck,
    Sparkles,
    type LucideIcon,
} from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { SettingKey, useSearchTest, useSetSetting, useSettingList, type SearchTestResult } from '@/api/setting';
import { cn } from '@/lib/utils';

const DEFAULT_BASE_URL = 'https://api.tavily.com/search';
const DEFAULT_TOOL_ALIASES = 'web_search,web-search,websearch,web_search_preview,web_search_preview_2025_03_11,web_search_20250305,web_search_20260209,web_search_2025_08_26,web_search_tool,search_web,web_search_api,google_search,google_search_retrieval,googleSearch,internet_search,online_search,browse_web,web_browse,browser_search';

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
    'w-full resize-y rounded-xl border border-input bg-background/60 px-3 py-2 font-mono text-xs leading-5 shadow-2xs outline-none transition-[color,border-color,box-shadow,background-color] duration-200 placeholder:text-muted-foreground/75 hover:border-foreground/20 focus-visible:border-ring focus-visible:bg-background/90 focus-visible:ring-[3px] focus-visible:ring-ring/30 dark:bg-white/[0.04] dark:focus-visible:bg-white/[0.06]'
);

// SearchPage 是统一联网搜索页面：配置 Tavily 路由，并展示支持的原生搜索调用格式与转换。
export function SearchPage() {
    return (
        <div className="h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-4">
            <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-2">
                <SearchSettingsCard />
                <SearchFormatsCard />
            </div>
        </div>
    );
}

function SearchSettingsCard() {
    const t = useTranslations('setting.searchApi');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();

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
    const [testQuery, setTestQuery] = useState('');
    const [testResult, setTestResult] = useState<SearchTestResult | null>(null);
    const [testError, setTestError] = useState<string | null>(null);
    const searchTest = useSearchTest();

    const enabled = (draft.enabled ?? server.enabled) === 'true';
    const forceReplace = (draft.forceReplace ?? server.forceReplace) === 'true';
    const apiKeys = draft.keys ?? server.keys;
    const baseUrl = draft.baseUrl ?? server.baseUrl;
    const maxResults = draft.maxResults ?? server.maxResults;
    const maxRounds = draft.maxRounds ?? server.maxRounds;
    const aliases = draft.aliases ?? server.aliases;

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

    const handleSaveBaseUrl = () => {
        const normalized = baseUrl.trim();
        if (normalized === server.baseUrl.trim()) return;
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
        if (normalized === server[field].trim()) return;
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

    const savingKey = (key: string) => savingField === key;
    const keysChanged = apiKeys.trim() !== server.keys.trim();
    const aliasesChanged = aliases.trim() !== server.aliases.trim();
    const baseUrlSaving = savingKey(SettingKey.SearchAPIBaseURL);

    const handleTestSearch = () => {
        const query = testQuery.trim();
        setTestError(null);
        setTestResult(null);
        searchTest.mutate(query, {
            onSuccess: (result) => {
                setTestResult(result);
                const count = result.results?.length ?? 0;
                toast.success(t('test.success', { count }));
            },
            onError: (cause) => {
                const message = cause instanceof Error ? cause.message : String(cause);
                setTestError(message);
                toast.error(t('test.failed'), { description: message });
            },
        });
    };

    return (
        <div className="space-y-5 rounded-3xl border border-border bg-card p-6">
            <div className="space-y-1">
                <h2 className="flex items-center gap-2.5 text-lg font-bold tracking-tight text-card-foreground">
                    <span className="flex size-8 items-center justify-center rounded-xl bg-emerald-500/12 text-emerald-500 ring-1 ring-emerald-500/20 dark:text-emerald-400">
                        <SearchIcon className="size-4" />
                    </span>
                    {t('title')}
                </h2>
                <p className="text-xs leading-5 text-muted-foreground">{t('description')}</p>
            </div>

            {/* 启用统一搜索 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-start gap-3">
                    <ShieldCheck className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
                    <div className="space-y-0.5">
                        <div className="text-sm font-medium">{t('enabled.label')}</div>
                        <div className="text-xs leading-4 text-muted-foreground">{t('enabled.hint')}</div>
                    </div>
                </div>
                <Switch
                    checked={enabled}
                    disabled={savingKey(SettingKey.SearchAPIEnabled)}
                    onCheckedChange={(checked) =>
                        handleToggle(SettingKey.SearchAPIEnabled, 'enabled', checked)
                    }
                />
            </div>

            {/* 强制替换模型原生搜索 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-start gap-3">
                    <Repeat2 className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
                    <div className="space-y-0.5">
                        <div className="text-sm font-medium">{t('forceReplace.label')}</div>
                        <div className="text-xs leading-4 text-muted-foreground">{t('forceReplace.hint')}</div>
                    </div>
                </div>
                <Switch
                    checked={forceReplace}
                    disabled={savingKey(SettingKey.SearchAPIFORCEReplace)}
                    onCheckedChange={(checked) =>
                        handleToggle(SettingKey.SearchAPIFORCEReplace, 'forceReplace', checked)
                    }
                />
            </div>

            {/* API Key 池 */}
            <div className="space-y-2">
                <div className="flex items-center justify-between gap-3">
                    <div className="flex items-center gap-3">
                        <KeyRound className="size-5 shrink-0 text-muted-foreground" />
                        <span className="text-sm font-medium">{t('keys.label')}</span>
                    </div>
                    <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        className="rounded-xl"
                        onClick={handleSaveKeys}
                        disabled={!keysChanged || savingKey(SettingKey.SearchAPIKeys)}
                    >
                        {savingKey(SettingKey.SearchAPIKeys) ? t('saving') : t('save')}
                    </Button>
                </div>
                <textarea
                    value={apiKeys}
                    onChange={(event) => setDraftField('keys', event.target.value)}
                    placeholder={t('keys.placeholder')}
                    rows={3}
                    spellCheck={false}
                    className={textareaClass}
                />
                <p className="text-xs leading-4 text-muted-foreground">{t('keys.hint')}</p>
            </div>

            {/* 搜索端点 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex min-w-0 items-center gap-3">
                    <Link2 className="size-5 shrink-0 text-muted-foreground" />
                    <div className="min-w-0">
                        <div className="text-sm font-medium">{t('baseUrl.label')}</div>
                        <div className="text-xs text-muted-foreground">{t('baseUrl.hint')}</div>
                    </div>
                </div>
                <Input
                    value={baseUrl}
                    onChange={(event) => setDraftField('baseUrl', event.target.value)}
                    disabled={baseUrlSaving}
                    onBlur={handleSaveBaseUrl}
                    onKeyDown={(event) => {
                        if (event.key === 'Enter') {
                            event.preventDefault();
                            event.currentTarget.blur();
                        }
                    }}
                    placeholder={DEFAULT_BASE_URL}
                    className="w-52 rounded-xl"
                />
            </div>

            {/* 结果数与轮次上限 */}
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div className="space-y-1.5 rounded-2xl border border-border/60 bg-muted/15 p-3">
                    <div className="flex items-center gap-2 text-sm font-medium">
                        <ListOrdered className="size-4 text-muted-foreground" />
                        {t('maxResults.label')}
                    </div>
                    <Input
                        type="number"
                        min={1}
                        max={20}
                        step={1}
                        value={maxResults}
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
                        className="rounded-xl"
                    />
                    <p className="text-[11px] leading-4 text-muted-foreground">{t('maxResults.hint')}</p>
                </div>
                <div className="space-y-1.5 rounded-2xl border border-border/60 bg-muted/15 p-3">
                    <div className="flex items-center gap-2 text-sm font-medium">
                        <Repeat2 className="size-4 text-muted-foreground" />
                        {t('maxRounds.label')}
                    </div>
                    <Input
                        type="number"
                        min={1}
                        max={12}
                        step={1}
                        value={maxRounds}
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
                        className="rounded-xl"
                    />
                    <p className="text-[11px] leading-4 text-muted-foreground">{t('maxRounds.hint')}</p>
                </div>
            </div>

            {/* 额外搜索工具名别名 */}
            <div className="space-y-2">
                <div className="flex items-center justify-between gap-3">
                    <div className="flex items-center gap-3">
                        <Braces className="size-5 shrink-0 text-muted-foreground" />
                        <div>
                            <div className="text-sm font-medium">{t('aliases.label')}</div>
                            <div className="text-xs text-muted-foreground">{t('aliases.hint')}</div>
                        </div>
                    </div>
                    <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        className="rounded-xl"
                        onClick={handleSaveAliases}
                        disabled={!aliasesChanged || savingKey(SettingKey.SearchAPIToolAliases)}
                    >
                        {savingKey(SettingKey.SearchAPIToolAliases) ? t('saving') : t('save')}
                    </Button>
                </div>
                <textarea
                    value={aliases}
                    onChange={(event) => setDraftField('aliases', event.target.value)}
                    placeholder={DEFAULT_TOOL_ALIASES}
                    rows={2}
                    spellCheck={false}
                    className={textareaClass}
                />
            </div>

            {/* 连接测试 */}
            <div className="space-y-2 rounded-2xl border border-border/60 bg-muted/15 p-3">
                <div className="flex items-center gap-2 text-sm font-medium">
                    <PlugZap className="size-4 text-muted-foreground" />
                    {t('test.title')}
                </div>
                <div className="flex flex-wrap items-center gap-2">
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
                        className="min-w-40 flex-1 rounded-xl"
                    />
                    <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        className="h-9 rounded-xl"
                        onClick={handleTestSearch}
                        disabled={searchTest.isPending}
                    >
                        {searchTest.isPending ? (
                            <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                            <SearchIcon className="size-3.5" />
                        )}
                        {searchTest.isPending ? t('test.testing') : t('test.run')}
                    </Button>
                </div>
                <p className="text-xs leading-4 text-muted-foreground">{t('test.hint')}</p>
                {testError && (
                    <p className="break-words rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-xs text-destructive">
                        {testError}
                    </p>
                )}
                {testResult && (
                    <div className="space-y-1.5">
                        <div className="flex items-center gap-1.5 text-xs font-medium text-emerald-600 dark:text-emerald-400">
                            <CheckCircle2 className="size-3.5" />
                            {t('test.resultCount', { count: testResult.results?.length ?? 0 })}
                        </div>
                        <ul className="space-y-1">
                            {(testResult.results ?? []).slice(0, 5).map((item, index) => (
                                <li key={`${item.url ?? index}-${index}`} className="rounded-lg bg-background/60 px-2 py-1.5 text-xs">
                                    <div className="truncate font-medium text-card-foreground">
                                        {item.title || item.url || t('test.untitled')}
                                    </div>
                                    {item.url && (
                                        <a
                                            href={item.url}
                                            target="_blank"
                                            rel="noreferrer"
                                            className="block truncate font-mono text-[11px] text-primary hover:underline"
                                        >
                                            {item.url}
                                        </a>
                                    )}
                                </li>
                            ))}
                        </ul>
                    </div>
                )}
            </div>

            <div className="rounded-2xl border border-border/60 bg-muted/20 px-3 py-2 text-xs leading-5 text-muted-foreground">
                <span className="font-medium text-card-foreground">{t('endpoint.label')}</span>
                <span className="ml-2 font-mono">POST /v1/search · GET /v1/search?q=...</span>
            </div>
        </div>
    );
}

function SearchFormatsCard() {
    const t = useTranslations('setting.searchApi.formats');
    const rows: { title: string; code: string; body: string; icon: LucideIcon }[] = [
        {
            title: t('chatTitle'),
            code: 'web_search_options / tools[type=web_search|web_search_preview|google_search]',
            body: t('chatBody'),
            icon: Sparkles,
        },
        {
            title: t('responsesTitle'),
            code: 'tools[type=web_search*] · function_call · web_search_call',
            body: t('responsesBody'),
            icon: Braces,
        },
        {
            title: t('anthropicTitle'),
            code: 'web_search_20250305 · server_tool_use · web_search_tool_result',
            body: t('anthropicBody'),
            icon: Globe,
        },
        {
            title: t('weirdTitle'),
            code: 'web-search / WebSearch / search_web / google_search / {google_search:{}}',
            body: t('weirdBody'),
            icon: Repeat2,
        },
        {
            title: t('endpointTitle'),
            code: 'query · q · input · messages · name+input · plain string',
            body: t('endpointBody'),
            icon: Link2,
        },
        {
            title: t('streamTitle'),
            code: 'Chat SSE · Anthropic SSE · Responses SSE',
            body: t('streamBody'),
            icon: ShieldCheck,
        },
    ];

    return (
        <div className="space-y-5 rounded-3xl border border-border bg-card p-6">
            <div className="space-y-1">
                <h2 className="flex items-center gap-2.5 text-lg font-bold tracking-tight text-card-foreground">
                    <span className="flex size-8 items-center justify-center rounded-xl bg-sky-500/12 text-sky-500 ring-1 ring-sky-500/20 dark:text-sky-400">
                        <Braces className="size-4" />
                    </span>
                    {t('title')}
                </h2>
                <p className="text-xs leading-5 text-muted-foreground">{t('description')}</p>
            </div>
            <div className="space-y-3">
                {rows.map((row) => {
                    const Icon = row.icon;
                    return (
                        <div key={row.title} className="rounded-2xl border border-border/60 bg-muted/15 p-3">
                            <div className="flex items-center gap-2 text-sm font-medium">
                                <Icon className="size-4 shrink-0 text-muted-foreground" />
                                {row.title}
                            </div>
                            <div className="mt-2 break-all rounded-lg bg-background/60 px-2 py-1 font-mono text-[11px] leading-4 text-muted-foreground">
                                {row.code}
                            </div>
                            <p className="mt-2 text-xs leading-5 text-muted-foreground">{row.body}</p>
                        </div>
                    );
                })}
            </div>
        </div>
    );
}
