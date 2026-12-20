import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { Edit3, KeyRound, Plus, RefreshCw, RotateCcw, Settings2, Trash2, X } from 'lucide-react';
import { AutoGroupType } from '@/api/group';
import {
    useAddSiteManualModels,
    useCreateSiteChannelKey,
    useDeleteSiteManualModel,
    useResetSiteChannelModelRoutes,
    useSiteChannelList,
    useUpdateSiteChannelModelDisabled,
    useUpdateSiteChannelModelRoutes,
    useUpdateSiteGroupProjection,
    useUpdateSiteProjectedChannelSettings,
    useUpdateSiteSourceKeys,
    type SiteChannelAccount,
    type SiteChannelCard,
    type SiteChannelGroup,
    type SiteChannelModel,
    type SiteGroupModelSyncStatus,
    type SiteModelRouteSource,
    type SiteModelRouteType,
    type SiteProjectedChannelSettings,
    type SiteSourceKey,
    type SiteSourceKeyUpdateItem,
} from '@/api/site-channel';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { cn } from '@/lib/utils';

const PROJECTABLE_ROUTE_TYPES = new Set<SiteModelRouteType>(['openai_chat', 'openai_response', 'anthropic']);
const ROUTE_TYPES: SiteModelRouteType[] = [
    'openai_chat',
    'openai_response',
    'anthropic',
    'gemini',
    'volcengine',
    'openai_embedding',
];
const ALL_ROUTE_TYPES: SiteModelRouteType[] = [...ROUTE_TYPES, 'unknown'];
const AUTO_GROUP_OPTIONS = [
    AutoGroupType.None,
    AutoGroupType.Fuzzy,
    AutoGroupType.Exact,
    AutoGroupType.Regex,
] as const;

const TONE = {
    emerald: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300',
    amber: 'border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-300',
    red: 'border-destructive/30 bg-destructive/10 text-destructive',
    blue: 'border-sky-500/30 bg-sky-500/10 text-sky-700 dark:text-sky-300',
    primary: 'border-primary/30 bg-primary/10 text-primary',
    muted: 'border-border bg-muted/40 text-muted-foreground',
} as const;

type Tone = keyof typeof TONE;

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

function normalizeAutoGroup(value: number): AutoGroupType {
    if (value === AutoGroupType.Fuzzy || value === AutoGroupType.Exact || value === AutoGroupType.Regex) {
        return value;
    }
    return AutoGroupType.None;
}

function routeTone(routeType: SiteModelRouteType): Tone {
    switch (routeType) {
        case 'openai_response':
            return 'blue';
        case 'anthropic':
            return 'amber';
        case 'gemini':
            return 'emerald';
        case 'volcengine':
            return 'blue';
        case 'openai_embedding':
            return 'primary';
        case 'unknown':
            return 'red';
        default:
            return 'primary';
    }
}

function syncTone(status: SiteGroupModelSyncStatus): Tone {
    switch (status) {
        case 'synced':
            return 'emerald';
        case 'failed':
            return 'red';
        case 'stale':
        case 'unresolved':
            return 'amber';
        case 'empty':
        case 'missing_key':
        case 'removed':
            return 'amber';
        default:
            return 'muted';
    }
}

function sourceTone(source: SiteModelRouteSource): Tone {
    switch (source) {
        case 'manual_override':
            return 'primary';
        case 'runtime_learned':
            return 'blue';
        case 'default_assigned':
            return 'amber';
        default:
            return 'muted';
    }
}

function maskSecret(value: string): string {
    const trimmed = (value ?? '').trim();
    if (!trimmed) return '';
    if (trimmed.length <= 8) return trimmed;
    return `${trimmed.slice(0, 4)}...${trimmed.slice(-4)}`;
}

function formatTime(ms?: number | null): string {
    if (!ms || !Number.isFinite(ms)) return '';
    try {
        return new Date(ms).toLocaleString();
    } catch {
        return '';
    }
}

function BadgeTone({ tone, children, title, className }: {
    tone: Tone;
    children: ReactNode;
    title?: string;
    className?: string;
}) {
    return (
        <Badge
            variant="outline"
            title={title}
            className={cn('text-[10px] font-medium', TONE[tone], className)}
        >
            {children}
        </Badge>
    );
}

// Modal 是站点渠道操作使用的小型受控弹窗，不依赖额外组件库。
function Modal({ title, onClose, children, footer, wide }: {
    title: ReactNode;
    onClose: () => void;
    children: ReactNode;
    footer?: ReactNode;
    wide?: boolean;
}) {
    const tc = useTranslations('common');
    useEffect(() => {
        const handleKey = (event: KeyboardEvent) => {
            if (event.key === 'Escape') onClose();
        };
        window.addEventListener('keydown', handleKey);
        return () => window.removeEventListener('keydown', handleKey);
    }, [onClose]);

    return createPortal(
        <div className="fixed inset-0 z-50 flex items-center justify-center p-3">
            <div className="absolute inset-0 bg-black/40 backdrop-blur-xs" onClick={onClose} />
            <div
                role="dialog"
                aria-modal="true"
                className={cn(
                    'relative z-10 flex max-h-[calc(100dvh-2rem)] w-full flex-col overflow-hidden rounded-3xl border border-border bg-card text-card-foreground shadow-2xl',
                    wide ? 'max-w-2xl' : 'max-w-lg',
                )}
            >
                <header className="flex shrink-0 items-center justify-between gap-3 border-b border-border/60 px-5 py-3.5">
                    <h3 className="min-w-0 truncate text-base font-semibold">{title}</h3>
                    <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        className="rounded-lg"
                        onClick={onClose}
                        aria-label={tc('close')}
                    >
                        <X className="size-4" />
                    </Button>
                </header>
                <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">{children}</div>
                {footer && (
                    <footer className="flex shrink-0 flex-wrap justify-end gap-2 border-t border-border/60 px-5 py-3">
                        {footer}
                    </footer>
                )}
            </div>
        </div>,
        document.body,
    );
}

