import { useEffect, useState } from 'react';
import {
    AlertTriangle,
    CheckCircle2,
    ChevronDown,
    ChevronUp,
    CircleSlash,
    Clock3,
    Fingerprint,
    Gauge,
    Hash,
    Loader2,
    RefreshCw,
    ShieldAlert,
    Sparkles,
    XCircle,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Progress } from '@/components/ui/progress';
import { cn } from '@/lib/utils';
import {
    formatDurationMs,
    formatLatency,
    formatNumber,
    formatPercent,
    toneBarClass,
    toneChipClass,
    toneTextClass,
    verdictTone,
    type TFunction,
    type RunItem,
} from './utils';
import type { FingerprintSample } from '@/api/account-test';

function Elapsed({ startedAt }: { startedAt?: number }) {
    const [now, setNow] = useState(() => Date.now());
    useEffect(() => {
        const timer = window.setInterval(() => setNow(Date.now()), 500);
        return () => window.clearInterval(timer);
    }, []);
    const seconds = startedAt ? Math.max(0, Math.floor((now - startedAt) / 1000)) : 0;
    return <span className="tabular-nums">{seconds}s</span>;
}

function sampleStatusLabel(status: string, t: TFunction): string {
    if (status === 'completed' || status === 'complete' || status === 'truncated') {
        return t('card.samples.status.completed');
    }
    if (status === 'failed') return t('card.samples.status.failed');
    if (status === 'cancelled') return t('card.samples.status.cancelled');
    if (status === 'running') return t('card.samples.status.running');
    return t('card.samples.status.queued');
}

function SampleRow({
    sample,
    t,
}: {
    sample: FingerprintSample;
    t: TFunction;
}) {
    const ratio = sample.expected_count > 0
        ? Math.min(100, Math.round((sample.accepted_count / sample.expected_count) * 100))
        : 0;
    const completed = sample.status === 'completed' || sample.status === 'complete' || sample.status === 'truncated';
    const failed = sample.status === 'failed' || sample.status === 'cancelled';
    return (
        <div className="rounded-2xl border border-border/60 bg-background/40 p-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-sm font-medium">
                    <span className="flex size-6 items-center justify-center rounded-lg bg-muted/70 text-[11px] font-semibold text-muted-foreground">
                        {sample.index + 1}
                    </span>
                    <span>{t('card.samples.challenge', { index: sample.index + 1 })}</span>
                    {sample.lang ? (
                        <Badge variant="outline" className="border-border/70 text-[10px] font-normal uppercase">
                            {sample.lang}
                        </Badge>
                    ) : null}
                </div>
                <div className="flex items-center gap-2 text-xs text-muted-foreground">
                    {sample.ttft_ms != null ? (
                        <span className="inline-flex items-center gap-1 tabular-nums">
                            <Clock3 className="size-3" />
                            {formatLatency(sample.ttft_ms)}
                        </span>
                    ) : null}
                    {sample.response_model ? (
                        <span className="max-w-[220px] truncate" title={sample.response_model}>
                            {sample.response_model}
                        </span>
                    ) : null}
                    <span
                        className={cn(
                            'inline-flex items-center gap-1 rounded-full border px-2 py-0.5',
                            completed && 'border-emerald-500/25 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300',
                            failed && 'border-rose-500/25 bg-rose-500/10 text-rose-600 dark:text-rose-300',
                            !completed && !failed && 'border-border/70 text-muted-foreground',
                        )}
                    >
                        {completed ? <CheckCircle2 className="size-3" /> : failed ? <XCircle className="size-3" /> : null}
                        {sampleStatusLabel(sample.status, t)}
                    </span>
                </div>
            </div>
            <div className="mt-2 flex items-center gap-3">
                <Progress value={ratio} className="h-1.5 flex-1" />
                <span className="w-24 text-right text-xs tabular-nums text-muted-foreground">
                    {t('card.samples.accepted', {
                        accepted: sample.accepted_count,
                        expected: sample.expected_count,
                    })}
                </span>
            </div>
            {sample.error ? (
                <p className="mt-2 rounded-xl border border-rose-500/20 bg-rose-500/8 px-2.5 py-1.5 text-xs leading-relaxed text-rose-600 dark:text-rose-300">
                    {sample.error}
                </p>
            ) : null}
            {sample.prompt || sample.raw_reply ? (
                <details className="mt-2 text-xs text-muted-foreground">
                    <summary className="cursor-pointer select-none text-[11px] font-medium text-muted-foreground/80 hover:text-foreground">
                        {t('card.samples.detail')}
                    </summary>
                    <div className="mt-2 space-y-2">
                        {sample.prompt ? (
                            <div>
                                <div className="mb-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground/70">
                                    {t('card.samples.prompt')}
                                </div>
                                <pre className="max-h-32 overflow-auto whitespace-pre-wrap break-words rounded-xl bg-muted/45 p-2.5 font-sans text-[11px] leading-relaxed text-foreground/80">
                                    {sample.prompt}
                                </pre>
                            </div>
                        ) : null}
                        {sample.raw_reply ? (
                            <div>
                                <div className="mb-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground/70">
                                    {t('card.samples.rawReply')}
                                </div>
                                <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-xl bg-muted/45 p-2.5 font-mono text-[11px] leading-relaxed text-foreground/80">
                                    {sample.raw_reply}
                                </pre>
                            </div>
                        ) : null}
                    </div>
                </details>
            ) : null}
        </div>
    );
}

