import { memo, useState, useMemo, useCallback, useEffect, useRef } from 'react';
import { Trash2, X, Pencil, ArrowRightLeft, Hand, Scale, ShieldCheck, type LucideIcon } from 'lucide-react';
import { motion, AnimatePresence } from 'motion/react';
import {
    GroupRoutePolicyMode,
    normalizeGroupRelayConfig,
    type Group,
    type GroupMode,
    type GroupUpdateRequest,
    useDeleteGroup,
    useUpdateGroup,
} from '@/api/group';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { CopyIconButton } from '@/components/common/CopyButton';
import { IconButton } from '@/components/common/IconButton';
import { Badge } from '@/components/ui/badge';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import type { SelectedMember } from './ItemList';
import { MemberList } from './ItemList';
import { GroupEditor, type GroupEditorValues } from './Editor';
import {
    groupItemToSelectedMember,
    memberKey,
    memberToItemInput,
    relayConfigEquals,
} from './utils';
import {
    MorphingDialog,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogDescription,
    MorphingDialogTrigger,
    useMorphingDialog,
} from '@/components/ui/morphing-dialog';

const MODE_META: Record<GroupMode, { icon: LucideIcon; className: string }> = {
    manual: { icon: Hand, className: 'border-border bg-muted/40 text-muted-foreground' },
    failover: { icon: ArrowRightLeft, className: 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400' },
    load_balance: { icon: Scale, className: 'border-sky-500/30 bg-sky-500/10 text-sky-600 dark:text-sky-400' },
};

interface EditDialogContentProps {
    group: Group;
    displayMembers: SelectedMember[];
    isSubmitting: boolean;
    onSubmit: (values: GroupEditorValues, onDone?: () => void) => void;
}

function EditDialogContent({ group, displayMembers, isSubmitting, onSubmit }: EditDialogContentProps) {
    const { setIsOpen } = useMorphingDialog();
    const t = useTranslations('group');
    return (
        <MorphingDialogDescription className="flex-1 min-h-0 overflow-hidden">
            <GroupEditor
                key={`edit-group-${group.id}`}
                currentGroupId={group.id}
                initial={{
                    name: group.name,
                    match_regex: group.match_regex ?? '',
                    mode: group.mode,
                    route_policy_mode: group.route_policy_mode ?? GroupRoutePolicyMode.Custom,
                    relay_config: group.relay_config,
                    members: displayMembers,
                }}
                submitText={t('detail.actions.save')}
                submittingText={t('create.submitting')}
                isSubmitting={isSubmitting}
                onCancel={() => setIsOpen(false)}
                onSubmit={(v) => onSubmit(v, () => setIsOpen(false))}
            />
        </MorphingDialogDescription>
    );
}

export const GroupCard = memo(function GroupCard({ group, now }: { group: Group; now: number }) {
    const t = useTranslations('group');
    const updateGroup = useUpdateGroup();
    const activateItem = useUpdateGroup(); // 与配置提交分开持有: 共用一个实例会让点选成员点亮编辑弹窗的提交态。
    const deleteGroup = useDeleteGroup();

    const [confirmDelete, setConfirmDelete] = useState(false);
    const [members, setMembers] = useState<SelectedMember[]>([]);
    const isDragging = useRef(false);

    // 成员的名称, 所属渠道与可用性由后端随分组给出, 此处只做展示形状的转换。
    // 不可用的成员同样列出: 否则用户看不到它的存在也就无法移除。
    const displayMembers = useMemo((): SelectedMember[] =>
        (group.items || []).map(groupItemToSelectedMember),
        [group.items]
    );

    useEffect(() => {
        if (!isDragging.current) setMembers([...displayMembers]);
    }, [displayMembers]);

    const onSuccess = useCallback(() => toast.success(t('toast.updated')), [t]);
    const onError = useCallback((error: Error) => toast.error(t('toast.updateFailed'), { description: error.message }), [t]);

    const handleDragStart = useCallback(() => { isDragging.current = true; }, []);
    const handleDragFinish = useCallback(() => { isDragging.current = false; }, []);

    // 成员为整体替换, 拖拽与移除都直接提交当前排列, 优先级由提交顺序决定。
    const submitMembers = useCallback((next: SelectedMember[]) => {
        updateGroup.mutate(
            { id: group.id, items: next.map(memberToItemInput) },
            { onSuccess, onError },
        );
    }, [group.id, updateGroup, onSuccess, onError]);

    const handleRemoveMember = useCallback((id: string) => {
        submitMembers(members.filter((m) => m.id !== id));
    }, [members, submitMembers]);

    // 点击当前成员即取消选择, 提交 0。
    const handleActivate = useCallback((itemId: number) => {
        if (group.mode !== 'manual' || activateItem.isPending) return;
        activateItem.mutate(
            { id: group.id, active_item_id: itemId === group.runtime.current_item_id ? 0 : itemId },
            { onSuccess, onError },
        );
    }, [activateItem, group.id, group.mode, group.runtime.current_item_id, onError, onSuccess]);

    const handleSubmitEdit = useCallback((values: GroupEditorValues, onDone?: () => void) => {
        const payload: GroupUpdateRequest & { id: number } = { id: group.id };

        if (values.name !== group.name) payload.name = values.name;
        if (values.match_regex !== (group.match_regex ?? '')) payload.match_regex = values.match_regex;
        if (values.mode !== group.mode) payload.mode = values.mode;
        const currentPolicyMode = group.route_policy_mode ?? GroupRoutePolicyMode.Custom;
        if (values.route_policy_mode !== currentPolicyMode) payload.route_policy_mode = values.route_policy_mode;
        if (!relayConfigEquals(values.relay_config, normalizeGroupRelayConfig(group.relay_config))) {
            payload.relay_config = values.relay_config;
        }
        // 成员集合、引用或顺序有任一处不同就整体提交; 后端按授权或子分组引用匹配, 已有成员保留其主键与统计。
        const nextKeys = values.members.map(memberKey);
        const currentKeys = displayMembers.map(memberKey);
        if (nextKeys.length !== currentKeys.length || nextKeys.some((key, i) => key !== currentKeys[i])) {
            payload.items = values.members.map(memberToItemInput);
        }

        if (Object.keys(payload).length === 1) {
            onDone?.();
            return;
        }

        updateGroup.mutate(payload, {
            onSuccess: () => {
                onSuccess();
                onDone?.();
            },
            onError,
        });
    }, [displayMembers, group.id, group.match_regex, group.mode, group.name, group.relay_config, group.route_policy_mode, onSuccess, onError, updateGroup]);

    const modeMeta = MODE_META[group.mode] ?? MODE_META.manual;
    const ModeIcon = modeMeta.icon;
    const modeLabel = group.mode === 'load_balance'
        ? t('form.loadBalance')
        : group.mode === 'failover'
            ? t('form.failover')
            : t('form.manual');
    const policyMode = group.route_policy_mode ?? GroupRoutePolicyMode.Custom;

    return (
        <article className="glass-card-interactive flex flex-col rounded-3xl border border-border bg-card p-4 text-card-foreground">
            <header className="flex items-start justify-between mb-3 relative overflow-visible rounded-xl -mx-1 px-1 -my-1 py-1">
                <div className="relative flex-1 mr-2 min-w-0 group/title">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <h3 className="min-w-0 truncate text-lg font-bold">{group.name}</h3>
                            </TooltipTrigger>
                            <TooltipContent key={group.name} side="top" sideOffset={10} align="center">
                                {group.name}
                            </TooltipContent>
                        </Tooltip>
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <Badge
                                    variant="outline"
                                    className={cn('h-5 px-1.5 py-0 text-[10px] font-medium', modeMeta.className)}
                                >
                                    <ModeIcon aria-hidden="true" />
                                    {modeLabel}
                                </Badge>
                            </TooltipTrigger>
                            <TooltipContent side="top" sideOffset={10} align="center">
                                {t(`form.modeDesc.${group.mode}`)}
                            </TooltipContent>
                        </Tooltip>
                        {policyMode === GroupRoutePolicyMode.Inherit && (
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <Badge
                                        variant="outline"
                                        className="h-5 border-violet-500/30 bg-violet-500/10 px-1.5 py-0 text-[10px] font-medium text-violet-600 dark:text-violet-400"
                                    >
                                        <ShieldCheck aria-hidden="true" />
                                        {t('form.policyInherit')}
                                    </Badge>
                                </TooltipTrigger>
                                <TooltipContent side="top" sideOffset={10} align="center">
                                    {t('card.inheritPolicyHint')}
                                </TooltipContent>
                            </Tooltip>
                        )}
                    </div>
                    {group.match_regex ? (
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <span className="block truncate font-mono text-[10px] text-muted-foreground">
                                    {group.match_regex}
                                </span>
                            </TooltipTrigger>
                            <TooltipContent side="top" sideOffset={10} align="start">
                                {t('card.matchRegex')}: {group.match_regex}
                            </TooltipContent>
                        </Tooltip>
                    ) : null}
                </div>

                <div className="flex items-center gap-1 shrink-0">
                    <MorphingDialog>
                        {/* trigger 自身渲染 motion.div 承担弹窗形变, 故由它出元素, IconButton 只补样式。 */}
                        <IconButton asChild className="size-7">
                            <MorphingDialogTrigger>
                                <Pencil className="size-4" />
                            </MorphingDialogTrigger>
                        </IconButton>

                        <MorphingDialogContainer>
                            <MorphingDialogContent
                                dismissOnClickOutside={false}
                                className="relative flex h-[calc(100vh-2rem)] w-screen max-w-full flex-col overflow-hidden rounded-3xl border border-border/80 bg-card px-6 py-4 text-card-foreground shadow-2xl md:max-w-4xl"
                            >
                                <EditDialogContent
                                    group={group}
                                    displayMembers={displayMembers}
                                    isSubmitting={updateGroup.isPending}
                                    onSubmit={handleSubmitEdit}
                                />
                            </MorphingDialogContent>
                        </MorphingDialogContainer>
                    </MorphingDialog>

                    {/* CopyIconButton 自带按钮元素与复制成功的图标切换, 故以 asChild 交给它渲染。 */}
                    <IconButton asChild className="size-7">
                        <CopyIconButton
                            text={group.name}
                            copyIconClassName="size-4"
                            checkIconClassName="size-4 text-primary"
                        />
                    </IconButton>
                    {/* asChild 保留 motion.button: 它与确认态共享 layoutId, 换成普通按钮会丢掉形变动画。 */}
                    {!confirmDelete && (
                        <IconButton asChild className="size-7 hover:text-destructive">
                            <motion.button layoutId={`delete-btn-group-${group.id}`} type="button" onClick={() => setConfirmDelete(true)}>
                                <Trash2 className="size-4" />
                            </motion.button>
                        </IconButton>
                    )}
                </div>

                <AnimatePresence>
                    {confirmDelete && (
                        <motion.div layoutId={`delete-btn-group-${group.id}`} className="absolute inset-0 flex items-center justify-center gap-2 bg-destructive p-2 rounded-xl" transition={{ type: 'spring', stiffness: 400, damping: 30 }}>
                            <button type="button" onClick={() => setConfirmDelete(false)} className="flex h-7 w-7 items-center justify-center rounded-lg bg-destructive-foreground/20 text-destructive-foreground transition-all hover:bg-destructive-foreground/30 active:scale-95">
                                <X className="size-4" />
                            </button>
                            <button type="button" onClick={() => deleteGroup.mutate(group.id, { onSuccess: () => toast.success(t('toast.deleted')) })} disabled={deleteGroup.isPending} className="flex-1 h-7 flex items-center justify-center gap-2 rounded-lg bg-destructive-foreground text-destructive text-sm font-semibold transition-all hover:bg-destructive-foreground/90 active:scale-[0.98] disabled:opacity-50 disabled:cursor-not-allowed">
                                <Trash2 className="size-3.5" />
                                {t('detail.actions.confirmDelete')}
                            </button>
                        </motion.div>
                    )}
                </AnimatePresence>
            </header>

            <section className="relative h-101 overflow-hidden rounded-2xl border border-border/60 bg-background/45 dark:bg-black/20">
                <MemberList
                    members={members}
                    onReorder={setMembers}
                    onRemove={handleRemoveMember}
                    onActivate={group.mode === 'manual' ? handleActivate : undefined}
                    activeItemId={group.runtime.current_item_id}
                    group={group}
                    now={now}
                    onDragStart={handleDragStart}
                    onDrop={submitMembers}
                    onDragFinish={handleDragFinish}
                    autoScrollOnAdd={false}
                    layoutScope={`card-${group.id}`}
                />
            </section>
        </article >
    );
});
