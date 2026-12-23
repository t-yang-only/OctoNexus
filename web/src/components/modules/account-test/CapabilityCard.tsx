import { useMemo, useState } from 'react';
import {
    AlertTriangle,
    CheckCircle2,
    ChevronDown,
    Clock3,
    Download,
    FileText,
    ListChecks,
    Loader2,
    RefreshCw,
    ShieldAlert,
    Sparkles,
    XCircle,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import type {
    CapabilityCatalog,
    CapabilityCategory,
    CapabilityScoreCheck,
} from '@/api/account-test';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { FailedCard, RunningCard } from './FingerprintCard';
import {
    capabilityScoreTone,
    capabilitySuiteTone,
    capabilityVerdictTone,
    formatDurationMs,
    formatPercent,
    toneBarClass,
    toneChipClass,
    toneTextClass,
    type RunItem,
    type TFunction,
} from './utils';

function capabilityCaseLabel(
    t: TFunction,
    caseId: string,
    fallback?: string,
): string {
    const key = `capability.cases.${caseId}`;
    try {
        return t(key);
    } catch {
        return fallback ?? caseId;
    }
}

function scoreStatusLabel(status: string, t: TFunction): string {
    return t(`capability.grading.${status}`);
}

function formatAnswerStatus(value: string | null | undefined, t: TFunction): string {
    if (!value) return '—';
    return t(`capability.grading.${value === 'unavailable' ? 'answerUnavailable' : value === 'passed' ? 'answerPassed' : value === 'partial' ? 'answerPartial' : 'answerFailed'}`);
}

function standaloneHtmlDocument(reply?: string): string | null {
    if (!reply) return null;
    let text = reply.trim();
    const fenced = text.match(/^```(?:html)?\s*\n?([\s\S]*?)\n?```$/i);
    if (fenced) text = (fenced[1] ?? '').trim();
    return /^(?:<!doctype\s+html\b|<html[\s>]|<svg[\s>])/i.test(text) ? text : null;
}

function CategoryBreakdown({ categories }: { categories: CapabilityCategory[] }) {
    const t = useTranslations('accountTest');
    if (categories.length === 0) return null;
    return (
        <div className="mt-3">
            <div className="mb-1.5 flex items-center justify-between text-[11px] text-muted-foreground">
                <span className="inline-flex items-center gap-1.5 font-medium">
                    <ListChecks className="size-3" />
                    {t('capability.card.categories')}
                </span>
            </div>
            <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
                {categories.map((category) => {
                    const tone = capabilityVerdictTone(category.verdict);
                    const pct = category.score != null ? Math.round(category.score * 100) : 0;
                    return (
                        <div
                            key={category.suite}
                            className="rounded-2xl border border-border/60 bg-background/35 px-3 py-2"
                        >
                            <div className="flex items-center justify-between gap-2">
                                <span className={cn('rounded-full border px-1.5 py-0.5 text-[9px] font-medium', capabilitySuiteTone(category.suite))}>
                                    {t(`capability.suites.${category.suite}`)}
                                </span>
                                <span className={cn('text-xs font-semibold tabular-nums', toneTextClass[tone])}>
                                    {category.score != null ? formatPercent(category.score) : t(`capability.verdict.${category.verdict}`)}
                                </span>
                            </div>
                            <div className="mt-1.5 h-1 overflow-hidden rounded-full bg-muted/70">
                                <div
                                    className={cn('h-full rounded-full transition-all', toneBarClass[tone])}
                                    style={{ width: `${Math.max(2, Math.min(100, pct))}%` }}
                                />
                            </div>
                            <div className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10px] text-muted-foreground tabular-nums">
                                <span>{t('capability.card.checks', { passed: category.passed_checks, total: category.total_checks })}</span>
                                <span>{t('capability.card.completed', { completed: category.completed_cases, total: category.total_cases })}</span>
                            </div>
                        </div>
                    );
                })}
            </div>
        </div>
    );
}