export function RunningCard({ item, t, hintKey }: { item: RunItem; t: TFunction; hintKey?: string }) {
    return (
        <div className="rounded-3xl border border-border/70 bg-card/80 p-4 text-card-foreground shadow-2xs sm:p-5">
            <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-sm font-semibold">{item.target.channel_name}</span>
                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[11px] font-normal">
                            {item.target.key_name}
                        </Badge>
                    </div>
                    <p className="mt-1 truncate text-xs text-muted-foreground">{item.target.model}</p>
                </div>
                <span className="inline-flex items-center gap-1.5 rounded-full border border-primary/25 bg-primary/10 px-2.5 py-1 text-[11px] font-medium text-primary">
                    <Loader2 className="size-3 animate-spin" />
                    {item.status === 'queued' ? t('card.status.queued') : t('card.status.running')}
                    {item.status === 'running' && item.startedAt ? (
                        <>
                            <span className="text-primary/50">·</span>
                            <Elapsed startedAt={item.startedAt} />
                        </>
                    ) : null}
                </span>
            </div>
            {item.status === 'running' ? (
                <div className="mt-4 space-y-2">
                    <div className="relative h-1.5 overflow-hidden rounded-full bg-primary/15">
                        <div className="absolute inset-y-0 left-0 w-1/3 animate-pulse rounded-full bg-primary/70" />
                    </div>
                    <p className="text-[11px] text-muted-foreground">{t(hintKey ?? 'card.runningHint')}</p>
                </div>
            ) : (
                <p className="mt-3 text-[11px] text-muted-foreground">{t('card.queuedHint')}</p>
            )}
        </div>
    );
}

