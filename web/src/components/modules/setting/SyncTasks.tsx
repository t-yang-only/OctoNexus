import { useEffect, useState } from 'react';
import { useTranslations } from 'use-intl';
import {
    CalendarCheck2,
    CalendarSync,
    Globe2,
    Loader2,
    RefreshCw,
    type LucideIcon,
} from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { SettingKey, useSetSetting, useSettingList } from '@/api/setting';
import {
    useCheckinAllSites,
    useSiteLastCheckinTime,
    useSiteLastSyncTime,
    useSyncAllSites,
} from '@/api/site';
import { translateSiteMessage } from '@/components/modules/site/site-message';
import { formatDateTime, getErrorMessage } from '@/components/modules/site/site-utils';
import { cn } from '@/lib/utils';

function parsePositiveInteger(value: string): number | null {
    const trimmed = value.trim();
    if (!/^\d+$/.test(trimmed)) return null;
    const parsed = Number(trimmed);
    if (!Number.isInteger(parsed) || parsed <= 0) return null;
    return parsed;
}

type TaskRowProps = {
    icon: LucideIcon;
    label: string;
    description: string;
    intervalLabel: string;
    intervalPlaceholder: string;
    value: string;
    baseline: string;
    error: string | null;
    saving: boolean;
    saveDisabled: boolean;
    loading: boolean;
    lastLabel: string;
    lastTime: string;
    saveLabel: string;
    savingLabel: string;
    runLabel: string;
    pendingLabel: string;
    running: boolean;
    runIcon: LucideIcon;
    onChange: (value: string) => void;
    onBlur: () => void;
    onSave: () => void;
    onRun: () => void;
};

function TaskRow({
    icon: Icon,
    label,
    description,
    intervalLabel,
    intervalPlaceholder,
    value,
    baseline,
    error,
    saving,
    saveDisabled,
    loading,
    lastLabel,
    lastTime,
    saveLabel,
    savingLabel,
    runLabel,
    pendingLabel,
    running,
    runIcon: RunIcon,
    onChange,
    onBlur,
    onSave,
    onRun,
}: TaskRowProps) {
    return (
        <div className="space-y-3 rounded-2xl border border-border/60 bg-muted/15 p-4">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="flex min-w-0 items-start gap-3">
                    <Icon className="mt-0.5 h-5 w-5 shrink-0 text-muted-foreground" />
                    <div className="min-w-0">
                        <div className="text-sm font-medium">{label}</div>
                        <div className="text-xs text-muted-foreground">{description}</div>
                        <div className="mt-1 text-xs text-muted-foreground">
                            {lastLabel}: {lastTime}
                        </div>
                    </div>
                </div>
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="rounded-xl"
                    onClick={onRun}
                    disabled={running}
                >
                    {running ? (
                        <Loader2 className="size-4 animate-spin" />
                    ) : (
                        <RunIcon className="size-4" />
                    )}
                    {running ? pendingLabel : runLabel}
                </Button>
            </div>

            <div className="flex flex-wrap items-center gap-2 sm:pl-8">
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                    <span>{intervalLabel}</span>
                    <Input
                        type="number"
                        min={1}
                        step={1}
                        value={value}
                        onChange={(event) => onChange(event.target.value)}
                        onBlur={onBlur}
                        placeholder={intervalPlaceholder}
                        disabled={loading || saving || running}
                        aria-invalid={!!error || undefined}
                        className={cn('h-8 w-24 rounded-xl', error && 'border-destructive')}
                    />
                </label>
                <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    className="rounded-xl"
                    onClick={onSave}
                    disabled={loading || saveDisabled || saving || value.trim() === baseline.trim()}
                >
                    {saving ? savingLabel : saveLabel}
                </Button>
                {error ? <span className="text-xs text-destructive">{error}</span> : null}
            </div>
        </div>
    );
}

