import { memo, useEffect, useMemo, useState, type CSSProperties, type ReactNode } from 'react';
import {
    AlertCircle,
    ArrowDown,
    ArrowDownToLine,
    ArrowRight,
    ArrowUpRight,
    ArrowUpFromLine,
    Brain,
    ChevronDown,
    ChevronUp,
    CircleOff,
    Clock,
    Database,
    DatabaseZap,
    DollarSign,
    Gauge,
    Globe,
    Info,
    KeyRound,
    Laptop,
    Loader2,
    MessageSquare,
    Percent,
    RotateCw,
    Send,
    SlidersHorizontal,
    Square,
    Terminal,
    Timer,
    Zap,
    type LucideIcon,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import JsonView from '@uiw/react-json-view';
import { githubDarkTheme } from '@uiw/react-json-view/githubDark';
import { githubLightTheme } from '@uiw/react-json-view/githubLight';
import { useTheme } from '@/provider/theme';
import {
    isPendingStatus,
    useDisableSiteModel,
    useLogDetail,
    useLogRequestBody,
    useLogResponseBody,
    useLogResponseBodyByLog,
    useStopRequest,
    type LogEntry,
    type LogSiteActionTarget,
    type LogSiteActionTargets,
    type RequestState,
} from '@/api/log';
import { Protocol } from '@/api/channel';
import { getModelIcon } from '@/lib/model-icons';
import { Badge } from '@/components/ui/badge';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import { CopyIconButton } from '@/components/common/CopyButton';
import { ConfirmDialog } from '@/components/common/ConfirmDialog';
import { toast } from 'sonner';
import {
    MorphingDialog,
    MorphingDialogTrigger,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogClose,
    MorphingDialogTitle,
    MorphingDialogDescription,
    useMorphingDialog,
} from '@/components/ui/morphing-dialog';

// formatTime 将后端 RFC3339 时间转换为本地时分秒。
function formatTime(value: string) {
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getUTCFullYear() === 1) return '--';
    return date.toLocaleTimeString(undefined, {
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
    });
}

// formatDateTime 在详情中展示含日期的完整本地时间。
function formatDateTime(value: string) {
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getUTCFullYear() === 1) return '--';
    return date.toLocaleString(undefined, {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
    });
}

// formatRoundStartedAt 将服务端轮次开始时间格式化为本地时分秒.毫秒, 各部分固定补零。
function formatRoundStartedAt(value: string) {
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getUTCFullYear() === 1) return '--:--:--.---';
    return `${date.toLocaleTimeString(undefined, {
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
    })}.${String(date.getMilliseconds()).padStart(3, '0')}`;
}

// formatDuration 将毫秒转换为带单位的耗时文本。
function formatDuration(ms: number) {
    if (ms < 1000) return `${Math.round(Math.max(0, ms))}ms`;
    return `${(Math.max(0, ms) / 1000).toFixed(2)}s`;
}

// formatDurationCompact 压缩长耗时的小数位, 避免卡片指标过宽。
function formatDurationCompact(ms: number) {
    if (ms < 1000) return `${Math.round(Math.max(0, ms))}ms`;
    const seconds = ms / 1000;
    if (seconds < 10) return `${seconds.toFixed(2)}s`;
    if (seconds < 100) return `${seconds.toFixed(1)}s`;
    return `${Math.round(seconds)}s`;
}

// formatCompactTokenCount 把大词元数截断为 K/M 形式 (非四舍五入).
function formatCompactTokenCount(value: number): string {
    if (value < 1000) return value.toLocaleString();
    const trunc = (n: number, decimals: number) => {
        const factor = 10 ** decimals;
        return (Math.floor(n * factor + 1e-9) / factor).toFixed(decimals);
    };
    if (value < 10000) return `${trunc(value / 1000, 2)}K`;
    if (value < 1000000) return `${trunc(value / 1000, 1)}K`;
    return `${trunc(value / 1000000, 2)}M`;
}

// formatCardTokens 控制卡片内词元数最多占用的字符宽度, 完整数值在详情底部展示。
function formatCardTokens(value: number): string {
    return value < 100000 ? value.toLocaleString() : formatCompactTokenCount(value);
}

// sanitizeErrorMessage 清理上游错误文本: 缩短 HTTP 前缀并把 HTML 错误页压成标题加摘要。
function sanitizeErrorMessage(raw: string | undefined | null): string {
    if (!raw) return '';
    let text = raw.replace(/^upstream error:\s*(\d+):\s*/i, (_m, code) => `[HTTP ${code}] `);
    if (/<\/?(html|body|head|title|div|p|h[1-6]|br|script|style)[\s>]/i.test(text)) {
        const titleMatch = text.match(/<title[^>]*>([\s\S]*?)<\/title>/i);
        const h1Match = text.match(/<h1[^>]*>([\s\S]*?)<\/h1>/i);
        const summarySource = titleMatch?.[1] || h1Match?.[1] || '';
        const summary = summarySource
            ? summarySource.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim()
            : '(HTML response)';
        const stripped = text
            .replace(/<script[\s\S]*?<\/script>/gi, ' ')
            .replace(/<style[\s\S]*?<\/style>/gi, ' ')
            .replace(/<[^>]+>/g, ' ')
            .replace(/&nbsp;/gi, ' ')
            .replace(/&amp;/gi, '&')
            .replace(/&lt;/gi, '<')
            .replace(/&gt;/gi, '>')
            .replace(/&quot;/gi, '"')
            .replace(/\s+/g, ' ')
            .trim();
        const detail = stripped.length > 500 ? `${stripped.slice(0, 500)}…` : stripped;
        text = summary && detail && detail !== summary ? `${summary} — ${detail}` : (summary || detail || '(HTML response)');
    }
    return text;
}

// PROTOCOL_LABELS 是协议位值对应的界面标识, 与渠道页和分组页的授权标签同一套词。
const PROTOCOL_LABELS: Record<number, string> = {
    [Protocol.OpenAIChatCompletion]: 'Chat',
    [Protocol.OpenAIResponse]: 'Response',
    [Protocol.AnthropicMessage]: 'Message',
    [Protocol.OpenAIImage]: 'Image',
};

function protocolLabel(protocol: number) {
    return PROTOCOL_LABELS[protocol] ?? '-';
}

// channelDisplay 统一渠道与 Key 的展示串, 后端 target_channel_key 已包含二者。
function channelDisplay(log: LogEntry) {
    const combined = log.target_channel_key?.trim();
    if (combined) return combined;
    const channel = log.channel_name?.trim() ?? '';
    const key = log.key_name?.trim() ?? '';
    if (channel && key) return `${channel} · ${key}`;
    return channel || key || '-';
}

// AttemptStatus 是单轮尝试的展示状态; canceled 用于客户端取消的请求。
type AttemptStatus = 'running' | 'success' | 'failed' | 'canceled' | 'skipped';

// ObservedRound 保存卡片存留期间观察到的一轮上游请求状态。
interface ObservedRound {
    round: number;
    channelKey: string;
    modelName: string;
    error: string;
    sending: boolean;
    startedAt: string;
}

// AttemptView 是适配 RequestLog 单行字段后的尝试视图; 后端不保存完整尝试数组,
// 运行中从 SSE 快照累积, 持久化日志按 round 计数补齐缺失的早期轮次。
interface AttemptView {
    attempt_num: number;
    channel_name: string;
    model_name: string;
    status: AttemptStatus;
    msg: string;
    duration: number; // 毫秒。
}

interface MergedAttempt extends AttemptView {
    repeat: number;
    lastAttemptNum: number;
    totalDuration: number;
}

// mergeAdjacentAttempts 合并相邻且渠道/模型/状态/错误完全相同的尝试, 用 ×N 展示重复重试。
function mergeAdjacentAttempts(attempts: AttemptView[]): MergedAttempt[] {
    const merged: MergedAttempt[] = [];
    for (const attempt of attempts) {
        const last = merged[merged.length - 1];
        if (
            last
            && last.channel_name === attempt.channel_name
            && last.model_name === attempt.model_name
            && last.status === attempt.status
            && (last.msg ?? '') === (attempt.msg ?? '')
        ) {
            last.repeat += 1;
            last.lastAttemptNum = attempt.attempt_num;
            last.totalDuration += attempt.duration;
            continue;
        }
        merged.push({
            ...attempt,
            repeat: 1,
            lastAttemptNum: attempt.attempt_num,
            totalDuration: attempt.duration,
        });
    }
    return merged;
}

