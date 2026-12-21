import { useCallback, useMemo, useState, type FormEvent } from 'react';
import { Check, ChevronDownIcon, FolderTree, HelpCircle, Info, Plus, Search, Sparkles, Trash2 } from 'lucide-react';
import { useTranslations } from 'use-intl';
import * as AccordionPrimitive from '@radix-ui/react-accordion';
import { Protocol, useChannelGrantList } from '@/api/channel';
import {
    DEFAULT_GROUP_RELAY_CONFIG,
    GroupRoutePolicyMode,
    MAX_GROUP_TOTAL_ATTEMPTS,
    normalizeGroupRelayConfig,
    useGroupList,
    type GroupMode,
    type GroupRelayConfig,
} from '@/api/group';
import { Button } from '@/components/ui/button';
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field';
import { Input } from '@/components/ui/input';
import { Accordion, AccordionContent, AccordionItem } from '@/components/ui/accordion';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import { getModelIcon } from '@/lib/model-icons';
import { ModelMetaBadges } from './ModelMeta';
import { MemberList } from './ItemList';
import {
    groupReferencesGroup,
    matchesGroupRule,
    memberKey,
    normalizeKey,
    type SelectedChildGroupMember,
    type SelectedGrantMember,
    type SelectedMember,
} from './utils';

export type GroupEditorValues = {
    name: string;
    match_regex: string;
    mode: GroupMode;
    route_policy_mode: GroupRoutePolicyMode;
    relay_config: GroupRelayConfig;
    members: SelectedMember[];
};

// PROTOCOL_TAGS 是凭据行上的协议标识。
// 此处写全称: 凭据行只有名称一列, 横向有余量; 渠道表单的授权矩阵是三列复选框, 列宽紧张才用缩写。
const PROTOCOL_TAGS = [
    { bit: Protocol.OpenAIChatCompletion, label: 'Chat' },
    { bit: Protocol.OpenAIResponse, label: 'Response' },
    { bit: Protocol.AnthropicMessage, label: 'Message' },
    { bit: Protocol.OpenAIImage, label: 'Image' },
];

// FieldHelp 渲染配置字段的简短帮助提示。
function FieldHelp({ text }: { text: string }) {
    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <HelpCircle className="size-4 cursor-help text-muted-foreground" />
            </TooltipTrigger>
            <TooltipContent side="top" sideOffset={10} align="center">
                {text}
            </TooltipContent>
        </Tooltip>
    );
}

// RelayConfigNumberField 是 Relay 策略的整数输入：输入期间保留草稿，合法值即时回写，失焦时恢复或规范化。
function RelayConfigNumberField({
    id,
    label,
    hint,
    value,
    min,
    max,
    disabled,
    onChange,
}: {
    id: string;
    label: string;
    hint: string;
    value: number;
    min: number;
    max?: number;
    disabled?: boolean;
    onChange: (value: number) => void;
}) {
    const t = useTranslations('group');
    const [draft, setDraft] = useState(String(value));
    const parsed = draft.trim() === '' ? Number.NaN : Number(draft);
    const invalid = !Number.isInteger(parsed) || parsed < min || (max !== undefined && parsed > max);

    const handleChange = (raw: string) => {
        setDraft(raw);
        const next = raw.trim() === '' ? Number.NaN : Number(raw);
        if (Number.isInteger(next) && next >= min && (max === undefined || next <= max)) {
            onChange(next);
        }
    };

    const handleBlur = () => {
        if (invalid) {
            setDraft(String(value));
            return;
        }
        const next = Number(parsed);
        if (next !== value) onChange(next);
        setDraft(String(next));
    };

    return (
        <Field>
            <FieldLabel htmlFor={id}>
                {label}
                <FieldHelp text={hint} />
            </FieldLabel>
            <Input
                id={id}
                type="number"
                inputMode="numeric"
                min={min}
                max={max}
                step={1}
                value={draft}
                disabled={disabled}
                aria-invalid={invalid}
                onChange={(event) => handleChange(event.target.value)}
                onBlur={handleBlur}
                className="rounded-xl"
            />
            {invalid && !disabled && (
                <p className="text-xs text-destructive">
                    {max !== undefined
                        ? t('form.rangeInvalid', { min, max })
                        : t('form.minInvalid', { min })}
                </p>
            )}
        </Field>
    );
}

