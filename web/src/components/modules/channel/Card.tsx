import {
    MorphingDialog,
    MorphingDialogTrigger,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogDescription,
} from '@/components/ui/morphing-dialog';
import { AnimatePresence, motion } from 'motion/react';
import { AlertTriangle, CheckCircle2, Clock, DollarSign, Layers, MessageSquare, XCircle } from 'lucide-react';
import { type ChannelStatsFormatted, useEnableChannel } from '@/api/channel';
import { usePageActionsStore } from '@/components/common/PageActions';
import { ChannelStats } from './Stats';
import { ChannelForm } from './Form';
import { useLocale, useTranslations } from 'use-intl';
import { Tooltip, TooltipTrigger, TooltipContent } from '@/components/ui/tooltip';
import { Switch } from '@/components/ui/switch';
import { Badge } from '@/components/ui/badge';
import { toast } from 'sonner';
import { useState } from 'react';

// formatNextScheduleChange 按渠道配置的时区展示下一次窗口开闭时间；未配置或非法时退回浏览器本地时区。
function formatNextScheduleChange(ms: number, locale: string, timeZone: string): string {
    const date = new Date(ms);
    if (Number.isNaN(date.getTime())) return '';
    const options: Intl.DateTimeFormatOptions = {
        month: 'short',
        day: 'numeric',
        weekday: 'short',
        hour: '2-digit',
        minute: '2-digit',
        hourCycle: 'h23',
    };
    if (timeZone) {
        try {
            return new Intl.DateTimeFormat(locale, { ...options, timeZone }).format(date);
        } catch {
            // 时区名非法时退回本地时区显示，避免卡片渲染失败。
        }
    }
    return new Intl.DateTimeFormat(locale, options).format(date);
}