// finalAttemptStatus 把请求终态映射到尝试状态。
function finalAttemptStatus(status: RequestState): AttemptStatus {
    if (status === 'success') return 'success';
    if (status === 'canceled') return 'canceled';
    if (status === 'running' || status === 'committed') return 'running';
    return 'failed';
}

// buildAttemptViews 根据当前日志与观察到的轮次构造尝试列表。
function buildAttemptViews(log: LogEntry, observedRounds: ObservedRound[], fallbackChannel: string): AttemptView[] {
    const total = Math.max(log.round || 0, ...observedRounds.map((round) => round.round), 1);
    const byRound = new Map(observedRounds.map((round) => [round.round, round]));
    const active = !log.persisted && isPendingStatus(log.status);
    const views: AttemptView[] = [];
    for (let round = 1; round <= total; round += 1) {
        const observed = byRound.get(round);
        const isFinal = round === total;
        const status: AttemptStatus = isFinal ? (active ? 'running' : finalAttemptStatus(log.status)) : 'failed';
        views.push({
            attempt_num: round,
            channel_name: observed?.channelKey || fallbackChannel,
            model_name: observed?.modelName || log.target_model || log.model,
            status,
            msg: observed?.error || (isFinal ? log.error ?? '' : ''),
            duration: isFinal && status !== 'running' ? Math.max(0, log.duration / 1_000_000) : 0,
        });
    }
    return views;
}

// makeDisableTargetKey 为站点模型禁用目标生成稳定的比较键。
function makeDisableTargetKey(target: LogSiteActionTarget | null | undefined) {
    if (!target) return '';
    return `${target.site_id}\u0000${target.account_id}\u0000${target.group_key}\u0000${target.model_name}`;
}

// resolveLogSiteActionTarget 从渠道级动作元数据中按日志模型名选取对应目标。
// 后端 /site-action-targets 返回 {channelID: [target, ...]}, 一个渠道可能包含多个站点模型。
function resolveLogSiteActionTarget(siteTargets: LogSiteActionTargets | null | undefined, log: LogEntry): LogSiteActionTarget | null {
    if (!siteTargets) return null;
    const attemptTargets = (siteTargets.attempt_targets ?? []).filter((target): target is LogSiteActionTarget => Boolean(target));
    const candidates = [...attemptTargets];
    if (siteTargets.legacy_error_target && !candidates.some((target) => makeDisableTargetKey(target) === makeDisableTargetKey(siteTargets.legacy_error_target))) {
        candidates.push(siteTargets.legacy_error_target);
    }
    if (candidates.length === 0) return null;
    const names = [log.target_model, log.model]
        .map((value) => value?.trim().toLowerCase())
        .filter((value): value is string => Boolean(value));
    for (const name of names) {
        const match = candidates.find((target) => target.model_name.trim().toLowerCase() === name);
        if (match) return match;
    }
    // 请求尚未选出目标或目标名缺失时, 仅在只有一个候选目标时兜底, 避免禁错模型。
    if (names.length === 0) {
        const legacy = siteTargets.legacy_error_target;
        if (legacy) return legacy;
        if (candidates.length === 1) return candidates[0];
    }
    return null;
}

const ATTEMPT_STATUS_META: Record<AttemptStatus, {
    labelKey: string;
    badgeClassName: string;
    containerClassName: string;
    messageClassName: string;
}> = {
    success: {
        labelKey: 'success',
        badgeClassName: 'bg-primary/15 text-primary',
        containerClassName: 'bg-primary/5 border-primary/20 hover:bg-primary/10',
        messageClassName: 'text-primary/90 border-primary/30',
    },
    skipped: {
        labelKey: 'skipped',
        badgeClassName: 'bg-muted text-muted-foreground',
        containerClassName: 'bg-muted/40 border-border/60 hover:bg-muted/60',
        messageClassName: 'text-muted-foreground border-border/50',
    },
    failed: {
        labelKey: 'failed',
        badgeClassName: 'bg-destructive/15 text-destructive',
        containerClassName: 'bg-destructive/5 border-destructive/20 hover:bg-destructive/10',
        messageClassName: 'text-destructive/90 border-destructive/30',
    },
    canceled: {
        labelKey: 'canceled',
        badgeClassName: 'bg-amber-500/15 text-amber-700 dark:text-amber-300',
        containerClassName: 'bg-amber-500/5 border-amber-500/20 hover:bg-amber-500/10',
        messageClassName: 'text-amber-700 dark:text-amber-300 border-amber-500/30',
    },
    running: {
        labelKey: 'running',
        badgeClassName: 'bg-sky-500/15 text-sky-700 dark:text-sky-300',
        containerClassName: 'bg-sky-500/5 border-sky-500/20 hover:bg-sky-500/10',
        messageClassName: 'text-sky-700 dark:text-sky-300 border-sky-500/30',
    },
};

// STATUS_CLASSES 为请求状态徽章提供配色。
const STATUS_CLASSES: Record<RequestState, string> = {
    running: 'bg-sky-500/15 text-sky-700 dark:text-sky-300',
    committed: 'bg-primary/15 text-primary',
    success: 'bg-primary/15 text-primary',
    failed: 'bg-destructive/15 text-destructive',
    canceled: 'bg-amber-500/15 text-amber-700 dark:text-amber-300',
};

function StatusBadge({ status }: { status: RequestState }) {
    const t = useTranslations('log.status');
    const active = status === 'running' || status === 'committed';
    return (
        <Badge variant="secondary" className={cn('shrink-0 gap-1 px-1.5 py-0 text-[11px] font-medium', STATUS_CLASSES[status])}>
            {active ? <Loader2 aria-hidden="true" className="size-3 shrink-0 animate-spin" /> : null}
            {t(status)}
        </Badge>
    );
}

// LiveDuration 以收到快照时的服务端耗时加上本地流逝时间估算运行中耗时。
function LiveDuration({ log }: { log: LogEntry }) {
    const [now, setNow] = useState(() => Date.now());

    useEffect(() => {
        const timer = window.setInterval(() => setNow(Date.now()), 1000);
        return () => window.clearInterval(timer);
    }, []);

    const startedMs = new Date(log.started_at).getTime();
    const elapsed = Number.isFinite(startedMs) ? Math.max(0, now - startedMs) : 0;
    return <>{formatDurationCompact(elapsed)}</>;
}

interface MetricItem {
    key: string;
    label: string;
    Icon: LucideIcon;
    iconClassName?: string;
    iconStyle?: CSSProperties;
    value: ReactNode;
    valueClassName?: string;
    cell?: string;
}

