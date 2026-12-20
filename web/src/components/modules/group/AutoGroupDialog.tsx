import { useEffect, useMemo, useState } from 'react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { Search, WandSparkles, X } from 'lucide-react';
import {
    AutoGroupType,
    useGroupAutoGroupConfig,
    useRunGroupAutoGroup,
    useUpdateGroupAutoGroupConfig,
    type GroupAutoGroupConfigUpdateRequest,
    type GroupAutoGroupSource,
    type GroupAutoGroupSourceUpdateRequest,
} from '@/api/group';
import { Badge } from '@/components/ui/badge';
import { Button, buttonVariants } from '@/components/ui/button';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import {
    MorphingDialog,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogDescription,
    MorphingDialogTitle,
    MorphingDialogTrigger,
    useMorphingDialog,
} from '@/components/ui/morphing-dialog';
import { cn } from '@/lib/utils';

const AUTO_GROUP_MODES = [
    AutoGroupType.None,
    AutoGroupType.Fuzzy,
    AutoGroupType.Exact,
    AutoGroupType.Regex,
] as const;

function modeKey(value: number): 'none' | 'fuzzy' | 'exact' | 'regex' {
    switch (value) {
        case AutoGroupType.Fuzzy:
            return 'fuzzy';
        case AutoGroupType.Exact:
            return 'exact';
        case AutoGroupType.Regex:
            return 'regex';
        default:
            return 'none';
    }
}

function SourceRow({ source, mode, effectiveMode, globalOverride, onModeChange, disabled }: {
    source: GroupAutoGroupSource;
    mode: AutoGroupType;
    effectiveMode: AutoGroupType;
    globalOverride: boolean;
    onModeChange: (mode: AutoGroupType) => void;
    disabled?: boolean;
}) {
    const t = useTranslations('group.autoGroup');
    const tAg = useTranslations('autoGroup');
    const metaParts = [
        source.site_name,
        source.site_account_name,
        source.site_group_name,
        source.endpoint_type,
    ].filter((part): part is string => !!part && part.trim() !== '');
    const modelNames = source.models ?? [];

    return (
        <div className="flex flex-wrap items-center gap-2 border-b border-border/30 px-3 py-2.5 last:border-b-0">
            <div className="min-w-0 flex-1 space-y-1">
                <div className="flex flex-wrap items-center gap-1.5">
                    <span className="max-w-64 truncate text-xs font-medium text-foreground">
                        {source.channel_name}
                    </span>
                    {source.managed && (
                        <Badge variant="outline" className="border-primary/30 bg-primary/10 px-1.5 py-0 text-[10px] text-primary">
                            {t('managed')}
                        </Badge>
                    )}
                    {!source.enabled && (
                        <Badge variant="outline" className="border-border bg-muted/40 px-1.5 py-0 text-[10px] text-muted-foreground">
                            {t('sourceDisabled')}
                        </Badge>
                    )}
                    {source.managed && metaParts.length > 0 && (
                        <span className="min-w-0 truncate text-[10px] text-muted-foreground" title={metaParts.join(' / ')}>
                            {metaParts.join(' / ')}
                        </span>
                    )}
                </div>
                <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] text-muted-foreground">
                    <span title={modelNames.join('\n') || undefined}>
                        {t('modelsCount', { count: source.model_count })}
                    </span>
                    <span>{t('effectiveMode', { mode: tAg(`mode.${modeKey(effectiveMode)}`) })}</span>
                    {globalOverride && (
                        <span className="text-primary">{t('globalOverrideBadge')}</span>
                    )}
                    {source.endpoint_type && !source.managed && (
                        <span>{source.endpoint_type}</span>
                    )}
                </div>
            </div>

            <Select
                value={String(mode)}
                onValueChange={(value) => onModeChange(Number(value) as AutoGroupType)}
                disabled={disabled}
            >
                <SelectTrigger
                    size="sm"
                    className={cn('h-7 w-28 rounded-lg text-xs', globalOverride && 'opacity-70')}
                >
                    <SelectValue />
                </SelectTrigger>
                <SelectContent className="rounded-xl">
                    {AUTO_GROUP_MODES.map((option) => (
                        <SelectItem key={option} value={String(option)} className="rounded-lg text-xs">
                            {tAg(`mode.${modeKey(option)}`)}
                        </SelectItem>
                    ))}
                </SelectContent>
            </Select>
        </div>
    );
}

