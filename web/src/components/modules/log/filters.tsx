import { useMemo } from 'react';
import { useTranslations } from 'use-intl';
import { RefreshCw, Search, X } from 'lucide-react';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { DatePicker } from '@/components/common/DatePicker';
import { useAPIKeyList } from '@/api/apikey';
import { useGroupList } from '@/api/group';
import {
    RANGE_KEYS,
    isLogFilterActive,
    createDefaultLogFilter,
    type LogFilterState,
} from './filter-state';
import { FilterPopover } from './FilterPopover';
import { cn } from '@/lib/utils';

interface FilterOption {
    value: string;
    label: string;
}

// addSelectedFallback 为当前已选但不在选项列表中的值补一个占位项, 避免下拉显示空白。
function withSelectedFallback(options: FilterOption[], selected: string): FilterOption[] {
    if (selected === 'all' || options.some((option) => option.value === selected)) return options;
    return [{ value: selected, label: selected }, ...options];
}

// FilterSelect 统一筛选下拉的宽高与配色, 使各筛选与搜索框、刷新按钮对齐同一套描边和底色。
function FilterSelect({
    value,
    onChange,
    allLabel,
    options,
    ariaLabel,
}: {
    value: string;
    onChange: (next: string) => void;
    allLabel: string;
    options: FilterOption[];
    ariaLabel: string;
}) {
    const itemClass = 'py-1.5 pl-2.5 pr-7 text-xs [&_svg]:size-3.5';
    return (
        <Select value={value} onValueChange={onChange}>
            <SelectTrigger
                size="sm"
                aria-label={ariaLabel}
                className="h-8 w-28 shrink-0 rounded-xl border-border/70 bg-muted/20 px-2.5 text-xs hover:bg-muted/40 [&>svg]:size-3.5 [&>svg]:opacity-50"
            >
                <SelectValue />
            </SelectTrigger>
            <SelectContent align="start" className="min-w-0 rounded-xl">
                <SelectItem value="all" className={itemClass}>{allLabel}</SelectItem>
                {options.map((option) => (
                    <SelectItem key={option.value} value={option.value} className={itemClass}>
                        {option.label}
                    </SelectItem>
                ))}
            </SelectContent>
        </Select>
    );
}

interface LogFiltersProps {
    value: LogFilterState;
    onChange: (next: LogFilterState) => void;
    onRefresh: () => void;
    refreshing: boolean;
    total: number;
}