function Panel({ title, count, action, children }: {
    title: string;
    count?: number;
    action?: ReactNode;
    children: ReactNode;
}) {
    return (
        <section className="rounded-xl border border-border/50 bg-muted/20">
            <header className="flex items-center justify-between gap-2 border-b border-border/40 px-3 py-2">
                <span className="text-xs font-semibold">
                    {title}
                    {count !== undefined ? ` · ${count}` : ''}
                </span>
                {action}
            </header>
            <div className="p-2">{children}</div>
        </section>
    );
}

function EmptyText({ children }: { children: ReactNode }) {
    return <p className="px-1 py-2 text-xs text-muted-foreground">{children}</p>;
}

function AutoGroupSelect({ value, onChange, disabled, className }: {
    value: AutoGroupType;
    onChange: (value: AutoGroupType) => void;
    disabled?: boolean;
    className?: string;
}) {
    const t = useTranslations('autoGroup');
    return (
        <Select
            value={String(value)}
            onValueChange={(next) => onChange(Number(next) as AutoGroupType)}
            disabled={disabled}
        >
            <SelectTrigger size="sm" className={cn('rounded-lg', className)}>
                <SelectValue />
            </SelectTrigger>
            <SelectContent className="rounded-xl">
                {AUTO_GROUP_OPTIONS.map((option) => (
                    <SelectItem key={option} value={String(option)} className="rounded-lg">
                        {t(`mode.${modeKey(option)}`)}
                    </SelectItem>
                ))}
            </SelectContent>
        </Select>
    );
}

// ---- 分组下的弹窗 ----

