import type { ChannelRoutePolicy } from '@/api/channel';

// ROUTE_POLICY_FIELDS 是渠道级路由策略覆盖的全部可编辑字段，与后端 RoutePolicy JSON 字段一致。
export const ROUTE_POLICY_FIELDS = [
    'member_max_attempts',
    'member_retry_interval_seconds',
    'member_non_stream_response_timeout_seconds',
    'member_stream_first_event_timeout_seconds',
    'member_cooldown_seconds',
    'member_affinity_seconds',
    'max_total_attempts',
] as const;

export type RoutePolicyField = (typeof ROUTE_POLICY_FIELDS)[number];
export type RoutePolicyFormState = Record<RoutePolicyField, string>;

export const emptyRoutePolicyForm: RoutePolicyFormState = {
    member_max_attempts: '',
    member_retry_interval_seconds: '',
    member_non_stream_response_timeout_seconds: '',
    member_stream_first_event_timeout_seconds: '',
    member_cooldown_seconds: '',
    member_affinity_seconds: '',
    max_total_attempts: '',
};

// routePolicyFromChannel 把读取到的可选字段转成表单字符串，空值表示继承全局默认。
export function routePolicyFromChannel(policy?: ChannelRoutePolicy | null): RoutePolicyFormState {
    const result = { ...emptyRoutePolicyForm };
    if (!policy) return result;
    for (const field of ROUTE_POLICY_FIELDS) {
        const value = policy[field];
        result[field] = value === undefined || value === null ? '' : String(value);
    }
    return result;
}

// validateRoutePolicyForm 按后端范围校验表单；空值合法（表示不覆盖）。
export function validateRoutePolicyForm(form: RoutePolicyFormState): string | null {
    for (const field of ROUTE_POLICY_FIELDS) {
        const raw = form[field].trim();
        if (raw === '') continue;
        if (!/^\d+$/.test(raw)) return field;
        const value = Number(raw);
        if (field === 'member_affinity_seconds') {
            if (value < 0) return field;
        } else if (field === 'max_total_attempts') {
            if (value < 1 || value > 1000) return field;
        } else if (value < 1) {
            return field;
        }
    }
    return null;
}

// routePolicyToPayload 仅提交已填写的字段；返回 undefined 表示不覆盖全局默认。
export function routePolicyToPayload(form: RoutePolicyFormState): ChannelRoutePolicy | undefined {
    const payload: ChannelRoutePolicy = {};
    let hasValue = false;
    for (const field of ROUTE_POLICY_FIELDS) {
        const raw = form[field].trim();
        if (raw === '') continue;
        payload[field] = Number(raw);
        hasValue = true;
    }
    return hasValue ? payload : undefined;
}
