export function normalizeKey(value: string) {
    return value.trim().toLowerCase();
}

export function memberKey(member: { channel_grant_id: number }) {
    return String(member.channel_grant_id);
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