// Card 展示单个渠道的概览; 名称, 启停与统计都在同一条统计查询里, 整份配置只在点开编辑时另取。
export function Card({ channel }: { channel: ChannelStatsFormatted }) {
    const t = useTranslations('channel.card');
    const locale = useLocale();
    // 布局是渠道页共享的视图选项, 直接取用而不由列表层层传入。
    const layout = usePageActionsStore((state) => state.layouts.channel || 'grid');
    const enableChannel = useEnableChannel();
    // 弹窗默认展示统计, 编辑入口在统计视图的头部; 关闭后下次打开仍回到统计, 故点卡片时复位。
    const [openInEditing, setOpenInEditing] = useState(false);
    const metrics = channel.formatted;

    // 定时窗口状态：effective_enabled 是总开关与窗口共同作用后的实际可用性。
    // 总开关打开但处于窗口外时给出暂停态，总开关关闭但处于窗口内时标明窗口内·总开关已关。
    const scheduleBadge = channel.schedule_enabled
        ? {
            label: channel.in_schedule
                ? (channel.enabled ? t('inSchedule') : t('inScheduleMasterOff'))
                : (channel.enabled ? t('outOfSchedulePaused') : t('outOfSchedule')),
            className: channel.effective_enabled
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                : channel.enabled
                    ? 'border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400'
                    : 'border-border bg-muted/50 text-muted-foreground',
        }
        : null;
    const nextScheduleChange = channel.schedule_enabled && channel.next_schedule_change_at !== null
        ? formatNextScheduleChange(channel.next_schedule_change_at, locale, channel.schedule_timezone)
        : '';

    // 列表布局的统计项, 缺少 unit 时只显示数值
    const listMetrics: { icon: React.ReactNode; label: string; value: string | number; unit?: string }[] = [
        { icon: <MessageSquare className="size-4 shrink-0 text-primary" />, label: t('requestCount'), value: metrics.request_count.formatted.value, unit: metrics.request_count.formatted.unit },
        { icon: <Layers className="size-4 shrink-0 text-primary" />, label: t('model'), value: channel.models.length },
        { icon: <CheckCircle2 className="size-4 shrink-0 text-emerald-500" />, label: t('successRequests'), value: metrics.request_success.formatted.value },
        { icon: <XCircle className="size-4 shrink-0 text-destructive" />, label: t('failedRequests'), value: metrics.request_failed.formatted.value },
        { icon: <DollarSign className="size-4 shrink-0 text-primary" />, label: t('totalCost'), value: metrics.total_cost.formatted.value, unit: metrics.total_cost.formatted.unit },
    ];

    // 网格布局的统计项
    const gridMetrics = [
        { icon: <MessageSquare className="size-4 shrink-0 text-primary" />, label: t('requestCount'), metric: metrics.request_count },
        { icon: <DollarSign className="size-4 shrink-0 text-primary" />, label: t('totalCost'), metric: metrics.total_cost },
    ];

    const handleEnableChange = (checked: boolean) => {
        enableChannel.mutate(
            { id: channel.channel_id, enabled: checked },
            {
                onSuccess: () => {
                    toast.success(checked ? t('toast.enabled') : t('toast.disabled'));
                },
                onError: (error) => {
                    toast.error(error.message);
                },
            }
        );
    };

    return (
        <MorphingDialog>
            <MorphingDialogTrigger className="w-full">
                <article
                    onClickCapture={() => setOpenInEditing(false)}
                    className="glass-card-interactive flex flex-col gap-4 rounded-3xl border border-border bg-card p-4 text-card-foreground"
                >
                    <header className="flex items-center justify-between gap-2">
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <div className="flex min-w-0 items-center gap-2">
                                    <span
                                        aria-hidden="true"
                                        className={
                                            channel.effective_enabled
                                                ? 'size-2 shrink-0 rounded-full bg-emerald-400 shadow-[0_0_8px_rgba(52,211,153,0.75)]'
                                                : channel.enabled
                                                    ? 'size-2 shrink-0 rounded-full bg-amber-400'
                                                    : 'size-2 shrink-0 rounded-full bg-muted-foreground/40'
                                        }
                                    />
                                    <h3 className="min-w-0 truncate text-base font-bold tracking-tight">{channel.channel_name}</h3>
                                </div>
                            </TooltipTrigger>
                            <TooltipContent key={channel.channel_name} side="top" sideOffset={10} align="center">
                                {channel.channel_name}
                            </TooltipContent>
                        </Tooltip>
                        <div className="flex shrink-0 items-center gap-1">
                            <Switch
                                checked={channel.enabled}
                                onCheckedChange={handleEnableChange}
                                disabled={enableChannel.isPending}
                                onClick={(e) => e.stopPropagation()}
                            />
                        </div>
                    </header>

                    {(scheduleBadge || channel.proxy_missing) && (
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                            {channel.proxy_missing && (
                                <Badge
                                    variant="outline"
                                    className="gap-1 border-amber-500/40 bg-amber-500/15 text-[10px] text-amber-600 dark:text-amber-300"
                                >
                                    <AlertTriangle className="size-3" />
                                    {t('proxyMissing')}
                                </Badge>
                            )}
                            {scheduleBadge && (
                                <Badge variant="outline" className={`gap-1 text-[10px] ${scheduleBadge.className}`}>
                                    <Clock className="size-3" />
                                    {scheduleBadge.label}
                                </Badge>
                            )}
                            {nextScheduleChange && (
                                <span
                                    className="min-w-0 truncate tabular-nums text-muted-foreground"
                                    title={channel.schedule_timezone || undefined}
                                >
                                    {t('nextScheduleChange', { time: nextScheduleChange })}
                                </span>
                            )}
                        </div>
                    )}

                    {layout === 'list' ? (
                        <dl className="grid grid-cols-2 gap-2 lg:grid-cols-5">
                            {listMetrics.map(({ icon, label, value, unit }) => (
                                <div key={label} className="rounded-2xl border border-border/60 bg-background/50 p-2.5 dark:bg-white/[0.03]">
                                    <dt className="mb-1 flex items-center gap-1.5 text-xs text-muted-foreground">
                                        {icon}
                                        <span className="truncate">{label}</span>
                                    </dt>
                                    <dd className="text-right text-lg font-bold tabular-nums tracking-tight">
                                        {value}
                                        {unit && <span className="ml-1 text-xs font-normal text-muted-foreground">{unit}</span>}
                                    </dd>
                                </div>
                            ))}
                        </dl>
                    ) : (
                        <dl className="grid grid-cols-1 gap-2.5">
                            {gridMetrics.map(({ icon, label, metric }) => (
                                <div key={label} className="rounded-2xl border border-border/60 bg-background/50 p-2.5 dark:bg-white/[0.03]">
                                    <dt className="flex items-center gap-1.5 text-xs text-muted-foreground">
                                        {icon}
                                        <span className="truncate">{label}</span>
                                    </dt>
                                    <dd className="mt-1 text-right text-lg font-bold tabular-nums tracking-tight">
                                        {metric.formatted.value}
                                        <span className="ml-1 text-xs font-normal text-muted-foreground">{metric.formatted.unit}</span>
                                    </dd>
                                </div>
                            ))}
                        </dl>
                    )}

                </article>
            </MorphingDialogTrigger>

            <MorphingDialogContainer>
                <MorphingDialogContent
                    dismissOnClickOutside={!openInEditing}
                    className="relative h-fit w-full overflow-hidden rounded-3xl border border-border/80 bg-card p-4 text-card-foreground shadow-2xl md:max-w-3xl"
                >
                    {/* 高度固定在外层, 与表单自带的高度取同一值: 切换时两者同高, 弹窗才不会随内容缩放。
                        两个视图绝对定位重叠, 退场与入场同时进行: 串行会在两段动画之间留出谁都不在的空档。
                        重叠期间旧视图 pointer-events-none, 否则正在淡出的那份还能挡住点击。
                        位移方向表达前进与后退: 进编辑时表单自右侧推入, 返回统计时反向。 */}
                    <MorphingDialogDescription className="relative h-[min(29rem,calc(100vh-10rem))]">
                        <AnimatePresence initial={false}>
                            {openInEditing ? (
                                <motion.div
                                    key="form"
                                    initial={{ opacity: 0, x: 20 }}
                                    animate={{ opacity: 1, x: 0 }}
                                    exit={{ opacity: 0, x: 20, pointerEvents: 'none' }}
                                    transition={{ type: 'spring', stiffness: 500, damping: 40 }}
                                    className="absolute inset-0"
                                >
                                    <ChannelForm
                                        channelId={channel.channel_id}
                                        onBack={() => setOpenInEditing(false)}
                                    />
                                </motion.div>
                            ) : (
                                <motion.div
                                    key="stats"
                                    initial={{ opacity: 0, x: -20 }}
                                    animate={{ opacity: 1, x: 0 }}
                                    exit={{ opacity: 0, x: -20, pointerEvents: 'none' }}
                                    transition={{ type: 'spring', stiffness: 500, damping: 40 }}
                                    className="absolute inset-0 overflow-y-auto overscroll-contain"
                                >
                                    <ChannelStats
                                        channel={channel}
                                        onEdit={() => setOpenInEditing(true)}
                                    />
                                </motion.div>
                            )}
                        </AnimatePresence>
                    </MorphingDialogDescription>
                </MorphingDialogContent>
            </MorphingDialogContainer>
        </MorphingDialog>
    );
}