export function AutoGroupDialogContent() {
    const t = useTranslations('group.autoGroup');
    const tAg = useTranslations('autoGroup');
    const { setIsOpen } = useMorphingDialog();
    const { data: config, isLoading, isError, error, refetch } = useGroupAutoGroupConfig();
    const updateConfig = useUpdateGroupAutoGroupConfig();
    const runNow = useRunGroupAutoGroup();

    const [keyword, setKeyword] = useState('');
    const [modes, setModes] = useState<Record<number, AutoGroupType>>({});
    const [globalMode, setGlobalMode] = useState<AutoGroupType>(AutoGroupType.None);

    useEffect(() => {
        if (!config) return;
        const next: Record<number, AutoGroupType> = {};
        for (const source of config.sources ?? []) {
            next[source.channel_id] = source.auto_group;
        }
        setModes(next);
        setGlobalMode(config.projected_global_auto_group);
    }, [config]);

    const sources = config?.sources ?? [];
    const normalizedKeyword = keyword.trim().toLowerCase();

    const filteredSources = useMemo(() => {
        if (!normalizedKeyword) return sources;
        return sources.filter((source) => [
            source.channel_name,
            source.site_name,
            source.site_account_name,
            source.site_group_name,
            source.site_group_key,
            source.endpoint_type,
            ...(source.models ?? []),
        ].filter(Boolean).join('\n').toLowerCase().includes(normalizedKeyword));
    }, [sources, normalizedKeyword]);

    const dirtyItems = useMemo<GroupAutoGroupSourceUpdateRequest[]>(() => {
        if (!config) return [];
        const items: GroupAutoGroupSourceUpdateRequest[] = [];
        for (const source of config.sources ?? []) {
            const next = modes[source.channel_id] ?? source.auto_group;
            if (next !== source.auto_group) {
                items.push({ channel_id: source.channel_id, auto_group: next });
            }
        }
        return items;
    }, [config, modes]);

    const globalDirty = !!config && globalMode !== config.projected_global_auto_group;
    const shouldRunAfterSave = useMemo(() => {
        if (!config) return false;
        if (globalDirty && globalMode !== AutoGroupType.None) return true;
        return dirtyItems.some((item) => item.auto_group !== undefined && item.auto_group !== AutoGroupType.None);
    }, [config, dirtyItems, globalDirty, globalMode]);
    const hasChanges = globalDirty || dirtyItems.length > 0;

    const configuredCount = useMemo(
        () => sources.filter((source) => (modes[source.channel_id] ?? source.auto_group) !== AutoGroupType.None).length,
        [sources, modes],
    );

    const handleSave = () => {
        if (!config || !hasChanges) return;
        const payload: GroupAutoGroupConfigUpdateRequest = { run_now: shouldRunAfterSave };
        if (globalDirty) payload.projected_global_auto_group = globalMode;
        if (dirtyItems.length > 0) payload.items = dirtyItems;
        updateConfig.mutate(payload, {
            onSuccess: () => {
                toast.success(shouldRunAfterSave ? t('toast.savedAndRun') : t('toast.saved'));
                setIsOpen(false);
            },
            onError: (err) => toast.error(t('toast.saveFailed'), { description: err.message }),
        });
    };

    const handleRunNow = () => {
        runNow.mutate({}, {
            onSuccess: () => toast.success(t('toast.ran')),
            onError: (err) => toast.error(t('toast.runFailed'), { description: err.message }),
        });
    };

    const isPending = updateConfig.isPending || runNow.isPending;

    return (
        <>
            <header className="flex shrink-0 items-start justify-between gap-3 pb-3">
                <div className="min-w-0">
                    <MorphingDialogTitle className="flex items-center gap-2 text-xl font-bold text-card-foreground">
                        <WandSparkles className="size-5 shrink-0 text-primary" />
                        <span className="truncate">{t('title')}</span>
                    </MorphingDialogTitle>
                    <p className="mt-1 text-xs text-muted-foreground">{t('description')}</p>
                </div>
                <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    className="rounded-lg"
                    onClick={() => setIsOpen(false)}
                    aria-label={t('close')}
                >
                    <X className="size-4" />
                </Button>
            </header>

            <MorphingDialogDescription className="flex min-h-0 flex-1 flex-col overflow-hidden">
                {isError ? (
                    <div className="flex flex-col items-start gap-3 rounded-2xl border border-destructive/30 bg-destructive/10 p-4 text-sm text-destructive">
                        <span>{t('loadFailed', { message: error instanceof Error ? error.message : String(error) })}</span>
                        <Button type="button" variant="secondary" size="sm" className="rounded-xl" onClick={() => void refetch()}>
                            {t('retry')}
                        </Button>
                    </div>
                ) : (
                    <>
                        <div className="mb-3 shrink-0 rounded-xl border border-border/50 bg-muted/30 px-3 py-2.5">
                            <div className="flex flex-wrap items-center justify-between gap-3">
                                <div className="min-w-0 flex-1">
                                    <div className="text-sm font-medium text-foreground">{t('global.title')}</div>
                                    <p className="mt-0.5 text-[11px] text-muted-foreground">{t('global.description')}</p>
                                </div>
                                <Select
                                    value={String(globalMode)}
                                    onValueChange={(value) => setGlobalMode(Number(value) as AutoGroupType)}
                                    disabled={isLoading || isPending}
                                >
                                    <SelectTrigger size="sm" className="w-36 rounded-xl bg-background text-xs">
                                        <SelectValue />
                                    </SelectTrigger>
                                    <SelectContent className="rounded-xl">
                                        {AUTO_GROUP_MODES.map((option) => (
                                            <SelectItem key={option} value={String(option)} className="rounded-lg text-xs">
                                                {tAg(`mode.${modeKey(option)}`)}
                                            </SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                            </div>
                        </div>

                        <section className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-xl border border-border/50 bg-muted/30">
                            <div className="flex min-h-10 shrink-0 flex-wrap items-center gap-2 border-b border-border/30 bg-muted/50 px-3 py-1.5">
                                <span className="truncate text-sm font-medium text-foreground">
                                    {t('channels.title')}
                                </span>
                                <Badge variant="secondary" className="h-5 px-1.5 text-[10px]">
                                    {t('channels.count', { count: sources.length })}
                                </Badge>
                                {configuredCount > 0 && (
                                    <Badge variant="outline" className="h-5 border-primary/30 bg-primary/10 px-1.5 text-[10px] text-primary">
                                        {t('channels.configured', { count: configuredCount })}
                                    </Badge>
                                )}
                                <div className="relative ml-auto w-40 sm:w-48">
                                    <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                                    <input
                                        value={keyword}
                                        onChange={(event) => setKeyword(event.target.value)}
                                        placeholder={t('searchPlaceholder')}
                                        className="h-7 w-full rounded-lg border border-border/60 bg-background/70 pl-7 pr-2 text-xs outline-none focus-visible:ring-1 focus-visible:ring-ring"
                                    />
                                </div>
                            </div>
                            <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
                                {isLoading ? (
                                    <div className="p-6 text-center text-sm text-muted-foreground">{t('loading')}</div>
                                ) : sources.length === 0 ? (
                                    <div className="p-6 text-center text-sm text-muted-foreground">{t('empty')}</div>
                                ) : filteredSources.length === 0 ? (
                                    <div className="p-6 text-center text-sm text-muted-foreground">{t('noResults')}</div>
                                ) : filteredSources.map((source) => {
                                    const mode = modes[source.channel_id] ?? source.auto_group;
                                    const overridden = source.managed && globalMode !== AutoGroupType.None;
                                    const effectiveMode = overridden ? globalMode : mode;
                                    return (
                                        <SourceRow
                                            key={source.channel_id}
                                            source={source}
                                            mode={mode}
                                            effectiveMode={effectiveMode}
                                            globalOverride={overridden}
                                            disabled={isPending}
                                            onModeChange={(next) => setModes((current) => ({
                                                ...current,
                                                [source.channel_id]: next,
                                            }))}
                                        />
                                    );
                                })}
                            </div>
                        </section>
                    </>
                )}

                <div className="mt-4 flex shrink-0 flex-col gap-2 sm:flex-row">
                    <Button
                        type="button"
                        variant="secondary"
                        className="h-10 flex-1 rounded-xl"
                        onClick={() => setIsOpen(false)}
                        disabled={isPending}
                    >
                        {t('buttons.cancel')}
                    </Button>
                    <Button
                        type="button"
                        variant="outline"
                        className="h-10 flex-1 rounded-xl"
                        onClick={handleRunNow}
                        disabled={isPending || isLoading || isError}
                    >
                        {runNow.isPending ? t('buttons.running') : t('buttons.runNow')}
                    </Button>
                    <Button
                        type="button"
                        className="h-10 flex-1 rounded-xl"
                        onClick={handleSave}
                        disabled={isPending || isLoading || isError || !hasChanges}
                    >
                        {updateConfig.isPending ? t('buttons.saving') : t('buttons.save')}
                    </Button>
                </div>
            </MorphingDialogDescription>
        </>
    );
}

// AutoGroupDialog 是分组页顶栏的自动分组配置入口：全局覆盖模式、各渠道模式与手动执行。
export function AutoGroupDialog({ className }: { className?: string }) {
    const t = useTranslations('group.autoGroup');
    return (
        <MorphingDialog>
            <MorphingDialogTrigger
                className={buttonVariants({
                    variant: 'ghost',
                    size: 'icon',
                    className: cn(
                        'rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground',
                        className,
                    ),
                })}
            >
                <span title={t('trigger')} className="flex items-center justify-center">
                    <WandSparkles className="size-4 transition-colors duration-300" />
                </span>
            </MorphingDialogTrigger>
            <MorphingDialogContainer>
                <MorphingDialogContent
                    dismissOnClickOutside={false}
                    className="relative flex h-[min(42rem,calc(100vh-2rem))] w-screen max-w-full flex-col overflow-hidden rounded-3xl bg-card px-6 py-4 text-card-foreground md:max-w-2xl"
                >
                    <AutoGroupDialogContent />
                </MorphingDialogContent>
            </MorphingDialogContainer>
        </MorphingDialog>
    );
}

export default AutoGroupDialog;