export function FailedCard({
    item,
    t,
    onRetry,
    retrying,
}: {
    item: RunItem;
    t: TFunction;
    onRetry?: () => void;
    retrying?: boolean;
}) {
    const cancelled = item.status === 'cancelled';
    const message = item.error || item.result?.error || (cancelled ? t('card.cancelled') : t('card.failed'));
    return (
        <div className="rounded-3xl border border-border/70 bg-card/80 p-4 text-card-foreground shadow-2xs sm:p-5">
            <div className="flex items-start justify-between gap-3">
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-sm font-semibold">{item.target.channel_name}</span>
                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[11px] font-normal">
                            {item.target.key_name}
                        </Badge>
                    </div>
                    <p className="mt-1 truncate text-xs text-muted-foreground">{item.target.model}</p>
                </div>
                <span
                    className={cn(
                        'inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-medium',
                        cancelled
                            ? 'border-border/70 bg-muted/40 text-muted-foreground'
                            : 'border-rose-500/30 bg-rose-500/12 text-rose-600 dark:text-rose-300',
                    )}
                >
                    {cancelled ? <CircleSlash className="size-3" /> : <AlertTriangle className="size-3" />}
                    {cancelled ? t('card.status.cancelled') : t('card.status.failed')}
                </span>
            </div>
            <p className={cn('mt-3 break-words rounded-2xl px-3 py-2 text-xs leading-relaxed', cancelled ? 'bg-muted/40 text-muted-foreground' : 'bg-rose-500/8 text-rose-600 dark:text-rose-300')}>
                {message}
            </p>
            {item.result?.samples?.length ? (
                <details className="mt-3 text-xs text-muted-foreground">
                    <summary className="cursor-pointer select-none text-[11px] font-medium hover:text-foreground">
                        {t('card.samples.title', { completed: item.result.samples.filter((s) => s.status === 'completed').length, total: item.result.samples.length })}
                    </summary>
                    <div className="mt-2 space-y-2">
                        {item.result.samples.map((sample) => (
                            <SampleRow key={sample.index} sample={sample} t={t} />
                        ))}
                    </div>
                </details>
            ) : null}
            {item.result?.samples?.length ? null : onRetry ? (
                <div className="mt-3">
                    <Button type="button" variant="outline" size="sm" onClick={onRetry} disabled={retrying}>
                        {retrying ? <Loader2 className="animate-spin" /> : <RefreshCw />}
                        {t('card.retry')}
                    </Button>
                </div>
            ) : null}
        </div>
    );
}

