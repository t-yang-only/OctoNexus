import { useEffect, useMemo, useState } from 'react';
import { createPortal } from 'react-dom';
import { AnimatePresence, motion } from 'motion/react';
import {
    AlertTriangle,
    ArrowDown,
    ArrowUp,
    Check,
    CheckCircle2,
    ChevronDown,
    Clock,
    Fingerprint,
    FlaskConical,
    Gauge,
    Loader2,
    Pin,
    Play,
    Plus,
    Radio,
    RefreshCw,
    Search,
    SlidersHorizontal,
    Trash2,
    X,
    XCircle,
    Zap,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { Protocol, useChannelStats, useTestChannelModel, type ChannelTestResult } from '@/api/channel';
import {
    useChannelStatusMonitor,
    useDeleteChannelStatusItem,
    useSaveChannelStatusMode,
    useSaveChannelStatusTargets,
    type ChannelHealthState,
    type ChannelModelStatusCard,
    type ChannelStatusDiscoveryMode,
    type ChannelStatusRecentRecord,
    type ChannelStatusTarget,
    type StatusMonitorDays,
} from '@/api/monitor';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { AccountTest } from '@/components/modules/account-test';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { getModelIcon } from '@/lib/model-icons';
import { cn, formatCount, formatMoney } from '@/lib/utils';

const STATUS_PERIODS: StatusMonitorDays[] = [1, 7, 15, 30];
const HISTORY_SLOTS = 60;

function targetCardKey(channelId: number, modelName: string): string {
    return `${channelId}:${modelName}`;
}

function formatLatencyMs(ms: number): string {
    if (!Number.isFinite(ms) || ms <= 0) return '--';
    if (ms < 1000) return `${Math.round(ms)}ms`;
    if (ms < 10_000) return `${(ms / 1000).toFixed(2)}s`;
    return `${(ms / 1000).toFixed(1)}s`;
}

function formatRecordTime(value: string): string {
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return '--';
    return date.toLocaleString(undefined, {
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
        hour12: false,
    });
}

function protocolBadges(mask: number): Array<{ label: string; className: string }> {
    const items: Array<{ label: string; className: string }> = [];
    if (mask & Protocol.AnthropicMessage) {
        items.push({ label: 'Anthropic', className: 'bg-amber-500/15 text-amber-600 dark:text-amber-300 border-amber-500/25' });
    }
    if (mask & Protocol.OpenAIResponse) {
        items.push({ label: 'Responses', className: 'bg-sky-500/15 text-sky-600 dark:text-sky-300 border-sky-500/25' });
    }
    if (mask & Protocol.OpenAIChatCompletion) {
        items.push({ label: 'Chat', className: 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-300 border-emerald-500/25' });
    }
    if (mask & Protocol.OpenAIImage) {
        items.push({ label: 'Image', className: 'bg-violet-500/15 text-violet-600 dark:text-violet-300 border-violet-500/25' });
    }
    return items;
}

function healthMeta(health: ChannelHealthState, t: ReturnType<typeof useTranslations>) {
    switch (health) {
        case 'operational':
            return {
                label: t('health.operational'),
                pill: 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border-emerald-500/25',
                dot: 'bg-emerald-400',
            };
        case 'degraded':
            return {
                label: t('health.degraded'),
                pill: 'bg-amber-500/15 text-amber-600 dark:text-amber-300 border-amber-500/25',
                dot: 'bg-amber-400',
            };
        case 'outage':
            return {
                label: t('health.outage'),
                pill: 'bg-rose-500/15 text-rose-600 dark:text-rose-400 border-rose-500/25',
                dot: 'bg-rose-500',
            };
        default:
            return {
                label: t('health.nodata'),
                pill: 'bg-muted/70 text-muted-foreground border-border/60',
                dot: 'bg-muted-foreground/50',
            };
    }
}

function availabilityColorClass(value: number, hasData: boolean): string {
    if (!hasData) return 'text-muted-foreground';
    if (value >= 98) return 'text-emerald-500 dark:text-emerald-400';
    if (value >= 90) return 'text-amber-500 dark:text-amber-400';
    return 'text-rose-500 dark:text-rose-400';
}

function errorRateColorClass(value: number, hasData: boolean): string {
    if (!hasData) return 'text-muted-foreground';
    if (value === 0) return 'text-emerald-500 dark:text-emerald-400';
    if (value < 5) return 'text-amber-500 dark:text-amber-400';
    return 'text-rose-500 dark:text-rose-400';
}

function barAppearance(record: ChannelStatusRecentRecord | null, slowThresholdMs: number) {
    if (!record) {
        return {
            height: 'h-1.5',
            color: 'bg-muted-foreground/20',
        };
    }
    if (record.status === 'failed') {
        return {
            height: 'h-3',
            color: 'bg-rose-500 hover:bg-rose-400',
        };
    }
    if (record.status === 'canceled') {
        return {
            height: 'h-4',
            color: 'bg-orange-400 hover:bg-orange-300',
        };
    }
    if (record.latency_ms > slowThresholdMs) {
        return {
            height: 'h-5',
            color: 'bg-amber-400 hover:bg-amber-300',
        };
    }
    return {
        height: 'h-6',
        color: 'bg-emerald-500 hover:bg-emerald-400',
    };
}

function HistoryStrip({
    recent,
    avgLatencyMs,
}: {
    recent: ChannelStatusRecentRecord[];
    avgLatencyMs: number;
}) {
    const t = useTranslations('monitor.channelStatus');
    const slowThreshold = Math.max(12_000, avgLatencyMs > 0 ? avgLatencyMs * 2.6 : 15_000);
    const padded: Array<ChannelStatusRecentRecord | null> = useMemo(() => {
        const sliced = recent.slice(-HISTORY_SLOTS);
        const padCount = Math.max(0, HISTORY_SLOTS - sliced.length);
        return [...Array<ChannelStatusRecentRecord | null>(padCount).fill(null), ...sliced];
    }, [recent]);

    return (
        <div className="space-y-1.5 pt-1">
            <div className="flex items-center justify-between text-[11px] text-muted-foreground">
                <span>{t('recentRecords', { count: Math.min(recent.length, HISTORY_SLOTS), max: HISTORY_SLOTS })}</span>
                <span className="opacity-75">{t('passiveHint')}</span>
            </div>

            <div className="flex h-7 items-end gap-[2px] sm:gap-[3px]">
                {padded.map((record, index) => {
                    const look = barAppearance(record, slowThreshold);
                    if (!record) {
                        return (
                            <span
                                key={`empty-${index}`}
                                className={cn('min-w-0 flex-1 rounded-full transition-all', look.height, look.color)}
                            />
                        );
                    }
                    return (
                        <Tooltip key={`${record.id}-${index}`}>
                            <TooltipTrigger asChild>
                                <button
                                    type="button"
                                    aria-label={`${record.status} ${formatLatencyMs(record.latency_ms)}`}
                                    className={cn(
                                        'min-w-0 flex-1 cursor-pointer rounded-full transition-all focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-primary',
                                        look.height,
                                        look.color,
                                    )}
                                />
                            </TooltipTrigger>
                            <TooltipContent
                                side="top"
                                className="max-w-72 rounded-xl border border-border bg-popover/95 px-3 py-2 text-xs text-popover-foreground shadow-xl backdrop-blur-md [&>svg]:fill-popover"
                            >
                                <div className="space-y-1">
                                    <div className="flex items-center justify-between gap-3">
                                        <span className={cn(
                                            'font-semibold',
                                            record.status === 'success'
                                                ? 'text-emerald-500 dark:text-emerald-400'
                                                : record.status === 'canceled'
                                                    ? 'text-amber-500 dark:text-amber-400'
                                                    : 'text-rose-500 dark:text-rose-400',
                                        )}>
                                            {record.status === 'success'
                                                ? t('recordStatus.success')
                                                : record.status === 'canceled'
                                                    ? t('recordStatus.canceled')
                                                    : t('recordStatus.failed')}
                                        </span>
                                        <span className="font-mono text-[10px] tabular-nums text-muted-foreground">
                                            {formatRecordTime(record.started_at)}
                                        </span>
                                    </div>
                                    <div className="grid grid-cols-2 gap-x-3 gap-y-0.5 text-[11px] tabular-nums text-muted-foreground">
                                        <span>{t('latency')}: <strong className="text-foreground">{formatLatencyMs(record.latency_ms)}</strong></span>
                                        <span>{t('ttft')}: <strong className="text-foreground">{formatLatencyMs(record.ttft_ms)}</strong></span>
                                        <span>{t('speed')}: <strong className="text-foreground">{record.tps > 0 ? `${record.tps.toFixed(1)} t/s` : '--'}</strong></span>
                                        <span>{t('tokens')}: <strong className="text-foreground">{record.tokens.toLocaleString()}</strong></span>
                                    </div>
                                    {(record.client_type || record.client_ip) && (
                                        <div className="border-t border-border/50 pt-1 text-[10px] text-muted-foreground">
                                            {[record.client_type, record.client_ip].filter(Boolean).join(' · ')}
                                        </div>
                                    )}
                                    {record.error && (
                                        <p className="line-clamp-2 border-t border-border/50 pt-1 text-[10px] leading-snug text-rose-500 dark:text-rose-400">
                                            {record.error}
                                        </p>
                                    )}
                                </div>
                            </TooltipContent>
                        </Tooltip>
                    );
                })}
            </div>

            <div className="flex items-center justify-between font-mono text-[10px] tracking-wider text-muted-foreground/70">
                <span>PAST</span>
                <span>NOW</span>
            </div>
        </div>
    );
}

interface ManualTestEntry {
    loading: boolean;
    result?: ChannelTestResult;
    error?: string;
}

function StatusCard({
    card,
    days,
    manualTestEnabled,
    testEntry,
    onRunTest,
    onSelect,
}: {
    card: ChannelModelStatusCard;
    days: StatusMonitorDays;
    manualTestEnabled: boolean;
    testEntry?: ManualTestEntry;
    onRunTest: (card: ChannelModelStatusCard) => void;
    onSelect: (card: ChannelModelStatusCard) => void;
}) {
    const t = useTranslations('monitor.channelStatus');
    const { Icon, className: iconClassName } = getModelIcon(card.model_name);
    const health = healthMeta(card.health, t);
    const protos = protocolBadges(card.protocols);
    const hasData = card.requests > 0;
    const totalTokensFmt = formatCount(card.total_tokens).formatted;
    const costFmt = formatMoney(card.cost).formatted;

    return (
        <article
            role="button"
            tabIndex={0}
            onClick={() => onSelect(card)}
            onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    onSelect(card);
                }
            }}
            className="glass-card-interactive group relative flex cursor-pointer flex-col justify-between gap-4 rounded-3xl border border-border bg-card p-4 text-left text-card-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 sm:p-5"
        >
            {/* 头部：图标 + 渠道名 + 协议/模型 + 健康状态 */}
            <div className="flex items-start justify-between gap-3">
                <div className="flex min-w-0 items-start gap-3">
                    <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl border border-border/60 bg-background/60 dark:bg-white/[0.04]">
                        <Icon aria-hidden="true" className={iconClassName} width={22} height={22} />
                    </span>
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1.5">
                            <h3 className="truncate text-sm font-semibold tracking-tight text-card-foreground sm:text-base" title={card.channel_name}>
                                {card.channel_name}
                            </h3>
                            {!card.channel_enabled && (
                                <Badge variant="outline" className="h-4 border-border/70 px-1.5 text-[10px] text-muted-foreground">
                                    {t('disabled')}
                                </Badge>
                            )}
                            {card.pinned && (
                                <Pin aria-hidden="true" className="size-3 shrink-0 text-primary/70" />
                            )}
                        </div>
                        <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs">
                            {protos.length > 0 ? protos.slice(0, 2).map((p) => (
                                <span
                                    key={p.label}
                                    className={cn('inline-flex items-center rounded-md border px-1.5 py-0 text-[10px] font-medium', p.className)}
                                >
                                    {p.label}
                                </span>
                            )) : null}
                            <span className="truncate font-mono text-[11px] text-muted-foreground" title={card.model_name}>
                                {card.model_name}
                            </span>
                            {card.label && (
                                <span className="max-w-36 truncate rounded-md border border-border/60 bg-muted/50 px-1.5 py-0 text-[10px] text-muted-foreground" title={card.label}>
                                    {card.label}
                                </span>
                            )}
                        </div>
                    </div>
                </div>

                <div className="flex shrink-0 items-center gap-1.5" onClick={(e) => e.stopPropagation()}>
                    {manualTestEnabled && (
                        <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            disabled={Boolean(testEntry?.loading)}
                            onClick={() => onRunTest(card)}
                            className="h-6 rounded-full px-2.5 text-[11px]"
                        >
                            {testEntry?.loading ? (
                                <Loader2 aria-hidden="true" className="size-3 animate-spin" />
                            ) : (
                                <Play aria-hidden="true" className="size-2.5" />
                            )}
                            {t('manualTest.runOne')}
                        </Button>
                    )}
                    <span className={cn('inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium', health.pill)}>
                        <span aria-hidden="true" className={cn('size-1.5 rounded-full', health.dot)} />
                        {health.label}
                    </span>
                </div>
            </div>

            {/* 仅在手动开启测试且已执行时展示探测结果，平时完全隐藏 */}
            {manualTestEnabled && testEntry && (testEntry.loading || testEntry.result || testEntry.error) && (
                <div className={cn(
                    'flex flex-col gap-1 rounded-2xl border px-3 py-2 text-xs',
                    testEntry.loading
                        ? 'border-sky-500/25 bg-sky-500/10 text-sky-600 dark:text-sky-300'
                        : testEntry.result?.ok
                            ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300'
                            : 'border-rose-500/25 bg-rose-500/10 text-rose-600 dark:text-rose-300',
                )}>
                    <div className="flex items-center justify-between gap-2">
                        <span className="inline-flex items-center gap-1.5 font-medium">
                            {testEntry.loading ? (
                                <>
                                    <Loader2 aria-hidden="true" className="size-3.5 animate-spin" />
                                    {t('manualTest.testing')}
                                </>
                            ) : testEntry.result?.ok ? (
                                <>
                                    <CheckCircle2 aria-hidden="true" className="size-3.5" />
                                    {t('manualTest.passed')}
                                </>
                            ) : (
                                <>
                                    <XCircle aria-hidden="true" className="size-3.5" />
                                    {t('manualTest.failed')}
                                </>
                            )}
                        </span>
                        {testEntry.result && (
                            <span className="font-mono text-[11px] tabular-nums opacity-85">
                                {testEntry.result.status_code > 0 ? `HTTP ${testEntry.result.status_code} · ` : ''}
                                {formatLatencyMs(testEntry.result.latency_ms)}
                            </span>
                        )}
                    </div>
                    {(testEntry.error || testEntry.result?.message) && !testEntry.loading && (
                        <p className="line-clamp-2 text-[11px] opacity-90">
                            {testEntry.error || testEntry.result?.message}
                        </p>
                    )}
                </div>
            )}

            {/* 2x2 详细指标：对话延迟(含P95) · 首字延迟(TTFT) · 输出速度(t/s) · 错误率(含成功/失败数) */}
            <div className="grid grid-cols-2 gap-2.5">
                <div className="rounded-2xl border border-border/60 bg-background/50 px-3 py-2.5 dark:bg-white/[0.025]">
                    <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <Zap aria-hidden="true" className="size-3 text-amber-400" />
                        <span>{t('latency')}</span>
                    </div>
                    <div className="mt-1 flex items-baseline justify-between gap-2">
                        <span className="text-base font-semibold tabular-nums text-card-foreground sm:text-lg">
                            {formatLatencyMs(card.avg_latency_ms)}
                        </span>
                        <span className="text-[10px] tabular-nums text-muted-foreground">
                            P95 {formatLatencyMs(card.p95_latency_ms)}
                        </span>
                    </div>
                </div>

                <div className="rounded-2xl border border-border/60 bg-background/50 px-3 py-2.5 dark:bg-white/[0.025]">
                    <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <Clock aria-hidden="true" className="size-3 text-sky-400" />
                        <span>{t('ttft')}</span>
                    </div>
                    <div className="mt-1 flex items-baseline justify-between gap-2">
                        <span className="text-base font-semibold tabular-nums text-card-foreground sm:text-lg">
                            {formatLatencyMs(card.avg_ttft_ms)}
                        </span>
                        <span className="text-[10px] tabular-nums text-muted-foreground">
                            P95 {formatLatencyMs(card.p95_ttft_ms)}
                        </span>
                    </div>
                </div>

                <div className="rounded-2xl border border-border/60 bg-background/50 px-3 py-2.5 dark:bg-white/[0.025]">
                    <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <Gauge aria-hidden="true" className="size-3 text-primary" />
                        <span>{t('speed')}</span>
                    </div>
                    <div className="mt-1 flex items-baseline justify-between gap-2">
                        <span className="text-base font-semibold tabular-nums text-card-foreground sm:text-lg">
                            {card.avg_tps > 0 ? (
                                <>
                                    {card.avg_tps.toFixed(1)}
                                    <span className="ml-0.5 text-xs font-normal text-muted-foreground">t/s</span>
                                </>
                            ) : '--'}
                        </span>
                        <span className="truncate text-[10px] tabular-nums text-muted-foreground">
                            {totalTokensFmt.value}{totalTokensFmt.unit} {t('tokensShort')}
                        </span>
                    </div>
                </div>

                <div className="rounded-2xl border border-border/60 bg-background/50 px-3 py-2.5 dark:bg-white/[0.025]">
                    <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <AlertTriangle aria-hidden="true" className="size-3 text-rose-400" />
                        <span>{t('errorRate')}</span>
                    </div>
                    <div className="mt-1 flex items-baseline justify-between gap-2">
                        <span className={cn('text-base font-semibold tabular-nums sm:text-lg', errorRateColorClass(card.error_rate, hasData))}>
                            {hasData ? `${card.error_rate.toFixed(2)}%` : '--'}
                        </span>
                        <span className="truncate text-[10px] tabular-nums text-muted-foreground">
                            {t('errorCounts', { failed: card.failed + card.canceled, total: card.requests })}
                        </span>
                    </div>
                </div>
            </div>

            {/* 可用性大数字 + 调用量/费用摘要 */}
            <div className="flex items-end justify-between gap-3 border-t border-border/50 pt-3">
                <div className="min-w-0 space-y-0.5">
                    <div className="text-xs text-muted-foreground">
                        {t('availabilityLabel', { days: days === 1 ? t('period24h') : t('periodDays', { days }) })}
                    </div>
                    <div className="flex flex-wrap items-center gap-x-2 text-[11px] tabular-nums text-muted-foreground/85">
                        <span>{t('callsCount', { count: card.requests })}</span>
                        <span>·</span>
                        <span>{costFmt.unit}{costFmt.value}</span>
                    </div>
                </div>
                <div className={cn('text-2xl leading-none font-bold tracking-tight tabular-nums sm:text-3xl', availabilityColorClass(card.availability, hasData))}>
                    {hasData ? (
                        <>
                            {card.availability.toFixed(2)}
                            <span className="ml-0.5 text-sm font-semibold opacity-80">%</span>
                        </>
                    ) : '--'}
                </div>
            </div>

            {/* 近 60 次状态竖条 */}
            <div onClick={(e) => e.stopPropagation()}>
                <HistoryStrip recent={card.recent} avgLatencyMs={card.avg_latency_ms} />
            </div>

            {card.last_error && card.health !== 'operational' && (
                <div className="rounded-xl border border-rose-500/20 bg-rose-500/10 px-2.5 py-1.5 text-[11px] leading-snug text-rose-600 dark:text-rose-300">
                    <span className="line-clamp-1">{card.last_error}</span>
                </div>
            )}
        </article>
    );
}