function ModelPickerSection({
    grantMembers,
    childGroups,
    selectedMembers,
    onAdd,
    onAutoAdd,
    autoAddDisabled,
}: {
    grantMembers: SelectedGrantMember[];
    childGroups: SelectedChildGroupMember[];
    selectedMembers: SelectedMember[];
    onAdd: (channel: SelectedMember) => void;
    onAutoAdd: () => void;
    autoAddDisabled: boolean;
}) {
    const t = useTranslations('group');
    const [searchKeyword, setSearchKeyword] = useState('');

    const selectedKeys = useMemo(() => new Set(selectedMembers.map(memberKey)), [selectedMembers]);
    const normalizedSearch = searchKeyword.trim().toLowerCase();

    // 候选按渠道 -> 模型 -> 凭据三级组织: 一个模型可有多份凭据, 各自是独立授权, 需再展开一级才能分别选取。
    // 三级顺序沿用后端给出的候选顺序: Map 保留插入顺序, 后端已按渠道, 模型, 凭据排好, 此处无需再排。
    const channels = useMemo(() => {
        const byChannel = new Map<number, {
            id: number;
            name: string;
            models: Map<string, SelectedGrantMember[]>;
        }>();
        grantMembers.forEach((mc) => {
            let channel = byChannel.get(mc.channel_id);
            if (!channel) {
                channel = { id: mc.channel_id, name: mc.channel_name, models: new Map() };
                byChannel.set(mc.channel_id, channel);
            }
            const grants = channel.models.get(mc.name);
            if (grants) grants.push(mc);
            else channel.models.set(mc.name, [mc]);
        });

        return Array.from(byChannel.values()).map((channel) => ({
            id: channel.id,
            name: channel.name,
            models: Array.from(channel.models, ([name, grants]) => ({ name, grants })),
        }));
    }, [grantMembers]);

    const filteredChannels = useMemo(() => {
        if (!normalizedSearch) return channels;
        return channels.reduce<typeof channels>((acc, channel) => {
            if (channel.name.toLowerCase().includes(normalizedSearch)) {
                acc.push(channel);
                return acc;
            }

            const models = channel.models.filter((model) => model.name.toLowerCase().includes(normalizedSearch));
            if (models.length > 0) acc.push({ ...channel, models });
            return acc;
        }, []);
    }, [channels, normalizedSearch]);

    const filteredChildGroups = useMemo(() => {
        if (!normalizedSearch) return childGroups;
        return childGroups.filter((group) => group.name.toLowerCase().includes(normalizedSearch));
    }, [childGroups, normalizedSearch]);

    const childGroupTotal = filteredChildGroups.length;
    const childGroupSelected = filteredChildGroups.reduce(
        (acc, group) => acc + (selectedKeys.has(memberKey(group)) ? 1 : 0),
        0
    );
    const childGroupAvailable = childGroupTotal - childGroupSelected;

    return (
        <div className="rounded-xl border border-border/50 bg-muted/30 flex flex-col min-h-0">
            <div className="grid grid-cols-[1fr_auto_1fr] items-center gap-2 px-3 py-2 border-b border-border/30 bg-muted/50">
                <span className="min-w-0 justify-self-start text-sm font-medium text-foreground">
                    {t('form.addItem')}
                </span>

                <div className="relative justify-self-center w-30">
                    <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                    <Input
                        value={searchKeyword}
                        onChange={(event) => setSearchKeyword(event.target.value)}
                        className="h-6 rounded-lg border-border/60 bg-background/70 pl-7 pr-2 text-xs shadow-none focus-visible:border-border/60 focus-visible:ring-0"
                        aria-label="search"
                    />
                </div>

                <button
                    type="button"
                    onClick={onAutoAdd}
                    className={cn(
                        'justify-self-end shrink-0 flex items-center gap-1 px-2 py-1 rounded-lg text-xs font-medium transition-colors',
                        autoAddDisabled
                            ? 'text-muted-foreground/50 cursor-not-allowed'
                            : 'hover:bg-muted text-muted-foreground hover:text-foreground'
                    )}
                    disabled={autoAddDisabled}
                >
                    <Sparkles className="size-3.5" />
                    <span>{t('form.autoAdd')}</span>
                </button>
            </div>

            <div className="flex-1 min-h-0 overflow-y-auto p-2">
                {filteredChildGroups.length > 0 && (
                    <div className="mb-2 rounded-lg border border-border/50 bg-background">
                        <div className="flex items-center justify-between gap-2 px-2.5 py-2">
                            <span className="flex items-center gap-2 text-sm font-medium">
                                <FolderTree aria-hidden="true" className="size-4 text-muted-foreground" />
                                {t('form.childGroups')}
                            </span>
                            <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
                                {childGroupAvailable}/{childGroupTotal}
                            </span>
                        </div>
                        <div className="flex flex-col border-t border-border/50">
                            {filteredChildGroups.map((group) => {
                                const key = memberKey(group);
                                const isSelected = selectedKeys.has(key);
                                return (
                                    <button
                                        key={key}
                                        type="button"
                                        title={t('form.childGroupHint')}
                                        onClick={() => !isSelected && onAdd(group)}
                                        disabled={isSelected}
                                        className={cn(
                                            'flex w-full items-center justify-between gap-2 px-2.5 py-1.5 text-left transition-colors',
                                            isSelected ? 'opacity-60 cursor-not-allowed' : 'hover:bg-muted'
                                        )}
                                    >
                                        <span className="flex min-w-0 items-center gap-2">
                                            <FolderTree aria-hidden="true" className="size-3.5 shrink-0 text-primary" />
                                            <span className="truncate text-sm text-foreground">{group.name}</span>
                                            <span className="shrink-0 rounded border border-primary/30 bg-primary/10 px-1 text-[9px] font-medium leading-4 text-primary">
                                                {t('form.childGroup')}
                                            </span>
                                        </span>
                                        <span className="shrink-0 text-muted-foreground">
                                            {isSelected ? (
                                                <Check className="size-4 text-primary" />
                                            ) : (
                                                <Plus className="size-4" />
                                            )}
                                        </span>
                                    </button>
                                );
                            })}
                        </div>
                    </div>
                )}

                <Accordion type="multiple" className="w-full space-y-2">
                    {filteredChannels.map((channel) => {
                        // 计数按授权算而非按模型: 展开后每份凭据都是一个可选项。
                        const grants = channel.models.flatMap((model) => model.grants);
                        const total = grants.length;
                        const selectedCount = grants.reduce(
                            (acc, m) => acc + (selectedKeys.has(memberKey(m)) ? 1 : 0),
                            0
                        );
                        const available = total - selectedCount;

                        return (
                            <AccordionItem key={channel.id} value={`channel-${channel.id}`}>
                                <AccordionPrimitive.Header className="rounded-lg bg-muted sticky top-0 z-10 flex px-2 overflow-hidden">
                                    <AccordionPrimitive.Trigger className="flex flex-1 min-w-0 items-center gap-4 py-4 text-left text-sm transition-all outline-none focus-visible:ring-[3px] disabled:pointer-events-none disabled:opacity-50 [&[data-state=open]>svg]:rotate-180">
                                        <span className="truncate">{channel.name}</span>
                                        <span className="text-xs text-muted-foreground shrink-0">
                                            {available}/{total}
                                        </span>
                                        <ChevronDownIcon className="text-muted-foreground pointer-events-none size-4 shrink-0 transition-transform duration-200" />
                                    </AccordionPrimitive.Trigger>
                                </AccordionPrimitive.Header>
                                <AccordionContent className="px-2 pt-2">
                                    <div className="flex flex-col gap-1.5">
                                        {channel.models.map((model) => {
                                            const { Icon, className: iconClassName } = getModelIcon(model.name);
                                            const modelSelected = model.grants.reduce(
                                                (acc, m) => acc + (selectedKeys.has(memberKey(m)) ? 1 : 0),
                                                0
                                            );
                                            const metaSource = model.grants.find((grant) =>
                                                grant.max_context_tokens !== undefined ||
                                                grant.max_output_tokens !== undefined ||
                                                (grant.capabilities && grant.capabilities.length > 0)
                                            );
                                            return (
                                                <div key={model.name} className="rounded-lg border border-border/50 bg-background">
                                                    {/* 模型行只作分组标题, 不可点选: 可选的是它下面的凭据, 一份凭据一条授权。 */}
                                                    <div className="flex items-center justify-between gap-2 px-2.5 py-2">
                                                        <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                                                            <Icon aria-hidden="true" className={iconClassName} width={16} height={16} />
                                                            <span className="text-sm font-medium truncate">{model.name}</span>
                                                            {metaSource && (
                                                                <ModelMetaBadges
                                                                    maxContextTokens={metaSource.max_context_tokens}
                                                                    maxOutputTokens={metaSource.max_output_tokens}
                                                                    capabilities={metaSource.capabilities}
                                                                />
                                                            )}
                                                        </span>
                                                        <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
                                                            {model.grants.length - modelSelected}/{model.grants.length}
                                                        </span>
                                                    </div>

                                                    <div className="flex flex-col border-t border-border/50">
                                                        {model.grants.map((m) => {
                                                            const isSelected = selectedKeys.has(memberKey(m));
                                                            return (
                                                                <button
                                                                    key={memberKey(m)}
                                                                    type="button"
                                                                    onClick={() => !isSelected && onAdd(m)}
                                                                    disabled={isSelected}
                                                                    className={cn(
                                                                        'flex w-full items-center justify-between gap-2 px-2.5 py-1.5 pl-8 text-left transition-colors',
                                                                        isSelected ? 'opacity-60 cursor-not-allowed' : 'hover:bg-muted'
                                                                    )}
                                                                >
                                                                    <span className="flex min-w-0 items-center gap-2">
                                                                        <span className="truncate text-xs text-muted-foreground">{m.key_name}</span>
                                                                        {/* 标出该凭据讲得通的协议: 同一模型的不同凭据可能只支持其中一部分, 选之前就要能看出来。 */}
                                                                        {PROTOCOL_TAGS.map(({ bit, label }) => (m.protocols & bit) !== 0 && (
                                                                            <span
                                                                                key={bit}
                                                                                className="shrink-0 rounded border border-border/60 px-1 text-[10px] leading-4 text-muted-foreground"
                                                                            >
                                                                                {label}
                                                                            </span>
                                                                        ))}
                                                                    </span>
                                                                    <span className="shrink-0 text-muted-foreground">
                                                                        {isSelected ? (
                                                                            <Check className="size-4 text-primary" />
                                                                        ) : (
                                                                            <Plus className="size-4" />
                                                                        )}
                                                                    </span>
                                                                </button>
                                                            );
                                                        })}
                                                    </div>
                                                </div>
                                            );
                                        })}
                                    </div>
                                </AccordionContent>
                            </AccordionItem>
                        );
                    })}
                </Accordion>
            </div>
        </div>
    );
}