export function FingerprintCard({
    item,
    onRetry,
    retrying,
}: {
    item: RunItem;
    onRetry?: () => void;
    retrying?: boolean;
}) {
    const t = useTranslations('accountTest');
    const [showAllCandidates, setShowAllCandidates] = useState(false);
    const fp = item.result;

    if (item.status === 'queued' || item.status === 'running') {
        return <RunningCard item={item} t={t} />;
    }
    if (!fp || fp.status !== 'completed' || !fp.decision) {
        return <FailedCard item={item} t={t} onRetry={onRetry} retrying={retrying} />;
    }

    const verdict = fp.match_verdict;
    const tone = verdictTone(verdict);
    const topCandidates = fp.candidates.slice(0, 3);
    const shownCandidates = showAllCandidates ? fp.candidates : topCandidates;
    const completedSamples = fp.samples.filter((sample) => sample.status === 'completed').length;
    const probabilityAvailable = fp.probability_status === 'reference_calibrated' && fp.probability != null;
    const verdictLabel = verdict ? t(`card.verdict.${verdict}`) : t('card.verdict.neutral');
    const decisionUnscorable = fp.decision === 'unscorable' || fp.decision === 'not_model';

    return (
        <div className="rounded-3xl border border-border/70 bg-card/80 p-4 text-card-foreground shadow-2xs sm:p-5">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-sm font-semibold">{fp.channel_name || item.target.channel_name}</span>
                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[11px] font-normal">
                            {fp.key_name || item.target.key_name}
                        </Badge>
                    </div>
                    <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                        <span className="inline-flex min-w-0 items-center gap-1">
                            <span className="shrink-0">{t('card.requested')}:</span>
                            <strong className="max-w-[220px] truncate font-medium text-foreground/85">{fp.model}</strong>
                        </span>
                        {fp.response_models.length > 0 ? (
                            <span className="inline-flex min-w-0 items-center gap-1">
                                <span className="shrink-0">{t('card.returned')}:</span>
                                <strong className="max-w-[260px] truncate font-medium text-foreground/85" title={fp.response_models.join(', ')}>
                                    {fp.response_models.join(', ')}
                                </strong>
                            </span>
                        ) : null}
                    </div>
                </div>
                <div className="flex items-center gap-2">
                    <span
                        className={cn(
                            'inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-medium',
                            toneChipClass[tone],
                        )}
                    >
                        {tone === 'ok' ? (
                            <CheckCircle2 className="size-3" />
                        ) : tone === 'danger' ? (
                            <ShieldAlert className="size-3" />
                        ) : (
                            <AlertTriangle className="size-3" />
                        )}
                        {verdictLabel}
                    </span>
                    {onRetry ? (
                        <Button type="button" variant="ghost" size="icon-xs" onClick={onRetry} disabled={retrying} title={t('card.retry')}>
                            {retrying ? <Loader2 className="animate-spin" /> : <RefreshCw />}
                        </Button>
                    ) : null}
                </div>
            </div>

            {decisionUnscorable ? (
                <div className="mt-4 flex items-center gap-2 rounded-2xl border border-border/70 bg-muted/35 px-3 py-3 text-sm">
                    {fp.decision === 'not_model' ? (
                        <ShieldAlert className="size-4 shrink-0 text-rose-500" />
                    ) : (
                        <Fingerprint className="size-4 shrink-0 text-muted-foreground" />
                    )}
                    <span className="font-medium">{verdictLabel}</span>
                    <span className="text-xs text-muted-foreground">
                        {fp.decision === 'not_model' ? t('card.notModelHint') : t('card.unscorableHint')}
                    </span>
                </div>
            ) : (
                <div className="mt-4 rounded-2xl border border-border/70 bg-background/45 p-3.5 sm:p-4">
                    <div className="flex flex-wrap items-end justify-between gap-3">
                        <div className="min-w-0">
                            <div className="flex items-center gap-1.5 text-[10px] font-semibold uppercase tracking-[0.16em] text-muted-foreground/80">
                                <Sparkles className="size-3" />
                                {t('card.prediction')}
                            </div>
                            <div className="mt-1 truncate text-lg font-bold tracking-tight sm:text-xl">
                                {fp.prediction_name || fp.prediction_id || '—'}
                            </div>
                            {fp.family_prediction_name ? (
                                <div className="mt-0.5 text-[11px] text-muted-foreground">
                                    {t('card.family', { family: fp.family_prediction_name })}
                                </div>
                            ) : null}
                        </div>
                        <div className="text-right">
                            <div className={cn('text-2xl font-bold tabular-nums tracking-tight', toneTextClass[tone])}>
                                {probabilityAvailable ? formatPercent(fp.probability) : t('card.probUnavailable')}
                            </div>
                            <div className="text-[10px] text-muted-foreground">
                                {probabilityAvailable ? t('card.probabilityHint') : t('card.probabilityUnavailableHint')}
                            </div>
                        </div>
                    </div>
                    {probabilityAvailable ? (
                        <div className="mt-3 h-1.5 overflow-hidden rounded-full bg-muted/70">
                            <div
                                className={cn('h-full rounded-full transition-all', toneBarClass[tone])}
                                style={{ width: `${Math.max(2, Math.min(100, (fp.probability ?? 0) * 100))}%` }}
                            />
                        </div>
                    ) : null}
                    {topCandidates.length > 0 ? (
                        <div className="mt-3">
                            <div className="mb-1.5 flex items-center justify-between text-[11px] text-muted-foreground">
                                <span>{t('card.candidates')}</span>
                                {fp.candidates.length > 3 ? (
                                    <button
                                        type="button"
                                        className="inline-flex items-center gap-1 text-[11px] font-medium text-primary hover:underline"
                                        onClick={() => setShowAllCandidates((value) => !value)}
                                    >
                                        {showAllCandidates ? t('card.showLess') : t('card.showAll', { count: fp.candidates.length })}
                                        {showAllCandidates ? <ChevronUp className="size-3" /> : <ChevronDown className="size-3" />}
                                    </button>
                                ) : null}
                            </div>
                            <ol className={cn('space-y-1', showAllCandidates && 'max-h-64 overflow-y-auto pr-1')}>
                                {shownCandidates.map((candidate, index) => (
                                    <li
                                        key={candidate.model_id}
                                        className="flex items-center gap-2 rounded-xl px-1.5 py-1 text-xs transition-colors hover:bg-muted/40"
                                    >
                                        <span className="flex size-5 shrink-0 items-center justify-center rounded-md bg-muted/70 text-[10px] font-semibold text-muted-foreground">
                                            {index + 1}
                                        </span>
                                        <span className="min-w-0 flex-1 truncate font-medium" title={`${candidate.name} (${candidate.family})`}>
                                            {candidate.name}
                                        </span>
                                        <span className="shrink-0 text-[10px] text-muted-foreground">{candidate.family}</span>
                                        <span className="w-14 shrink-0 text-right tabular-nums text-muted-foreground">
                                            {candidate.probability != null ? formatPercent(candidate.probability) : formatNumber(candidate.score, 2)}
                                        </span>
                                    </li>
                                ))}
                            </ol>
                        </div>
                    ) : null}
                </div>
            )}

            <div className="mt-3 flex flex-wrap items-center gap-1.5">
                {!decisionUnscorable ? (
                    <span className="inline-flex items-center gap-1 rounded-full border border-emerald-500/25 bg-emerald-500/10 px-2 py-0.5 text-[10px] font-medium text-emerald-600 dark:text-emerald-300">
                        <CheckCircle2 className="size-3" />
                        {t('card.sequencePassed')}
                    </span>
                ) : null}
                {fp.used_outputs < 3 ? (
                    <span className={cn('inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium', toneChipClass.warn)}>
                        <AlertTriangle className="size-3" />
                        {t('card.warning.partial_samples')}
                    </span>
                ) : null}
                {fp.warnings
                    .filter((warning) => warning !== 'partial_samples')
                    .map((warning) => (
                        <span
                            key={warning}
                            className={cn('inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium', toneChipClass.warn)}
                        >
                            <AlertTriangle className="size-3" />
                            {t(`card.warning.${warning}`)}
                        </span>
                    ))}
            </div>

            <div className="mt-4 grid grid-cols-2 gap-2 sm:grid-cols-4">
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="flex items-center gap-1 text-[10px] uppercase tracking-wide text-muted-foreground">
                        <Clock3 className="size-3" />
                        {t('card.metrics.duration')}
                    </div>
                    <div className="mt-0.5 text-sm font-semibold tabular-nums">{formatDurationMs(fp.duration_ms)}</div>
                </div>
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="flex items-center gap-1 text-[10px] uppercase tracking-wide text-muted-foreground">
                        <Gauge className="size-3" />
                        {t('card.metrics.ttft')}
                    </div>
                    <div className="mt-0.5 text-sm font-semibold tabular-nums">{formatLatency(fp.median_ttft_ms)}</div>
                </div>
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="flex items-center gap-1 text-[10px] uppercase tracking-wide text-muted-foreground">
                        <Hash className="size-3" />
                        {t('card.metrics.samples')}
                    </div>
                    <div className="mt-0.5 text-sm font-semibold tabular-nums">{fp.used_outputs}/3</div>
                </div>
                <div className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2">
                    <div className="flex items-center gap-1 text-[10px] uppercase tracking-wide text-muted-foreground">
                        <Fingerprint className="size-3" />
                        {t('card.metrics.speed')}
                    </div>
                    <div className="mt-0.5 text-sm font-semibold tabular-nums">
                        {fp.median_tokens_per_second != null
                            ? `${fp.speed_estimated ? '~' : ''}${formatNumber(fp.median_tokens_per_second, 0)} tok/s`
                            : '—'}
                    </div>
                </div>
            </div>

            {fp.samples.length > 0 ? (
                <details className="group mt-4 rounded-2xl border border-border/60 bg-background/25">
                    <summary className="flex cursor-pointer select-none items-center justify-between gap-2 px-3 py-2.5 text-xs font-medium">
                        <span className="inline-flex items-center gap-2">
                            <Fingerprint className="size-3.5 text-primary" />
                            {t('card.samples.title')}
                            <span className="text-[11px] font-normal text-muted-foreground">
                                {t('card.samples.completed', { completed: completedSamples, total: fp.samples.length })}
                            </span>
                        </span>
                        <ChevronDown className="size-3.5 text-muted-foreground transition-transform group-open:rotate-180" />
                    </summary>
                    <div className="space-y-2 border-t border-border/50 p-3">
                        {fp.samples.map((sample) => (
                            <SampleRow key={sample.index} sample={sample} t={t} />
                        ))}
                        {fp.detector_built_at || fp.detector_model_count ? (
                            <p className="px-1 pt-1 text-[10px] text-muted-foreground/80">
                                {t('card.referenceMeta', {
                                    count: fp.detector_model_count ?? '—',
                                    date: fp.detector_built_at ? fp.detector_built_at.slice(0, 10) : '—',
                                })}
                            </p>
                        ) : null}
                    </div>
                </details>
            ) : null}
        </div>
    );
}