// SettingSyncTasks 渲染站点自动化设置卡片：同步/签到周期与手动全量触发。
export function SettingSyncTasks() {
    const t = useTranslations('setting.syncTasks');
    const tSite = useTranslations('site');
    const { data: settings, isLoading: settingsLoading, error: settingsError } = useSettingList();
    const setSetting = useSetSetting();
    const syncAllSites = useSyncAllSites();
    const checkinAllSites = useCheckinAllSites();
    const { data: lastSyncTime } = useSiteLastSyncTime();
    const { data: lastCheckinTime } = useSiteLastCheckinTime();

    const serverSync = settings?.find((item) => item.key === SettingKey.SiteSyncInterval)?.value;
    const serverCheckin = settings?.find((item) => item.key === SettingKey.SiteCheckinInterval)?.value;

    const [syncValue, setSyncValue] = useState<string | null>(null);
    const [syncBaseline, setSyncBaseline] = useState('');
    const [checkinValue, setCheckinValue] = useState<string | null>(null);
    const [checkinBaseline, setCheckinBaseline] = useState('');

    const [syncError, setSyncError] = useState<string | null>(null);
    const [checkinError, setCheckinError] = useState<string | null>(null);
    const [savingKey, setSavingKey] = useState<string | null>(null);

    useEffect(() => {
        if (serverSync === undefined) return;
        setSyncBaseline(serverSync);
        setSyncValue((current) => (current === null ? serverSync : current));
    }, [serverSync]);

    useEffect(() => {
        if (serverCheckin === undefined) return;
        setCheckinBaseline(serverCheckin);
        setCheckinValue((current) => (current === null ? serverCheckin : current));
    }, [serverCheckin]);

    const saveInterval = (key: string, rawValue: string, onSaved: (value: string) => void) => {
        const parsed = parsePositiveInteger(rawValue);
        if (parsed === null) {
            const message = t('intervalInvalid');
            if (key === SettingKey.SiteSyncInterval) setSyncError(message);
            else setCheckinError(message);
            toast.error(message);
            return;
        }
        const normalized = String(parsed);
        if (key === SettingKey.SiteSyncInterval) {
            setSyncError(null);
            setSyncValue(normalized);
        } else {
            setCheckinError(null);
            setCheckinValue(normalized);
        }
        setSavingKey(key);
        setSetting.mutate(
            { key, value: normalized },
            {
                onSuccess: () => {
                    onSaved(normalized);
                    toast.success(t('intervalSaved'));
                },
                onError: (error) => {
                    const rawMessage = getErrorMessage(error, '');
                    const message = rawMessage ? translateSiteMessage(tSite, rawMessage) : '';
                    toast.error(message || t('intervalSaveFailed'));
                },
                onSettled: () => setSavingKey(null),
            },
        );
    };

    const handleSyncBlur = () => {
        if (syncValue === null) return;
        if (syncValue.trim() === syncBaseline.trim()) {
            setSyncError(null);
            return;
        }
        if (parsePositiveInteger(syncValue) === null) {
            setSyncError(t('intervalInvalid'));
            return;
        }
        saveInterval(SettingKey.SiteSyncInterval, syncValue, setSyncBaseline);
    };

    const handleCheckinBlur = () => {
        if (checkinValue === null) return;
        if (checkinValue.trim() === checkinBaseline.trim()) {
            setCheckinError(null);
            return;
        }
        if (parsePositiveInteger(checkinValue) === null) {
            setCheckinError(t('intervalInvalid'));
            return;
        }
        saveInterval(SettingKey.SiteCheckinInterval, checkinValue, setCheckinBaseline);
    };

    const handleSaveSync = () => {
        if (syncValue === null) return;
        saveInterval(SettingKey.SiteSyncInterval, syncValue, setSyncBaseline);
    };

    const handleSaveCheckin = () => {
        if (checkinValue === null) return;
        saveInterval(SettingKey.SiteCheckinInterval, checkinValue, setCheckinBaseline);
    };

    const handleSyncAll = () => {
        syncAllSites.mutate(undefined, {
            onSuccess: () => toast.success(t('siteSync.success')),
            onError: (error) => {
                const message = translateSiteMessage(
                    tSite,
                    getErrorMessage(error, t('siteSync.failed')),
                );
                toast.error(message || t('siteSync.failed'));
            },
        });
    };

    const handleCheckinAll = () => {
        checkinAllSites.mutate(undefined, {
            onSuccess: () => toast.success(t('siteCheckin.success')),
            onError: (error) => {
                const message = translateSiteMessage(
                    tSite,
                    getErrorMessage(error, t('siteCheckin.failed')),
                );
                toast.error(message || t('siteCheckin.failed'));
            },
        });
    };

    const loading = settingsLoading && !settings;
    const never = t('never');

    return (
        <div className="space-y-5 rounded-3xl border border-border bg-card p-6">
            <div className="flex items-start gap-3">
                <span className="flex size-8 shrink-0 items-center justify-center rounded-xl bg-teal-500/12 text-teal-500 ring-1 ring-teal-500/20 dark:text-teal-400">
                    <CalendarSync className="size-4" />
                </span>
                <div className="min-w-0">
                    <h2 className="text-lg font-bold tracking-tight text-card-foreground">{t('title')}</h2>
                    <p className="mt-1 text-xs text-muted-foreground">{t('description')}</p>
                </div>
            </div>

            {settingsError ? (
                <div className="rounded-xl border border-destructive/30 bg-destructive/5 px-3 py-2 text-xs text-destructive">
                    {t('loadFailed')}
                </div>
            ) : null}

            <div className="space-y-3">
                <TaskRow
                    icon={Globe2}
                    label={t('siteSync.label')}
                    description={t('siteSync.description')}
                    intervalLabel={t('intervalLabel')}
                    intervalPlaceholder={t('intervalPlaceholder')}
                    value={syncValue ?? ''}
                    baseline={syncBaseline}
                    error={syncError}
                    saving={savingKey === SettingKey.SiteSyncInterval && setSetting.isPending}
                    saveDisabled={setSetting.isPending}
                    loading={loading}
                    lastLabel={t('last')}
                    lastTime={formatDateTime(lastSyncTime, never)}
                    saveLabel={t('intervalSave')}
                    savingLabel={t('intervalSaving')}
                    runLabel={t('siteSync.button')}
                    pendingLabel={t('siteSync.pending')}
                    running={syncAllSites.isPending}
                    runIcon={RefreshCw}
                    onChange={(value) => {
                        setSyncValue(value);
                        if (syncError) setSyncError(null);
                    }}
                    onBlur={handleSyncBlur}
                    onSave={handleSaveSync}
                    onRun={handleSyncAll}
                />
                <TaskRow
                    icon={CalendarCheck2}
                    label={t('siteCheckin.label')}
                    description={t('siteCheckin.description')}
                    intervalLabel={t('intervalLabel')}
                    intervalPlaceholder={t('intervalPlaceholder')}
                    value={checkinValue ?? ''}
                    baseline={checkinBaseline}
                    error={checkinError}
                    saving={savingKey === SettingKey.SiteCheckinInterval && setSetting.isPending}
                    saveDisabled={setSetting.isPending}
                    loading={loading}
                    lastLabel={t('last')}
                    lastTime={formatDateTime(lastCheckinTime, never)}
                    saveLabel={t('intervalSave')}
                    savingLabel={t('intervalSaving')}
                    runLabel={t('siteCheckin.button')}
                    pendingLabel={t('siteCheckin.pending')}
                    running={checkinAllSites.isPending}
                    runIcon={CalendarCheck2}
                    onChange={(value) => {
                        setCheckinValue(value);
                        if (checkinError) setCheckinError(null);
                    }}
                    onBlur={handleCheckinBlur}
                    onSave={handleSaveCheckin}
                    onRun={handleCheckinAll}
                />
            </div>
        </div>
    );
}
