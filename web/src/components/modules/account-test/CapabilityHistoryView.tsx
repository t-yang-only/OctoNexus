import { Clock3, Eye, History, Loader2, Trash2 } from 'lucide-react';
import { useTranslations } from 'use-intl';
import type { CapabilityHistory, CapabilityHistoryBatch } from '@/api/account-test';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import {
    capabilityVerdictTone,
    formatDate,
    formatPercent,
    toneChipClass,
    toneTextClass,
} from './utils';

export function CapabilityHistoryView({
    history,
    loading,
    onOpenBatch,
    onDeleteBatch,
    onClear,
    deletingId,
}: {
    history?: CapabilityHistory;
    loading: boolean;
    onOpenBatch: (batch: CapabilityHistoryBatch) => void;
    onDeleteBatch: (batchId: string) => void;
    onClear: () => void;
    deletingId?: string | null;
}) {
    const t = useTranslations('accountTest');
    const batches = history?.batches ?? [];

    return (
        <div className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-3xl border border-border/70 bg-card/65 p-4">
                <div className="flex items-start gap-3">
                    <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary">
                        <History className="size-5" />
                    </span>
                    <div>
                        <h2 className="text-sm font-semibold">{t('capability.history.title')}</h2>
                        <p className="mt-0.5 text-xs text-muted-foreground">{t('capability.history.description')}</p>
                    </div>
                </div>
                {batches.length > 0 ? (
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="rounded-xl text-rose-600 dark:text-rose-300"
                        onClick={() => {
                            if (window.confirm(t('history.clearConfirm'))) onClear();
                        }}
                    >
                        <Trash2 />
                        {t('history.clear')}
                    </Button>
                ) : null}
            </div>

            {loading ? (
                <div className="flex items-center justify-center gap-2 rounded-3xl border border-dashed border-border/70 py-14 text-sm text-muted-foreground">
                    <Loader2 className="size-4 animate-spin" />
                    {t('history.loading')}
                </div>
            ) : batches.length === 0 ? (
                <div className="rounded-3xl border border-dashed border-border/70 px-4 py-14 text-center">
                    <History className="mx-auto size-8 text-muted-foreground/50" />
                    <p className="mt-3 text-sm font-medium">{t('history.emptyTitle')}</p>
                    <p className="mt-1 text-xs text-muted-foreground">{t('capability.history.empty')}</p>
                </div>
            ) : (
                <div className="space-y-3">
                    {batches.map((batch) => (
                        <div key={batch.id} className="rounded-3xl border border-border/70 bg-card/75 p-4 shadow-2xs">
                            <div className="flex flex-wrap items-start justify-between gap-3">
                                <div className="flex flex-wrap items-center gap-2">
                                    <span className="inline-flex items-center gap-1.5 text-sm font-semibold">
                                        <Clock3 className="size-3.5 text-muted-foreground" />
                                        {formatDate(batch.created_at)}
                                    </span>
                                    <Badge variant="outline" className="border-border/70 bg-muted/40 text-[10px] font-normal">
                                        {t('capability.history.items', { count: batch.items.length })}
                                    </Badge>
                                    <Badge variant="outline" className="border-border/70 bg-muted/40 text-[10px] font-normal">
                                        {t('capability.history.cases', { count: batch.case_ids?.length ?? batch.items[0]?.case_ids?.length ?? 0 })}
                                    </Badge>
                                    {batch.effort ? (
                                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[10px] font-normal">
                                            {t('history.effort', { effort: batch.effort })}
                                        </Badge>
                                    ) : null}
                                </div>
                                <div className="flex items-center gap-1.5">
                                    <Button
                                        type="button"
                                        variant="outline"
                                        size="sm"
                                        className="h-8 rounded-xl px-3 text-xs"
                                        onClick={() => onOpenBatch(batch)}
                                    >
                                        <Eye />
                                        {t('history.view')}
                                    </Button>
                                    <Button
                                        type="button"
                                        variant="ghost"
                                        size="icon-sm"
                                        className="text-muted-foreground hover:text-rose-500"
                                        disabled={deletingId === batch.id}
                                        onClick={() => onDeleteBatch(batch.id)}
                                        title={t('history.delete')}
                                    >
                                        {deletingId === batch.id ? <Loader2 className="animate-spin" /> : <Trash2 />}
                                    </Button>
                                </div>
                            </div>
                            <div className="mt-3 grid gap-1.5 sm:grid-cols-2">
                                {batch.items.map((item) => {
                                    const tone = capabilityVerdictTone(item.aggregate.verdict);
                                    return (
                                        <div
                                            key={item.id}
                                            className="flex items-center justify-between gap-2 rounded-2xl border border-border/55 bg-background/35 px-3 py-2 text-xs"
                                        >
                                            <div className="min-w-0">
                                                <div className="truncate font-medium">
                                                    {item.channel_name || `#${item.channel_id}`}
                                                    <span className="mx-1.5 text-muted-foreground/50">·</span>
                                                    <span className="font-normal text-muted-foreground">{item.key_name}</span>
                                                </div>
                                                <div className="mt-0.5 truncate text-[11px] text-muted-foreground">
                                                    {item.model} · {t('capability.card.completed', { completed: item.aggregate.completed_cases, total: item.aggregate.total_cases })}
                                                </div>
                                            </div>
                                            <span className={cn('inline-flex shrink-0 items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium', toneChipClass[tone])}>
                                                {t(`capability.verdict.${item.aggregate.verdict}`)}
                                                {item.aggregate.score != null ? (
                                                    <span className={cn('tabular-nums', toneTextClass[tone])}> · {formatPercent(item.aggregate.score)}</span>
                                                ) : null}
                                            </span>
                                        </div>
                                    );
                                })}
                            </div>
                        </div>
                    ))}
                </div>
            )}
        </div>
    );
}
