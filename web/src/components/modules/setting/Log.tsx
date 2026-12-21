import { useState } from 'react';
import { Database, Eraser, ScrollText, Trash2 } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useCleanupLogs, useClearLogs, useLogStats } from '@/api/log';
import { Button } from '@/components/ui/button';
import { ConfirmDialog } from '@/components/common/ConfirmDialog';
import { toast } from 'sonner';

// formatTimestamp 把 Unix 秒转换为本地日期时间, 无记录时占位。
function formatTimestamp(value: number | undefined) {
    if (!value) return '--';
    const date = new Date(value * 1000);
    if (Number.isNaN(date.getTime())) return '--';
    return date.toLocaleString();
}

// SettingLog 展示持久化日志的存量、保留设置与手动清理入口, 并提供带确认的清空历史操作。
export function SettingLog() {
    const t = useTranslations('setting');
    const { data: stats, isLoading, error } = useLogStats();
    const cleanupLogs = useCleanupLogs();
    const clearLogs = useClearLogs();
    const [confirmClearOpen, setConfirmClearOpen] = useState(false);

    const retentionKeepForever = stats !== undefined && stats.retention <= 0;
    const cleanupDisabled = cleanupLogs.isPending || retentionKeepForever;

    const handleCleanup = () => {
        cleanupLogs.mutate(undefined, {
            onSuccess: (result) => {
                toast.success(t('log.retention.cleanupSuccess', { count: result.deleted }));
            },
            onError: (cause) => {
                toast.error(t('log.retention.cleanupFailed'), {
                    description: cause instanceof Error ? cause.message : undefined,
                });
            },
        });
    };

    const handleClear = () => {
        clearLogs.mutate(undefined, {
            onSuccess: (result) => {
                setConfirmClearOpen(false);
                toast.success(t('log.clearSuccess', { count: result.deleted }));
            },
            onError: (cause) => {
                toast.error(t('log.clearFailed'), {
                    description: cause instanceof Error ? cause.message : undefined,
                });
            },
        });
    };

    return (
        <div className="space-y-5 rounded-3xl border border-border bg-card p-6">
            <h2 className="flex items-center gap-2.5 text-lg font-bold tracking-tight text-card-foreground">
                <span className="flex size-8 items-center justify-center rounded-xl bg-rose-500/12 text-rose-500 ring-1 ring-rose-500/20 dark:text-rose-400">
                    <ScrollText className="size-4" />
                </span>
                {t('log.title')}
            </h2>

            {/* 日志存量与保留天数 */}
            <div className="flex items-start justify-between gap-4">
                <div className="flex min-w-0 items-start gap-3">
                    <Database className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
                    <div className="flex min-w-0 flex-col gap-1">
                        <span className="text-sm font-medium">{t('log.storage.label')}</span>
                        {stats ? (
                            <div className="grid grid-cols-1 gap-x-4 gap-y-1 text-xs text-muted-foreground sm:grid-cols-2">
                                <span>{t('log.storage.total')}: <span className="font-medium tabular-nums text-card-foreground">{stats.total.toLocaleString()}</span></span>
                                <span>{t('log.storage.oldest')}: <span className="tabular-nums text-card-foreground">{formatTimestamp(stats.oldest_at)}</span></span>
                                <span>{t('log.storage.newest')}: <span className="tabular-nums text-card-foreground">{formatTimestamp(stats.newest_at)}</span></span>
                                <span>
                                    {t('log.storage.retention')}:{' '}
                                    <span className="font-medium text-card-foreground">
                                        {stats.retention > 0
                                            ? t('log.storage.retentionDays', { days: stats.retention })
                                            : t('log.storage.keepForever')}
                                    </span>
                                </span>
                            </div>
                        ) : isLoading ? (
                            <span className="text-xs text-muted-foreground">{t('log.storage.loading')}</span>
                        ) : error ? (
                            <span className="text-xs text-destructive">{t('log.storage.unavailable')}</span>
                        ) : null}
                    </div>
                </div>
                <span title={retentionKeepForever ? t('log.retention.keepForeverHint') : undefined}>
                    <Button
                        variant="outline"
                        size="sm"
                        onClick={handleCleanup}
                        disabled={cleanupDisabled}
                        className="rounded-xl"
                    >
                        <Eraser className="size-4" />
                        {cleanupLogs.isPending ? t('log.retention.cleaning') : t('log.retention.cleanup')}
                    </Button>
                </span>
            </div>

            {/* 清空历史日志 */}
            <div className="flex items-center justify-between gap-4">
                <div className="flex items-center gap-3">
                    <Trash2 className="size-5 shrink-0 text-muted-foreground" />
                    <div className="flex flex-col">
                        <span className="text-sm font-medium">{t('log.clear.label')}</span>
                        <span className="text-xs text-muted-foreground">{t('log.clear.detail')}</span>
                    </div>
                </div>
                <Button
                    variant="destructive"
                    size="sm"
                    onClick={() => setConfirmClearOpen(true)}
                    disabled={clearLogs.isPending}
                    className="rounded-xl"
                >
                    {clearLogs.isPending ? t('log.clear.clearing') : t('log.clear.button')}
                </Button>
            </div>

            <ConfirmDialog
                open={confirmClearOpen}
                onOpenChange={(open) => {
                    if (!clearLogs.isPending) setConfirmClearOpen(open);
                }}
                title={t('log.clear.confirmTitle')}
                description={t('log.clear.confirmDescription')}
                confirmLabel={clearLogs.isPending ? t('log.clear.clearing') : t('log.clear.confirm')}
                cancelLabel={t('log.clear.cancel')}
                pending={clearLogs.isPending}
                onConfirm={handleClear}
            />
        </div>
    );
}
