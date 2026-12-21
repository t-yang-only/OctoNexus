import { useEffect, useMemo, useRef, useState } from 'react';
import { useTranslations } from 'use-intl';
import { HelpCircle, Info, RotateCcw, Save, Workflow } from 'lucide-react';
import { toast } from 'sonner';
import {
    DEFAULT_GROUP_RELAY_CONFIG,
    GROUP_RELAY_CONFIG_FIELDS,
    normalizeGroupRelayConfig,
    type GroupRelayConfig,
} from '@/api/group';
import { SettingKey, useSetSetting, useSettingList } from '@/api/setting';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';

type RelayFieldKey = keyof GroupRelayConfig;
type RelayConfigDraft = Record<RelayFieldKey, string>;

const FIELD_COPY: Record<RelayFieldKey, { labelKey: string; hintKey: string }> = {
    member_max_attempts: {
        labelKey: 'routePolicy.fields.memberMaxAttempts.label',
        hintKey: 'routePolicy.fields.memberMaxAttempts.hint',
    },
    member_retry_interval_seconds: {
        labelKey: 'routePolicy.fields.memberRetryInterval.label',
        hintKey: 'routePolicy.fields.memberRetryInterval.hint',
    },
    member_non_stream_response_timeout_seconds: {
        labelKey: 'routePolicy.fields.memberNonStreamTimeout.label',
        hintKey: 'routePolicy.fields.memberNonStreamTimeout.hint',
    },
    member_stream_first_event_timeout_seconds: {
        labelKey: 'routePolicy.fields.memberStreamTimeout.label',
        hintKey: 'routePolicy.fields.memberStreamTimeout.hint',
    },
    member_cooldown_seconds: {
        labelKey: 'routePolicy.fields.memberCooldown.label',
        hintKey: 'routePolicy.fields.memberCooldown.hint',
    },
    member_affinity_seconds: {
        labelKey: 'routePolicy.fields.memberAffinity.label',
        hintKey: 'routePolicy.fields.memberAffinity.hint',
    },
    max_total_attempts: {
        labelKey: 'routePolicy.fields.maxTotalAttempts.label',
        hintKey: 'routePolicy.fields.maxTotalAttempts.hint',
    },
};

function toDraft(config: GroupRelayConfig): RelayConfigDraft {
    return {
        member_max_attempts: String(config.member_max_attempts),
        member_retry_interval_seconds: String(config.member_retry_interval_seconds),
        member_non_stream_response_timeout_seconds: String(config.member_non_stream_response_timeout_seconds),
        member_stream_first_event_timeout_seconds: String(config.member_stream_first_event_timeout_seconds),
        member_cooldown_seconds: String(config.member_cooldown_seconds),
        member_affinity_seconds: String(config.member_affinity_seconds),
        max_total_attempts: String(config.max_total_attempts),
    };
}

// parsePolicyDefaults 解析后端返回的 JSON；缺失、非法或非对象时回落到内置默认值，部分字段用默认值补齐。
function parsePolicyDefaults(raw: string | undefined): GroupRelayConfig {
    if (!raw) return { ...DEFAULT_GROUP_RELAY_CONFIG };
    try {
        const parsed: unknown = JSON.parse(raw);
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
            return { ...DEFAULT_GROUP_RELAY_CONFIG };
        }
        const record = parsed as Record<string, unknown>;
        const partial: Partial<GroupRelayConfig> = {};
        for (const field of GROUP_RELAY_CONFIG_FIELDS) {
            const value = record[field.key];
            if (typeof value === 'number' && Number.isFinite(value)) {
                partial[field.key] = Math.trunc(value);
            }
        }
        return normalizeGroupRelayConfig(partial);
    } catch {
        return { ...DEFAULT_GROUP_RELAY_CONFIG };
    }
}

function validateDraft(draft: RelayConfigDraft): {
    config: GroupRelayConfig | null;
    invalidFields: Set<RelayFieldKey>;
} {
    const invalidFields = new Set<RelayFieldKey>();
    const values: Partial<GroupRelayConfig> = {};
    for (const field of GROUP_RELAY_CONFIG_FIELDS) {
        const raw = draft[field.key].trim();
        const parsed = /^\d+$/.test(raw) ? Number(raw) : Number.NaN;
        if (!Number.isInteger(parsed) || parsed < field.min || (field.max !== undefined && parsed > field.max)) {
            invalidFields.add(field.key);
            continue;
        }
        values[field.key] = parsed;
    }
    if (invalidFields.size > 0) return { config: null, invalidFields };
    return { config: values as GroupRelayConfig, invalidFields };
}