function CheckRow({ check, t }: { check: CapabilityScoreCheck; t: TFunction }) {
    const ruleLabel = t(`capability.gradeRules.${check.kind}`, { count: check.count ?? 0 });
    return (
        <li className="flex items-start gap-2 rounded-xl bg-muted/30 px-2.5 py-1.5 text-xs">
            {check.passed ? (
                <CheckCircle2 className="mt-0.5 size-3.5 shrink-0 text-emerald-500" />
            ) : (
                <XCircle className="mt-0.5 size-3.5 shrink-0 text-rose-500" />
            )}
            <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                    <span className="font-medium">
                        {check.passed ? t('capability.grading.checkPassed') : t('capability.grading.checkFailed')} · {ruleLabel}
                    </span>
                    {check.field ? (
                        <code className="rounded bg-background/70 px-1 py-0.5 text-[10px] text-muted-foreground">{check.field}</code>
                    ) : null}
                </div>
                {check.expected !== undefined || check.actual !== undefined ? (
                    <div className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-[11px] text-muted-foreground">
                        {check.expected !== undefined ? (
                            <span className="break-all">{t('capability.grading.expected', { value: check.expected })}</span>
                        ) : null}
                        {check.actual !== undefined ? (
                            <span className="break-all">{t('capability.grading.actual', { value: check.actual })}</span>
                        ) : null}
                    </div>
                ) : null}
            </div>
        </li>
    );
}