// LogMetrics 渲染日志指标: 请求与耗时、输入与缓存、输出与费用共 11 项。
// card 变体只显示图标和数值并按容器宽度换行; footer 变体带文字标签兼作图例。
function LogMetrics({ log, brandColor, variant }: { log: LogEntry; brandColor: string; variant: 'card' | 'footer' }) {
    const t = useTranslations('log.card');
    const pending = !log.persisted && isPendingStatus(log.status);
    const apiKeyName = log.api_key_name?.trim() ?? '';
    const promptTokens = log.usage.prompt_tokens;
    const completionTokens = log.usage.completion_tokens;
    const cachedTokens = log.usage.prompt_tokens_details?.cached_tokens ?? 0;
    const writeCachedTokens = log.usage.prompt_tokens_details?.write_cached_tokens ?? 0;
    const nonCachedInput = Math.max(0, promptTokens - cachedTokens - writeCachedTokens);
    const cacheRate = promptTokens > 0 ? Math.round((cachedTokens / promptTokens) * 100) : 0;
    const responseMs = (log.stream_duration || log.response_duration) / 1_000_000;
    const outputCount = pending ? log.output_chars : completionTokens;
    const outputSpeed = responseMs > 0 ? outputCount / (responseMs / 1000) : 0;
    const speedText = outputSpeed > 0 ? `${outputSpeed.toFixed(0)}${pending ? 'c/s' : 't/s'}` : '-';
    const tokenValue = (value: number) => {
        if (pending) return '-';
        return variant === 'card' ? formatCardTokens(value) : value.toLocaleString();
    };
    const firstToken = log.first_token_duration > 0 ? formatDurationCompact(log.first_token_duration / 1_000_000) : '-';

    const metrics: MetricItem[] = [
        { key: 'time', label: t('time'), Icon: Clock, iconStyle: { color: brandColor }, value: formatTime(log.started_at), cell: 'col-span-5 @lg:col-span-2 @4xl:col-span-1' },
        { key: 'apiKey', label: t('apiKey'), Icon: KeyRound, iconClassName: 'text-orange-500', value: apiKeyName || '-', cell: 'col-span-4' },
        { key: 'firstToken', label: t('firstToken'), Icon: Zap, iconClassName: 'text-amber-500', value: firstToken, cell: 'order-2 @lg:order-none' },
        { key: 'totalTime', label: t('totalTime'), Icon: Timer, iconClassName: 'text-blue-500', value: pending ? <LiveDuration log={log} /> : formatDurationCompact(log.duration / 1_000_000), cell: 'order-2 @lg:order-none' },
        { key: 'tokenSpeed', label: t('tokenSpeed'), Icon: Gauge, iconClassName: 'text-sky-500', value: speedText, cell: 'order-2 @lg:order-none' },
        { key: 'input', label: t('input'), Icon: ArrowDownToLine, iconClassName: 'text-green-500', value: tokenValue(nonCachedInput), cell: 'order-3 @lg:order-none' },
        { key: 'cacheRead', label: t('cacheRead'), Icon: Database, iconClassName: 'text-cyan-500', value: tokenValue(cachedTokens), cell: 'order-3 @lg:order-none' },
        { key: 'cacheRate', label: t('cacheRate'), Icon: Percent, iconClassName: 'text-teal-500', value: pending ? '-' : promptTokens > 0 ? `${cacheRate}%` : '-', cell: 'order-3 @lg:order-none' },
        { key: 'cacheWrite', label: t('cacheWrite'), Icon: DatabaseZap, iconClassName: 'text-orange-500', value: tokenValue(writeCachedTokens), cell: 'order-3 @lg:order-none' },
        { key: 'output', label: t('output'), Icon: ArrowUpFromLine, iconClassName: 'text-purple-500', value: pending ? formatCardTokens(log.output_chars) : tokenValue(completionTokens), cell: 'order-2 @lg:order-none' },
        { key: 'cost', label: t('cost'), Icon: DollarSign, iconClassName: 'text-emerald-500', value: pending ? '-' : log.cost.toFixed(6), valueClassName: 'whitespace-nowrap font-medium text-emerald-600 dark:text-emerald-400', cell: 'order-1 @lg:order-none' },
    ];

    return metrics
        .filter((metric) => variant === 'card' || metric.key !== 'apiKey' || apiKeyName)
        .map((metric) => (
            <div
                key={metric.key}
                title={metric.key === 'apiKey' && apiKeyName ? `${metric.label}: ${apiKeyName}` : metric.label}
                className={cn('flex min-w-0 items-center gap-1.5', variant === 'card' && cn('col-span-3 @lg:col-span-1', metric.cell))}
            >
                <metric.Icon aria-hidden="true" className={cn('size-3.5 shrink-0', metric.iconClassName)} style={metric.iconStyle} />
                {variant === 'footer' && metric.key !== 'time' && metric.key !== 'apiKey' ? <span>{metric.label}</span> : null}
                <span className={metric.valueClassName ?? 'truncate'}>{metric.value}</span>
            </div>
        ));
}

// ReasoningEffortBadge 展示生效的上游思考等级; 客户端原始值不同时以琥珀色描边和小图标提示覆盖。
function ReasoningEffortBadge({ effort, clientEffort }: { effort?: string; clientEffort?: string }) {
    const t = useTranslations('log.card');
    const effective = (effort ?? '').trim();
    const client = (clientEffort ?? '').trim();
    if (!effective && !client) return null;
    const display = effective || client;
    const overridden = Boolean(effective && client && effective.toLowerCase() !== client.toLowerCase());
    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <Badge
                    variant="secondary"
                    className={cn(
                        'max-w-36 shrink-0 gap-1 px-1.5 py-0 text-xs text-violet-700 dark:text-violet-300',
                        overridden
                            ? 'bg-amber-500/15 ring-1 ring-amber-500/40'
                            : 'bg-violet-500/10',
                    )}
                >
                    <Brain aria-hidden="true" className="size-3.5 shrink-0" />
                    <span className="truncate">{display}</span>
                    {overridden ? <SlidersHorizontal aria-hidden="true" className="size-3 shrink-0" /> : null}
                </Badge>
            </TooltipTrigger>
            <TooltipContent>
                {overridden ? t('reasoningOverride', { client, effective }) : t('reasoningEffort')}
            </TooltipContent>
        </Tooltip>
    );
}

interface RetryBadgeWithTooltipProps {
    channelName: string;
    brandColor: string;
    attempts: AttemptView[];
    pending?: boolean;
}

// RetryBadgeWithTooltip 展示渠道徽章与多轮尝试摘要, 悬浮时列出合并后的尝试明细。
function RetryBadgeWithTooltip({ channelName, brandColor, attempts, pending }: RetryBadgeWithTooltipProps) {
    const t = useTranslations('log.card');
    const merged = useMemo(() => mergeAdjacentAttempts(attempts), [attempts]);

    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <Badge
                    variant="secondary"
                    className="max-w-56 shrink-0 cursor-help gap-1 px-1.5 py-0 text-xs"
                    style={{ backgroundColor: `${brandColor}15`, color: brandColor }}
                >
                    {pending ? (
                        <Loader2 aria-hidden="true" className="size-3 shrink-0 animate-spin opacity-80" />
                    ) : (
                        <RotateCw aria-hidden="true" className="size-3 shrink-0 opacity-80" />
                    )}
                    <span className="truncate">{channelName}</span>
                    {attempts.length > 1 ? <span className="shrink-0 tabular-nums opacity-80">×{attempts.length}</span> : null}
                </Badge>
            </TooltipTrigger>
            <TooltipContent
                side="bottom"
                className="max-w-96 whitespace-normal rounded-2xl border border-border bg-card p-2 text-card-foreground shadow-xl [&>svg]:fill-card"
            >
                <div className="flex flex-col gap-1">
                    {merged.map((attempt, index) => {
                        const meta = ATTEMPT_STATUS_META[attempt.status];
                        const message = sanitizeErrorMessage(attempt.msg);
                        return (
                            <div key={`${attempt.attempt_num}-${attempt.lastAttemptNum}-${attempt.channel_name}-${attempt.model_name}-${index}`} className="flex flex-col gap-1">
                                <div className="flex items-center gap-2 rounded-md px-1.5 py-1 hover:bg-muted/50">
                                    <Badge className={cn('h-5 shrink-0 border-0 px-1.5 text-[10px] font-bold uppercase shadow-none', meta.badgeClassName)}>
                                        {t(meta.labelKey)}
                                    </Badge>
                                    <div className="flex min-w-0 flex-1 flex-col">
                                        <span className="truncate text-xs font-semibold text-foreground">{attempt.channel_name || '-'}</span>
                                        <span className="truncate text-[10px] text-muted-foreground">
                                            {attempt.model_name || '-'}
                                            {attempt.status === 'running' ? '' : ` • ${formatDuration(attempt.totalDuration)}`}
                                        </span>
                                    </div>
                                    {attempt.repeat > 1 ? (
                                        <Badge variant="outline" className="h-5 shrink-0 px-1.5 text-[10px] font-semibold tabular-nums">
                                            ×{attempt.repeat}
                                        </Badge>
                                    ) : null}
                                </div>
                                {message ? (
                                    <div className={cn('mx-1.5 line-clamp-3 border-l-2 pl-2 text-[10px] leading-relaxed whitespace-pre-wrap wrap-break-word', meta.messageClassName)}>
                                        {message}
                                    </div>
                                ) : null}
                                {index < merged.length - 1 ? (
                                    <div className="flex justify-center py-0.5">
                                        <ArrowDown aria-hidden="true" className="size-3 text-muted-foreground/30" />
                                    </div>
                                ) : null}
                            </div>
                        );
                    })}
                </div>
            </TooltipContent>
        </Tooltip>
    );
}

