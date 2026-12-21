import { useState } from 'react';
import { ChevronLeft, Clock, Plus, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import {
    type ChannelDetail,
    useChannelDetail,
    useCreateChannel,
    useUpdateChannel,
} from '@/api/channel';
import { CHANNEL_PRESETS, type ChannelPreset } from '@/lib/channel-presets';
import { useMorphingDialog } from '@/components/ui/morphing-dialog';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { FormGrants } from './FormGrants';
import { FormKeys } from './FormKeys';
import { ProxySelector } from './ProxySelector';
import { IconButton } from '@/components/common/IconButton';
import { useSettingStore } from '@/stores/setting';
import {
    emptyFormState,
    fromChannel,
    toChannelDetail,
    type ChannelFormState,
} from './state';
import {
    COMMON_TIMEZONES,
    formatScheduleClock,
    isValidScheduleTimeZone,
    normalizeScheduleDays,
    parseScheduleClock,
} from './schedule';
import {
    ROUTE_POLICY_FIELDS,
    validateRoutePolicyForm,
} from './route-policy';

type StepID = 'preset' | 'connection' | 'schedule' | 'keys' | 'grants' | 'advanced';

// ChannelForm 新建与编辑共用; 编辑时按 id 取回整份配置, 到齐后再进表单。
// 配置不随渠道列表下发, 故编辑必然要等这一趟请求; 占位与表单同高, 弹窗不会因此跳动。
export function ChannelForm({ channelId, onBack }: {
    channelId?: number;
    onBack?: () => void; // 编辑态由统计视图切入, 给出返回入口; 新建态没有可返回的视图。
}) {
    const t = useTranslations('channel.form');
    const { data: detail, isPending, isError } = useChannelDetail(channelId);

    if (channelId === undefined) {
        return <ChannelFormFields />;
    }
    if (!detail) {
        return (
            <div className="flex items-center justify-center h-[min(29rem,calc(100vh-10rem))]">
                <p className="text-sm text-muted-foreground">
                    {isError ? t('detailFailed') : isPending ? t('detailLoading') : null}
                </p>
            </div>
        );
    }
    return <ChannelFormFields channel={detail} onBack={onBack} />;
}

// ChannelFormFields 承载表单本体; 初始状态在挂载时定稿, 故必须等配置到齐后才渲染。
// 新建从模板步骤起, 编辑跳过模板直接进连接步骤; 步骤顺序即数据依赖顺序:
// 模板给出地址与路径 -> 拉取需要地址与凭据 -> 授权引用凭据与模型。
function ChannelFormFields({ channel, onBack }: { channel?: ChannelDetail; onBack?: () => void }) {
    const t = useTranslations('channel.form');
    const locale = useSettingStore((state) => state.locale);
    const { setIsOpen } = useMorphingDialog();
    const createChannel = useCreateChannel();
    const updateChannel = useUpdateChannel();
    const [state, setState] = useState<ChannelFormState>(channel ? fromChannel(channel) : emptyFormState);
    const [step, setStep] = useState<StepID>(channel ? 'connection' : 'preset');
    const isPending = createChannel.isPending || updateChannel.isPending;
    // 新建与编辑弹窗可同时存在, 控件 id 需按渠道隔离。
    const idPrefix = channel ? `channel-${channel.id}` : 'new-channel';

    // 定时窗口校验与后端 NormalizeSchedule 对齐：启用时开始与结束必填；
    // 未启用时允许留空，但只填一端、格式非法或时区无法解析仍会挡住提交。
    const scheduleStart = state.schedule_start.trim();
    const scheduleEnd = state.schedule_end.trim();
    const startMinutes = parseScheduleClock(scheduleStart);
    const endMinutes = parseScheduleClock(scheduleEnd);
    const scheduleDays = normalizeScheduleDays(state.schedule_days);
    const scheduleError = !isValidScheduleTimeZone(state.schedule_timezone)
        ? t('scheduleTimezoneInvalid')
        : state.schedule_enabled
            ? (!scheduleStart || !scheduleEnd
                ? t('scheduleStartEndRequired')
                : startMinutes === null || endMinutes === null
                    ? t('scheduleInvalidTime')
                    : null)
            : ((scheduleStart === '') !== (scheduleEnd === ''))
                ? t('scheduleStartEndPair')
                : ((scheduleStart !== '' || scheduleEnd !== '') && (startMinutes === null || endMinutes === null))
                    ? t('scheduleInvalidTime')
                    : null;

    // 人类可读的窗口摘要：例如 09:00–18:00 · 工作日 · Asia/Shanghai。
    let scheduleSummary = t('scheduleDisabledSummary');
    if (state.schedule_enabled) {
        const rangeText = startMinutes !== null && endMinutes !== null
            ? startMinutes === endMinutes
                ? t('scheduleAllDay')
                : `${formatScheduleClock(startMinutes)}–${formatScheduleClock(endMinutes)}${startMinutes > endMinutes ? ` (${t('scheduleCrossMidnight')})` : ''}`
            : '—';
        const isWeekdays = scheduleDays.length === 5 && scheduleDays.every((day, index) => day === index + 1);
        const isWeekends = scheduleDays.length === 2 && scheduleDays[0] === 0 && scheduleDays[1] === 6;
        const daysText = scheduleDays.length === 0
            ? t('scheduleEveryDay')
            : isWeekdays
                ? t('scheduleWeekdays')
                : isWeekends
                    ? t('scheduleWeekends')
                    : scheduleDays.map((day) => t(`day${day}`)).join(' ');
        const timezoneText = state.schedule_timezone.trim() || t('scheduleTimezoneServer');
        scheduleSummary = `${rangeText} · ${daysText} · ${timezoneText}`;
    }

    const toggleScheduleDay = (day: number) => {
        const next = scheduleDays.includes(day)
            ? scheduleDays.filter((item) => item !== day)
            : [...scheduleDays, day];
        setState({ ...state, schedule_days: normalizeScheduleDays(next) });
    };

    // 后端会拒的项在此先挡: 名称与地址非空, 路径以 / 开头, 定时窗口合法,
    // 至少一份填了 Key 的凭据, 至少一个模型。
    const routePolicyError = validateRoutePolicyForm(state.route_policy);
    const canSubmit = state.name.trim() !== ''
        && state.base_url.trim() !== ''
        && [
            state.openai_chat_completion_path,
            state.openai_response_path,
            state.anthropic_message_path,
            state.openai_image_generation_path,
            state.openai_image_edit_path,
            state.openai_image_variation_path,
        ]
            .every((path) => path === '' || path.startsWith('/'))
        && scheduleError === null
        && routePolicyError === null
        && state.keys.length > 0
        && state.keys.every((k) => k.key.trim() !== '')
        && state.models.length > 0;

    const steps: { id: StepID; label: string }[] = [
        ...(channel ? [] : [{ id: 'preset' as StepID, label: t('stepPreset') }]),
        { id: 'connection', label: t('stepConnection') },
        { id: 'schedule', label: t('stepSchedule') },
        { id: 'keys', label: t('stepKeys') },
        { id: 'grants', label: t('stepGrants') },
        { id: 'advanced', label: t('stepAdvanced') },
    ];

    const applyPreset = (preset: ChannelPreset) => {
        setState({
            ...state,
            name: state.name || preset.label,
            dialect: preset.dialect,
            base_url: preset.base_url,
            openai_chat_completion_path: preset.openai_chat_completion_path,
            openai_response_path: preset.openai_response_path,
            anthropic_message_path: preset.anthropic_message_path,
        });
        setStep('connection');
    };

    // 新建与编辑都一趟完成且都提交整份配置: 授权按名称引用, 与凭据和模型在同一次请求里原子生效。
    const submit = (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (!canSubmit) return;
        const detail = toChannelDetail(state, channel?.id ?? 0);
        if (channel) {
            updateChannel.mutate(detail, {
                onSuccess: () => setIsOpen(false),
                onError: (error) => toast.error(error.message),
            });
        } else {
            createChannel.mutate(detail, {
                onSuccess: () => setIsOpen(false),
                onError: (error) => toast.error(error.message),
            });
        }
    };

    // 表单高度固定, 否则切换步骤时弹窗会随内容高度跳动; 内容更高的步骤由步骤区内部滚动消化。
    // 29rem 是连接页恰好铺满所需: 首行留白 8px + 五个字段组 290px + 五道间距 80px + 开关行 20px + 底部按钮 52px。
    // 各步骤首行统一落在同一水平线: connection 与 advanced 的首行是无边框文案, 补 8px 才能与步骤导航的按钮文案对齐;
    // keys 与 grants 的首行是 36px 控件行, 文案居中后天然齐平, 无需补白。步骤区自带 4px 内边距供焦点环显示。
    // calc 一项夹住矮屏, 弹窗不提供滚动, 内容超出视口时底部按钮会点不到。详情视图取同一高度以对齐尺寸。
    return (
        <form onSubmit={submit} className="flex flex-col md:flex-row gap-6 h-[min(29rem,calc(100vh-10rem))]">
            <nav className="md:w-28 shrink-0 flex md:flex-col gap-1 overflow-x-auto pt-1">
                {steps.map((s) => (
                    <button
                        key={s.id}
                        type="button"
                        onClick={() => setStep(s.id)}
                        className={`rounded-xl px-3 py-2 text-left text-sm font-medium whitespace-nowrap transition-colors ${step === s.id ? 'bg-muted' : 'text-muted-foreground hover:bg-muted/50'}`}
                    >
                        {s.label}
                    </button>
                ))}
                {/* 返回统计的入口与步骤同列, 顶到底部与步骤拉开距离, 表明它不是其中一步。
                    窄屏下步骤横向排布, 此时它跟在末尾, mt-auto 不生效。 */}
                {onBack && (
                    <button
                        type="button"
                        onClick={onBack}
                        className="md:mt-auto flex items-center gap-1.5 rounded-xl px-3 py-2 text-left text-sm whitespace-nowrap text-muted-foreground transition-colors hover:bg-muted/50"
                    >
                        <ChevronLeft className="size-4 shrink-0" />
                        {t('backToStats')}
                    </button>
                )}
            </nav>

            <div className="flex-1 min-w-0 flex flex-col min-h-0">
                <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain p-1">
                    {step === 'preset' && (
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                            {CHANNEL_PRESETS.map((preset) => (
                                <button
                                    key={preset.id}
                                    type="button"
                                    onClick={() => applyPreset(preset)}
                                    className="flex items-center gap-4 rounded-xl border border-border px-5 py-4 hover:bg-muted/50 transition-colors"
                                >
                                    <preset.Icon className={`size-7 shrink-0 ${preset.iconClassName ?? ''}`} />
                                    <span className="min-w-0 text-left">
                                        <span className="block truncate text-lg font-semibold">{preset.label}</span>
                                        <span className="block truncate text-xs text-muted-foreground">{preset.description[locale]}</span>
                                    </span>
                                </button>
                            ))}
                        </div>
                    )}

                    {step === 'connection' && (
                        <div className="space-y-4 pt-2">
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-name`}>{t('name')}</Label>
                                <Input
                                    id={`${idPrefix}-name`}
                                    value={state.name}
                                    onChange={(e) => setState({ ...state, name: e.target.value })}
                                    className="rounded-xl"
                                    required
                                />
                            </div>
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-base-url`}>{t('baseUrl')}</Label>
                                <Input
                                    id={`${idPrefix}-base-url`}
                                    type="url"
                                    value={state.base_url}
                                    onChange={(e) => setState({ ...state, base_url: e.target.value })}
                                    className="rounded-xl"
                                    required
                                />
                            </div>
                            {([
                                ['openai_chat_completion_path', 'OpenAI Chat'],
                                ['openai_response_path', 'OpenAI Responses'],
                                ['anthropic_message_path', 'Anthropic'],
                                ['openai_image_generation_path', t('imageGenerationPath')],
                                ['openai_image_edit_path', t('imageEditPath')],
                                ['openai_image_variation_path', t('imageVariationPath')],
                            ] as const).map(([field, label]) => (
                                <div key={field} className="space-y-2">
                                    <Label htmlFor={`${idPrefix}-${field}`}>{label}</Label>
                                    <Input
                                        id={`${idPrefix}-${field}`}
                                        value={state[field]}
                                        onChange={(e) => setState({ ...state, [field]: e.target.value })}
                                        aria-invalid={state[field] !== '' && !state[field].startsWith('/')}
                                        className="rounded-xl font-mono text-sm"
                                    />
                                </div>
                            ))}
                            <div className="flex flex-wrap items-center gap-6">
                                <label className="flex items-center gap-2 cursor-pointer">
                                    <Switch
                                        checked={state.enabled}
                                        onCheckedChange={(checked) => setState({ ...state, enabled: checked })}
                                    />
                                    <span className="text-sm">{t('enabled')}</span>
                                </label>
                                <label className="flex items-center gap-2 cursor-pointer">
                                    <Switch
                                        checked={state.proxy_mode !== 'direct'}
                                        onCheckedChange={(checked) => {
                                            const nextMode = checked
                                                ? (state.proxy_target.trim()
                                                    ? 'node'
                                                    : state.channel_proxy.trim()
                                                        ? 'manual'
                                                        : 'system')
                                                : 'direct';
                                            setState({ ...state, proxy: checked, proxy_mode: nextMode });
                                        }}
                                    />
                                    <span className="text-sm">{t('proxy')}</span>
                                </label>
                            </div>
                        </div>
                    )}

                    {step === 'schedule' && (
                        <div className="space-y-4 pt-2">
                            <div className="flex items-start justify-between gap-4 rounded-xl border border-border px-3 py-2.5">
                                <div className="space-y-1">
                                    <Label htmlFor={`${idPrefix}-schedule-enabled`} className="cursor-pointer">
                                        {t('scheduleEnable')}
                                    </Label>
                                    <p className="text-xs leading-relaxed text-muted-foreground">
                                        {t('scheduleEnableHint')}
                                    </p>
                                </div>
                                <Switch
                                    id={`${idPrefix}-schedule-enabled`}
                                    checked={state.schedule_enabled}
                                    onCheckedChange={(checked) => setState({ ...state, schedule_enabled: checked })}
                                />
                            </div>

                            <div className="grid grid-cols-2 gap-3">
                                {([
                                    ['schedule_start', 'scheduleStart'],
                                    ['schedule_end', 'scheduleEnd'],
                                ] as const).map(([field, label]) => (
                                    <div key={field} className="space-y-2">
                                        <Label htmlFor={`${idPrefix}-${field}`}>{t(label)}</Label>
                                        <Input
                                            id={`${idPrefix}-${field}`}
                                            type="time"
                                            step={60}
                                            value={state[field]}
                                            onChange={(e) => setState({ ...state, [field]: e.target.value.slice(0, 5) })}
                                            aria-invalid={state.schedule_enabled && parseScheduleClock(state[field]) === null}
                                            className="rounded-xl dark:[color-scheme:dark]"
                                        />
                                    </div>
                                ))}
                            </div>

                            <div className="space-y-2">
                                <Label>{t('scheduleDays')}</Label>
                                <div className="flex flex-wrap gap-1.5">
                                    {[0, 1, 2, 3, 4, 5, 6].map((day) => {
                                        const selected = scheduleDays.includes(day);
                                        return (
                                            <button
                                                key={day}
                                                type="button"
                                                aria-pressed={selected}
                                                onClick={() => toggleScheduleDay(day)}
                                                className={`rounded-full border px-2.5 py-1 text-xs transition-colors ${selected
                                                    ? 'border-primary bg-primary text-primary-foreground'
                                                    : 'border-border text-muted-foreground hover:bg-muted/60 hover:text-foreground'}`}
                                            >
                                                {t(`day${day}`)}
                                            </button>
                                        );
                                    })}
                                </div>
                                <p className="text-xs text-muted-foreground">{t('scheduleDaysHint')}</p>
                            </div>

                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-schedule-timezone`}>{t('scheduleTimezone')}</Label>
                                <Input
                                    id={`${idPrefix}-schedule-timezone`}
                                    list={`${idPrefix}-schedule-timezone-options`}
                                    value={state.schedule_timezone}
                                    onChange={(e) => setState({ ...state, schedule_timezone: e.target.value })}
                                    placeholder={t('scheduleTimezonePlaceholder')}
                                    aria-invalid={!isValidScheduleTimeZone(state.schedule_timezone)}
                                    className="rounded-xl font-mono text-sm"
                                />
                                <datalist id={`${idPrefix}-schedule-timezone-options`}>
                                    {COMMON_TIMEZONES.map((timezone) => (
                                        <option key={timezone} value={timezone} />
                                    ))}
                                </datalist>
                                <p className="text-xs text-muted-foreground">{t('scheduleTimezoneHint')}</p>
                            </div>

                            {scheduleError && (
                                <p className="text-xs text-destructive">{scheduleError}</p>
                            )}

                            <div className="space-y-1 rounded-xl border border-border bg-muted/30 px-3 py-2.5">
                                <div className="flex items-center gap-2 text-sm font-medium">
                                    <Clock className="size-4 shrink-0 text-primary" />
                                    <span className="min-w-0 break-words">{scheduleSummary}</span>
                                </div>
                                <p className="text-xs leading-relaxed text-muted-foreground">
                                    {t('scheduleSemantics')}
                                </p>
                            </div>
                        </div>
                    )}

                    {step === 'keys' && (
                        <FormKeys state={state} setState={setState} channelId={channel?.id} />
                    )}
                    {step === 'grants' && (
                        <FormGrants state={state} setState={setState} channelId={channel?.id} />
                    )}

                    {step === 'advanced' && (
                        <div className="space-y-4 pt-2">
                            <ProxySelector
                                level="channel"
                                mode={state.proxy_mode}
                                manualUrl={state.channel_proxy}
                                target={state.proxy_target}
                                fallback={state.proxy_fallback}
                                onChange={(patch) => {
                                    const nextMode = patch.proxy_mode ?? state.proxy_mode;
                                    setState({
                                        ...state,
                                        proxy: nextMode !== 'direct',
                                        proxy_mode: nextMode,
                                        channel_proxy: patch.proxy_url ?? state.channel_proxy,
                                        proxy_target: patch.proxy_target ?? state.proxy_target,
                                        proxy_fallback: patch.proxy_fallback ?? state.proxy_fallback,
                                    });
                                }}
                            />
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-match_regex`}>{t('matchRegex')}</Label>
                                <Input
                                    id={`${idPrefix}-match_regex`}
                                    value={state.match_regex}
                                    onChange={(e) => setState({ ...state, match_regex: e.target.value })}
                                    className="rounded-xl"
                                />
                            </div>
                            <div className="space-y-2">
                                <Label htmlFor={`${idPrefix}-param-override`}>{t('paramOverride')}</Label>
                                <textarea
                                    id={`${idPrefix}-param-override`}
                                    value={state.param_override}
                                    onChange={(e) => setState({ ...state, param_override: e.target.value })}
                                    className="min-h-24 w-full rounded-xl border border-border bg-background px-3 py-2 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                                />
                            </div>

                            <div className="space-y-3 rounded-xl border border-border px-3 py-3">
                                <div className="space-y-1">
                                    <Label>{t('routePolicyTitle')}</Label>
                                    <p className="text-xs text-muted-foreground">{t('routePolicyHint')}</p>
                                </div>
                                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                                    {ROUTE_POLICY_FIELDS.map((field) => (
                                        <div key={field} className="space-y-1">
                                            <Label htmlFor={`${idPrefix}-route-${field}`} className="text-xs">
                                                {t(`routePolicyField.${field}`)}
                                            </Label>
                                            <Input
                                                id={`${idPrefix}-route-${field}`}
                                                type="number"
                                                min={field === 'member_affinity_seconds' ? 0 : 1}
                                                max={field === 'max_total_attempts' ? 1000 : undefined}
                                                value={state.route_policy[field]}
                                                placeholder={t('routePolicyInherit')}
                                                aria-invalid={routePolicyError === field}
                                                onChange={(e) => setState({
                                                    ...state,
                                                    route_policy: { ...state.route_policy, [field]: e.target.value },
                                                })}
                                                className="rounded-xl"
                                            />
                                        </div>
                                    ))}
                                </div>
                                {routePolicyError && (
                                    <p className="text-xs text-destructive">{t('routePolicyInvalid')}</p>
                                )}
                            </div>

                            <div className="space-y-2">
                                <div className="flex items-center justify-between">
                                    <Label>{t('customHeader')}</Label>
                                    <IconButton
                                        onClick={() => setState({
                                            ...state,
                                            custom_header: [...state.custom_header, { header_key: '', header_value: '' }],
                                        })}
                                        className="size-9"
                                        tip={t('customHeaderAdd')}
                                    >
                                        <Plus className="size-4" />
                                    </IconButton>
                                </div>
                                {/* 列名只在有行时出现, 两列各占一半, 与下方输入框对齐; 末尾留出删除按钮的宽度。 */}
                                {state.custom_header.length > 0 && (
                                    <div className="flex items-center gap-2">
                                        <Label className="flex-1 text-muted-foreground">{t('customHeaderKey')}</Label>
                                        <Label className="flex-1 text-muted-foreground">{t('customHeaderValue')}</Label>
                                        <span className="size-9 shrink-0" />
                                    </div>
                                )}
                                {state.custom_header.map((header, idx) => (
                                    <div key={idx} className="flex items-center gap-2">
                                        {(['header_key', 'header_value'] as const).map((field) => (
                                            <Input
                                                key={field}
                                                value={header[field]}
                                                onChange={(e) => setState({
                                                    ...state,
                                                    custom_header: state.custom_header.map((h, i) =>
                                                        i === idx ? { ...h, [field]: e.target.value } : h),
                                                })}
                                                className="rounded-xl flex-1"
                                            />
                                        ))}
                                        <IconButton
                                            onClick={() => setState({
                                                ...state,
                                                custom_header: state.custom_header.filter((_, i) => i !== idx),
                                            })}
                                            className="size-9 hover:text-destructive"
                                            tip={t('delete')}
                                        >
                                            <Trash2 className="size-4" />
                                        </IconButton>
                                    </div>
                                ))}
                            </div>
                        </div>
                    )}
                </div>

                <div className="shrink-0 flex justify-end gap-2 pt-4">
                    <Button
                        type="button"
                        variant="secondary"
                        onClick={() => setIsOpen(false)}
                        className="rounded-xl h-9 px-4"
                    >
                        {t('cancel')}
                    </Button>
                    <Button type="submit" disabled={isPending || !canSubmit} className="rounded-xl h-9 px-4">
                        {channel ? t('save') : t('submit')}
                    </Button>
                </div>
            </div>
        </form>
    );
}