function ManageTargetsDialog({
    open,
    onOpenChange,
    initialTargets,
    onSave,
    saving,
}: {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    initialTargets: ChannelStatusTarget[];
    onSave: (targets: ChannelStatusTarget[]) => Promise<void>;
    saving: boolean;
}) {
    const t = useTranslations('monitor.channelStatus.manage');
    const { data: channels = [], isLoading: channelsLoading } = useChannelStats(open);
    const [draft, setDraft] = useState<ChannelStatusTarget[]>(initialTargets);
    const [selectedChannelId, setSelectedChannelId] = useState<number>(0);
    const [channelPickerOpen, setChannelPickerOpen] = useState(false);
    const [channelSearch, setChannelSearch] = useState('');
    const [selectedModel, setSelectedModel] = useState<string>('');
    const [modelFilter, setModelFilter] = useState<string>('');
    const [label, setLabel] = useState<string>('');

    useEffect(() => {
        if (open) {
            setDraft(initialTargets);
            setChannelSearch('');
            setModelFilter('');
            setLabel('');
        }
    }, [open, initialTargets]);

    useEffect(() => {
        if (!open || channels.length === 0) return;
        setSelectedChannelId((current) => {
            if (current > 0 && channels.some((ch) => ch.channel_id === current)) return current;
            return channels[0].channel_id;
        });
    }, [open, channels]);

    const currentChannel = useMemo(
        () => channels.find((ch) => ch.channel_id === selectedChannelId),
        [channels, selectedChannelId],
    );

    const filteredChannels = useMemo(() => {
        const q = channelSearch.trim().toLowerCase();
        if (!q) return channels;
        return channels.filter((ch) => ch.channel_name.toLowerCase().includes(q));
    }, [channels, channelSearch]);

    const filteredModels = useMemo(() => {
        const list = currentChannel?.models.map((m) => m.model_name) ?? [];
        const q = modelFilter.trim().toLowerCase();
        if (!q) return list;
        return list.filter((name) => name.toLowerCase().includes(q));
    }, [currentChannel, modelFilter]);

    useEffect(() => {
        if (!currentChannel) return;
        const models = currentChannel.models.map((m) => m.model_name);
        if (models.length === 0) {
            setSelectedModel('');
        } else if (!models.includes(selectedModel)) {
            setSelectedModel(models[0]);
        }
    }, [currentChannel, selectedModel]);

    const channelNameById = useMemo(
        () => new Map(channels.map((ch) => [ch.channel_id, ch.channel_name])),
        [channels],
    );

    const handleAdd = () => {
        const modelName = selectedModel.trim();
        if (!selectedChannelId || !modelName) return;
        if (draft.some((item) => item.channel_id === selectedChannelId && item.model_name === modelName)) {
            toast.info(t('duplicate'));
            return;
        }
        setDraft((prev) => [...prev, { channel_id: selectedChannelId, model_name: modelName, label: label.trim() || undefined }]);
        setLabel('');
    };

    const moveItem = (index: number, delta: -1 | 1) => {
        setDraft((prev) => {
            const targetIdx = index + delta;
            if (targetIdx < 0 || targetIdx >= prev.length) return prev;
            const next = [...prev];
            [next[index], next[targetIdx]] = [next[targetIdx], next[index]];
            return next;
        });
    };

    const removeItem = (index: number) => {
        setDraft((prev) => prev.filter((_, i) => i !== index));
    };

    useEffect(() => {
        if (!open) return;
        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape' && !saving && !channelPickerOpen) onOpenChange(false);
        };
        window.addEventListener('keydown', handleKeyDown);
        return () => window.removeEventListener('keydown', handleKeyDown);
    }, [open, saving, channelPickerOpen, onOpenChange]);

    if (typeof document === 'undefined') return null;

    return createPortal(
        <AnimatePresence>
            {open ? (
                <>
                    <motion.div
                        key="status-targets-backdrop"
                        initial={{ opacity: 0 }}
                        animate={{ opacity: 1 }}
                        exit={{ opacity: 0 }}
                        transition={{ duration: 0.15 }}
                        className="fixed inset-0 z-[70] bg-black/50 backdrop-blur-xs"
                        onClick={() => {
                            if (!saving) onOpenChange(false);
                        }}
                    />
                    <div className="fixed inset-0 z-[70] flex items-center justify-center p-4">
                        <motion.div
                            key="status-targets-modal"
                            role="dialog"
                            aria-modal="true"
                            initial={{ opacity: 0, scale: 0.96, y: 8 }}
                            animate={{ opacity: 1, scale: 1, y: 0 }}
                            exit={{ opacity: 0, scale: 0.96, y: 8 }}
                            transition={{ duration: 0.18 }}
                            className="flex max-h-[88vh] w-full max-w-xl flex-col overflow-hidden rounded-3xl border border-border bg-card p-5 text-card-foreground shadow-2xl sm:p-6"
                        >
                            <div className="flex items-start justify-between gap-3">
                                <div className="min-w-0">
                                    <h3 className="text-base font-semibold text-card-foreground">{t('title')}</h3>
                                    <p className="mt-1 text-xs leading-relaxed text-muted-foreground">{t('description')}</p>
                                </div>
                                <button
                                    type="button"
                                    disabled={saving}
                                    onClick={() => onOpenChange(false)}
                                    className="flex size-7 shrink-0 items-center justify-center rounded-xl text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-40"
                                    aria-label={t('cancel')}
                                >
                                    <X aria-hidden="true" className="size-4" />
                                </button>
                            </div>

                            <div className="mt-4 min-h-0 flex-1 space-y-4 overflow-y-auto pr-0.5">
                                {/* 添加表单 */}
                                <div className="space-y-3 rounded-2xl border border-border/70 bg-muted/20 p-3.5">
                                    <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                                        <div className="space-y-1">
                                            <label className="text-xs font-medium text-muted-foreground">{t('channel')}</label>
                                            <Popover open={channelPickerOpen} onOpenChange={setChannelPickerOpen}>
                                                <PopoverTrigger asChild>
                                                    <button
                                                        type="button"
                                                        disabled={channelsLoading}
                                                        className={cn(
                                                            'flex h-9 w-full items-center justify-between gap-2 rounded-xl border border-input bg-background/60 px-3 text-left text-xs text-foreground shadow-2xs backdrop-blur-sm transition-[border-color,background-color,box-shadow] duration-200 hover:border-foreground/20 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/35 focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-50 dark:bg-white/[0.04] dark:hover:bg-white/[0.07]',
                                                            channelPickerOpen && 'border-primary/50 ring-[3px] ring-primary/20',
                                                        )}
                                                    >
                                                        <span className="flex min-w-0 items-center gap-2">
                                                            <span className="truncate font-medium">
                                                                {currentChannel ? currentChannel.channel_name : t('selectChannel')}
                                                            </span>
                                                            {currentChannel && (
                                                                <span className="shrink-0 rounded-md bg-muted/80 px-1.5 py-0.5 text-[10px] tabular-nums text-muted-foreground">
                                                                    {currentChannel.models.length}
                                                                </span>
                                                            )}
                                                        </span>
                                                        <ChevronDown
                                                            aria-hidden="true"
                                                            className={cn('size-3.5 shrink-0 text-muted-foreground transition-transform duration-200', channelPickerOpen && 'rotate-180')}
                                                        />
                                                    </button>
                                                </PopoverTrigger>
                                                <PopoverContent
                                                    align="start"
                                                    sideOffset={6}
                                                    className="w-[var(--radix-popover-trigger-width)] min-w-60 p-2"
                                                >
                                                    <div className="relative mb-2">
                                                        <Search aria-hidden="true" className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                                                        <Input
                                                            value={channelSearch}
                                                            onChange={(e) => setChannelSearch(e.target.value)}
                                                            placeholder={t('searchChannelPlaceholder')}
                                                            className="h-8 rounded-xl pl-8 pr-7 text-xs"
                                                        />
                                                        {channelSearch && (
                                                            <button
                                                                type="button"
                                                                onClick={() => setChannelSearch('')}
                                                                className="absolute right-2 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                                                            >
                                                                <X aria-hidden="true" className="size-3" />
                                                            </button>
                                                        )}
                                                    </div>
                                                    <div className="max-h-60 space-y-0.5 overflow-y-auto">
                                                        {filteredChannels.length === 0 ? (
                                                            <div className="py-5 text-center text-xs text-muted-foreground">
                                                                {t('noChannelMatch')}
                                                            </div>
                                                        ) : (
                                                            filteredChannels.map((ch) => {
                                                                const selected = ch.channel_id === selectedChannelId;
                                                                return (
                                                                    <button
                                                                        key={ch.channel_id}
                                                                        type="button"
                                                                        onClick={() => {
                                                                            setSelectedChannelId(ch.channel_id);
                                                                            setModelFilter('');
                                                                            setChannelPickerOpen(false);
                                                                        }}
                                                                        className={cn(
                                                                            'flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-2 text-left text-xs transition-colors',
                                                                            selected
                                                                                ? 'bg-primary/14 font-medium text-primary'
                                                                                : 'text-popover-foreground hover:bg-muted/70',
                                                                        )}
                                                                    >
                                                                        <span className="flex min-w-0 items-center gap-2">
                                                                            <span
                                                                                aria-hidden="true"
                                                                                className={cn(
                                                                                    'size-1.5 shrink-0 rounded-full',
                                                                                    ch.effective_enabled ? 'bg-emerald-400' : 'bg-muted-foreground/40',
                                                                                )}
                                                                            />
                                                                            <span className="truncate">{ch.channel_name}</span>
                                                                        </span>
                                                                        <span className="flex shrink-0 items-center gap-1.5">
                                                                            <span className="rounded-md bg-muted/70 px-1.5 py-0.5 text-[10px] tabular-nums text-muted-foreground">
                                                                                {ch.models.length}
                                                                            </span>
                                                                            {selected && <Check aria-hidden="true" className="size-3.5 text-primary" />}
                                                                        </span>
                                                                    </button>
                                                                );
                                                            })
                                                        )}
                                                    </div>
                                                </PopoverContent>
                                            </Popover>
                                        </div>

                                        <div className="space-y-1">
                                            <label className="text-xs font-medium text-muted-foreground">{t('model')}</label>
                                            <Input
                                                value={modelFilter}
                                                onChange={(e) => {
                                                    setModelFilter(e.target.value);
                                                    if (e.target.value.trim()) setSelectedModel(e.target.value.trim());
                                                }}
                                                placeholder={t('searchModelPlaceholder')}
                                                className="h-9 rounded-xl text-xs"
                                            />
                                        </div>
                                    </div>

                                    {filteredModels.length > 0 && (
                                        <div className="flex max-h-28 flex-wrap gap-1.5 overflow-y-auto rounded-xl border border-border/50 bg-background/60 p-2">
                                            {filteredModels.slice(0, 60).map((name) => {
                                                const active = selectedModel === name;
                                                return (
                                                    <button
                                                        key={name}
                                                        type="button"
                                                        onClick={() => setSelectedModel(name)}
                                                        className={cn(
                                                            'rounded-lg border px-2 py-0.5 font-mono text-[11px] transition-colors',
                                                            active
                                                                ? 'border-primary/50 bg-primary/15 font-medium text-primary'
                                                                : 'border-border/60 bg-card/80 text-muted-foreground hover:border-primary/30 hover:text-foreground',
                                                        )}
                                                    >
                                                        {name}
                                                    </button>
                                                );
                                            })}
                                        </div>
                                    )}

                                    <div className="flex flex-col gap-2 sm:flex-row">
                                        <Input
                                            value={label}
                                            onChange={(e) => setLabel(e.target.value)}
                                            placeholder={t('labelPlaceholder')}
                                            maxLength={48}
                                            className="h-9 flex-1 rounded-xl text-xs"
                                        />
                                        <Button
                                            type="button"
                                            size="sm"
                                            onClick={handleAdd}
                                            disabled={!selectedChannelId || !selectedModel.trim()}
                                            className="h-9 shrink-0 rounded-xl px-4"
                                        >
                                            <Plus aria-hidden="true" className="size-3.5" />
                                            {t('add')}
                                        </Button>
                                    </div>
                                </div>

                                {/* 已固定列表 */}
                                <div className="space-y-2">
                                    <div className="flex items-center justify-between text-xs">
                                        <span className="font-medium text-muted-foreground">
                                            {t('pinnedList', { count: draft.length })}
                                        </span>
                                        {draft.length > 0 && (
                                            <button
                                                type="button"
                                                onClick={() => setDraft([])}
                                                className="text-xs text-muted-foreground transition-colors hover:text-destructive"
                                            >
                                                {t('clearAll')}
                                            </button>
                                        )}
                                    </div>

                                    {draft.length === 0 ? (
                                        <div className="rounded-2xl border border-dashed border-border/70 px-4 py-6 text-center text-xs text-muted-foreground">
                                            {t('emptyHint')}
                                        </div>
                                    ) : (
                                        <div className="max-h-56 space-y-1.5 overflow-y-auto pr-1">
                                            {draft.map((item, index) => (
                                                <div
                                                    key={`${item.channel_id}:${item.model_name}`}
                                                    className="flex items-center gap-2 rounded-xl border border-border/60 bg-background/60 px-3 py-2 text-xs"
                                                >
                                                    <div className="min-w-0 flex-1">
                                                        <div className="flex flex-wrap items-center gap-1.5">
                                                            <span className="font-medium text-foreground">
                                                                {channelNameById.get(item.channel_id) ?? `#${item.channel_id}`}
                                                            </span>
                                                            <span className="font-mono text-[11px] text-muted-foreground">
                                                                {item.model_name}
                                                            </span>
                                                            {item.label && (
                                                                <Badge variant="secondary" className="h-4 px-1.5 text-[10px]">
                                                                    {item.label}
                                                                </Badge>
                                                            )}
                                                        </div>
                                                    </div>
                                                    <div className="flex shrink-0 items-center gap-0.5">
                                                        <button
                                                            type="button"
                                                            disabled={index === 0}
                                                            onClick={() => moveItem(index, -1)}
                                                            className="flex size-6 items-center justify-center rounded-md text-muted-foreground hover:bg-muted disabled:opacity-30"
                                                        >
                                                            <ArrowUp aria-hidden="true" className="size-3.5" />
                                                        </button>
                                                        <button
                                                            type="button"
                                                            disabled={index === draft.length - 1}
                                                            onClick={() => moveItem(index, 1)}
                                                            className="flex size-6 items-center justify-center rounded-md text-muted-foreground hover:bg-muted disabled:opacity-30"
                                                        >
                                                            <ArrowDown aria-hidden="true" className="size-3.5" />
                                                        </button>
                                                        <button
                                                            type="button"
                                                            onClick={() => removeItem(index)}
                                                            className="flex size-6 items-center justify-center rounded-md text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
                                                        >
                                                            <Trash2 aria-hidden="true" className="size-3.5" />
                                                        </button>
                                                    </div>
                                                </div>
                                            ))}
                                        </div>
                                    )}
                                </div>
                            </div>

                            <div className="mt-5 flex items-center justify-end gap-2 border-t border-border/50 pt-4">
                                <Button type="button" variant="outline" size="sm" className="rounded-xl" disabled={saving} onClick={() => onOpenChange(false)}>
                                    {t('cancel')}
                                </Button>
                                <Button
                                    type="button"
                                    size="sm"
                                    className="rounded-xl"
                                    disabled={saving}
                                    onClick={() => void onSave(draft)}
                                >
                                    {saving && <Loader2 aria-hidden="true" className="size-3.5 animate-spin" />}
                                    {t('save')}
                                </Button>
                            </div>
                        </motion.div>
                    </div>
                </>
            ) : null}
        </AnimatePresence>,
        document.body,
    );
}