function SourceKeysDialog({ siteId, accountId, groupKey, sourceKeys, onClose }: {
    siteId: number;
    accountId: number;
    groupKey: string;
    sourceKeys: SiteSourceKey[];
    onClose: () => void;
}) {
    const t = useTranslations('siteChannel');
    const tc = useTranslations('common');
    const updateKeys = useUpdateSiteSourceKeys(siteId, accountId);

    const [existing, setExisting] = useState(() => sourceKeys.map((key) => ({
        id: key.id,
        name: key.name ?? '',
        enabled: key.enabled,
        token: '',
        tokenMasked: key.token_masked || maskSecret(key.token),
        maskedPending: key.value_status === 'masked_pending',
        deleted: false,
    })));
    const [added, setAdded] = useState<{ name: string; token: string; enabled: boolean }[]>([]);

    const originalById = useMemo(
        () => new Map(sourceKeys.map((key) => [key.id, key])),
        [sourceKeys],
    );

    const idsToDelete = existing.filter((row) => row.deleted).map((row) => row.id);
    const rowsToUpdate: SiteSourceKeyUpdateItem[] = [];
    for (const row of existing) {
        if (row.deleted) continue;
        const original = originalById.get(row.id);
        if (!original) continue;
        const item: SiteSourceKeyUpdateItem = { id: row.id };
        let changed = false;
        if (row.enabled !== original.enabled) {
            item.enabled = row.enabled;
            changed = true;
        }
        if (row.name.trim() !== (original.name ?? '').trim()) {
            item.name = row.name.trim();
            changed = true;
        }
        if (row.token.trim() !== '') {
            item.token = row.token.trim();
            changed = true;
        }
        if (changed) rowsToUpdate.push(item);
    }
    const rowsToAdd = added
        .map((row) => ({ name: row.name.trim(), token: row.token.trim(), enabled: row.enabled }))
        .filter((row) => row.token !== '');
    const missingToken = added.some((row) => row.token.trim() === '');
    const hasChanges = rowsToAdd.length > 0 || rowsToUpdate.length > 0 || idsToDelete.length > 0;

    const handleSave = () => {
        if (!hasChanges || missingToken) return;
        updateKeys.mutate(
            {
                group_key: groupKey,
                keys_to_add: rowsToAdd.length > 0 ? rowsToAdd : undefined,
                keys_to_update: rowsToUpdate.length > 0 ? rowsToUpdate : undefined,
                keys_to_delete: idsToDelete.length > 0 ? idsToDelete : undefined,
            },
            {
                onSuccess: () => {
                    toast.success(t('toast.sourceKeysSaved'));
                    onClose();
                },
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    return (
        <Modal
            title={t('dialog.sourceKeys.title')}
            onClose={onClose}
            wide
            footer={(
                <>
                    <Button type="button" variant="secondary" size="sm" className="rounded-xl" onClick={onClose} disabled={updateKeys.isPending}>
                        {tc('cancel')}
                    </Button>
                    <Button
                        type="button"
                        size="sm"
                        className="rounded-xl"
                        onClick={handleSave}
                        disabled={!hasChanges || missingToken || updateKeys.isPending}
                    >
                        {updateKeys.isPending ? tc('saving') : tc('save')}
                    </Button>
                </>
            )}
        >
            <div className="space-y-3">
                <p className="text-xs text-muted-foreground">{t('dialog.sourceKeys.description')}</p>

                {existing.length === 0 && added.length === 0 && (
                    <EmptyText>{t('dialog.sourceKeys.empty')}</EmptyText>
                )}

                {existing.map((row) => (
                    <div key={row.id} className="space-y-2 rounded-xl border border-border/60 bg-background/50 p-3">
                        {row.deleted ? (
                            <div className="flex items-center justify-between gap-2">
                                <span className="truncate text-xs text-muted-foreground line-through">
                                    {row.name || `#${row.id}`} · {row.tokenMasked}
                                </span>
                                <Button
                                    type="button"
                                    variant="ghost"
                                    size="xs"
                                    className="rounded-lg"
                                    onClick={() => setExisting((prev) => prev.map((item) => item.id === row.id ? { ...item, deleted: false } : item))}
                                >
                                    <RotateCcw className="size-3" />
                                    {tc('restore')}
                                </Button>
                            </div>
                        ) : (
                            <>
                                <div className="flex flex-wrap items-center gap-2">
                                    <Switch
                                        checked={row.enabled}
                                        onCheckedChange={(checked) => setExisting((prev) => prev.map((item) => item.id === row.id ? { ...item, enabled: checked } : item))}
                                        aria-label={t('dialog.sourceKeys.enabled')}
                                    />
                                    <Input
                                        value={row.name}
                                        onChange={(event) => setExisting((prev) => prev.map((item) => item.id === row.id ? { ...item, name: event.target.value } : item))}
                                        placeholder={t('dialog.sourceKeys.namePlaceholder')}
                                        className="h-8 flex-1 rounded-lg text-xs"
                                    />
                                    <Button
                                        type="button"
                                        variant="ghost"
                                        size="icon-sm"
                                        className="rounded-lg hover:text-destructive"
                                        onClick={() => setExisting((prev) => prev.map((item) => item.id === row.id ? { ...item, deleted: true } : item))}
                                        aria-label={tc('delete')}
                                        title={tc('delete')}
                                    >
                                        <Trash2 className="size-3.5" />
                                    </Button>
                                </div>
                                <Input
                                    value={row.token}
                                    onChange={(event) => setExisting((prev) => prev.map((item) => item.id === row.id ? { ...item, token: event.target.value } : item))}
                                    placeholder={row.maskedPending
                                        ? `${t('dialog.sourceKeys.maskedTokenPlaceholder')} (${row.tokenMasked})`
                                        : `${t('dialog.sourceKeys.keepTokenPlaceholder')} (${row.tokenMasked})`}
                                    autoComplete="off"
                                    spellCheck={false}
                                    className="h-8 rounded-lg font-mono text-xs"
                                />
                                {row.maskedPending && (
                                    <p className="text-[11px] text-amber-600 dark:text-amber-300">
                                        {t('dialog.sourceKeys.maskedPendingHint')}
                                    </p>
                                )}
                            </>
                        )}
                    </div>
                ))}

                {added.map((row, index) => (
                    <div key={`new-${index}`} className="space-y-2 rounded-xl border border-dashed border-border/70 bg-background/40 p-3">
                        <div className="flex flex-wrap items-center gap-2">
                            <Switch
                                checked={row.enabled}
                                onCheckedChange={(checked) => setAdded((prev) => prev.map((item, i) => i === index ? { ...item, enabled: checked } : item))}
                                aria-label={t('dialog.sourceKeys.enabled')}
                            />
                            <Input
                                value={row.name}
                                onChange={(event) => setAdded((prev) => prev.map((item, i) => i === index ? { ...item, name: event.target.value } : item))}
                                placeholder={t('dialog.sourceKeys.namePlaceholder')}
                                className="h-8 flex-1 rounded-lg text-xs"
                            />
                            <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                className="rounded-lg hover:text-destructive"
                                onClick={() => setAdded((prev) => prev.filter((_, i) => i !== index))}
                                aria-label={tc('delete')}
                                title={tc('delete')}
                            >
                                <Trash2 className="size-3.5" />
                            </Button>
                        </div>
                        <Input
                            value={row.token}
                            onChange={(event) => setAdded((prev) => prev.map((item, i) => i === index ? { ...item, token: event.target.value } : item))}
                            placeholder={t('dialog.sourceKeys.tokenPlaceholder')}
                            autoComplete="off"
                            spellCheck={false}
                            className="h-8 rounded-lg font-mono text-xs"
                        />
                    </div>
                ))}

                {missingToken && (
                    <p className="text-[11px] text-destructive">{t('dialog.sourceKeys.tokenRequired')}</p>
                )}

                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="rounded-xl"
                    onClick={() => setAdded((prev) => [...prev, { name: '', token: '', enabled: true }])}
                >
                    <Plus className="size-3.5" />
                    {t('dialog.sourceKeys.addKey')}
                </Button>
            </div>
        </Modal>
    );
}

function CreateKeyDialog({ siteId, accountId, groupKey, onClose }: {
    siteId: number;
    accountId: number;
    groupKey: string;
    onClose: () => void;
}) {
    const t = useTranslations('siteChannel');
    const tc = useTranslations('common');
    const createKey = useCreateSiteChannelKey(siteId, accountId);
    const [name, setName] = useState('');

    const handleSubmit = () => {
        if (createKey.isPending) return;
        createKey.mutate(
            { group_key: groupKey, name: name.trim() || undefined },
            {
                onSuccess: () => {
                    toast.success(t('toast.keyCreated'));
                    onClose();
                },
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    return (
        <Modal
            title={t('dialog.createKey.title')}
            onClose={onClose}
            footer={(
                <>
                    <Button type="button" variant="secondary" size="sm" className="rounded-xl" onClick={onClose} disabled={createKey.isPending}>
                        {tc('cancel')}
                    </Button>
                    <Button type="button" size="sm" className="rounded-xl" onClick={handleSubmit} disabled={createKey.isPending}>
                        {createKey.isPending ? t('dialog.createKey.creating') : tc('create')}
                    </Button>
                </>
            )}
        >
            <div className="space-y-3">
                <p className="text-xs text-muted-foreground">{t('dialog.createKey.description')}</p>
                <label className="block space-y-1.5">
                    <span className="text-xs font-medium">{t('dialog.createKey.name')}</span>
                    <Input
                        value={name}
                        onChange={(event) => setName(event.target.value)}
                        onKeyDown={(event) => {
                            if (event.key === 'Enter') {
                                event.preventDefault();
                                handleSubmit();
                            }
                        }}
                        placeholder={t('dialog.createKey.namePlaceholder')}
                        className="rounded-xl"
                        disabled={createKey.isPending}
                    />
                </label>
                <p className="text-[11px] text-muted-foreground">
                    {t('dialog.createKey.group')}: <span className="font-mono">{groupKey}</span>
                </p>
            </div>
        </Modal>
    );
}

function AddManualModelDialog({ siteId, accountId, groupKey, onClose }: {
    siteId: number;
    accountId: number;
    groupKey: string;
    onClose: () => void;
}) {
    const t = useTranslations('siteChannel');
    const tc = useTranslations('common');
    const addModels = useAddSiteManualModels(siteId, accountId);
    const [modelName, setModelName] = useState('');
    const [routeType, setRouteType] = useState<SiteModelRouteType>('openai_chat');

    const handleSubmit = () => {
        const name = modelName.trim();
        if (!name || addModels.isPending) return;
        addModels.mutate(
            { group_key: groupKey, models: [{ model_name: name, route_type: routeType }] },
            {
                onSuccess: () => {
                    toast.success(t('toast.modelAdded'));
                    onClose();
                },
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    return (
        <Modal
            title={t('dialog.addModel.title')}
            onClose={onClose}
            footer={(
                <>
                    <Button type="button" variant="secondary" size="sm" className="rounded-xl" onClick={onClose} disabled={addModels.isPending}>
                        {tc('cancel')}
                    </Button>
                    <Button
                        type="button"
                        size="sm"
                        className="rounded-xl"
                        onClick={handleSubmit}
                        disabled={!modelName.trim() || addModels.isPending}
                    >
                        {addModels.isPending ? tc('saving') : tc('add')}
                    </Button>
                </>
            )}
        >
            <div className="space-y-3">
                <label className="block space-y-1.5">
                    <span className="text-xs font-medium">{t('dialog.addModel.modelName')}</span>
                    <Input
                        value={modelName}
                        onChange={(event) => setModelName(event.target.value)}
                        onKeyDown={(event) => {
                            if (event.key === 'Enter') {
                                event.preventDefault();
                                handleSubmit();
                            }
                        }}
                        placeholder={t('dialog.addModel.modelPlaceholder')}
                        className="rounded-xl font-mono text-sm"
                        disabled={addModels.isPending}
                    />
                </label>
                <div className="space-y-1.5">
                    <span className="text-xs font-medium">{t('dialog.addModel.routeType')}</span>
                    <Select value={routeType} onValueChange={(value) => setRouteType(value as SiteModelRouteType)} disabled={addModels.isPending}>
                        <SelectTrigger className="w-full rounded-xl">
                            <SelectValue />
                        </SelectTrigger>
                        <SelectContent className="rounded-xl">
                            {ROUTE_TYPES.map((type) => (
                                <SelectItem key={type} value={type} className="rounded-lg">
                                    {t(`route.${type}`)}
                                    {!PROJECTABLE_ROUTE_TYPES.has(type) ? ` · ${t('route.unprojected')}` : ''}
                                </SelectItem>
                            ))}
                        </SelectContent>
                    </Select>
                    <p className="text-[11px] text-muted-foreground">{t('dialog.addModel.unsupportedHint')}</p>
                </div>
                <p className="text-[11px] text-muted-foreground">
                    {t('dialog.addModel.group')}: <span className="font-mono">{groupKey}</span>
                </p>
            </div>
        </Modal>
    );
}

function ProjectedSettingsDialog({ siteId, accountId, channel, onClose }: {
    siteId: number;
    accountId: number;
    channel: SiteProjectedChannelSettings;
    onClose: () => void;
}) {
    const t = useTranslations('siteChannel');
    const tc = useTranslations('common');
    const tAg = useTranslations('autoGroup');
    const updateSettings = useUpdateSiteProjectedChannelSettings(siteId, accountId);
    const [autoGroup, setAutoGroup] = useState<AutoGroupType>(() => normalizeAutoGroup(channel.auto_group));
    const [paramOverride, setParamOverride] = useState(channel.param_override ?? '');

    const trimmed = paramOverride.trim();
    let jsonError = '';
    if (trimmed !== '') {
        try {
            const parsed: unknown = JSON.parse(trimmed);
            if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
                jsonError = t('dialog.settings.paramOverrideObject');
            }
        } catch {
            jsonError = t('dialog.settings.paramOverrideInvalid');
        }
    }

    const handleSave = () => {
        if (jsonError || updateSettings.isPending) return;
        updateSettings.mutate(
            [{
                channel_id: channel.channel_id,
                auto_group: autoGroup,
                param_override: trimmed,
            }],
            {
                onSuccess: () => {
                    toast.success(t('toast.settingsSaved'));
                    onClose();
                },
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    return (
        <Modal
            title={t('dialog.settings.title')}
            onClose={onClose}
            footer={(
                <>
                    <Button type="button" variant="secondary" size="sm" className="rounded-xl" onClick={onClose} disabled={updateSettings.isPending}>
                        {tc('cancel')}
                    </Button>
                    <Button
                        type="button"
                        size="sm"
                        className="rounded-xl"
                        onClick={handleSave}
                        disabled={!!jsonError || updateSettings.isPending}
                    >
                        {updateSettings.isPending ? tc('saving') : tc('save')}
                    </Button>
                </>
            )}
        >
            <div className="space-y-3">
                <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-sm font-medium">{channel.channel_name}</span>
                    <span className="text-xs text-muted-foreground">#{channel.channel_id}</span>
                    <BadgeTone tone={routeTone(channel.route_type)}>{t(`route.${channel.route_type}`)}</BadgeTone>
                </div>

                {channel.global_override && (
                    <p className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-700 dark:text-amber-300">
                        {t('dialog.settings.globalOverrideHint')}
                    </p>
                )}

                <div className="space-y-1.5">
                    <span className="text-xs font-medium">{t('dialog.settings.autoGroup')}</span>
                    <AutoGroupSelect value={autoGroup} onChange={setAutoGroup} disabled={updateSettings.isPending} className="w-44" />
                    <p className="text-[11px] text-muted-foreground">{t('dialog.settings.autoGroupHint')}</p>
                    <p className="text-[11px] text-muted-foreground">
                        {t('group.autoGroupEffective', {
                            mode: tAg(`mode.${modeKey(normalizeAutoGroup(channel.effective_auto_group))}`),
                        })}
                    </p>
                </div>

                <label className="block space-y-1.5">
                    <span className="text-xs font-medium">{t('dialog.settings.paramOverride')}</span>
                    <textarea
                        value={paramOverride}
                        onChange={(event) => setParamOverride(event.target.value)}
                        placeholder={t('dialog.settings.paramOverridePlaceholder')}
                        spellCheck={false}
                        className={cn(
                            'min-h-28 w-full rounded-xl border bg-background px-3 py-2 font-mono text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                            jsonError ? 'border-destructive' : 'border-border',
                        )}
                        disabled={updateSettings.isPending}
                    />
                    {jsonError && <p className="text-[11px] text-destructive">{jsonError}</p>}
                </label>
            </div>
        </Modal>
    );
}

// ---- 分组卡片 ----

type GroupDialogState =
    | { kind: 'source-keys' }
    | { kind: 'create-key' }
    | { kind: 'add-model' }
    | { kind: 'settings'; channel: SiteProjectedChannelSettings };

function SiteGroupCard({ siteId, accountId, group }: {
    siteId: number;
    accountId: number;
    group: SiteChannelGroup;
}) {
    const t = useTranslations('siteChannel');
    const tc = useTranslations('common');
    const tAg = useTranslations('autoGroup');
    const [dialog, setDialog] = useState<GroupDialogState | null>(null);
    const [confirmReset, setConfirmReset] = useState(false);

    const updateProjection = useUpdateSiteGroupProjection(siteId, accountId);
    const updateRoutes = useUpdateSiteChannelModelRoutes(siteId, accountId);
    const updateDisabled = useUpdateSiteChannelModelDisabled();
    const deleteManualModel = useDeleteSiteManualModel(siteId, accountId);
    const resetRoutes = useResetSiteChannelModelRoutes(siteId, accountId);

    const sourceKeys = group.source_keys ?? [];
    const projectedKeys = group.projected_keys ?? [];
    const projectedChannels = group.projected_channels ?? [];
    const models = group.models ?? [];

    const handleToggleProjection = () => {
        const nextDisabled = !group.projection_disabled;
        updateProjection.mutate(
            { group_key: group.group_key, projection_disabled: nextDisabled },
            {
                onSuccess: () => toast.success(nextDisabled ? t('toast.projectionDisabled') : t('toast.projectionEnabled')),
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    const handleRouteChange = (model: SiteChannelModel, routeType: SiteModelRouteType) => {
        if (routeType === model.route_type) return;
        updateRoutes.mutate(
            [{ group_key: group.group_key, model_name: model.model_name, route_type: routeType }],
            {
                onSuccess: () => toast.success(t('toast.routeUpdated')),
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    const handleDisabledChange = (model: SiteChannelModel, disabled: boolean) => {
        updateDisabled.mutate(
            {
                siteId,
                accountId,
                payload: [{ group_key: group.group_key, model_name: model.model_name, disabled }],
            },
            {
                onSuccess: () => toast.success(disabled ? t('toast.modelDisabled') : t('toast.modelEnabled')),
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    const handleDeleteManualModel = (model: SiteChannelModel) => {
        deleteManualModel.mutate(
            { group_key: group.group_key, model_name: model.model_name },
            {
                onSuccess: () => toast.success(t('toast.modelDeleted')),
                onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
            },
        );
    };

    const handleResetRoutes = () => {
        if (!confirmReset) {
            setConfirmReset(true);
            return;
        }
        setConfirmReset(false);
        resetRoutes.mutate(undefined, {
            onSuccess: () => toast.success(t('toast.routesReset')),
            onError: (error) => toast.error(t('toast.actionFailed'), { description: error.message }),
        });
    };

    return (
        <article className="rounded-2xl border border-border/70 bg-card/80 p-3 text-card-foreground">
            <header className="flex flex-wrap items-start justify-between gap-2">
                <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                        <h4 className="truncate text-sm font-semibold">{group.group_name || group.group_key}</h4>
                        {group.group_name && group.group_name !== group.group_key && (
                            <span className="text-[11px] text-muted-foreground">({group.group_key})</span>
                        )}
                        <BadgeTone tone={syncTone(group.model_sync_status)}>
                            {t(`syncStatus.${group.model_sync_status}`)}
                        </BadgeTone>
                        {group.projection_disabled && (
                            <BadgeTone tone="amber">{t('group.projectionDisabled')}</BadgeTone>
                        )}
                        {group.projection_suspended && (
                            <BadgeTone tone="red">{t('group.projectionSuspended')}</BadgeTone>
                        )}
                        {group.has_projected_channel ? (
                            <BadgeTone tone="emerald">{t('group.hasProjected')}</BadgeTone>
                        ) : (
                            <BadgeTone tone="muted">{t('group.noProjected')}</BadgeTone>
                        )}
                    </div>
                    <div className="flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-muted-foreground">
                        <span>{t('group.keysSummary', { enabled: group.enabled_key_count, total: group.key_count })}</span>
                        {group.masked_pending_key_count > 0 && (
                            <span className="text-amber-600 dark:text-amber-300">
                                {t('group.maskedPending', { count: group.masked_pending_key_count })}
                            </span>
                        )}
                        {group.model_sync_model_count > 0 && (
                            <span>{t('group.syncModels', { count: group.model_sync_model_count })}</span>
                        )}
                        {group.last_model_sync_at ? (
                            <span>{t('group.lastSync', { time: formatTime(group.last_model_sync_at) })}</span>
                        ) : null}
                        {group.model_sync_failure_count > 0 && (
                            <span className="text-destructive">
                                {t('group.syncFailures', { count: group.model_sync_failure_count })}
                            </span>
                        )}
                    </div>
                    {group.model_sync_message && (
                        <p className="break-words text-[11px] text-muted-foreground">{group.model_sync_message}</p>
                    )}
                    {group.projection_suspended && (group.projection_suspend_reason || group.projection_suspended_at) && (
                        <p className="break-words text-[11px] text-destructive/90">
                            {group.projection_suspend_reason}
                            {group.projection_suspended_at ? ` · ${formatTime(group.projection_suspended_at)}` : ''}
                        </p>
                    )}
                </div>

                <div className="flex flex-wrap items-center gap-1.5">
                    <Button
                        type="button"
                        size="xs"
                        variant="secondary"
                        className="rounded-lg"
                        onClick={handleToggleProjection}
                        disabled={updateProjection.isPending}
                    >
                        {group.projection_disabled ? t('group.enableProjection') : t('group.disableProjection')}
                    </Button>
                    <Button
                        type="button"
                        size="xs"
                        variant="outline"
                        className="rounded-lg"
                        onClick={() => setDialog({ kind: 'create-key' })}
                    >
                        <KeyRound className="size-3" />
                        {t('group.createKey')}
                    </Button>
                    <Button
                        type="button"
                        size="xs"
                        variant="outline"
                        className="rounded-lg"
                        onClick={() => setDialog({ kind: 'add-model' })}
                    >
                        <Plus className="size-3" />
                        {t('group.addManualModel')}
                    </Button>
                    <Button
                        type="button"
                        size="xs"
                        variant="outline"
                        className="rounded-lg"
                        onClick={() => setDialog({ kind: 'source-keys' })}
                    >
                        <Edit3 className="size-3" />
                        {t('group.editSourceKeys')}
                    </Button>
                    <Button
                        type="button"
                        size="xs"
                        variant={confirmReset ? 'destructive' : 'outline'}
                        className="rounded-lg"
                        onClick={handleResetRoutes}
                        onBlur={() => setConfirmReset(false)}
                        disabled={resetRoutes.isPending}
                    >
                        <RotateCcw className={cn('size-3', resetRoutes.isPending && 'animate-spin')} />
                        {confirmReset ? t('group.confirmResetRoutes') : t('group.resetRoutes')}
                    </Button>
                </div>
            </header>

            <div className="mt-3 grid gap-3 lg:grid-cols-2">
                <Panel title={t('group.projectedChannels')} count={projectedChannels.length}>
                    {projectedChannels.length === 0 ? (
                        <EmptyText>{t('group.noProjectedChannels')}</EmptyText>
                    ) : (
                        <div className="space-y-2">
                            {projectedChannels.map((channel) => (
                                <div key={channel.channel_id} className="rounded-lg border border-border/50 bg-background/60 p-2">
                                    <div className="flex flex-wrap items-center gap-1.5">
                                        <span className="truncate text-xs font-medium">{channel.channel_name}</span>
                                        <span className="text-[10px] text-muted-foreground">#{channel.channel_id}</span>
                                        <BadgeTone tone={routeTone(channel.route_type)}>
                                            {t(`route.${channel.route_type}`)}
                                        </BadgeTone>
                                        <BadgeTone tone="primary">
                                            {t('group.autoGroupEffective', {
                                                mode: tAg(`mode.${modeKey(normalizeAutoGroup(channel.effective_auto_group))}`),
                                            })}
                                        </BadgeTone>
                                        {channel.global_override && (
                                            <BadgeTone tone="amber">{t('group.globalOverride')}</BadgeTone>
                                        )}
                                        <Button
                                            type="button"
                                            size="xs"
                                            variant="ghost"
                                            className="ml-auto rounded-lg"
                                            onClick={() => setDialog({ kind: 'settings', channel })}
                                        >
                                            <Settings2 className="size-3" />
                                            {t('group.channelSettings')}
                                        </Button>
                                    </div>
                                    <p
                                        className="mt-1 truncate font-mono text-[10px] text-muted-foreground"
                                        title={channel.param_override}
                                    >
                                        {channel.param_override || t('group.noParamOverride')}
                                    </p>
                                </div>
                            ))}
                        </div>
                    )}
                </Panel>

                <Panel
                    title={t('group.sourceKeys')}
                    count={sourceKeys.length}
                    action={(
                        <Button
                            type="button"
                            size="xs"
                            variant="ghost"
                            className="rounded-lg"
                            onClick={() => setDialog({ kind: 'source-keys' })}
                        >
                            <Edit3 className="size-3" />
                            {tc('edit')}
                        </Button>
                    )}
                >
                    {sourceKeys.length === 0 ? (
                        <EmptyText>{t('group.noSourceKeys')}</EmptyText>
                    ) : (
                        <div className="space-y-1.5">
                            {sourceKeys.map((key) => {
                                const masked = key.token_masked || maskSecret(key.token);
                                return (
                                    <div key={key.id} className="flex flex-wrap items-center gap-1.5 rounded-lg border border-border/40 bg-background/60 px-2 py-1.5">
                                        <KeyRound className="size-3.5 shrink-0 text-muted-foreground" />
                                        <span className="max-w-40 truncate text-xs font-medium">{key.name || `#${key.id}`}</span>
                                        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-muted-foreground" title={masked}>
                                            {masked}
                                        </span>
                                        <BadgeTone tone={key.enabled ? 'emerald' : 'muted'}>
                                            {key.enabled ? t('group.keyEnabled') : t('group.keyDisabled')}
                                        </BadgeTone>
                                        {key.value_status === 'masked_pending' && (
                                            <BadgeTone tone="amber">{t('group.maskedPendingBadge')}</BadgeTone>
                                        )}
                                        {key.last_sync_at ? (
                                            <span className="text-[10px] text-muted-foreground">
                                                {t('group.lastSync', { time: formatTime(key.last_sync_at) })}
                                            </span>
                                        ) : null}
                                    </div>
                                );
                            })}
                        </div>
                    )}
                </Panel>
            </div>

            <div className="mt-3">
                <Panel title={t('group.models')} count={models.length}>
                    {models.length === 0 ? (
                        <EmptyText>{t('group.noModels')}</EmptyText>
                    ) : (
                        <div className="space-y-1.5">
                            {models.map((model) => {
                                const unsupported = !PROJECTABLE_ROUTE_TYPES.has(model.route_type);
                                return (
                                    <div
                                        key={model.model_name}
                                        className="flex flex-wrap items-center gap-2 rounded-lg border border-border/40 bg-background/60 px-2 py-1.5"
                                    >
                                        <div className="min-w-0 flex-1 space-y-0.5">
                                            <div className="flex flex-wrap items-center gap-1.5">
                                                <span className="truncate text-xs font-medium">{model.model_name}</span>
                                                <BadgeTone tone={sourceTone(model.route_source)}>
                                                    {t(`source.${model.route_source}`)}
                                                </BadgeTone>
                                                {model.manual_override && (
                                                    <BadgeTone tone="primary">{t('group.manual')}</BadgeTone>
                                                )}
                                                {model.source === 'manual' && (
                                                    <BadgeTone tone="blue">{t('group.sourceManual')}</BadgeTone>
                                                )}
                                                {model.disabled && (
                                                    <BadgeTone tone="red">{t('group.modelDisabled')}</BadgeTone>
                                                )}
                                                {model.projected_channel_id ? (
                                                    <BadgeTone tone="primary">
                                                        {t('group.projectedTo', { id: model.projected_channel_id })}
                                                    </BadgeTone>
                                                ) : null}
                                                {model.route_metadata && !model.route_metadata.route_supported && (
                                                    <BadgeTone tone="amber">
                                                        {t('group.unsupportedRoute')}
                                                    </BadgeTone>
                                                )}
                                                {model.route_metadata?.route_guessed && (
                                                    <BadgeTone tone="muted">{t('group.routeGuessed')}</BadgeTone>
                                                )}
                                                {model.history && (model.history.success_count > 0 || model.history.failure_count > 0) && (
                                                    <span className="text-[10px] text-muted-foreground">
                                                        {t('group.historySummary', {
                                                            success: model.history.success_count,
                                                            failure: model.history.failure_count,
                                                        })}
                                                    </span>
                                                )}
                                            </div>
                                            {model.route_metadata?.unsupported_reason && (
                                                <p
                                                    className="truncate text-[10px] text-amber-600 dark:text-amber-300"
                                                    title={model.route_metadata.unsupported_reason}
                                                >
                                                    {model.route_metadata.unsupported_reason}
                                                </p>
                                            )}
                                        </div>

                                        <div className="flex items-center gap-1.5">
                                            <Select
                                                value={model.route_type}
                                                onValueChange={(value) => handleRouteChange(model, value as SiteModelRouteType)}
                                                disabled={updateRoutes.isPending}
                                            >
                                                <SelectTrigger size="sm" className="h-7 w-44 rounded-lg text-xs">
                                                    <SelectValue />
                                                </SelectTrigger>
                                                <SelectContent className="rounded-xl">
                                                    {ALL_ROUTE_TYPES.map((type) => (
                                                        <SelectItem key={type} value={type} className="rounded-lg text-xs">
                                                            {t(`route.${type}`)}
                                                            {!PROJECTABLE_ROUTE_TYPES.has(type) ? ` · ${t('route.unprojected')}` : ''}
                                                        </SelectItem>
                                                    ))}
                                                </SelectContent>
                                            </Select>
                                            <Switch
                                                checked={!model.disabled}
                                                onCheckedChange={(checked) => handleDisabledChange(model, !checked)}
                                                disabled={updateDisabled.isPending}
                                                aria-label={t('group.modelEnabledToggle')}
                                                title={model.disabled ? t('group.modelDisabled') : t('group.modelEnabled')}
                                            />
                                            {model.source === 'manual' && (
                                                <Button
                                                    type="button"
                                                    size="icon-xs"
                                                    variant="ghost"
                                                    className="rounded-lg hover:text-destructive"
                                                    onClick={() => handleDeleteManualModel(model)}
                                                    disabled={deleteManualModel.isPending}
                                                    aria-label={t('group.deleteManualModel')}
                                                    title={t('group.deleteManualModel')}
                                                >
                                                    <Trash2 className="size-3.5" />
                                                </Button>
                                            )}
                                        </div>
                                    </div>
                                );
                            })}
                        </div>
                    )}
                </Panel>
            </div>

            <div className="mt-3">
                <Panel title={t('group.projectedKeys')} count={projectedKeys.length}>
                    {projectedKeys.length === 0 ? (
                        <EmptyText>{t('group.noProjectedKeys')}</EmptyText>
                    ) : (
                        <div className="grid gap-1.5 sm:grid-cols-2">
                            {projectedKeys.map((key) => {
                                const masked = key.channel_key_masked || maskSecret(key.channel_key);
                                return (
                                    <div
                                        key={`${key.channel_id}-${key.id}`}
                                        className="flex flex-wrap items-center gap-1.5 rounded-lg border border-border/40 bg-background/60 px-2 py-1.5"
                                    >
                                        <span className="max-w-40 truncate text-xs font-medium">
                                            {key.channel_name} · {key.remark || `#${key.id}`}
                                        </span>
                                        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-muted-foreground" title={masked}>
                                            {masked}
                                        </span>
                                        <BadgeTone tone={key.enabled ? 'emerald' : 'muted'}>
                                            {key.enabled ? t('group.keyEnabled') : t('group.keyDisabled')}
                                        </BadgeTone>
                                        {key.total_cost > 0 && (
                                            <span className="text-[10px] tabular-nums text-muted-foreground">
                                                ${key.total_cost.toFixed(4)}
                                            </span>
                                        )}
                                    </div>
                                );
                            })}
                        </div>
                    )}
                </Panel>
            </div>

            {dialog?.kind === 'source-keys' && (
                <SourceKeysDialog
                    siteId={siteId}
                    accountId={accountId}
                    groupKey={group.group_key}
                    sourceKeys={sourceKeys}
                    onClose={() => setDialog(null)}
                />
            )}
            {dialog?.kind === 'create-key' && (
                <CreateKeyDialog
                    siteId={siteId}
                    accountId={accountId}
                    groupKey={group.group_key}
                    onClose={() => setDialog(null)}
                />
            )}
            {dialog?.kind === 'add-model' && (
                <AddManualModelDialog
                    siteId={siteId}
                    accountId={accountId}
                    groupKey={group.group_key}
                    onClose={() => setDialog(null)}
                />
            )}
            {dialog?.kind === 'settings' && (
                <ProjectedSettingsDialog
                    siteId={siteId}
                    accountId={accountId}
                    channel={dialog.channel}
                    onClose={() => setDialog(null)}
                />
            )}
        </article>
    );
}

// ---- 账号 / 站点卡片 ----

function AccountView({ account }: { account: SiteChannelAccount }) {
    const t = useTranslations('siteChannel');
    const groups = account.groups ?? [];
    const summaries = account.route_summaries ?? [];

    return (
        <section className="rounded-2xl border border-border/60 bg-muted/20 p-3">
            <header className="flex flex-wrap items-center gap-2">
                <h3 className="truncate text-sm font-semibold">{account.account_name}</h3>
                <BadgeTone tone={account.enabled ? 'emerald' : 'muted'}>
                    {account.enabled ? t('enabled') : t('disabled')}
                </BadgeTone>
                {account.auto_sync && <BadgeTone tone="blue">{t('account.autoSync')}</BadgeTone>}
                <span className="ml-auto flex flex-wrap gap-2 text-[11px] text-muted-foreground">
                    <span>{t('account.groups', { count: account.group_count })}</span>
                    <span>{t('account.models', { count: account.model_count })}</span>
                </span>
            </header>

            {summaries.length > 0 && (
                <div className="mt-2 flex flex-wrap gap-1.5">
                    {summaries.map((summary) => (
                        <BadgeTone key={summary.route_type} tone={routeTone(summary.route_type)}>
                            {t(`route.${summary.route_type}`)} · {summary.count}
                        </BadgeTone>
                    ))}
                </div>
            )}

            <div className="mt-3 space-y-3">
                {groups.length === 0 ? (
                    <EmptyText>{t('account.noGroups')}</EmptyText>
                ) : groups.map((group) => (
                    <SiteGroupCard
                        key={`${account.site_id}-${account.account_id}-${group.group_key}`}
                        siteId={account.site_id}
                        accountId={account.account_id}
                        group={group}
                    />
                ))}
            </div>
        </section>
    );
}

function SiteCardView({ card }: { card: SiteChannelCard }) {
    const t = useTranslations('siteChannel');
    const accounts = card.accounts ?? [];

    return (
        <article className="rounded-3xl border border-border bg-card p-4 text-card-foreground">
            <header className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                        <h2 className="truncate text-lg font-bold">{card.site_name}</h2>
                        <BadgeTone tone="muted">{card.platform}</BadgeTone>
                        <BadgeTone tone={card.enabled ? 'emerald' : 'muted'}>
                            {card.enabled ? t('siteEnabled') : t('siteDisabled')}
                        </BadgeTone>
                    </div>
                    <p className="mt-0.5 truncate text-xs text-muted-foreground" title={card.base_url}>
                        {card.base_url}
                    </p>
                </div>
                <BadgeTone tone="primary">{t('accounts', { count: card.account_count })}</BadgeTone>
            </header>

            <div className="mt-4 space-y-4">
                {accounts.length === 0 ? (
                    <EmptyText>{t('noAccounts')}</EmptyText>
                ) : accounts.map((account) => (
                    <AccountView key={account.account_id} account={account} />
                ))}
            </div>
        </article>
    );
}

// ---- 过滤 ----

function accountMatches(account: SiteChannelAccount, keyword: string): SiteChannelAccount | null {
    if (account.account_name.toLowerCase().includes(keyword)) return account;
    const groups = (account.groups ?? []).filter((group) => groupMatches(group, keyword));
    if (groups.length === 0) return null;
    return { ...account, groups };
}

function groupMatches(group: SiteChannelGroup, keyword: string): boolean {
    if (group.group_name.toLowerCase().includes(keyword)) return true;
    if (group.group_key.toLowerCase().includes(keyword)) return true;
    if ((group.models ?? []).some((model) => model.model_name.toLowerCase().includes(keyword))) return true;
    if ((group.projected_channels ?? []).some((channel) => channel.channel_name.toLowerCase().includes(keyword))) return true;
    if ((group.source_keys ?? []).some((key) => (key.name ?? '').toLowerCase().includes(keyword))) return true;
    if ((group.projected_keys ?? []).some((key) => (key.remark ?? '').toLowerCase().includes(keyword) || key.channel_name.toLowerCase().includes(keyword))) return true;
    return false;
}

function filterCard(card: SiteChannelCard, keyword: string): SiteChannelCard | null {
    if (!keyword) return card;
    if (
        card.site_name.toLowerCase().includes(keyword)
        || card.base_url.toLowerCase().includes(keyword)
        || card.platform.toLowerCase().includes(keyword)
    ) {
        return card;
    }
    const accounts = (card.accounts ?? [])
        .map((account) => accountMatches(account, keyword))
        .filter((account): account is SiteChannelAccount => account !== null);
    if (accounts.length === 0) return null;
    return { ...card, accounts };
}

// ---- 页面主组件 ----

export function SiteChannelSection({ searchTerm = '', className }: {
    searchTerm?: string;
    className?: string;
}) {
    const t = useTranslations('siteChannel');
    const tc = useTranslations('common');
    const { data: cards, isLoading, isError, error, refetch, isFetching } = useSiteChannelList({ includeHistory: true });
    const keyword = searchTerm.trim().toLowerCase();

    const filteredCards = useMemo(() => {
        const result: SiteChannelCard[] = [];
        for (const card of cards ?? []) {
            const filtered = filterCard(card, keyword);
            if (filtered) result.push(filtered);
        }
        return result;
    }, [cards, keyword]);

    return (
        <div className={cn('flex h-full min-h-0 flex-col', className)}>
            <div className="flex shrink-0 items-center justify-between gap-2 px-1 pb-2">
                <p className="min-w-0 truncate text-xs text-muted-foreground">{t('subtitle')}</p>
                <Button
                    type="button"
                    variant="ghost"
                    size="xs"
                    className="rounded-lg"
                    onClick={() => void refetch()}
                    disabled={isFetching}
                >
                    <RefreshCw className={cn('size-3.5', isFetching && 'animate-spin')} />
                    {tc('refresh')}
                </Button>
            </div>

            <div className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain px-1 pb-2">
                {isLoading ? (
                    Array.from({ length: 2 }).map((_, index) => (
                        <div key={index} className="h-48 animate-pulse rounded-3xl border border-border/70 bg-muted/40" />
                    ))
                ) : isError ? (
                    <div className="flex flex-col items-start gap-3 rounded-3xl border border-destructive/30 bg-destructive/10 px-4 py-6 text-sm text-destructive">
                        <span>{t('loadFailed', { message: error instanceof Error ? error.message : String(error) })}</span>
                        <Button type="button" variant="secondary" size="sm" className="rounded-xl" onClick={() => void refetch()}>
                            {t('retry')}
                        </Button>
                    </div>
                ) : (cards ?? []).length === 0 ? (
                    <div className="flex flex-col items-center gap-2 rounded-3xl border border-border/70 bg-card/70 px-4 py-10 text-center">
                        <p className="text-sm font-medium text-foreground">{t('empty')}</p>
                        <p className="text-xs text-muted-foreground">{t('emptyHint')}</p>
                    </div>
                ) : filteredCards.length === 0 ? (
                    <div className="rounded-3xl border border-border/70 bg-card/70 px-4 py-8 text-center text-sm text-muted-foreground">
                        {t('filterEmpty')}
                    </div>
                ) : (
                    filteredCards.map((card) => <SiteCardView key={card.site_id} card={card} />)
                )}
            </div>
        </div>
    );
}