// DeferredJsonContent 在弹窗打开且展开动画结束后再解析正文; JSON 使用折叠视图, 文本/占位符按等宽文本展示。
function DeferredJsonContent({ content, fallbackText, isLoading }: { content: string | undefined; fallbackText: string; isLoading?: boolean }) {
    const { resolvedTheme } = useTheme();
    const { isOpen } = useMorphingDialog();
    const [ready, setReady] = useState(false);

    const parsed = useMemo(() => {
        if (content === undefined || content === null || content.trim() === '') return null;
        try {
            const data: unknown = JSON.parse(content);
            if (data !== null && typeof data === 'object') {
                return { kind: 'json' as const, data };
            }
            return { kind: 'text' as const, text: content };
        } catch {
            return { kind: 'text' as const, text: content };
        }
    }, [content]);

    useEffect(() => {
        if (!isOpen) return;
        const timer = window.setTimeout(() => setReady(true), 300);
        return () => window.clearTimeout(timer);
    }, [isOpen]);

    if (!isOpen) return null;

    if (!ready) {
        return (
            <div className="flex h-full min-h-24 items-center justify-center p-4">
                <Loader2 aria-hidden="true" className="size-5 animate-spin text-muted-foreground" />
            </div>
        );
    }

    if (!parsed) {
        return (
            <pre className="p-4 text-xs leading-relaxed whitespace-pre-wrap wrap-break-word text-muted-foreground">
                {isLoading ? '…' : fallbackText}
            </pre>
        );
    }

    if (parsed.kind === 'text') {
        const placeholder = /^<.*(?:omitted|bytes).*>$/i.test(parsed.text.trim());
        return (
            <pre className={cn(
                'animate-in fade-in p-4 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-break-word duration-200',
                placeholder ? 'italic text-muted-foreground/80' : 'text-muted-foreground',
            )}>
                {parsed.text}
            </pre>
        );
    }

    return (
        <div className="animate-in fade-in p-4 duration-200">
            <JsonView
                value={parsed.data as object}
                style={{
                    ...(resolvedTheme === 'dark' ? githubDarkTheme : githubLightTheme),
                    fontSize: '12px',
                    fontFamily: 'ui-monospace, SFMono-Regular, "SF Mono", Menlo, Consolas, monospace',
                    backgroundColor: 'transparent',
                }}
                displayDataTypes={false}
                displayObjectSize={false}
                collapsed={false}
            />
        </div>
    );
}

// BodyTab 是详情弹窗内的正文页签: 客户端原始请求/归一化响应/实际出站请求/上游原始响应。
type BodyTab = 'request' | 'response' | 'effective' | 'upstream';

function isBodyTab(value: string): value is BodyTab {
    return value === 'request' || value === 'response' || value === 'effective' || value === 'upstream';
}

// looksLikeSSE 判断捕获内容是否为原始 SSE 帧(含以 data:/event: 开头的行)。
function looksLikeSSE(content: string): boolean {
    return content.split(/\r?\n/).some((line) => line.startsWith('data:') || line.startsWith('event:'));
}

// isStructuredJson 判断正文是否为可折叠展示的 JSON 对象或数组。
function isStructuredJson(content: string): boolean {
    const trimmed = content.trim();
    if (!trimmed || (trimmed[0] !== '{' && trimmed[0] !== '[')) return false;
    try {
        const data: unknown = JSON.parse(trimmed);
        return data !== null && typeof data === 'object';
    } catch {
        return false;
    }
}

// RawUpstreamContent 忠实展示上游原始响应: SSE 帧保持原文, JSON 使用折叠视图, 其余文本按原文展示。
function RawUpstreamContent({ content, emptyText }: { content: string; emptyText: string }) {
    if (!content.trim()) {
        return (
            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-center text-xs text-muted-foreground">
                <Terminal aria-hidden="true" className="size-5 opacity-70" />
                <span className="max-w-md leading-relaxed">{emptyText}</span>
            </div>
        );
    }
    if (looksLikeSSE(content)) {
        return (
            <pre className="p-4 font-mono text-xs leading-relaxed whitespace-pre text-foreground">
                {content}
            </pre>
        );
    }
    if (isStructuredJson(content)) {
        return <DeferredJsonContent content={content} fallbackText={emptyText} />;
    }
    return (
        <pre className="p-4 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-break-word text-muted-foreground">
            {content}
        </pre>
    );
}

// AttemptDisableButton 在站点操作元数据可用时呈现禁用模型入口, 缺失或不允许操作时自动隐藏。
function AttemptDisableButton({
    target,
    pending,
    onDisable,
}: {
    target: LogSiteActionTarget | null;
    pending: boolean;
    onDisable: (target: LogSiteActionTarget) => void;
}) {
    const t = useTranslations('log.card');
    if (!target?.can_disable_model) return null;

    const tooltipLabel = target.model_disabled
        ? t('disabled')
        : pending
            ? t('disabling')
            : t('disableModel');

    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <button
                    type="button"
                    disabled={pending || target.model_disabled}
                    onClick={() => onDisable(target)}
                    aria-label={tooltipLabel}
                    className={cn(
                        'inline-flex size-7 items-center justify-center rounded-lg transition disabled:cursor-not-allowed disabled:opacity-60',
                        target.model_disabled
                            ? 'text-destructive hover:bg-destructive/10'
                            : 'text-muted-foreground hover:bg-destructive/10 hover:text-destructive',
                    )}
                >
                    {pending ? (
                        <Loader2 aria-hidden="true" className="size-4 animate-spin" />
                    ) : (
                        <CircleOff aria-hidden="true" className="size-4" />
                    )}
                </button>
            </TooltipTrigger>
            <TooltipContent>{tooltipLabel}</TooltipContent>
        </Tooltip>
    );
}

interface LogDetailProps {
    log: LogEntry;
    attempts: AttemptView[];
    observedRounds: ObservedRound[];
    finalTarget: LogSiteActionTarget | null;
    disablePendingKey: string | null;
    onDisable: (target: LogSiteActionTarget) => void;
}