function StatusDetailModal({
    card,
    days,
    discoveryMode,
    testEntry,
    deleting,
    pinning,
    onClose,
    onRunTest,
    onPin,
    onDelete,
}: {
    card: ChannelModelStatusCard | null;
    days: StatusMonitorDays;
    discoveryMode: ChannelStatusDiscoveryMode;
    testEntry?: ManualTestEntry;
    deleting: boolean;
    pinning: boolean;
    onClose: () => void;
    onRunTest: (card: ChannelModelStatusCard) => void;
    onPin: (card: ChannelModelStatusCard) => Promise<void>;
    onDelete: (card: ChannelModelStatusCard) => Promise<void>;
}) {
    const t = useTranslations('monitor.channelStatus');

    useEffect(() => {
        if (!card) return;
        const onKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape' && !deleting && !pinning) onClose();
        };
        window.addEventListener('keydown', onKeyDown);
        return () => window.removeEventListener('keydown', onKeyDown);
    }, [card, deleting, pinning, onClose]);

    if (typeof document === 'undefined') return null;

    const recentDesc = card ? [...card.recent].reverse() : [];

    return createPortal(
        <AnimatePresence>
            {card ? (
                <>
                    <motion.div
                        key="status-detail-backdrop"
                        initial={{ opacity: 0 }}
                        animate={{ opacity: 1 }}
                        exit={{ opacity: 0 }}
                        transition={{ duration: 0.15 }}
                        className="fixed inset-0 z-[70] bg-black/55 backdrop-blur-xs"
                        onClick={() => {
                            if (!deleting && !pinning) onClose();
                        }}
                    />
                    <div className="fixed inset-0 z-[70] flex items-center justify-center p-4">
                        <motion.div
                            key="status-detail-modal"
                            role="dialog"
                            aria-modal="true"
                            initial={{ opacity: 0, scale: 0.96, y: 10 }}
                            animate={{ opacity: 1, scale: 1, y: 0 }}
                            exit={{ opacity: 0, scale: 0.96, y: 10 }}
                            transition={{ duration: 0.18 }}
                            className="flex max-h-[88vh] w-full max-w-2xl flex-col overflow-hidden rounded-3xl border border-border bg-card p-5 text-card-foreground shadow-2xl sm:p-6"
                        >
                            {(() => {
                                const { Icon, className: iconClassName } = getModelIcon(card.model_name);
                                const health = healthMeta(card.health, t);
                                const protos = protocolBadges(card.protocols);
                                const hasData = card.requests > 0;
                                const inFmt = formatCount(card.input_tokens).formatted;
                                const outFmt = formatCount(card.output_tokens).formatted;
                                const cacheFmt = formatCount(card.cached_tokens).formatted;
                                const costFmt = formatMoney(card.cost).formatted;

                                return (
                                    <>
                                        {/* 头部 */}
                                        <div className="flex items-start justify-between gap-3">
                                            <div className="flex min-w-0 items-start gap-3">
                                                <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl border border-border/60 bg-background/60 dark:bg-white/[0.04]">
                                                    <Icon aria-hidden="true" className={iconClassName} width={22} height={22} />
                                                </span>
                                                <div className="min-w-0">
                                                    <div className="flex flex-wrap items-center gap-1.5">
                                                        <h3 className="truncate text-base font-semibold tracking-tight">
                                                            {card.channel_name}
                                                        </h3>
                                                        <span className={cn('inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium', health.pill)}>
                                                            <span aria-hidden="true" className={cn('size-1.5 rounded-full', health.dot)} />
                                                            {health.label}
                                                        </span>
                                                        <Badge variant="outline" className="h-5 px-1.5 text-[10px]">
                                                            {card.pinned ? t('detail.sourceManual') : t('detail.sourceAuto')}
                                                        </Badge>
                                                        {!card.channel_enabled && (
                                                            <Badge variant="outline" className="h-5 px-1.5 text-[10px] text-muted-foreground">
                                                                {t('disabled')}
                                                            </Badge>
                                                        )}
                                                    </div>
                                                    <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs">
                                                        {protos.map((p) => (
                                                            <span key={p.label} className={cn('inline-flex items-center rounded-md border px-1.5 py-0 text-[10px] font-medium', p.className)}>
                                                                {p.label}
                                                            </span>
                                                        ))}
                                                        <span className="break-all font-mono text-xs text-muted-foreground">{card.model_name}</span>
                                                        {card.label && (
                                                            <Badge variant="secondary" className="h-4 px-1.5 text-[10px]">{card.label}</Badge>
                                                        )}
                                                    </div>
                                                </div>
                                            </div>
                                            <button
                                                type="button"
                                                disabled={deleting || pinning}
                                                onClick={onClose}
                                                aria-label={t('manage.cancel')}
                                                className="flex size-8 shrink-0 items-center justify-center rounded-xl text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-40"
                                            >
                                                <X aria-hidden="true" className="size-4" />
                                            </button>
                                        </div>

                                        {/* 滚动正文 */}
                                        <div className="mt-4 min-h-0 flex-1 space-y-4 overflow-y-auto pr-0.5">
                                            {/* 探测结果（若刚执行过） */}
                                            {testEntry && (testEntry.loading || testEntry.result || testEntry.error) && (
                                                <div className={cn(
                                                    'flex flex-col gap-1 rounded-2xl border px-3.5 py-2.5 text-xs',
                                                    testEntry.loading
                                                        ? 'border-sky-500/25 bg-sky-500/10 text-sky-600 dark:text-sky-300'
                                                        : testEntry.result?.ok
                                                            ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300'
                                                            : 'border-rose-500/25 bg-rose-500/10 text-rose-600 dark:text-rose-300',
                                                )}>
                                                    <div className="flex items-center justify-between gap-2">
                                                        <span className="inline-flex items-center gap-1.5 font-medium">
                                                            {testEntry.loading ? <Loader2 className="size-3.5 animate-spin" /> : testEntry.result?.ok ? <CheckCircle2 className="size-3.5" /> : <XCircle className="size-3.5" />}
                                                            {testEntry.loading ? t('manualTest.testing') : testEntry.result?.ok ? t('manualTest.passed') : t('manualTest.failed')}
                                                        </span>
                                                        {testEntry.result && (
                                                            <span className="font-mono text-[11px] tabular-nums">
                                                                {testEntry.result.status_code > 0 ? `HTTP ${testEntry.result.status_code} · ` : ''}
                                                                {formatLatencyMs(testEntry.result.latency_ms)}
                                                            </span>
                                                        )}
                                                    </div>
                                                    {(testEntry.error || testEntry.result?.message) && !testEntry.loading && (
                                                        <p className="break-words text-[11px] opacity-90">{testEntry.error || testEntry.result?.message}</p>
                                                    )}
                                                </div>
                                            )}

                                            {/* 完整指标网格 */}
                                            <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
                                                <div className="rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.025]">
                                                    <div className="text-[11px] text-muted-foreground">
                                                        {t('availabilityLabel', { days: days === 1 ? t('period24h') : t('periodDays', { days }) })}
                                                    </div>
                                                    <div className={cn('mt-1 text-lg font-bold tabular-nums', availabilityColorClass(card.availability, hasData))}>
                                                        {hasData ? `${card.availability.toFixed(2)}%` : '--'}
                                                    </div>
                                                    <div className="text-[10px] tabular-nums text-muted-foreground">
                                                        {t('detail.callBreakdown', { ok: card.success, err: card.failed + card.canceled })}
                                                    </div>
                                                </div>
                                                <div className="rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.025]">
                                                    <div className="text-[11px] text-muted-foreground">{t('latency')}</div>
                                                    <div className="mt-1 text-lg font-bold tabular-nums">{formatLatencyMs(card.avg_latency_ms)}</div>
                                                    <div className="text-[10px] tabular-nums text-muted-foreground">
                                                        P50 {formatLatencyMs(card.p50_latency_ms)} · P95 {formatLatencyMs(card.p95_latency_ms)}
                                                    </div>
                                                </div>
                                                <div className="rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.025]">
                                                    <div className="text-[11px] text-muted-foreground">{t('ttft')} / {t('speed')}</div>
                                                    <div className="mt-1 text-lg font-bold tabular-nums">{formatLatencyMs(card.avg_ttft_ms)}</div>
                                                    <div className="text-[10px] tabular-nums text-muted-foreground">
                                                        {card.avg_tps > 0 ? `${card.avg_tps.toFixed(1)} t/s` : '--'} · P95 {formatLatencyMs(card.p95_ttft_ms)}
                                                    </div>
                                                </div>
                                                <div className="rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.025]">
                                                    <div className="text-[11px] text-muted-foreground">{t('tokens')} / {t('detail.cost')}</div>
                                                    <div className="mt-1 text-lg font-bold tabular-nums">{costFmt.unit}{costFmt.value}</div>
                                                    <div className="truncate text-[10px] tabular-nums text-muted-foreground">
                                                        ↑{inFmt.value}{inFmt.unit} ↓{outFmt.value}{outFmt.unit} ⚡{cacheFmt.value}{cacheFmt.unit}
                                                    </div>
                                                </div>
                                            </div>

                                            {/* 完整最近错误 */}
                                            {card.last_error && (
                                                <div className="rounded-2xl border border-rose-500/25 bg-rose-500/10 p-3 text-xs text-rose-600 dark:text-rose-300">
                                                    <div className="mb-1 text-[11px] font-medium opacity-80">{t('detail.lastError')}</div>
                                                    <p className="break-all font-mono text-[11px] leading-relaxed">{card.last_error}</p>
                                                </div>
                                            )}

                                            {/* 最近请求列表 */}
                                            <div className="space-y-2">
                                                <div className="flex items-center justify-between text-xs">
                                                    <span className="font-medium text-foreground">
                                                        {t('recentRecords', { count: recentDesc.length, max: HISTORY_SLOTS })}
                                                    </span>
                                                    {card.last_request_at > 0 && (
                                                        <span className="font-mono text-[10px] text-muted-foreground">
                                                            {formatRecordTime(new Date(card.last_request_at * 1000).toISOString())}
                                                        </span>
                                                    )}
                                                </div>
                                                {recentDesc.length === 0 ? (
                                                    <div className="rounded-2xl border border-dashed border-border/70 py-6 text-center text-xs text-muted-foreground">
                                                        {t('health.nodata')}
                                                    </div>
                                                ) : (
                                                    <div className="max-h-64 space-y-1.5 overflow-y-auto pr-1">
                                                        {recentDesc.map((rec) => (
                                                            <div
                                                                key={rec.id}
                                                                className="rounded-xl border border-border/60 bg-background/50 px-3 py-2 text-xs dark:bg-white/[0.02]"
                                                            >
                                                                <div className="flex flex-wrap items-center justify-between gap-2">
                                                                    <div className="flex items-center gap-2">
                                                                        <span className={cn(
                                                                            'font-semibold',
                                                                            rec.status === 'success'
                                                                                ? 'text-emerald-500 dark:text-emerald-400'
                                                                                : rec.status === 'canceled'
                                                                                    ? 'text-amber-500 dark:text-amber-400'
                                                                                    : 'text-rose-500 dark:text-rose-400',
                                                                        )}>
                                                                            {rec.status === 'success'
                                                                                ? t('recordStatus.success')
                                                                                : rec.status === 'canceled'
                                                                                    ? t('recordStatus.canceled')
                                                                                    : t('recordStatus.failed')}
                                                                        </span>
                                                                        <span className="font-mono text-[11px] tabular-nums text-muted-foreground">
                                                                            {formatRecordTime(rec.started_at)}
                                                                        </span>
                                                                        {(rec.client_type || rec.client_ip) && (
                                                                            <span className="truncate text-[10px] text-muted-foreground">
                                                                                {[rec.client_type, rec.client_ip].filter(Boolean).join(' · ')}
                                                                            </span>
                                                                        )}
                                                                    </div>
                                                                    <div className="flex items-center gap-2.5 font-mono text-[11px] tabular-nums text-muted-foreground">
                                                                        <span>{formatLatencyMs(rec.latency_ms)}</span>
                                                                        {rec.ttft_ms > 0 && <span>TTFT {formatLatencyMs(rec.ttft_ms)}</span>}
                                                                        {rec.tps > 0 && <span>{rec.tps.toFixed(1)} t/s</span>}
                                                                        {rec.tokens > 0 && <span>{rec.tokens.toLocaleString()} tok</span>}
                                                                    </div>
                                                                </div>
                                                                {rec.error && (
                                                                    <p className="mt-1 break-all font-mono text-[10px] text-rose-500 dark:text-rose-400">
                                                                        {rec.error}
                                                                    </p>
                                                                )}
                                                            </div>
                                                        ))}
                                                    </div>
                                                )}
                                            </div>
                                        </div>

                                        {/* 底部操作栏 */}
                                        <div className="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-border/50 pt-4">
                                            <div className="flex flex-wrap items-center gap-2">
                                                <Button
                                                    type="button"
                                                    variant="outline"
                                                    size="sm"
                                                    disabled={Boolean(testEntry?.loading)}
                                                    onClick={() => onRunTest(card)}
                                                    className="h-8 rounded-xl px-3 text-xs"
                                                >
                                                    {testEntry?.loading ? <Loader2 className="size-3.5 animate-spin" /> : <Play className="size-3" />}
                                                    {t('manualTest.runOne')}
                                                </Button>
                                                {!card.pinned && (
                                                    <Button
                                                        type="button"
                                                        variant="outline"
                                                        size="sm"
                                                        disabled={pinning || deleting}
                                                        onClick={() => void onPin(card)}
                                                        className="h-8 rounded-xl px-3 text-xs"
                                                    >
                                                        {pinning ? <Loader2 className="size-3.5 animate-spin" /> : <Pin className="size-3.5" />}
                                                        {t('detail.pinToManual')}
                                                    </Button>
                                                )}
                                            </div>
                                            <div className="flex items-center gap-2">
                                                <Button
                                                    type="button"
                                                    variant="destructive"
                                                    size="sm"
                                                    disabled={deleting || pinning}
                                                    onClick={() => void onDelete(card)}
                                                    className="h-8 rounded-xl px-3 text-xs"
                                                    title={discoveryMode === 'auto' ? t('detail.deleteAutoHint') : undefined}
                                                >
                                                    {deleting ? <Loader2 className="size-3.5 animate-spin" /> : <Trash2 className="size-3.5" />}
                                                    {t('detail.deleteMonitor')}
                                                </Button>
                                            </div>
                                        </div>
                                    </>
                                );
                            })()}
                        </motion.div>
                    </div>
                </>
            ) : null}
        </AnimatePresence>,
        document.body,
    );
}

