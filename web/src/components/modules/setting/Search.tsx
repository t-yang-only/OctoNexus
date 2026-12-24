import { useEffect, useRef, useState } from 'react';
import { useTranslations } from 'use-intl';
import { KeyRound, Link2, ListOrdered, Repeat2, Search as SearchIcon, ShieldCheck } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { SettingKey, useSetSetting, useSettingList } from '@/api/setting';
import { cn } from '@/lib/utils';

const DEFAULT_BASE_URL = 'https://api.tavily.com/search';

type SavedSearchSettings = {
    enabled: string;
    forceReplace: string;
    keys: string;
    baseUrl: string;
    maxResults: string;
    maxRounds: string;
};

// SettingSearch 配置统一联网搜索 API：启用开关、强制替换模型原生搜索、Tavily Key 池与路由参数。
export function SettingSearch() {
    const t = useTranslations('setting.searchApi');
    const { data: settings } = useSettingList();
    const setSetting = useSetSetting();

    const [enabled, setEnabled] = useState(true);
    const [forceReplace, setForceReplace] = useState(true);
    const [apiKeys, setApiKeys] = useState('');
    const [baseUrl, setBaseUrl] = useState(DEFAULT_BASE_URL);
    const [maxResults, setMaxResults] = useState('5');
    const [maxRounds, setMaxRounds] = useState('6');

    const savedRef = useRef<SavedSearchSettings>({
        enabled: 'true',
        forceReplace: 'true',
        keys: '',
        baseUrl: DEFAULT_BASE_URL,
        maxResults: '5',
        maxRounds: '6',
    });

    useEffect(() => {
        if (!settings) return;
        const valueOf = (key: string) => settings.find((item) => item.key === key)?.value;
        const next: SavedSearchSettings = {
            enabled: valueOf(SettingKey.SearchAPIEnabled) ?? 'true',
            forceReplace: valueOf(SettingKey.SearchAPIFORCEReplace) ?? 'true',
            keys: valueOf(SettingKey.SearchAPIKeys) ?? '',
            baseUrl: valueOf(SettingKey.SearchAPIBaseURL) ?? DEFAULT_BASE_URL,
            maxResults: valueOf(SettingKey.SearchAPIMaxResults) ?? '5',
            maxRounds: valueOf(SettingKey.SearchAPIMaxRounds) ?? '6',
        };
        savedRef.current = next;
        setEnabled(next.enabled === 'true');
        setForceReplace(next.forceReplace === 'true');
        setApiKeys(next.keys);
        setBaseUrl(next.baseUrl);
        setMaxResults(next.maxResults);
        setMaxRounds(next.maxRounds);
    }, [settings]);

    const showError = (cause: unknown) => {
        toast.error(t('saveFailed'), {
            description: cause instanceof Error ? cause.message : undefined,
        });
    };

    const saveSetting = (key: string, value: string, onSaved?: () => void, onFailed?: () => void) => {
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
            }
        );
    };

    const handleToggle = (
        key: string,
        next: boolean,
        setter: (value: boolean) => void,
        updateSaved: (value: string) => void
    ) => {
        const previous = !next;
        setter(next);
        const value = next ? 'true' : 'false';
        saveSetting(
            key,
            value,
            () => updateSaved(value),
            () => setter(previous)
        );
    };

    const handleSaveKeys = () => {
        const normalized = apiKeys.trim();
        if (normalized === savedRef.current.keys.trim()) return;
        saveSetting(SettingKey.SearchAPIKeys, normalized, () => {
            savedRef.current.keys = normalized;
            setApiKeys(normalized);
        });
    };

    const handleSaveBaseUrl = () => {
        const normalized = baseUrl.trim();
        if (normalized === savedRef.current.baseUrl.trim()) return;
        if (!/^https?:\/\//i.test(normalized)) {
            toast.error(t('baseUrl.invalid'));
            setBaseUrl(savedRef.current.baseUrl);
            return;
        }
        saveSetting(
            SettingKey.SearchAPIBaseURL,
            normalized,
            () => {
                savedRef.current.baseUrl = normalized;
                setBaseUrl(normalized);
            },
            () => setBaseUrl(savedRef.current.baseUrl)
        );
    };

    const handleSaveNumber = (
        key: string,
        value: string,
        savedValue: string,
        min: number,
        max: number,
        setter: (value: string) => void,
        updateSaved: (value: string) => void
    ) => {
        const normalized = value.trim();
        if (normalized === savedValue) return;
        const parsed = Number(normalized);
        if (!/^\d+$/.test(normalized) || !Number.isInteger(parsed) || parsed < min || parsed > max) {
            toast.error(t('numberInvalid', { min, max }));
            setter(savedValue);
            return;
        }
        saveSetting(
            key,
            normalized,
            () => {
                updateSaved(normalized);
                setter(normalized);
            },
            () => setter(savedValue)
        );
    };

    const keysSaving = setSetting.isPending;
    const keysChanged = apiKeys.trim() !== savedRef.current.keys.trim();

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
                    onCheckedChange={(checked) =>
                        handleToggle(
                            SettingKey.SearchAPIEnabled,
                            checked,
                            setEnabled,
                            (value) => {
                                savedRef.current.enabled = value;
                            }
                        )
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
                    onCheckedChange={(checked) =>
                        handleToggle(
                            SettingKey.SearchAPIFORCEReplace,
                            checked,
                            setForceReplace,
                            (value) => {
                                savedRef.current.forceReplace = value;
                            }
                        )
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
                        disabled={!keysChanged || keysSaving}
                    >
                        {keysSaving ? t('saving') : t('save')}
                    </Button>
                </div>
                <textarea
                    value={apiKeys}
                    onChange={(event) => setApiKeys(event.target.value)}
                    placeholder={t('keys.placeholder')}
                    rows={3}
                    spellCheck={false}
                    className={cn(
                        'w-full resize-y rounded-xl border border-input bg-background/60 px-3 py-2 font-mono text-xs leading-5 shadow-2xs outline-none transition-[color,border-color,box-shadow,background-color] duration-200 placeholder:text-muted-foreground/75 hover:border-foreground/20 focus-visible:border-ring focus-visible:bg-background/90 focus-visible:ring-[3px] focus-visible:ring-ring/30 dark:bg-white/[0.04] dark:focus-visible:bg-white/[0.06]'
                    )}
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
                    onChange={(event) => setBaseUrl(event.target.value)}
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
                        onChange={(event) => setMaxResults(event.target.value)}
                        onBlur={() =>
                            handleSaveNumber(
                                SettingKey.SearchAPIMaxResults,
                                maxResults,
                                savedRef.current.maxResults,
                                1,
                                20,
                                setMaxResults,
                                (value) => {
                                    savedRef.current.maxResults = value;
                                }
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
                        onChange={(event) => setMaxRounds(event.target.value)}
                        onBlur={() =>
                            handleSaveNumber(
                                SettingKey.SearchAPIMaxRounds,
                                maxRounds,
                                savedRef.current.maxRounds,
                                1,
                                12,
                                setMaxRounds,
                                (value) => {
                                    savedRef.current.maxRounds = value;
                                }
                            )
                        }
                        className="rounded-xl"
                    />
                    <p className="text-[11px] leading-4 text-muted-foreground">{t('maxRounds.hint')}</p>
                </div>
            </div>

            <div className="rounded-2xl border border-border/60 bg-muted/20 px-3 py-2 text-xs leading-5 text-muted-foreground">
                <span className="font-medium text-card-foreground">{t('endpoint.label')}</span>
                <span className="ml-2 font-mono">POST /v1/search · GET /v1/search?q=...</span>
            </div>
        </div>
    );
}