// SettingRoutePolicy 配置全局默认路由策略（route_policy_defaults），仅对继承模式的分组生效。
export function SettingRoutePolicy() {
    const t = useTranslations('setting');
    const { data: settings, isLoading, isError, refetch } = useSettingList();
    const setSetting = useSetSetting();

    const savedRaw = settings?.find((item) => item.key === SettingKey.RoutePolicyDefaults)?.value;
    const savedConfig = useMemo(() => parsePolicyDefaults(savedRaw), [savedRaw]);

    const [draft, setDraft] = useState<RelayConfigDraft>(() => toDraft(DEFAULT_GROUP_RELAY_CONFIG));
    const lastSyncedRaw = useRef<string | null>(null);

    useEffect(() => {
        if (!settings) return;
        const raw = savedRaw ?? '';
        if (lastSyncedRaw.current === raw) return;
        lastSyncedRaw.current = raw;
        setDraft(toDraft(savedConfig));
    }, [settings, savedRaw, savedConfig]);

    const { config: parsedConfig, invalidFields } = useMemo(() => validateDraft(draft), [draft]);
    const hasInvalid = invalidFields.size > 0;
    const isDirty = parsedConfig !== null && GROUP_RELAY_CONFIG_FIELDS.some(
        (field) => parsedConfig[field.key] !== savedConfig[field.key]
    );

    const handleSave = () => {
        if (!parsedConfig) {
            toast.error(t('routePolicy.invalid'));
            return;
        }
        setSetting.mutate(
            { key: SettingKey.RoutePolicyDefaults, value: JSON.stringify(parsedConfig) },
            {
                onSuccess: () => toast.success(t('routePolicy.saved')),
                onError: (cause) => toast.error(t('routePolicy.saveFailed'), {
                    description: cause instanceof Error ? cause.message : undefined,
                }),
            }
        );
    };

    const handleReset = () => {
        setDraft(toDraft(DEFAULT_GROUP_RELAY_CONFIG));
    };

    const header = (
        <h2 className="flex items-center gap-2.5 text-lg font-bold tracking-tight text-card-foreground">
            <span className="flex size-8 items-center justify-center rounded-xl bg-indigo-500/12 text-indigo-500 ring-1 ring-indigo-500/20 dark:text-indigo-400">
                <Workflow className="size-4" />
            </span>
            {t('routePolicy.title')}
        </h2>
    );

    if (isLoading) {
        return (
            <div className="space-y-4 rounded-3xl border border-border bg-card p-6">
                {header}
                <p className="text-sm text-muted-foreground">{t('routePolicy.loading')}</p>
            </div>
        );
    }

    if (isError) {
        return (
            <div className="space-y-4 rounded-3xl border border-border bg-card p-6">
                {header}
                <div className="flex flex-col items-start gap-3 rounded-2xl border border-destructive/30 bg-destructive/10 p-4 text-sm text-destructive">
                    <span>{t('routePolicy.loadFailed')}</span>
                    <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        className="rounded-xl"
                        onClick={() => void refetch()}
                    >
                        {t('routePolicy.retry')}
                    </Button>
                </div>
            </div>
        );
    }

    return (
        <div className="space-y-5 rounded-3xl border border-border bg-card p-6">
            {header}

            <div className="flex items-start gap-2 rounded-xl border border-border/60 bg-muted/30 p-3 text-xs leading-5 text-muted-foreground">
                <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                <span>{t('routePolicy.description')}</span>
            </div>

            <div className="space-y-3">
                {GROUP_RELAY_CONFIG_FIELDS.map((field) => {
                    const copy = FIELD_COPY[field.key];
                    const invalid = invalidFields.has(field.key);
                    const rangeText = field.max !== undefined ? `${field.min}–${field.max}` : `≥ ${field.min}`;
                    return (
                        <div key={field.key} className="flex items-start justify-between gap-3">
                            <div className="min-w-0 flex-1">
                                <div className="flex items-center gap-1.5">
                                    <label
                                        htmlFor={`setting-route-policy-${field.key}`}
                                        className="text-sm font-medium"
                                    >
                                        {t(copy.labelKey)}
                                    </label>
                                    <Tooltip>
                                        <TooltipTrigger asChild>
                                            <HelpCircle className="size-3.5 cursor-help text-muted-foreground" />
                                        </TooltipTrigger>
                                        <TooltipContent side="top" sideOffset={10} align="center" className="max-w-64">
                                            {t(copy.hintKey)}
                                        </TooltipContent>
                                    </Tooltip>
                                    <span className="text-[10px] text-muted-foreground tabular-nums">{rangeText}</span>
                                </div>
                            </div>
                            <div className="flex w-28 shrink-0 flex-col items-end gap-1">
                                <Input
                                    id={`setting-route-policy-${field.key}`}
                                    type="number"
                                    inputMode="numeric"
                                    min={field.min}
                                    max={field.max}
                                    step={1}
                                    aria-invalid={invalid}
                                    value={draft[field.key]}
                                    onChange={(event) => setDraft((prev) => ({
                                        ...prev,
                                        [field.key]: event.target.value,
                                    }))}
                                    disabled={setSetting.isPending}
                                    className="w-full rounded-xl text-right tabular-nums"
                                />
                                {invalid && (
                                    <span className="text-right text-[11px] leading-4 text-destructive">
                                        {field.max !== undefined
                                            ? t('routePolicy.rangeInvalidMax', { min: field.min, max: field.max })
                                            : t('routePolicy.rangeInvalid', { min: field.min })}
                                    </span>
                                )}
                            </div>
                        </div>
                    );
                })}
            </div>

            {hasInvalid && (
                <p className="text-xs text-destructive">{t('routePolicy.invalid')}</p>
            )}

            <div className="flex flex-col gap-2 sm:flex-row sm:justify-end">
                <Button
                    type="button"
                    variant="outline"
                    onClick={handleReset}
                    disabled={setSetting.isPending}
                    className="rounded-xl"
                >
                    <RotateCcw className="size-4" />
                    {t('routePolicy.reset')}
                </Button>
                <Button
                    type="button"
                    onClick={handleSave}
                    disabled={setSetting.isPending || hasInvalid || !isDirty}
                    className="rounded-xl"
                >
                    <Save className="size-4" />
                    {setSetting.isPending ? t('routePolicy.saving') : t('routePolicy.save')}
                </Button>
            </div>
        </div>
    );
}