// ChannelStatusPanel 默认自动模式（有调用自动建立监控），支持切换为纯手动模式，点击卡片可展开详情与删除监控。
export function ChannelStatusPanel() {
    const t = useTranslations('monitor.channelStatus');
    const [section, setSection] = useState<'status' | 'model'>('status');
    // modelMounted 首次切到模型检测后才挂载（避免进页面就拉取题库/参考库），
    // 之后保持挂载，切走标签页不会中断正在运行的测试。
    const [modelMounted, setModelMounted] = useState(false);
    const [days, setDays] = useState<StatusMonitorDays>(7);
    const [manualTestEnabled, setManualTestEnabled] = useState(false);
    const [manageOpen, setManageOpen] = useState(false);
    const [selectedCardKey, setSelectedCardKey] = useState<string | null>(null);
    const [testResults, setTestResults] = useState<Record<string, ManualTestEntry>>({});
    const [testingAll, setTestingAll] = useState(false);

    const { data, isPending, isFetching, isError, error, refetch } = useChannelStatusMonitor(days, true);
    const saveTargets = useSaveChannelStatusTargets();
    const saveMode = useSaveChannelStatusMode();
    const deleteItem = useDeleteChannelStatusItem();
    const testModelMutation = useTestChannelModel();

    const discoveryMode: ChannelStatusDiscoveryMode = data?.discovery_mode === 'manual' ? 'manual' : 'auto';
    const visibleItems = data?.items ?? [];
    const pinnedCount = visibleItems.filter((item) => item.pinned).length;
    const activeAutoCount = visibleItems.filter((item) => !item.pinned).length;

    const selectedCard = useMemo(
        () => (selectedCardKey ? visibleItems.find((item) => targetCardKey(item.channel_id, item.model_name) === selectedCardKey) ?? null : null),
        [selectedCardKey, visibleItems],
    );

    const overall = data?.overall_status ?? 'nodata';
    const overallPill = useMemo(() => {
        switch (overall) {
            case 'operational':
                return { text: 'OPERATIONAL', cls: 'border-emerald-500/30 bg-emerald-500/12 text-emerald-500 dark:text-emerald-400', dot: 'bg-emerald-400' };
            case 'degraded':
                return { text: 'DEGRADED', cls: 'border-amber-500/30 bg-amber-500/12 text-amber-500 dark:text-amber-400', dot: 'bg-amber-400' };
            case 'outage':
                return { text: 'OUTAGE', cls: 'border-rose-500/30 bg-rose-500/12 text-rose-500 dark:text-rose-400', dot: 'bg-rose-500' };
            default:
                return { text: 'NO DATA', cls: 'border-border/70 bg-muted/50 text-muted-foreground', dot: 'bg-muted-foreground/50' };
        }
    }, [overall]);

    const handleSaveTargets = async (targets: ChannelStatusTarget[]) => {
        try {
            await saveTargets.mutateAsync(targets);
            toast.success(t('manage.saved'));
            setManageOpen(false);
        } catch (cause) {
            toast.error(t('manage.saveFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const handleModeChange = async (nextMode: ChannelStatusDiscoveryMode) => {
        if (nextMode === discoveryMode || saveMode.isPending) return;
        try {
            await saveMode.mutateAsync(nextMode);
            toast.success(nextMode === 'manual' ? t('modeSwitchedManual') : t('modeSwitchedAuto'));
        } catch (cause) {
            toast.error(t('manage.saveFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const handlePinCard = async (card: ChannelModelStatusCard) => {
        const current = data?.targets ?? [];
        if (current.some((item) => item.channel_id === card.channel_id && item.model_name === card.model_name)) {
            return;
        }
        try {
            await saveTargets.mutateAsync([...current, { channel_id: card.channel_id, model_name: card.model_name }]);
            toast.success(t('detail.pinnedToast'));
        } catch (cause) {
            toast.error(t('manage.saveFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const handleDeleteCard = async (card: ChannelModelStatusCard) => {
        try {
            await deleteItem.mutateAsync({ channel_id: card.channel_id, model_name: card.model_name });
            setSelectedCardKey(null);
            toast.success(discoveryMode === 'auto' ? t('detail.deletedAutoToast') : t('detail.deletedManualToast'));
        } catch (cause) {
            toast.error(t('detail.deleteFailed'), { description: cause instanceof Error ? cause.message : undefined });
        }
    };

    const runSingleTest = async (card: ChannelModelStatusCard) => {
        const key = targetCardKey(card.channel_id, card.model_name);
        setTestResults((prev) => ({ ...prev, [key]: { loading: true } }));
        try {
            const result = await testModelMutation.mutateAsync({
                channel_id: card.channel_id,
                model: card.model_name,
            });
            setTestResults((prev) => ({ ...prev, [key]: { loading: false, result } }));
        } catch (cause) {
            setTestResults((prev) => ({
                ...prev,
                [key]: { loading: false, error: cause instanceof Error ? cause.message : String(cause) },
            }));
        }
    };

    const runAllTests = async () => {
        if (visibleItems.length === 0 || testingAll) return;
        setTestingAll(true);
        try {
            await Promise.allSettled(visibleItems.map((card) => runSingleTest(card)));
        } finally {
            setTestingAll(false);
        }
    };

    return (
        <div className="space-y-4">
            {/* 顶层分区切换：渠道监控 / 模型检测（原账号测智） */}
            <div className="flex flex-wrap items-center justify-between gap-2">
                <Tabs
                    value={section}
                    onValueChange={(value) => {
                        if (value === 'status' || value === 'model') {
                            setSection(value);
                            if (value === 'model') setModelMounted(true);
                        }
                    }}
                >
                    <TabsList className="h-10 rounded-2xl p-1">
                        <TabsTrigger value="status" className="gap-1.5 rounded-xl px-3 text-xs sm:text-sm">
                            <Radio aria-hidden="true" className="size-3.5" />
                            {t('title')}
                        </TabsTrigger>
                        <TabsTrigger value="model" className="gap-1.5 rounded-xl px-3 text-xs sm:text-sm">
                            <Fingerprint aria-hidden="true" className="size-3.5" />
                            {t('tabs.label')}
                        </TabsTrigger>
                    </TabsList>
                </Tabs>
            </div>

            {/* 两个分区保持挂载，只隐藏切换：模型检测运行中切走标签页不会中断测试。 */}
            {modelMounted && (
                <div
                    className={cn(
                        'rounded-3xl border border-border bg-card p-4 sm:p-5',
                        section !== 'model' && 'hidden',
                    )}
                >
                    <AccountTest />
                </div>
            )}

            <div className={cn('space-y-4', section !== 'status' && 'hidden')}>
            {/* 顶部状态控制栏 */}
            <section className="rounded-3xl border border-border bg-card px-4 py-3.5 text-card-foreground sm:px-5">
                <div className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
                    <div className="flex min-w-0 items-center gap-3">
                        <span className="flex size-9 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary">
                            <Radio aria-hidden="true" className="size-4.5" />
                        </span>
                        <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-2">
                                <h2 className="text-base font-semibold tracking-tight sm:text-lg">{t('title')}</h2>
                                {pinnedCount > 0 && (
                                    <Badge variant="outline" className="h-5 border-primary/30 bg-primary/10 px-2 text-[10px] text-primary">
                                        {t('modePinned', { count: pinnedCount })}
                                    </Badge>
                                )}
                                {activeAutoCount > 0 && (
                                    <Badge variant="outline" className="h-5 border-border/70 px-2 text-[10px] text-muted-foreground">
                                        {t('activeCalledCount', { count: activeAutoCount })}
                                    </Badge>
                                )}
                            </div>
                            <p className="mt-0.5 text-xs text-muted-foreground">
                                {discoveryMode === 'manual' ? t('subtitleManual') : t('subtitle')}
                            </p>
                        </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-2">
                        <Tabs
                            value={discoveryMode}
                            onValueChange={(value) => {
                                if (value === 'auto' || value === 'manual') {
                                    void handleModeChange(value);
                                }
                            }}
                        >
                            <TabsList>
                                <TabsTrigger value="auto" disabled={saveMode.isPending} className="px-2.5 text-xs">
                                    {t('discoveryMode.auto')}
                                </TabsTrigger>
                                <TabsTrigger value="manual" disabled={saveMode.isPending} className="px-2.5 text-xs">
                                    {t('discoveryMode.manual')}
                                </TabsTrigger>
                            </TabsList>
                        </Tabs>

                        <Tabs
                            value={String(days)}
                            onValueChange={(value) => {
                                const next = Number(value) as StatusMonitorDays;
                                if (STATUS_PERIODS.includes(next)) setDays(next);
                            }}
                        >
                            <TabsList>
                                {STATUS_PERIODS.map((d) => (
                                    <TabsTrigger key={d} value={String(d)} className="px-2.5 text-xs">
                                        {d === 1 ? t('period24h') : t('periodDays', { days: d })}
                                    </TabsTrigger>
                                ))}
                            </TabsList>
                        </Tabs>

                        <span className={cn('inline-flex h-9 items-center gap-2 rounded-xl border px-3 font-mono text-xs font-semibold tracking-wide', overallPill.cls)}>
                            <span aria-hidden="true" className={cn('size-2 rounded-full', overallPill.dot, overall === 'operational' && 'animate-pulse')} />
                            {overallPill.text}
                        </span>

                        <Button
                            type="button"
                            variant="outline"
                            size="icon"
                            onClick={() => void refetch()}
                            disabled={isFetching}
                            className="size-9 rounded-xl"
                            aria-label={t('refresh')}
                        >
                            <RefreshCw aria-hidden="true" className={cn('size-3.5', isFetching && 'animate-spin')} />
                        </Button>

                        <Button
                            type="button"
                            variant={manualTestEnabled ? 'secondary' : 'outline'}
                            size="sm"
                            onClick={() => {
                                setManualTestEnabled((prev) => {
                                    const next = !prev;
                                    if (!next) setTestResults({});
                                    return next;
                                });
                            }}
                            className={cn(
                                'h-9 rounded-xl px-3 text-xs',
                                manualTestEnabled && 'border-primary/40 bg-primary/12 text-primary hover:bg-primary/18',
                            )}
                        >
                            <FlaskConical aria-hidden="true" className="size-3.5" />
                            {manualTestEnabled ? t('manualTest.on') : t('manualTest.off')}
                        </Button>

                        {manualTestEnabled && visibleItems.length > 0 && (
                            <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                disabled={testingAll}
                                onClick={() => void runAllTests()}
                                className="h-9 rounded-xl px-3 text-xs"
                            >
                                {testingAll ? (
                                    <Loader2 aria-hidden="true" className="size-3.5 animate-spin" />
                                ) : (
                                    <Play aria-hidden="true" className="size-3.5" />
                                )}
                                {t('manualTest.runAll')}
                            </Button>
                        )}

                        <Button
                            type="button"
                            size="sm"
                            onClick={() => setManageOpen(true)}
                            className="h-9 rounded-xl px-3 text-xs"
                        >
                            <SlidersHorizontal aria-hidden="true" className="size-3.5" />
                            {t('manageTargets')}
                        </Button>
                    </div>
                </div>
            </section>

            {/* 卡片网格 */}
            {isPending ? (
                <div className="flex min-h-[240px] flex-col items-center justify-center gap-2 rounded-3xl border border-border bg-card py-12 text-sm text-muted-foreground">
                    <Loader2 aria-hidden="true" className="size-6 animate-spin text-primary" />
                    <span>{t('loading')}</span>
                </div>
            ) : isError && !data ? (
                <div className="flex flex-col items-center justify-center gap-2 rounded-3xl border border-destructive/30 bg-card px-6 py-12 text-center text-sm text-destructive">
                    <span>{t('error')}</span>
                    <span className="text-xs text-muted-foreground">{error instanceof Error ? error.message : ''}</span>
                    <Button type="button" variant="outline" size="sm" onClick={() => void refetch()} className="mt-1 rounded-xl">
                        {t('retry')}
                    </Button>
                </div>
            ) : visibleItems.length === 0 ? (
                <div className="flex flex-col items-center justify-center gap-3 rounded-3xl border border-dashed border-border bg-card/60 px-6 py-14 text-center">
                    <span className="flex size-12 items-center justify-center rounded-2xl bg-primary/10 text-primary">
                        <Radio aria-hidden="true" className="size-6" />
                    </span>
                    <div className="space-y-1">
                        <p className="text-sm font-medium text-foreground">{t('emptyTitle')}</p>
                        <p className="max-w-md text-xs text-muted-foreground">{t('emptyDesc')}</p>
                    </div>
                    <Button type="button" size="sm" onClick={() => setManageOpen(true)} className="rounded-xl">
                        <Plus aria-hidden="true" className="size-3.5" />
                        {t('manageTargets')}
                    </Button>
                </div>
            ) : (
                <div className="grid grid-cols-1 gap-4 lg:grid-cols-2 2xl:grid-cols-3">
                    {visibleItems.map((card) => {
                        const key = targetCardKey(card.channel_id, card.model_name);
                        return (
                            <StatusCard
                                key={key}
                                card={card}
                                days={days}
                                manualTestEnabled={manualTestEnabled}
                                testEntry={testResults[key]}
                                onRunTest={(c) => void runSingleTest(c)}
                                onSelect={(c) => setSelectedCardKey(targetCardKey(c.channel_id, c.model_name))}
                            />
                        );
                    })}
                </div>
            )}

            <StatusDetailModal
                card={selectedCard}
                days={days}
                discoveryMode={discoveryMode}
                testEntry={selectedCard ? testResults[targetCardKey(selectedCard.channel_id, selectedCard.model_name)] : undefined}
                deleting={deleteItem.isPending}
                pinning={saveTargets.isPending}
                onClose={() => setSelectedCardKey(null)}
                onRunTest={(c) => void runSingleTest(c)}
                onPin={handlePinCard}
                onDelete={handleDeleteCard}
            />

            <ManageTargetsDialog
                open={manageOpen}
                onOpenChange={setManageOpen}
                initialTargets={data?.targets ?? []}
                onSave={handleSaveTargets}
                saving={saveTargets.isPending}
            />
            </div>
        </div>
    );
}