export function CapabilityCard({
    item,
    catalog,
    onRetry,
    retrying,
}: {
    item: RunItem;
    catalog?: CapabilityCatalog;
    onRetry?: () => void;
    retrying?: boolean;
}) {
    const t = useTranslations('accountTest');
    const [showAllChecks, setShowAllChecks] = useState(false);
    const catalogCases = useMemo(
        () => new Map((catalog?.cases ?? []).map((entry) => [entry.id, entry])),
        [catalog],
    );
    const result = item.capabilityRun;

    if (item.status === 'queued' || item.status === 'running') {
        return <RunningCard item={item} t={t} hintKey="capability.runningHint" />;
    }
    if (!result || result.status !== 'completed') {
        const failure = !result
            ? item
            : {
                  ...item,
                  error: result.error || item.error || (result.status === 'cancelled' ? t('card.cancelled') : t('capability.card.failed')),
              };
        return <FailedCard item={failure} t={t} onRetry={onRetry} retrying={retrying} />;
    }

    const aggregate = result.aggregate;
    const tone = capabilityVerdictTone(aggregate.verdict);
    const verdictLabel = t(`capability.verdict.${aggregate.verdict}`);
    const totalChecks = aggregate.total_checks;
    const completedCases = aggregate.completed_cases;

    return (
        <div className="rounded-3xl border border-border/70 bg-card/80 p-4 text-card-foreground shadow-2xs sm:p-5">
            <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-sm font-semibold">{result.channel_name || item.target.channel_name}</span>
                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[11px] font-normal">
                            {result.key_name || item.target.key_name}
                        </Badge>
                        <Badge variant="outline" className="border-border/70 bg-muted/40 text-[11px] font-normal">
                            {result.model || item.target.model}
                        </Badge>
                    </div>
                    <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                        <span className="inline-flex items-center gap-1">
                            <Clock3 className="size-3" />
                            {formatDurationMs(result.duration_ms)}
                        </span>
                        <span>{t('capability.card.completed', { completed: completedCases, total: aggregate.total_cases })}</span>
                        {aggregate.manual_cases > 0 ? (
                            <span>{t('capability.card.manualCases', { count: aggregate.manual_cases })}</span>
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

            <div className="mt-4 rounded-2xl border border-border/70 bg-background/45 p-3.5 sm:p-4">
                <div className="flex flex-wrap items-end justify-between gap-3">
                    <div className="min-w-0">
                        <div className="flex items-center gap-1.5 text-[10px] font-semibold uppercase tracking-[0.16em] text-muted-foreground/80">
                            <Sparkles className="size-3" />
                            {t('capability.card.aggregate')}
                        </div>
                        <div className="mt-1 flex items-baseline gap-2">
                            <span className={cn('text-2xl font-bold tabular-nums tracking-tight', toneTextClass[tone])}>
                                {aggregate.score != null ? formatPercent(aggregate.score) : '—'}
                            </span>
                            <span className="text-sm font-medium">{verdictLabel}</span>
                        </div>
                        <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
                            <span>{t('capability.card.checks', { passed: aggregate.passed_checks, total: totalChecks })}</span>
                            <span>{t('capability.card.passedCases', { count: aggregate.passed_cases })}</span>
                            {aggregate.partial_cases > 0 ? (
                                <span>{t('capability.card.partialCases', { count: aggregate.partial_cases })}</span>
                            ) : null}
                            {aggregate.invalid_cases + aggregate.too_long_cases + aggregate.failed_score_cases > 0 ? (
                                <span>{t('capability.card.failedCases', { count: aggregate.invalid_cases + aggregate.too_long_cases + aggregate.failed_score_cases })}</span>
                            ) : null}
                        </div>
                    </div>
                    <div className="grid grid-cols-2 gap-2 text-[11px]">
                        <div className="rounded-xl border border-border/60 bg-card/50 px-2.5 py-1.5">
                            <div className="text-[10px] text-muted-foreground">{t('capability.card.format')}</div>
                            <div className="mt-0.5 font-semibold tabular-nums">
                                {aggregate.format_total > 0 ? `${aggregate.format_passed}/${aggregate.format_total}` : '—'}
                            </div>
                        </div>
                        <div className="rounded-xl border border-border/60 bg-card/50 px-2.5 py-1.5">
                            <div className="text-[10px] text-muted-foreground">{t('capability.card.answer')}</div>
                            <div className="mt-0.5 font-semibold tabular-nums">
                                {aggregate.answer_total > 0 ? `${aggregate.answer_passed}/${aggregate.answer_total}` : '—'}
                            </div>
                        </div>
                    </div>
                </div>
                {aggregate.score != null ? (
                    <div className="mt-3 h-1.5 overflow-hidden rounded-full bg-muted/70">
                        <div
                            className={cn('h-full rounded-full transition-all', toneBarClass[tone])}
                            style={{ width: `${Math.max(2, Math.min(100, aggregate.score * 100))}%` }}
                        />
                    </div>
                ) : null}
                <CategoryBreakdown categories={aggregate.categories} />
            </div>

            <div className="mt-4 space-y-2">
                <div className="flex items-center justify-between px-0.5">
                    <div className="inline-flex items-center gap-1.5 text-xs font-medium">
                        <FileText className="size-3.5 text-primary" />
                        {t('capability.card.casesTitle')}
                        <span className="text-[11px] font-normal text-muted-foreground">
                            ({aggregate.completed_cases}/{aggregate.total_cases})
                        </span>
                    </div>
                    {result.cases.some((entry) => (entry.score?.checks.length ?? 0) > 4) ? (
                        <button
                            type="button"
                            className="inline-flex items-center gap-1 text-[11px] font-medium text-primary hover:underline"
                            onClick={() => setShowAllChecks((value) => !value)}
                        >
                            {showAllChecks ? t('capability.card.collapseChecks') : t('capability.card.expandAllChecks')}
                            <ChevronDown className={cn('size-3 transition-transform', showAllChecks && 'rotate-180')} />
                        </button>
                    ) : null}
                </div>

                {result.cases.map((entry) => {
                    const meta = catalogCases.get(entry.case_id);
                    const score = entry.score;
                    const scoreTone = capabilityScoreTone(score?.status);
                    const label = capabilityCaseLabel(t, entry.case_id);
                    const suite = entry.suite || meta?.suite || 'Manual';
                    const failed = entry.status !== 'completed';
                    const checks = score?.checks ?? [];
                    const visibleChecks = showAllChecks ? checks : checks.slice(0, 4);
                    const prompt = entry.case_id === 'custom' ? entry.prompt || result.custom_prompt : meta?.prompt;
                    const reference = entry.case_id === 'candy'
                        ? t('capability.candyReference')
                        : meta?.reference;
                    const htmlPreview = standaloneHtmlDocument(entry.reply);
                    return (
                        <details
                            key={entry.case_id}
                            className="group rounded-2xl border border-border/60 bg-background/30"
                        >
                            <summary className="flex cursor-pointer list-none flex-wrap items-center justify-between gap-2 px-3 py-2.5 text-xs">
                                <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                                    <ChevronDown className="size-3.5 shrink-0 text-muted-foreground transition-transform group-open:rotate-180" />
                                    <span className={cn('rounded-full border px-1.5 py-0.5 text-[9px] font-medium', capabilitySuiteTone(suite))}>
                                        {t(`capability.suites.${suite}`)}
                                    </span>
                                    <span className="font-medium">{label}</span>
                                    {entry.graded ? null : (
                                        <span className="rounded-full border border-border/70 bg-muted/40 px-1.5 py-0.5 text-[9px] text-muted-foreground">
                                            {t('capability.manualBadge')}
                                        </span>
                                    )}
                                    {meta?.legacy ? (
                                        <span className="rounded-full border border-border/70 bg-muted/30 px-1.5 py-0.5 text-[9px] text-muted-foreground">
                                            {t('capability.legacy')}
                                        </span>
                                    ) : null}
                                </div>
                                <div className="flex items-center gap-2">
                                    {entry.status === 'failed' ? (
                                        <span className="inline-flex items-center gap-1 rounded-full border border-rose-500/30 bg-rose-500/10 px-2 py-0.5 text-[10px] font-medium text-rose-600 dark:text-rose-300">
                                            <XCircle className="size-3" />
                                            {t('capability.card.failed')}
                                        </span>
                                    ) : null}
                                    {score ? (
                                        <span className={cn('inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium', toneChipClass[scoreTone])}>
                                            {score.status === 'passed' ? <CheckCircle2 className="size-3" /> : score.status === 'partial' ? <AlertTriangle className="size-3" /> : <XCircle className="size-3" />}
                                            {scoreStatusLabel(score.status, t)}
                                            {score.total > 0 ? ` · ${score.passed}/${score.total}` : ''}
                                        </span>
                                    ) : !entry.graded ? (
                                        <span className="rounded-full border border-border/70 bg-muted/40 px-2 py-0.5 text-[10px] text-muted-foreground">
                                            {t('capability.grading.manual')}
                                        </span>
                                    ) : null}
                                    <span className="text-[10px] tabular-nums text-muted-foreground">
                                        {formatDurationMs(entry.duration_ms)}
                                    </span>
                                </div>
                            </summary>

                            <div className="space-y-3 border-t border-border/50 px-3 py-3">
                                {entry.error ? (
                                    <p className="break-words rounded-xl border border-rose-500/20 bg-rose-500/8 px-2.5 py-1.5 text-xs leading-relaxed text-rose-600 dark:text-rose-300">
                                        {entry.error}
                                    </p>
                                ) : null}

                                {score ? (
                                    <div className="space-y-2">
                                        {score.status === 'tooLong' ? (
                                            <p className="rounded-xl border border-amber-500/25 bg-amber-500/10 px-2.5 py-2 text-xs leading-relaxed text-amber-700 dark:text-amber-300">
                                                {t('capability.grading.tooLong')}
                                            </p>
                                        ) : (
                                            <>
                                                <div className="flex flex-wrap items-center gap-1.5 text-[10px]">
                                                    <span className={cn('rounded-full border px-2 py-0.5 font-medium', toneChipClass[score.format === 'passed' ? 'ok' : 'danger'])}>
                                                        {t(score.format === 'passed' ? 'capability.grading.formatPassed' : 'capability.grading.formatFailed')}
                                                    </span>
                                                    {score.answer ? (
                                                        <span className={cn('rounded-full border px-2 py-0.5 font-medium', toneChipClass[capabilityScoreTone(score.answer === 'unavailable' ? 'failed' : score.answer)] )}>
                                                            {formatAnswerStatus(score.answer, t)}
                                                            {score.answer !== 'unavailable' ? ` · ${score.passed}/${score.total}` : ''}
                                                        </span>
                                                    ) : null}
                                                    <span className="ml-auto text-muted-foreground">{score.version}</span>
                                                </div>
                                                <p className="text-[11px] text-muted-foreground">
                                                    {score.answer === null ? t('capability.grading.formatOnly') : t('capability.grading.answerScope')}
                                                </p>
                                                {checks.length > 0 ? (
                                                    <ul className="space-y-1.5">
                                                        {visibleChecks.map((check, index) => (
                                                            <CheckRow key={`${check.kind}-${check.field ?? index}-${index}`} check={check} t={t} />
                                                        ))}
                                                        {!showAllChecks && checks.length > 4 ? (
                                                            <li className="px-2.5 text-[11px] text-muted-foreground">
                                                                {t('capability.card.moreChecks', { count: checks.length - 4 })}
                                                            </li>
                                                        ) : null}
                                                    </ul>
                                                ) : null}
                                            </>
                                        )}
                                    </div>
                                ) : entry.graded ? (
                                    <p className="text-xs text-muted-foreground">{t('capability.card.noScore')}</p>
                                ) : (
                                    <p className="rounded-xl border border-border/60 bg-muted/30 px-2.5 py-2 text-xs leading-relaxed text-muted-foreground">
                                        {t('capability.card.manualHint')}
                                    </p>
                                )}

                                {entry.reply ? (
                                    <div>
                                        <div className="mb-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground/70">
                                            {t('capability.card.reply')}
                                        </div>
                                        <pre className="max-h-72 overflow-auto whitespace-pre-wrap break-words rounded-xl bg-muted/45 p-2.5 font-mono text-[11px] leading-relaxed text-foreground/85">
                                            {entry.reply}
                                        </pre>
                                    </div>
                                ) : (
                                    <p className="text-xs text-muted-foreground">{t('capability.card.noReply')}</p>
                                )}

                                {htmlPreview ? (
                                    <details className="rounded-xl border border-border/50 bg-muted/20 px-2.5 py-2 text-xs">
                                        <summary className="cursor-pointer select-none text-[11px] font-medium text-muted-foreground hover:text-foreground">
                                            {t('capability.card.previewHtml')}
                                        </summary>
                                        <div className="mt-2 space-y-2">
                                            <p className="text-[10px] leading-relaxed text-muted-foreground">
                                                {t('capability.card.previewHint')}
                                            </p>
                                            <div className="overflow-hidden rounded-xl border border-border/60 bg-white">
                                                <iframe
                                                    title={`${label} preview`}
                                                    sandbox="allow-scripts"
                                                    referrerPolicy="no-referrer"
                                                    srcDoc={htmlPreview}
                                                    className="h-80 w-full border-0 bg-white"
                                                />
                                            </div>
                                            <Button
                                                type="button"
                                                variant="outline"
                                                size="sm"
                                                className="h-8 rounded-xl px-3 text-xs"
                                                onClick={() => {
                                                    const blob = new Blob([htmlPreview ?? ''], { type: 'text/html;charset=utf-8' });
                                                    const url = URL.createObjectURL(blob);
                                                    const link = document.createElement('a');
                                                    link.href = url;
                                                    link.download = `octonexus-${entry.case_id}.html`;
                                                    document.body.appendChild(link);
                                                    link.click();
                                                    link.remove();
                                                    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
                                                }}
                                            >
                                                <Download />
                                                {t('capability.card.downloadHtml')}
                                            </Button>
                                        </div>
                                    </details>
                                ) : null}

                                {prompt ? (
                                    <details className="rounded-xl border border-border/50 bg-muted/20 px-2.5 py-2 text-xs">
                                        <summary className="cursor-pointer select-none text-[11px] font-medium text-muted-foreground hover:text-foreground">
                                            {t('capability.card.prompt')}
                                        </summary>
                                        <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-words font-sans text-[11px] leading-relaxed text-foreground/80">
                                            {prompt}
                                        </pre>
                                    </details>
                                ) : null}
                                {reference ? (
                                    <details className="rounded-xl border border-border/50 bg-muted/20 px-2.5 py-2 text-xs">
                                        <summary className="cursor-pointer select-none text-[11px] font-medium text-muted-foreground hover:text-foreground">
                                            {t('capability.card.reference')}
                                        </summary>
                                        <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-words font-sans text-[11px] leading-relaxed text-foreground/80">
                                            {reference}
                                        </pre>
                                    </details>
                                ) : null}

                                <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[10px] text-muted-foreground tabular-nums">
                                    {entry.response_model ? <span>{t('capability.card.responseModel', { model: entry.response_model })}</span> : null}
                                    {entry.usage ? (
                                        <span>{t('capability.card.usage', { input: entry.usage.input_tokens, output: entry.usage.output_tokens })}</span>
                                    ) : null}
                                </div>
                            </div>
                        </details>
                    );
                })}
            </div>
        </div>
    );
}