// LogDetail 渲染日志详情弹窗内容, 仅在弹窗打开期间挂载, 由此避免列表中的卡片持有详情查询和状态。
function LogDetail({ log, attempts, observedRounds, finalTarget, disablePendingKey, onDisable }: LogDetailProps) {
    const t = useTranslations('log.card');
    const [bodyTab, setBodyTab] = useState<BodyTab>('request');
    const [detailReady, setDetailReady] = useState(false);
    const [diagnosticExpanded, setDiagnosticExpanded] = useState(() => {
        const hasError = Boolean(log.error);
        return hasError || attempts.length > 1 || observedRounds.length > 1;
    });
    const stopRequest = useStopRequest();

    const actualModel = log.target_model || log.model;
    const { Icon, className: iconClassName, color: brandColor } = getModelIcon(actualModel);
    const channelName = channelDisplay(log);
    const isPending = !log.persisted && isPendingStatus(log.status);
    const terminalFailed = log.status === 'failed' || log.status === 'canceled';
    const requestActive = isPending;
    const canStopRound = !log.persisted && log.status === 'running' && log.sending && log.round > 0;
    const effectiveEffort = (log.reasoning_effort ?? '').trim();
    const clientEffort = (log.client_reasoning_effort ?? '').trim();
    const overridden = Boolean(effectiveEffort && clientEffort && effectiveEffort.toLowerCase() !== clientEffort.toLowerCase());
    const mergedAttempts = useMemo(() => mergeAdjacentAttempts(attempts), [attempts]);
    const totalRounds = attempts.length;

    // 展开动画结束后再触发正文查询, 避免详情请求与状态更新占用动画起步帧。
    useEffect(() => {
        const timer = window.setTimeout(() => setDetailReady(true), 400);
        return () => window.clearTimeout(timer);
    }, []);

    // 请求体与实际出站/上游原始记录都只在详情接口返回; 实时请求按进程内请求 ID 读取内存正文。
    const needsPersistedDetail = bodyTab === 'request' || bodyTab === 'effective' || bodyTab === 'upstream';
    const persistedDetail = useLogDetail(log.log_id, detailReady && log.persisted && needsPersistedDetail);
    const liveRequestBody = useLogRequestBody(log.request_id, log.started_at, detailReady && !log.persisted && bodyTab === 'request');
    // 响应体: 持久化日志按日志主键只取响应体; 实时请求在终态后按进程内请求 ID 读取。
    const persistedResponse = useLogResponseBodyByLog(log.log_id, detailReady && log.persisted && bodyTab === 'response');
    const liveResponseBody = useLogResponseBody(log.request_id, log.started_at, detailReady && !log.persisted && bodyTab === 'response' && !isPending);

    const requestQuery = log.persisted ? persistedDetail : liveRequestBody;
    const responseQuery = log.persisted ? persistedResponse : liveResponseBody;
    const requestContent = log.persisted ? persistedDetail.data?.request_body : liveRequestBody.data;
    const responseContent = log.persisted ? persistedResponse.data : liveResponseBody.data;
    const effectiveUrl = (persistedDetail.data?.effective_request_url ?? '').trim();
    const effectiveHeaders = (persistedDetail.data?.effective_request_headers ?? '').trimEnd();
    const effectiveBody = persistedDetail.data?.effective_request_body ?? '';
    const hasEffectiveRequest = Boolean(effectiveUrl || effectiveHeaders || effectiveBody.trim());
    const upstreamContent = persistedDetail.data?.upstream_response_body ?? '';

    const hasError = Boolean(log.error);
    const showDiagnosticPanel = hasError || terminalFailed || totalRounds > 1 || observedRounds.length > 1;
    const diagnosticTitle = totalRounds > 1 || observedRounds.length > 1 ? t('retryDetails') : t('errorInfo');
    const DiagnosticIcon = totalRounds > 1 || observedRounds.length > 1 ? RotateCw : AlertCircle;

    const stopRound = async () => {
        try {
            await stopRequest.mutateAsync({ requestId: log.request_id, round: log.round });
        } catch (cause) {
            toast.error(t('stopFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const cancelRequest = async () => {
        try {
            await stopRequest.mutateAsync({ requestId: log.request_id });
        } catch (cause) {
            toast.error(t('cancelFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    return (
        <MorphingDialogContent className="relative flex h-[calc(100vh-2rem)] w-[calc(100vw-2rem)] flex-col overflow-hidden rounded-3xl border border-border/80 bg-card px-6 py-4 text-card-foreground shadow-2xl md:w-[80vw]">
            <MorphingDialogClose className="top-4 right-5 text-muted-foreground transition-colors hover:text-foreground" />
            <MorphingDialogTitle className="mb-2 flex min-w-0 shrink-0 flex-col gap-2 pr-10 text-sm">
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <Icon aria-hidden="true" className={cn('hidden shrink-0 md:block', iconClassName)} width={28} height={28} />
                    <span className="shrink-0 text-xs text-muted-foreground/70" title={t('clientProtocol')}><span className="md:hidden">{protocolLabel(log.protocol).charAt(0)}</span><span className="hidden md:inline">{protocolLabel(log.protocol)}</span></span>
                    <span className="min-w-0 truncate font-semibold text-card-foreground" title={log.model}>{log.model || t('unknownModel')}</span>
                    <ReasoningEffortBadge effort={log.reasoning_effort} clientEffort={log.client_reasoning_effort} />
                    <StatusBadge status={log.status} />
                    <ArrowRight aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground/50" />
                    <span className="shrink-0 text-xs text-muted-foreground/70" title={t('targetProtocol')}><span className="md:hidden">{protocolLabel(log.target_protocol).charAt(0)}</span><span className="hidden md:inline">{protocolLabel(log.target_protocol)}</span></span>
                    {totalRounds > 1 || isPending ? (
                        <RetryBadgeWithTooltip channelName={channelName} brandColor={brandColor} attempts={attempts} pending={isPending} />
                    ) : (
                        <Badge variant="secondary" className="max-w-56 shrink-0 truncate px-1.5 py-0 text-xs" style={{ backgroundColor: `${brandColor}15`, color: brandColor }} title={channelName}>
                            {channelName}
                        </Badge>
                    )}
                    <span className="min-w-0 truncate text-muted-foreground" title={actualModel}>{actualModel}</span>
                </div>
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-muted-foreground">
                    <span className="inline-flex min-w-0 items-center gap-1" title={t('channel')}>
                        <KeyRound aria-hidden="true" className="size-3 shrink-0" />
                        <span className="shrink-0">{t('channel')}:</span>
                        <span className="truncate font-medium text-card-foreground">{channelName}</span>
                    </span>
                    <span className="inline-flex min-w-0 items-center gap-1" title={t('target')}>
                        <span className="shrink-0">{t('target')}:</span>
                        <span className="truncate font-medium text-card-foreground">{actualModel}</span>
                    </span>
                    <span className="inline-flex items-center gap-1" title={t('protocol')}>
                        <span>{t('protocol')}:</span>
                        <span className="font-medium text-card-foreground">{protocolLabel(log.protocol)} → {protocolLabel(log.target_protocol)}</span>
                    </span>
                    <span className="inline-flex items-center gap-1" title={t('apiKey')}>
                        <span>{t('apiKey')}:</span>
                        <span className="font-medium text-card-foreground">{log.api_key_name || '-'}</span>
                    </span>
                    {log.client_type ? (
                        <span className="inline-flex items-center gap-1" title={log.user_agent || log.client_type}>
                            <Laptop aria-hidden="true" className="size-3 shrink-0" />
                            <span>{t('clientType')}:</span>
                            <span className="font-medium text-card-foreground">{log.client_type}</span>
                        </span>
                    ) : null}
                    {log.client_ip ? (
                        <span className="inline-flex items-center gap-1" title={t('clientIp')}>
                            <Globe aria-hidden="true" className="size-3 shrink-0" />
                            <span>{t('clientIp')}:</span>
                            <span className="font-mono font-medium tabular-nums text-card-foreground">{log.client_ip}</span>
                        </span>
                    ) : null}
                    <span className="inline-flex items-center gap-1" title={t('requestId')}>
                        <span>{t('requestId')}:</span>
                        <span className="font-medium tabular-nums text-card-foreground">#{log.request_id}</span>
                    </span>
                    <span className="inline-flex items-center gap-1" title={t('round')}>
                        <span>{t('round')}:</span>
                        <span className="font-medium tabular-nums text-card-foreground">{log.round}</span>
                    </span>
                    <span className="tabular-nums" title={t('startedAt')}>{formatDateTime(log.started_at)}</span>
                    {(canStopRound || requestActive) ? (
                        <span className="ml-auto flex items-center gap-1.5">
                            {canStopRound ? (
                                <button
                                    type="button"
                                    disabled={stopRequest.isPending}
                                    onClick={() => void stopRound()}
                                    className="flex items-center gap-1.5 rounded-md px-2 py-1 text-xs text-destructive transition-colors hover:bg-destructive/10 disabled:opacity-50"
                                >
                                    {stopRequest.isPending ? <Loader2 aria-hidden="true" className="size-3.5 animate-spin" /> : <Square aria-hidden="true" className="size-3.5" />}
                                    {t('stopRound')}
                                </button>
                            ) : null}
                            {requestActive ? (
                                <button
                                    type="button"
                                    disabled={stopRequest.isPending}
                                    onClick={() => void cancelRequest()}
                                    className="flex items-center gap-1.5 rounded-md px-2 py-1 text-xs text-destructive transition-colors hover:bg-destructive/10 disabled:opacity-50"
                                >
                                    {stopRequest.isPending ? <Loader2 aria-hidden="true" className="size-3.5 animate-spin" /> : <Square aria-hidden="true" className="size-3.5" />}
                                    {t('cancelRequest')}
                                </button>
                            ) : null}
                        </span>
                    ) : null}
                </div>
            </MorphingDialogTitle>

            <MorphingDialogDescription className="flex min-h-0 flex-1 flex-col gap-3">
                {showDiagnosticPanel ? (
                    <div className={cn(
                        'flex max-h-[40%] min-h-0 shrink-0 flex-col overflow-hidden rounded-2xl border',
                        hasError ? 'border-destructive/20 bg-destructive/5' : 'border-border/50 bg-secondary/30',
                    )}>
                        <button
                            type="button"
                            onClick={() => setDiagnosticExpanded((value) => !value)}
                            aria-expanded={diagnosticExpanded}
                            className={cn(
                                'flex w-full shrink-0 cursor-pointer items-center gap-2 px-3 py-2.5 text-left transition-colors hover:bg-muted/50',
                                hasError && 'hover:bg-destructive/10',
                            )}
                        >
                            <DiagnosticIcon aria-hidden="true" className={cn('size-4 shrink-0', hasError ? 'text-destructive' : 'text-muted-foreground')} />
                            <span className={cn('text-sm font-medium', hasError ? 'text-destructive' : 'text-secondary-foreground')}>
                                {diagnosticTitle}
                            </span>
                            <span className="ml-auto flex items-center gap-2">
                                {totalRounds > 1 ? (
                                    <Badge
                                        variant="outline"
                                        className={cn(
                                            'border-0 text-xs',
                                            hasError ? 'bg-destructive/10 text-destructive' : 'bg-secondary text-secondary-foreground',
                                        )}
                                    >
                                        {t('attemptsCount', { count: totalRounds })}
                                    </Badge>
                                ) : null}
                                {diagnosticExpanded ? <ChevronUp aria-hidden="true" className="size-4 text-muted-foreground" /> : <ChevronDown aria-hidden="true" className="size-4 text-muted-foreground" />}
                            </span>
                        </button>

                        {diagnosticExpanded ? (
                            <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-auto p-2.5 md:p-3">
                                {log.error ? (
                                    <div className="relative pl-1">
                                        <div className="absolute right-0 top-0">
                                            <CopyIconButton
                                                text={log.error}
                                                className="rounded-md p-1 text-destructive/60 transition-colors hover:bg-destructive/10 hover:text-destructive"
                                                copyIconClassName="size-4"
                                                checkIconClassName="size-4"
                                            />
                                        </div>
                                        <p className="pr-8 text-sm leading-relaxed text-destructive whitespace-pre-wrap wrap-break-word">
                                            {sanitizeErrorMessage(log.error)}
                                        </p>
                                    </div>
                                ) : null}

                                {mergedAttempts.length > 0 ? (
                                    <div className="flex flex-col gap-2">
                                        {mergedAttempts.map((attempt, idx) => {
                                            const meta = ATTEMPT_STATUS_META[attempt.status];
                                            const message = sanitizeErrorMessage(attempt.msg);
                                            const isFinalAttempt = attempt.lastAttemptNum === totalRounds;
                                            const attemptTarget = isFinalAttempt ? finalTarget : null;
                                            const canDisableAttempt = attempt.status === 'failed' && Boolean(attemptTarget?.can_disable_model);
                                            const disablePending = Boolean(attemptTarget && disablePendingKey && disablePendingKey === makeDisableTargetKey(attemptTarget));
                                            return (
                                                <div
                                                    key={`${attempt.attempt_num}-${attempt.lastAttemptNum}-${attempt.channel_name}-${attempt.model_name}-${idx}`}
                                                    className={cn(
                                                        'flex flex-col gap-2 rounded-xl border p-2.5 text-xs transition-colors',
                                                        meta.containerClassName,
                                                    )}
                                                >
                                                    <div className="flex items-start gap-2">
                                                        <Badge className={cn('h-5 shrink-0 border-0 px-1.5 text-[10px] font-bold uppercase shadow-none', meta.badgeClassName)}>
                                                            {t(meta.labelKey)}
                                                        </Badge>
                                                        <div className="min-w-0 flex-1">
                                                            <div className="flex flex-wrap items-center gap-2">
                                                                <span className="truncate font-semibold text-foreground">{attempt.channel_name || '-'}</span>
                                                                <span className="truncate text-muted-foreground">({attempt.model_name || '-'})</span>
                                                                <span className="text-[10px] tabular-nums text-muted-foreground">
                                                                    {t('retryIndex', { index: attempt.lastAttemptNum })}
                                                                </span>
                                                                {attempt.repeat > 1 ? (
                                                                    <Badge variant="outline" className="h-5 px-1.5 text-[10px] font-semibold tabular-nums">
                                                                        ×{attempt.repeat}
                                                                    </Badge>
                                                                ) : null}
                                                            </div>
                                                            {observedRounds.length > 0 && isFinalAttempt && attempt.status === 'running' ? (
                                                                <span className="mt-0.5 block text-[10px] tabular-nums text-muted-foreground">
                                                                    {formatRoundStartedAt(log.round_started_at || log.started_at)}
                                                                </span>
                                                            ) : null}
                                                        </div>
                                                        <div className="ml-auto flex shrink-0 items-center gap-2">
                                                            <span className="font-mono tabular-nums text-muted-foreground">
                                                                {attempt.status === 'running' ? null : formatDuration(attempt.totalDuration)}
                                                            </span>
                                                            {canDisableAttempt ? (
                                                                <AttemptDisableButton
                                                                    target={attemptTarget}
                                                                    pending={disablePending}
                                                                    onDisable={onDisable}
                                                                />
                                                            ) : null}
                                                        </div>
                                                    </div>
                                                    {message ? (
                                                        <div className={cn('border-l-2 pl-2 text-[11px] leading-relaxed whitespace-pre-wrap wrap-break-word', meta.messageClassName)}>
                                                            {message}
                                                        </div>
                                                    ) : null}
                                                </div>
                                            );
                                        })}
                                    </div>
                                ) : null}
                            </div>
                        ) : null}
                    </div>
                ) : null}

                <Tabs
                    value={bodyTab}
                    onValueChange={(value) => {
                        if (isBodyTab(value)) setBodyTab(value);
                    }}
                    className="flex min-h-0 flex-1 flex-col gap-0 overflow-hidden rounded-2xl border border-border bg-muted/20"
                >
                    <div className="flex h-10 shrink-0 items-center gap-2 border-b border-border bg-muted/50 px-2 md:px-3">
                        <TabsList
                            variant="text"
                            className="h-full min-w-0 flex-1 justify-start overflow-x-auto p-0 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
                        >
                            <TabsTrigger value="request" className="shrink-0 flex-none gap-1.5 px-2 text-xs">
                                <Send aria-hidden="true" className="size-3.5 text-green-500" />
                                {t('requestContent')}
                            </TabsTrigger>
                            <TabsTrigger value="response" className="shrink-0 flex-none gap-1.5 px-2 text-xs">
                                <MessageSquare aria-hidden="true" className="size-3.5 text-purple-500" />
                                {t('responseContent')}
                            </TabsTrigger>
                            <TabsTrigger value="effective" className="shrink-0 flex-none gap-1.5 px-2 text-xs">
                                <ArrowUpRight aria-hidden="true" className="size-3.5 text-sky-500" />
                                {t('effectiveRequest')}
                            </TabsTrigger>
                            <TabsTrigger value="upstream" className="shrink-0 flex-none gap-1.5 px-2 text-xs">
                                <Terminal aria-hidden="true" className="size-3.5 text-amber-500" />
                                {t('upstreamRawResponse')}
                            </TabsTrigger>
                        </TabsList>
                        {bodyTab === 'request' || bodyTab === 'response' ? (
                            <Badge variant="secondary" className="ml-auto shrink-0 text-xs">
                                {bodyTab === 'request'
                                    ? `${log.usage.prompt_tokens.toLocaleString()} ${t('tokens')}`
                                    : `${log.usage.completion_tokens.toLocaleString()} ${t('tokens')}`}
                            </Badge>
                        ) : null}
                    </div>

                    <TabsContent value="request" className="m-0 min-h-0 flex-1 overflow-auto">
                        {overridden ? (
                            <div className="flex items-start gap-2 border-b border-violet-500/20 bg-violet-500/10 px-4 py-2 text-[11px] leading-relaxed text-violet-700 dark:text-violet-300">
                                <SlidersHorizontal aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                                <span>{t('reasoningOverrideNote', { client: clientEffort, effective: effectiveEffort })}</span>
                            </div>
                        ) : null}
                        {!detailReady || requestQuery.isLoading ? (
                            <div className="flex min-h-32 items-center justify-center p-4">
                                <Loader2 aria-hidden="true" className="size-5 animate-spin text-muted-foreground" />
                            </div>
                        ) : requestQuery.error ? (
                            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-xs text-destructive">
                                <AlertCircle aria-hidden="true" className="size-5" />
                                <span>{t('detailUnavailable')}</span>
                            </div>
                        ) : (
                            <DeferredJsonContent
                                content={requestContent}
                                fallbackText={t('noRequestContent')}
                                isLoading={requestQuery.isFetching && requestContent === undefined}
                            />
                        )}
                    </TabsContent>

                    <TabsContent value="response" className="m-0 min-h-0 flex-1 overflow-auto">
                        {!detailReady ? (
                            <div className="flex min-h-32 items-center justify-center p-4">
                                <Loader2 aria-hidden="true" className="size-5 animate-spin text-muted-foreground" />
                            </div>
                        ) : isPending ? (
                            <div className="flex min-h-32 items-center justify-center gap-2 p-4 text-xs text-muted-foreground">
                                <Loader2 aria-hidden="true" className="size-4 animate-spin" />
                                {log.status === 'committed' ? t('responseStreaming') : t('waitingResponse')}
                            </div>
                        ) : responseQuery.isLoading ? (
                            <div className="flex min-h-32 items-center justify-center p-4">
                                <Loader2 aria-hidden="true" className="size-5 animate-spin text-muted-foreground" />
                            </div>
                        ) : responseQuery.error ? (
                            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-xs text-destructive">
                                <AlertCircle aria-hidden="true" className="size-5" />
                                <span>{t('detailUnavailable')}</span>
                            </div>
                        ) : (
                            <DeferredJsonContent
                                content={responseContent && responseContent.trim()
                                    ? responseContent
                                    : terminalFailed
                                        ? sanitizeErrorMessage(log.error)
                                        : responseContent}
                                fallbackText={t('noResponseContent')}
                            />
                        )}
                    </TabsContent>

                    <TabsContent value="effective" className="m-0 min-h-0 flex-1 overflow-auto">
                        {!log.persisted ? (
                            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-center text-xs text-muted-foreground">
                                <Info aria-hidden="true" className="size-5 opacity-70" />
                                <span className="max-w-md leading-relaxed">{t('effectiveUnavailableLive')}</span>
                            </div>
                        ) : !detailReady || persistedDetail.isLoading ? (
                            <div className="flex min-h-32 items-center justify-center p-4">
                                <Loader2 aria-hidden="true" className="size-5 animate-spin text-muted-foreground" />
                            </div>
                        ) : persistedDetail.error ? (
                            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-xs text-destructive">
                                <AlertCircle aria-hidden="true" className="size-5" />
                                <span>{t('detailUnavailable')}</span>
                            </div>
                        ) : (
                            <div className="flex flex-col gap-3 p-4">
                                <div className="flex items-start gap-2 rounded-xl border border-sky-500/20 bg-sky-500/10 px-3 py-2 text-[11px] leading-relaxed text-sky-700 dark:text-sky-300">
                                    <Info aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                                    <span>{t('effectiveRequestNote')}</span>
                                </div>
                                {effectiveEffort || clientEffort ? (
                                    <div className="flex items-start gap-2 rounded-xl border border-violet-500/20 bg-violet-500/10 px-3 py-2 text-[11px] leading-relaxed text-violet-700 dark:text-violet-300">
                                        {overridden ? (
                                            <SlidersHorizontal aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                                        ) : (
                                            <Brain aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                                        )}
                                        <span>
                                            {overridden
                                                ? t('reasoningOverrideNote', { client: clientEffort, effective: effectiveEffort })
                                                : t('effectiveReasoningNote', { effort: effectiveEffort || clientEffort })}
                                        </span>
                                    </div>
                                ) : null}
                                {!hasEffectiveRequest ? (
                                    <div className="flex min-h-24 flex-col items-center justify-center gap-2 rounded-xl border border-dashed border-border p-4 text-center text-xs text-muted-foreground">
                                        <Info aria-hidden="true" className="size-5 opacity-70" />
                                        <span className="max-w-md leading-relaxed">{t('noEffectiveRequest')}</span>
                                    </div>
                                ) : (
                                    <>
                                        <section className="flex flex-col gap-1.5">
                                            <div className="flex items-center justify-between gap-2">
                                                <span className="text-xs font-medium text-foreground">{t('effectiveUrl')}</span>
                                                {effectiveUrl ? (
                                                    <CopyIconButton
                                                        text={effectiveUrl}
                                                        className="rounded-md p-1 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                                                        copyIconClassName="size-3.5"
                                                        checkIconClassName="size-3.5"
                                                    />
                                                ) : null}
                                            </div>
                                            {effectiveUrl ? (
                                                <pre className="rounded-lg border border-border/60 bg-muted/40 px-3 py-2 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-break-word text-foreground">{effectiveUrl}</pre>
                                            ) : (
                                                <span className="px-1 text-xs italic text-muted-foreground">-</span>
                                            )}
                                        </section>
                                        <section className="flex flex-col gap-1.5">
                                            <div className="flex items-center justify-between gap-2">
                                                <span className="text-xs font-medium text-foreground">{t('effectiveHeaders')}</span>
                                                {effectiveHeaders ? (
                                                    <CopyIconButton
                                                        text={effectiveHeaders}
                                                        className="rounded-md p-1 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                                                        copyIconClassName="size-3.5"
                                                        checkIconClassName="size-3.5"
                                                    />
                                                ) : null}
                                            </div>
                                            {effectiveHeaders ? (
                                                <pre className="max-h-56 overflow-auto rounded-lg border border-border/60 bg-muted/40 px-3 py-2 font-mono text-xs leading-relaxed whitespace-pre-wrap wrap-break-word text-muted-foreground">{effectiveHeaders}</pre>
                                            ) : (
                                                <span className="px-1 text-xs italic text-muted-foreground">{t('noEffectiveHeaders')}</span>
                                            )}
                                        </section>
                                        <section className="flex flex-col gap-1.5">
                                            <div className="flex items-center justify-between gap-2">
                                                <span className="text-xs font-medium text-foreground">{t('effectiveBody')}</span>
                                                {effectiveBody ? (
                                                    <CopyIconButton
                                                        text={effectiveBody}
                                                        className="rounded-md p-1 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                                                        copyIconClassName="size-3.5"
                                                        checkIconClassName="size-3.5"
                                                    />
                                                ) : null}
                                            </div>
                                            <div className="overflow-hidden rounded-lg border border-border/60 bg-muted/20">
                                                <DeferredJsonContent
                                                    content={effectiveBody}
                                                    fallbackText={t('noEffectiveBody')}
                                                />
                                            </div>
                                        </section>
                                    </>
                                )}
                            </div>
                        )}
                    </TabsContent>

                    <TabsContent value="upstream" className="m-0 min-h-0 flex-1 overflow-auto">
                        {!log.persisted ? (
                            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-center text-xs text-muted-foreground">
                                <Info aria-hidden="true" className="size-5 opacity-70" />
                                <span className="max-w-md leading-relaxed">{t('upstreamUnavailableLive')}</span>
                            </div>
                        ) : !detailReady || persistedDetail.isLoading ? (
                            <div className="flex min-h-32 items-center justify-center p-4">
                                <Loader2 aria-hidden="true" className="size-5 animate-spin text-muted-foreground" />
                            </div>
                        ) : persistedDetail.error ? (
                            <div className="flex min-h-32 flex-col items-center justify-center gap-2 p-4 text-xs text-destructive">
                                <AlertCircle aria-hidden="true" className="size-5" />
                                <span>{t('detailUnavailable')}</span>
                            </div>
                        ) : (
                            <>
                                {upstreamContent.trim() ? (
                                    <div className="flex items-start gap-2 border-b border-border/50 bg-muted/30 px-4 py-2 text-[11px] leading-relaxed text-muted-foreground">
                                        <Info aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                                        <span>{t('upstreamRawNote')}</span>
                                    </div>
                                ) : null}
                                <RawUpstreamContent content={upstreamContent} emptyText={t('noUpstreamResponse')} />
                            </>
                        )}
                    </TabsContent>
                </Tabs>
            </MorphingDialogDescription>

            <div className="mt-3 flex w-full shrink-0 flex-wrap items-center gap-x-4 gap-y-2 text-xs tabular-nums text-muted-foreground">
                <LogMetrics log={log} brandColor={brandColor} variant="footer" />
            </div>
        </MorphingDialogContent>
    );
}

interface LogCardBodyProps {
    log: LogEntry;
    attempts: AttemptView[];
    channelName: string;
    actualModel: string;
    brandColor: string;
    Icon: ReturnType<typeof getModelIcon>['Icon'];
    iconClassName?: string;
}

// LogCardBody 渲染日志概览卡片, 点击后由外层 MorphingDialog 展开详情。
function LogCardBody({ log, attempts, channelName, actualModel, brandColor, Icon, iconClassName }: LogCardBodyProps) {
    const t = useTranslations('log.card');
    const isPending = !log.persisted && isPendingStatus(log.status);
    const terminalFailed = log.status === 'failed' || log.status === 'canceled';
    const latestAttemptError = useMemo(() => {
        for (let index = attempts.length - 1; index >= 0; index -= 1) {
            if (attempts[index].msg) return attempts[index].msg;
        }
        return '';
    }, [attempts]);
    const visibleError = log.status === 'committed' || log.status === 'success'
        ? ''
        : (log.error || latestAttemptError);
    const failedAttempts = attempts.filter((attempt) => attempt.status === 'failed').length;

    return (
        <MorphingDialogTrigger
            className={cn(
                'glass-card-interactive w-full rounded-3xl border bg-card text-left',
                terminalFailed
                    ? 'border-destructive/35 hover:border-destructive/60'
                    : isPending
                        ? 'border-sky-400/45 shadow-[0_0_24px_-10px_rgba(56,189,248,0.45)]'
                        : 'border-border',
            )}
        >
            <div className={cn('grid grid-cols-[auto_1fr] gap-4 p-4', terminalFailed || isPending ? 'items-start' : 'items-center')}>
                <div className="hidden md:block">
                    <Icon aria-hidden="true" className={iconClassName} width={40} height={40} />
                </div>
                <div className="@container col-span-2 flex min-w-0 flex-col gap-3 md:col-span-1">
                    <div className="flex min-w-0 items-start gap-3">
                        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 text-sm md:flex-nowrap">
                            <span className="flex w-full min-w-0 items-center gap-2 md:w-auto">
                                <span className="shrink-0 text-xs text-muted-foreground/70" title={t('clientProtocol')}>{protocolLabel(log.protocol)}</span>
                                <span className="truncate font-semibold text-card-foreground" title={log.model}>{log.model || t('unknownModel')}</span>
                                <ReasoningEffortBadge effort={log.reasoning_effort} clientEffort={log.client_reasoning_effort} />
                                <ArrowRight aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground/50" />
                            </span>
                            <span className="flex w-full min-w-0 items-center gap-2 md:w-auto">
                                <span className="shrink-0 text-xs text-muted-foreground/70" title={t('targetProtocol')}>{protocolLabel(log.target_protocol)}</span>
                                {attempts.length > 1 || isPending ? (
                                    <RetryBadgeWithTooltip channelName={channelName} brandColor={brandColor} attempts={attempts} pending={isPending} />
                                ) : (
                                    <Badge
                                        variant="secondary"
                                        className="max-w-56 shrink-0 truncate px-1.5 py-0 text-xs"
                                        style={{ backgroundColor: `${brandColor}15`, color: brandColor }}
                                        title={channelName}
                                    >
                                        {channelName}
                                    </Badge>
                                )}
                                <span className="truncate text-muted-foreground" title={actualModel}>{actualModel}</span>
                                {log.client_type ? (
                                    <Badge variant="outline" className="hidden h-5 shrink-0 gap-1 border-border/70 bg-muted/40 px-1.5 text-[10px] font-medium text-muted-foreground sm:inline-flex" title={log.user_agent || log.client_type}>
                                        <Laptop aria-hidden="true" className="size-2.5" />
                                        <span className="max-w-28 truncate">{log.client_type}</span>
                                    </Badge>
                                ) : null}
                                {log.client_ip ? (
                                    <span className="hidden shrink-0 items-center gap-1 font-mono text-[11px] tabular-nums text-muted-foreground/80 lg:inline-flex" title={t('clientIp')}>
                                        <Globe aria-hidden="true" className="size-3 opacity-70" />
                                        {log.client_ip}
                                    </span>
                                ) : null}
                            </span>
                        </div>
                        <StatusBadge status={log.status} />
                    </div>

                    <div className="grid grid-cols-12 gap-x-3 gap-y-2 text-xs tabular-nums text-muted-foreground @lg:grid-cols-6 @4xl:grid-cols-[minmax(max-content,1.7fr)_minmax(0,1.3fr)_repeat(8,minmax(0,1fr))_minmax(max-content,1.2fr)]">
                        <LogMetrics log={log} brandColor={brandColor} variant="card" />
                    </div>

                    {isPending ? (
                        <div className="overflow-hidden rounded-xl border border-sky-500/20 bg-sky-500/10 p-2.5">
                            <p className="line-clamp-2 text-xs text-sky-700 dark:text-sky-300">
                                <span className="font-medium">
                                    {log.status === 'committed'
                                        ? t('responseStreaming')
                                        : failedAttempts > 0
                                            ? t('retrying', { count: failedAttempts })
                                            : t('waitingResponse')}
                                </span>
                                {visibleError ? ` · ${sanitizeErrorMessage(visibleError)}` : null}
                            </p>
                        </div>
                    ) : null}

                    {!isPending && visibleError ? (
                        <div className="overflow-hidden rounded-xl border border-destructive/20 bg-destructive/10 p-2.5">
                            <p className="line-clamp-2 text-xs text-destructive whitespace-pre-line">
                                {sanitizeErrorMessage(visibleError)}
                            </p>
                        </div>
                    ) : null}

                </div>
            </div>
        </MorphingDialogTrigger>
    );
}

// LogCard 展示一条日志概览与详情弹窗; 运行中从 SSE 快照累积轮次, 失败时支持按站点元数据禁用模型。
export const LogCard = memo(function LogCard({ log, siteTargets = null }: { log: LogEntry; siteTargets?: LogSiteActionTargets | null }) {
    const t = useTranslations('log.card');
    const disableMutation = useDisableSiteModel();
    const [confirmTarget, setConfirmTarget] = useState<LogSiteActionTarget | null>(null);
    const [pendingDisableKey, setPendingDisableKey] = useState<string | null>(null);

    const actualModel = log.target_model || log.model;
    const { Icon, className: iconClassName, color: brandColor } = getModelIcon(actualModel);
    const channelName = channelDisplay(log);

    const [observedRounds, setObservedRounds] = useState<ObservedRound[]>(() => (
        log.round > 0
            ? [{
                round: log.round,
                channelKey: channelName,
                modelName: actualModel,
                error: log.error ?? '',
                sending: log.sending,
                startedAt: log.round_started_at || log.started_at,
            }]
            : []
    ));

    // 运行中逐条累积轮次快照; 进入新一轮时把此前仍在发送的轮次标记结束。
    useEffect(() => {
        if (log.round <= 0) return;
        const startedAt = log.round_started_at || log.started_at;
        setObservedRounds((current) => {
            const existing = current.find((item) => item.round === log.round);
            const unchanged = existing
                && existing.channelKey === channelName
                && existing.modelName === actualModel
                && existing.error === (log.error ?? '')
                && existing.sending === log.sending
                && existing.startedAt === startedAt
                && current.every((item) => item.round >= log.round || !item.sending);
            if (unchanged) return current;
            const nextRound: ObservedRound = {
                round: log.round,
                channelKey: channelName,
                modelName: actualModel,
                error: log.error ?? '',
                sending: log.sending,
                startedAt,
            };
            const closed = current.map((item) => (item.round < log.round && item.sending ? { ...item, sending: false } : item));
            return [nextRound, ...closed.filter((item) => item.round !== log.round)]
                .sort((a, b) => b.round - a.round)
                .slice(0, 50);
        });
    }, [log.round, channelName, actualModel, log.error, log.sending, log.round_started_at, log.started_at]);

    const attempts = useMemo(
        () => buildAttemptViews(log, observedRounds, channelName),
        [log, observedRounds, channelName],
    );

    const finalTarget = useMemo(
        () => resolveLogSiteActionTarget(siteTargets, log),
        [siteTargets, log],
    );

    const openDisableDialog = (target: LogSiteActionTarget) => {
        if (!target.can_disable_model || target.model_disabled) return;
        setConfirmTarget(target);
    };

    const confirmDisable = async () => {
        if (!confirmTarget || !confirmTarget.can_disable_model || confirmTarget.model_disabled) return;
        const target = confirmTarget;
        setPendingDisableKey(makeDisableTargetKey(target));
        try {
            await disableMutation.mutateAsync(target);
            toast.success(t('disabledSuccess', { model: target.model_name }));
            setConfirmTarget(null);
        } catch (cause) {
            toast.error(t('disableFailed'), { description: cause instanceof Error ? cause.message : undefined });
        } finally {
            setPendingDisableKey(null);
        }
    };

    return (
        <>
            <MorphingDialog>
                <LogCardBody
                    log={log}
                    attempts={attempts}
                    channelName={channelName}
                    actualModel={actualModel}
                    brandColor={brandColor}
                    Icon={Icon}
                    iconClassName={iconClassName}
                />
                <MorphingDialogContainer>
                    <LogDetail
                        log={log}
                        attempts={attempts}
                        observedRounds={observedRounds}
                        finalTarget={finalTarget}
                        disablePendingKey={pendingDisableKey}
                        onDisable={openDisableDialog}
                    />
                </MorphingDialogContainer>
            </MorphingDialog>
            <ConfirmDialog
                open={Boolean(confirmTarget)}
                onOpenChange={(open) => {
                    if (!open && !disableMutation.isPending) setConfirmTarget(null);
                }}
                title={t('confirmDisableTitle')}
                description={confirmTarget
                    ? t('confirmDisableDescription', {
                        site: confirmTarget.site_name || '-',
                        account: confirmTarget.account_name || '-',
                        group: confirmTarget.group_name || confirmTarget.group_key || '-',
                        model: confirmTarget.model_name,
                    })
                    : ''}
                confirmLabel={disableMutation.isPending ? t('disabling') : t('confirmDisable')}
                cancelLabel={t('cancel')}
                pending={disableMutation.isPending}
                onConfirm={() => void confirmDisable()}
            />
        </>
    );
});
