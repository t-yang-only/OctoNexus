import type { Group, GroupItem, GroupItemInput, GroupRelayConfig } from '@/api/group';

export interface SelectedMemberBase {
    id: string;
    kind: 'grant' | 'child_group';
    name: string;
    enabled: boolean;
    item_id?: number;
    max_context_tokens?: number;
    max_output_tokens?: number;
    capabilities?: string[];
}

// SelectedGrantMember 是直接引用渠道授权的组成员。
export interface SelectedGrantMember extends SelectedMemberBase {
    kind: 'grant';
    channel_grant_id: number;
    channel_id: number;
    channel_name: string;
    key_name: string;
    protocols: number;
}

// SelectedChildGroupMember 是引用另一个分组的子分组。
export interface SelectedChildGroupMember extends SelectedMemberBase {
    kind: 'child_group';
    child_group_id: number;
}

// SelectedMember 是分组编辑器与成员列表共用的成员形状，按 kind 区分授权与子分组。
export type SelectedMember = SelectedGrantMember | SelectedChildGroupMember;

export function normalizeKey(value: string) {
    return value.trim().toLowerCase();
}

// memberKey 生成成员在分组内的唯一键；授权与子分组的主键空间独立，故带前缀避免碰撞。
export function memberKey(member: { channel_grant_id?: number; child_group_id?: number }) {
    const childGroupId = member.child_group_id ?? 0;
    if (childGroupId > 0) return `child-${childGroupId}`;
    return `grant-${member.channel_grant_id ?? 0}`;
}

// memberToItemInput 把成员转成后端提交形状：授权只带 channel_grant_id，子分组只带 child_group_id。
export function memberToItemInput(member: SelectedMember): GroupItemInput {
    if (member.kind === 'child_group') {
        return { child_group_id: member.child_group_id };
    }
    return { channel_grant_id: member.channel_grant_id };
}

// groupItemToSelectedMember 把后端返回的组成员转成界面展示形状。
export function groupItemToSelectedMember(item: GroupItem): SelectedMember {
    const childGroupId = item.child_group_id ?? 0;
    if (childGroupId > 0) {
        const member: SelectedChildGroupMember = {
            id: `child-${childGroupId}`,
            kind: 'child_group',
            child_group_id: childGroupId,
            name: item.child_group_name || `#${childGroupId}`,
            enabled: item.available,
            item_id: item.id,
        };
        return { ...member, id: memberKey(member) };
    }

    const member: SelectedGrantMember = {
        id: `grant-${item.channel_grant_id}`,
        kind: 'grant',
        channel_grant_id: item.channel_grant_id,
        name: item.model_name,
        enabled: item.available,
        channel_id: item.channel_id,
        channel_name: item.channel_name,
        key_name: item.key_name,
        protocols: item.protocols,
        max_context_tokens: item.max_context_tokens,
        max_output_tokens: item.max_output_tokens,
        capabilities: item.capabilities,
        item_id: item.id,
    };
    return { ...member, id: memberKey(member) };
}

// relayConfigEquals 比较两份 Relay 配置的全部字段是否一致。
export function relayConfigEquals(a: GroupRelayConfig, b: GroupRelayConfig) {
    return (
        a.member_max_attempts === b.member_max_attempts &&
        a.member_retry_interval_seconds === b.member_retry_interval_seconds &&
        a.member_non_stream_response_timeout_seconds === b.member_non_stream_response_timeout_seconds &&
        a.member_stream_first_event_timeout_seconds === b.member_stream_first_event_timeout_seconds &&
        a.member_cooldown_seconds === b.member_cooldown_seconds &&
        a.member_affinity_seconds === b.member_affinity_seconds &&
        a.max_total_attempts === b.max_total_attempts
    );
}

// groupReferencesGroup 判断 startId 是否直接或间接把 targetId 作为子分组成员引用，
// 用于在选择子分组时提前排除会形成环路的候选。
export function groupReferencesGroup(groups: Group[], startId: number, targetId: number): boolean {
    if (startId === targetId) return true;
    const byId = new Map(groups.map((group) => [group.id, group]));
    const visited = new Set<number>();
    const stack = [startId];
    while (stack.length > 0) {
        const currentId = stack.pop()!;
        if (visited.has(currentId)) continue;
        visited.add(currentId);
        const current = byId.get(currentId);
        if (!current) continue;
        for (const item of current.items ?? []) {
            const childId = item.child_group_id ?? 0;
            if (childId <= 0) continue;
            if (childId === targetId) return true;
            stack.push(childId);
        }
    }
    return false;
}

// formatTokenCount 把 token 数格式化为紧凑形式，例如 128000 -> 128K、1000000 -> 1M。
export function formatTokenCount(value?: number): string | null {
    if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) return null;
    if (value >= 1_000_000) {
        const millions = Math.round((value / 1_000_000) * 10) / 10;
        return `${Number.isInteger(millions) ? millions.toFixed(0) : millions.toFixed(1)}M`;
    }
    if (value >= 1000) {
        return `${Math.round(value / 1000)}K`;
    }
    return String(value);
}

export function matchesGroupName(modelName: string, groupKey: string) {
    if (!groupKey) return false;
    return modelName.toLowerCase().includes(groupKey);
}

// matchesGroupRule 按 #105 的优先级判断模型是否命中分组规则：match_regex 非空时优先用正则，
// 否则退回按分组名称做模糊匹配；编译失败时不命中。
export function matchesGroupRule(modelName: string, groupKey: string, matchRegex?: string) {
    const pattern = (matchRegex ?? '').trim();
    if (pattern) {
        try {
            return new RegExp(pattern).test(modelName);
        } catch {
            return false;
        }
    }
    return matchesGroupName(modelName, groupKey);
}