function SortSection({
    members,
    onReorder,
    onRemove,
    removingIds,
    onClear,
}: {
    members: SelectedMember[];
    onReorder: (members: SelectedMember[]) => void;
    onRemove: (id: string) => void;
    removingIds: Set<string>;
    onClear: () => void;
}) {
    const t = useTranslations('group');

    return (
        <div className="rounded-xl border border-border/50 bg-muted/30 flex flex-col min-h-0">
            <div className="flex items-center justify-between px-3 py-2 border-b border-border/30 bg-muted/50">
                <span className="text-sm font-medium text-foreground">
                    {t('form.items')}
                    {members.length > 0 && (
                        <span className="ml-1.5 text-xs text-muted-foreground font-normal">
                            ({members.length})
                        </span>
                    )}
                </span>
                <button
                    type="button"
                    onClick={onClear}
                    disabled={members.length === 0}
                    className={cn(
                        'flex items-center gap-1 px-2 py-1 rounded-lg text-xs font-medium transition-colors',
                        members.length === 0
                            ? 'text-muted-foreground/50 cursor-not-allowed'
                            : 'hover:bg-muted text-muted-foreground hover:text-foreground'
                    )}
                >
                    <Trash2 className="size-3.5" />
                    <span>{t('form.clear')}</span>
                </button>
            </div>

            <div className="flex-1 min-h-0">
                <MemberList
                    members={members}
                    onReorder={onReorder}
                    onRemove={onRemove}
                    removingIds={removingIds}
                    showConfirmDelete={false}
                />
            </div>
        </div>
    );
}