// LogFilters 渲染日志页的时间范围、状态、模型、渠道多选、API Key 与关键字筛选。
export function LogFilters({ value, onChange, onRefresh, refreshing, total }: LogFiltersProps) {
    const t = useTranslations('log.filters');
    const { data: apiKeys } = useAPIKeyList();
    const { data: groups } = useGroupList();

    const update = (patch: Partial<LogFilterState>) => onChange({ ...value, ...patch });

    const modelOptions = useMemo(() => {
        const seen = new Set<string>();
        const options: FilterOption[] = [];
        for (const group of groups ?? []) {
            if (!group.name || seen.has(group.name)) continue;
            seen.add(group.name);
            options.push({ value: group.name, label: group.name });
        }
        return withSelectedFallback(options, value.model);
    }, [groups, value.model]);

    const apiKeyOptions = useMemo(() => {
        const seen = new Set<string>();
        const options: FilterOption[] = [];
        for (const key of apiKeys ?? []) {
            const id = String(key.id);
            if (seen.has(id)) continue;
            seen.add(id);
            options.push({ value: id, label: key.name || `#${key.id}` });
        }
        return withSelectedFallback(options, value.apiKeyID);
    }, [apiKeys, value.apiKeyID]);

    const filtered = isLogFilterActive(value);

    return (
        <div className="rounded-3xl border border-border bg-card px-3.5 py-2.5 text-card-foreground">
            <div className="flex flex-wrap items-center gap-2">
                {/* 时间范围: 分段按钮, 选中项反色 */}
                <div className="flex items-center rounded-xl border border-border/60 bg-muted/60 p-0.5 dark:bg-white/[0.04]">
                    {RANGE_KEYS.map((key) => (
                        <button
                            key={key}
                            type="button"
                            onClick={() => update({ range: key })}
                            aria-pressed={value.range === key}
                            className={cn(
                                'rounded-lg px-2 py-1 text-xs font-medium transition-all',
                                value.range === key
                                    ? 'bg-primary text-primary-foreground shadow-[0_4px_12px_-4px_var(--primary-glow)]'
                                    : 'text-muted-foreground hover:text-foreground'
                            )}
                        >
                            {t(`range.${key}`)}
                        </button>
                    ))}
                </div>

                {value.range === 'custom' && (
                    <div className="flex items-center gap-1.5">
                        <DatePicker
                            value={value.startDate}
                            onChange={(next) => update({
                                startDate: next,
                                endDate: value.endDate && value.endDate < next ? next : value.endDate,
                            })}
                            placeholder={t('startDate')}
                        />
                        <span className="text-xs text-muted-foreground">-</span>
                        <DatePicker
                            value={value.endDate}
                            onChange={(next) => update({
                                endDate: next,
                                startDate: value.startDate && next < value.startDate ? next : value.startDate,
                            })}
                            placeholder={t('endDate')}
                        />
                    </div>
                )}

                <FilterSelect
                    value={value.status}
                    onChange={(next) => update({ status: next })}
                    allLabel={t('status.all')}
                    options={[
                        { value: 'success', label: t('status.success') },
                        { value: 'failed', label: t('status.failed') },
                        { value: 'canceled', label: t('status.canceled') },
                    ]}
                    ariaLabel={t('status.all')}
                />

                <FilterSelect
                    value={value.model}
                    onChange={(next) => update({ model: next })}
                    allLabel={t('modelAll')}
                    options={modelOptions}
                    ariaLabel={t('modelAll')}
                />

                <FilterPopover
                    value={value.channelIds}
                    onChange={(channelIds) => update({ channelIds })}
                />

                <FilterSelect
                    value={value.apiKeyID}
                    onChange={(next) => update({ apiKeyID: next })}
                    allLabel={t('apiKeyAll')}
                    options={apiKeyOptions}
                    ariaLabel={t('apiKeyAll')}
                />

                {/* 搜索框与刷新按钮成组, 避免窄屏时刷新按钮孤立折行 */}
                <div className="ml-auto flex min-w-44 flex-1 items-center gap-1.5 md:max-w-72">
                    <div className="relative flex flex-1 items-center">
                        <Search className="pointer-events-none absolute left-2.5 size-3.5 text-muted-foreground" />
                        <Input
                            value={value.keyword}
                            onChange={(event) => update({ keyword: event.target.value })}
                            placeholder={t('keywordPlaceholder')}
                            className="h-8 rounded-xl pr-7 pl-8 text-xs md:text-xs"
                        />
                        {value.keyword && (
                            <button
                                type="button"
                                onClick={() => update({ keyword: '' })}
                                aria-label={t('clearFilter')}
                                className="absolute right-2 text-muted-foreground transition-colors hover:text-foreground"
                            >
                                <X className="size-3.5" />
                            </button>
                        )}
                    </div>

                    <button
                        type="button"
                        onClick={onRefresh}
                        disabled={refreshing}
                        aria-label={t('refresh')}
                        title={t('refresh')}
                        className="flex size-8 shrink-0 items-center justify-center rounded-xl border border-border/70 bg-background/50 text-muted-foreground transition-colors hover:border-primary/35 hover:text-foreground disabled:opacity-50 dark:bg-white/[0.04]"
                    >
                        <RefreshCw className={cn('size-3.5', refreshing && 'animate-spin')} />
                    </button>
                </div>
            </div>

            <div className="mt-2 flex flex-wrap items-center gap-2 px-1 text-xs text-muted-foreground">
                <span className="tabular-nums">{t('matched', { count: total })}</span>
                {value.channelIds.length > 0 && (
                    <span className="tabular-nums">{t('channel.selectedCount', { count: value.channelIds.length })}</span>
                )}
                {filtered && (
                    <button
                        type="button"
                        onClick={() => onChange(createDefaultLogFilter())}
                        className="font-medium text-primary transition-colors hover:opacity-80"
                    >
                        {t('reset')}
                    </button>
                )}
            </div>
        </div>
    );
}