export function GroupEditor({
    initial,
    currentGroupId,
    submitText,
    submittingText,
    isSubmitting,
    onSubmit,
    onCancel,
}: {
    initial?: {
        name?: string;
        match_regex?: string;
        mode?: GroupMode;
        route_policy_mode?: GroupRoutePolicyMode;
        relay_config?: Partial<GroupRelayConfig>;
        members?: SelectedMember[];
    };
    currentGroupId?: number; // 编辑已有分组时排除自身及会造成环路的子分组候选。
    submitText: string;
    submittingText: string;
    isSubmitting: boolean;
    onSubmit: (values: GroupEditorValues) => void;
    onCancel?: () => void;
}) {
    const t = useTranslations('group');
    const { data: grantCandidates = [] } = useChannelGrantList();
    const { data: groups = [] } = useGroupList();
    const grantMembers = useMemo<SelectedGrantMember[]>(() => grantCandidates.map((grant) => {
        const member: SelectedGrantMember = {
            id: '',
            kind: 'grant',
            channel_grant_id: grant.id,
            name: grant.model_name,
            enabled: grant.available,
            channel_id: grant.channel_id,
            channel_name: grant.channel_name,
            key_name: grant.key_name,
            protocols: grant.protocols,
            max_context_tokens: grant.max_context_tokens,
            max_output_tokens: grant.max_output_tokens,
            capabilities: grant.capabilities,
        };
        return { ...member, id: memberKey(member) };
    }), [grantCandidates]);
    const childGroupMembers = useMemo<SelectedChildGroupMember[]>(() => (
        groups
            .filter((group) => group.id !== currentGroupId)
            .filter((group) => currentGroupId === undefined || !groupReferencesGroup(groups, group.id, currentGroupId))
            .sort((a, b) => a.name.localeCompare(b.name))
            .map((group) => {
                const member: SelectedChildGroupMember = {
                    id: '',
                    kind: 'child_group',
                    child_group_id: group.id,
                    name: group.name,
                    enabled: true,
                };
                return { ...member, id: memberKey(member) };
            })
    ), [groups, currentGroupId]);

    const [groupName, setGroupName] = useState(initial?.name ?? '');
    const [matchRegex, setMatchRegex] = useState(initial?.match_regex ?? '');
    const [mode, setMode] = useState<GroupMode>(initial?.mode ?? 'manual');
    const [routePolicyMode, setRoutePolicyMode] = useState<GroupRoutePolicyMode>(
        initial?.route_policy_mode ?? GroupRoutePolicyMode.Custom
    );
    const [relayConfig, setRelayConfig] = useState<GroupRelayConfig>(() => normalizeGroupRelayConfig(
        initial?.relay_config ?? DEFAULT_GROUP_RELAY_CONFIG
    ));
    const [selectedMembers, setSelectedMembers] = useState<SelectedMember[]>(initial?.members ?? []);
    const [removingIds, setRemovingIds] = useState<Set<string>>(new Set());

    const groupKey = normalizeKey(groupName);
    const inheritPolicy = routePolicyMode === GroupRoutePolicyMode.Inherit;

    const regexInvalid = useMemo(() => {
        const pattern = matchRegex.trim();
        if (!pattern) return false;
        try {
            new RegExp(pattern);
            return false;
        } catch {
            return true;
        }
    }, [matchRegex]);

    const matchedModelChannels = useMemo(() => {
        if (!groupKey) return [];
        return grantMembers.filter((mc) => matchesGroupRule(mc.name, groupKey, matchRegex));
    }, [groupKey, grantMembers, matchRegex]);

    const handleAddMember = useCallback((channel: SelectedMember) => {
        const key = memberKey(channel);
        setSelectedMembers((prev) => {
            if (prev.some((m) => m.id === key)) return prev;
            return [...prev, { ...channel, id: key }];
        });
    }, []);

    const autoAddDisabled = useMemo(() => {
        if (!groupKey || matchedModelChannels.length === 0) return true;
        const existing = new Set(selectedMembers.map((m) => m.id));
        return matchedModelChannels.every((mc) => existing.has(memberKey(mc)));
    }, [groupKey, matchedModelChannels, selectedMembers]);

    const handleAutoAdd = useCallback(() => {
        if (matchedModelChannels.length === 0) return;
        setSelectedMembers((prev) => {
            const existing = new Set(prev.map((m) => m.id));
            const toAdd = matchedModelChannels
                .filter((mc) => !existing.has(memberKey(mc)))
                .map((mc) => ({ ...mc, id: memberKey(mc) }));
            return toAdd.length ? [...prev, ...toAdd] : prev;
        });
    }, [matchedModelChannels]);

    const handleRemoveMember = useCallback((id: string) => {
        setRemovingIds((prev) => new Set(prev).add(id));
        setTimeout(() => {
            setSelectedMembers((prev) => prev.filter((m) => m.id !== id));
            setRemovingIds((prev) => { const n = new Set(prev); n.delete(id); return n; });
        }, 200);
    }, []);

    const handleClearMembers = useCallback(() => {
        setSelectedMembers([]);
        setRemovingIds(new Set());
    }, []);

    const isValid = groupKey.length > 0 && selectedMembers.length > 0 && !regexInvalid;

    const handleSubmit = (event: FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        if (!isValid) return;
        onSubmit({
            name: groupName,
            match_regex: matchRegex.trim(),
            mode,
            route_policy_mode: routePolicyMode,
            relay_config: relayConfig,
            members: selectedMembers,
        });
    };


    return (
        <form onSubmit={handleSubmit} className="flex flex-col h-full min-h-0 ">
            <div className="flex-1 min-h-0 overflow-hidden px-1">
                <FieldGroup className="gap-4 flex flex-col min-h-0 h-full">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <Field>
                            <FieldLabel htmlFor="group-name">{t('form.name')}</FieldLabel>
                            <Input
                                id="group-name"
                                value={groupName}
                                onChange={(e) => setGroupName(e.target.value)}
                                className="rounded-xl"
                            />
                        </Field>
                        <Field>
                            <FieldLabel htmlFor="group-mode">
                                {t('form.mode')}
                                <FieldHelp text={t('form.modeHint')} />
                            </FieldLabel>
                            <Select
                                value={mode}
                                onValueChange={(value) => setMode(value as GroupMode)}
                            >
                                <SelectTrigger id="group-mode" className="w-full rounded-xl">
                                    <SelectValue />
                                </SelectTrigger>
                                <SelectContent className="rounded-xl">
                                    <SelectItem value="manual" className="rounded-xl">{t('form.manual')}</SelectItem>
                                    <SelectItem value="failover" className="rounded-xl">{t('form.failover')}</SelectItem>
                                    <SelectItem value="load_balance" className="rounded-xl">{t('form.loadBalance')}</SelectItem>
                                </SelectContent>
                            </Select>
                            <p className="text-xs text-muted-foreground">{t(`form.modeDesc.${mode}`)}</p>
                        </Field>
                    </div>

                    <Field>
                        <FieldLabel htmlFor="group-match-regex">
                            {t('form.matchRegex')}
                            <FieldHelp text={t('form.matchRegexHint')} />
                        </FieldLabel>
                        <Input
                            id="group-match-regex"
                            value={matchRegex}
                            onChange={(e) => setMatchRegex(e.target.value)}
                            placeholder="^gpt-5\.4(-pro)?$"
                            aria-invalid={regexInvalid}
                            className="rounded-xl font-mono text-sm"
                        />
                        {regexInvalid && (
                            <p className="text-xs text-destructive">{t('form.matchRegexInvalid')}</p>
                        )}
                    </Field>

                    <Tabs defaultValue="members" className="flex flex-1 min-h-0">
                        <TabsList className="grid w-full shrink-0 grid-cols-2">
                            <TabsTrigger value="members">{t('form.members')}</TabsTrigger>
                            <TabsTrigger value="relay">{t('form.relay')}</TabsTrigger>
                        </TabsList>

                        <TabsContent value="members" className="min-h-0 overflow-hidden">
                            <div className="grid h-full min-h-0 grid-cols-1 gap-4 md:grid-cols-2">
                                <ModelPickerSection
                                    grantMembers={grantMembers}
                                    childGroups={childGroupMembers}
                                    selectedMembers={selectedMembers}
                                    onAdd={handleAddMember}
                                    onAutoAdd={handleAutoAdd}
                                    autoAddDisabled={autoAddDisabled}
                                />
                                <SortSection
                                    members={selectedMembers}
                                    onReorder={setSelectedMembers}
                                    onRemove={handleRemoveMember}
                                    removingIds={removingIds}
                                    onClear={handleClearMembers}
                                />
                            </div>
                        </TabsContent>

                        <TabsContent value="relay" className="min-h-0 overflow-y-auto px-1">
                            <div className="flex flex-col gap-4">
                                <div className="rounded-xl border border-border/50 bg-muted/30 p-3">
                                    <Field>
                                        <FieldLabel htmlFor="group-route-policy-mode">
                                            {t('form.routePolicyMode')}
                                            <FieldHelp text={t('form.routePolicyModeHint')} />
                                        </FieldLabel>
                                        <Select
                                            value={routePolicyMode}
                                            onValueChange={(value) => setRoutePolicyMode(value as GroupRoutePolicyMode)}
                                        >
                                            <SelectTrigger id="group-route-policy-mode" className="w-full rounded-xl bg-background">
                                                <SelectValue />
                                            </SelectTrigger>
                                            <SelectContent className="rounded-xl">
                                                <SelectItem value="custom" className="rounded-xl">{t('form.policyCustom')}</SelectItem>
                                                <SelectItem value="inherit" className="rounded-xl">{t('form.policyInherit')}</SelectItem>
                                            </SelectContent>
                                        </Select>
                                        <p className="text-xs text-muted-foreground">
                                            {inheritPolicy ? t('form.policyInheritDesc') : t('form.policyCustomDesc')}
                                        </p>
                                    </Field>
                                </div>

                                {inheritPolicy && (
                                    <div className="flex items-start gap-2 rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
                                        <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                                        <div className="space-y-0.5">
                                            <p>{t('form.inheritBanner')}</p>
                                            <p className="font-medium">{t('form.inheritChain')}</p>
                                        </div>
                                    </div>
                                )}

                                <div className={cn('grid grid-cols-1 gap-4 md:grid-cols-2', inheritPolicy && 'opacity-70')}>
                                    <RelayConfigNumberField
                                        id="group-retry-count"
                                        label={t('form.retryCount')}
                                        hint={t('form.retryCountHint')}
                                        value={relayConfig.member_max_attempts}
                                        min={1}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, member_max_attempts: value }))}
                                    />
                                    <RelayConfigNumberField
                                        id="group-retry-interval"
                                        label={t('form.retryInterval')}
                                        hint={t('form.retryIntervalHint')}
                                        value={relayConfig.member_retry_interval_seconds}
                                        min={1}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, member_retry_interval_seconds: value }))}
                                    />
                                    <RelayConfigNumberField
                                        id="group-non-stream-timeout"
                                        label={t('form.nonStreamTimeout')}
                                        hint={t('form.nonStreamTimeoutHint')}
                                        value={relayConfig.member_non_stream_response_timeout_seconds}
                                        min={1}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, member_non_stream_response_timeout_seconds: value }))}
                                    />
                                    <RelayConfigNumberField
                                        id="group-stream-timeout"
                                        label={t('form.streamTimeout')}
                                        hint={t('form.streamTimeoutHint')}
                                        value={relayConfig.member_stream_first_event_timeout_seconds}
                                        min={1}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, member_stream_first_event_timeout_seconds: value }))}
                                    />
                                    <RelayConfigNumberField
                                        id="group-cooldown"
                                        label={t('form.cooldown')}
                                        hint={t('form.cooldownHint')}
                                        value={relayConfig.member_cooldown_seconds}
                                        min={1}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, member_cooldown_seconds: value }))}
                                    />
                                    <RelayConfigNumberField
                                        id="group-affinity"
                                        label={t('form.affinity')}
                                        hint={t('form.affinityHint')}
                                        value={relayConfig.member_affinity_seconds}
                                        min={0}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, member_affinity_seconds: value }))}
                                    />
                                    <RelayConfigNumberField
                                        id="group-max-total-attempts"
                                        label={t('form.maxTotalAttempts')}
                                        hint={t('form.maxTotalAttemptsHint')}
                                        value={relayConfig.max_total_attempts}
                                        min={1}
                                        max={MAX_GROUP_TOTAL_ATTEMPTS}
                                        disabled={inheritPolicy}
                                        onChange={(value) => setRelayConfig((prev) => ({ ...prev, max_total_attempts: value }))}
                                    />
                                </div>
                            </div>
                        </TabsContent>
                    </Tabs>
                </FieldGroup>
            </div>

            <div className="pt-4 mt-auto shrink-0">
                <div className="flex gap-2">
                    {onCancel && (
                        <Button type="button" variant="secondary" className="flex-1 rounded-xl h-11" onClick={onCancel}>
                            {t('detail.actions.cancel')}
                        </Button>
                    )}
                    <Button
                        type="submit"
                        disabled={!isValid || isSubmitting}
                        className="flex-1 rounded-xl h-11"
                    >
                        {isSubmitting ? submittingText : submitText}
                    </Button>
                </div>
            </div>
        </form>
    );
}
