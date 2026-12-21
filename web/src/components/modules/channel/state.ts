import type { ChannelDetail, ChannelModelMeta } from '@/api/channel';
import {
    formatScheduleClock,
    normalizeScheduleDays,
    parseScheduleClock,
} from './schedule';
import {
    emptyRoutePolicyForm,
    routePolicyFromChannel,
    routePolicyToPayload,
    type RoutePolicyFormState,
} from './route-policy';

// ChannelFormState 是渠道表单的全部可编辑内容。
// 全按名称组织而不存主键: 后端凭据与模型都按名称匹配增删改, 而新建渠道和新加模型时主键尚不存在。
export type ChannelFormState = {
    name: string;
    dialect: ChannelDetail['dialect'];
    base_url: string;
    enabled: boolean;
    proxy: boolean;
    openai_chat_completion_path: string;
    openai_response_path: string;
    anthropic_message_path: string;
    openai_image_generation_path: string;
    openai_image_edit_path: string;
    openai_image_variation_path: string;
    auto_group: number;
    keys: {
        name: string;
        key: string;
        enabled: boolean;
        max_concurrency: number;
        proxy_mode: string;
        proxy_url: string;
        proxy_target: string;
        proxy_fallback: string;
    }[];
    models: string[];
    grants: Map<string, number>; // 键为 grantKey(模型名, 凭据名), 值为 Protocol 位掩码。
    custom_header: ChannelDetail['custom_header'];
    channel_proxy: string;
    proxy_mode: string;
    proxy_target: string;
    proxy_fallback: string;
    param_override: string;
    match_regex: string;
    schedule_enabled: boolean;
    schedule_start: string;
    schedule_end: string;
    schedule_days: number[];
    schedule_timezone: string;
    model_meta: Record<string, ChannelModelMeta>;
    // 记录读取时原本是否带元数据：即便用户清空全部条目，提交时也要显式发送空对象以覆盖旧值。
    model_meta_loaded: boolean;
    route_policy: RoutePolicyFormState;
};

// grantKey 生成授权在状态里的键; 分隔符取 \0, 模型名与凭据名都不会含它。
export function grantKey(modelName: string, keyName: string) {
    return `${modelName}\0${keyName}`;
}

export const emptyFormState: ChannelFormState = {
    name: '',
    dialect: 'generic',
    base_url: '',
    enabled: true,
    proxy: false,
    openai_chat_completion_path: '/v1/chat/completions',
    openai_response_path: '/v1/responses',
    anthropic_message_path: '/v1/messages',
    openai_image_generation_path: '/v1/images/generations',
    openai_image_edit_path: '/v1/images/edits',
    openai_image_variation_path: '/v1/images/variations',
    auto_group: 0,
    keys: [],
    models: [],
    grants: new Map(),
    custom_header: [],
    channel_proxy: '',
    proxy_mode: 'direct',
    proxy_target: '',
    proxy_fallback: 'fail',
    param_override: '',
    match_regex: '',
    schedule_enabled: false,
    schedule_start: '',
    schedule_end: '',
    schedule_days: [],
    schedule_timezone: '',
    model_meta: {},
    model_meta_loaded: false,
    route_policy: { ...emptyRoutePolicyForm },
};

// fromChannel 把渠道完整配置还原为表单状态; 授权读写都按名称, 直接建索引即可。
// 时间字段规范化为 `<input type="time">` 接受的 HH:MM；无法解析时保留原值，由表单校验提示修正。
function toClockInput(value: string | undefined): string {
    const minutes = parseScheduleClock(value ?? '');
    return minutes === null ? (value ?? '') : formatScheduleClock(minutes);
}

export function fromChannel(channel: ChannelDetail): ChannelFormState {
    // 兼容历史旧渠道：proxy_mode 为空时按旧 proxy / channel_proxy 字段回显，绝不丢原值。
    let resolvedProxyMode = (channel.proxy_mode ?? '').trim();
    if (!resolvedProxyMode) {
        if (!channel.proxy) {
            resolvedProxyMode = 'direct';
        } else if ((channel.channel_proxy ?? '').trim()) {
            resolvedProxyMode = 'manual';
        } else {
            resolvedProxyMode = 'system';
        }
    }
    return {
        name: channel.name,
        dialect: channel.dialect,
        base_url: channel.base_url,
        enabled: channel.enabled,
        proxy: channel.proxy,
        openai_chat_completion_path: channel.openai_chat_completion_path,
        openai_response_path: channel.openai_response_path,
        anthropic_message_path: channel.anthropic_message_path,
        openai_image_generation_path: channel.openai_image_generation_path || '/v1/images/generations',
        openai_image_edit_path: channel.openai_image_edit_path || '/v1/images/edits',
        openai_image_variation_path: channel.openai_image_variation_path || '/v1/images/variations',
        auto_group: channel.auto_group ?? 0,
        keys: channel.keys.map(({ name, key, enabled, max_concurrency, proxy_mode, proxy_url, proxy_target, proxy_fallback }) => ({
            name,
            key,
            enabled,
            max_concurrency: max_concurrency ?? 0,
            proxy_mode: (proxy_mode ?? '').trim() || 'inherit',
            proxy_url: proxy_url ?? '',
            proxy_target: proxy_target ?? '',
            proxy_fallback: (proxy_fallback ?? '').trim() || 'inherit',
        })),
        models: [...channel.models],
        grants: new Map(channel.grants.map((g) => [grantKey(g.model_name, g.key_name), g.protocols])),
        custom_header: channel.custom_header,
        channel_proxy: channel.channel_proxy,
        proxy_mode: resolvedProxyMode,
        proxy_target: channel.proxy_target ?? '',
        proxy_fallback: (channel.proxy_fallback ?? '').trim() || 'fail',
        param_override: channel.param_override,
        match_regex: channel.match_regex,
        schedule_enabled: channel.schedule_enabled ?? false,
        schedule_start: toClockInput(channel.schedule_start),
        schedule_end: toClockInput(channel.schedule_end),
        schedule_days: normalizeScheduleDays(channel.schedule_days ?? []),
        schedule_timezone: channel.schedule_timezone ?? '',
        model_meta: cloneModelMeta(channel.model_meta),
        model_meta_loaded: Object.keys(channel.model_meta ?? {}).length > 0,
        route_policy: routePolicyFromChannel(channel.route_policy),
    };
}

// cloneModelMeta 深拷贝模型的元数据表，避免表单编辑直接改动查询缓存中的对象。
export function cloneModelMeta(meta?: Record<string, ChannelModelMeta>): Record<string, ChannelModelMeta> {
    if (!meta) return {};
    return Object.fromEntries(
        Object.entries(meta).map(([name, entry]) => [name, {
            max_context_tokens: entry.max_context_tokens ?? 0,
            max_output_tokens: entry.max_output_tokens ?? 0,
            capabilities: [...(entry.capabilities ?? [])],
        }]),
    );
}

// normalizeCapabilities 与后端一致：去空白、转小写、丢弃空项并保序去重。
export function normalizeCapabilities(capabilities: string[]): string[] {
    const seen = new Set<string>();
    const normalized: string[] = [];
    for (const raw of capabilities) {
        const capability = raw.trim().toLowerCase();
        if (!capability || seen.has(capability)) continue;
        seen.add(capability);
        normalized.push(capability);
    }
    return normalized;
}

// toChannelConfig 生成渠道自身的配置字段, 提交与探测共用。
// 探测只用得上其中的地址, 路径, 代理与过滤表达式, 但必须与保存后生效的完全一致, 故由同一处给出。
export function toChannelConfig(state: ChannelFormState) {
    return {
        name: state.name.trim(),
        dialect: state.dialect,
        enabled: state.enabled,
        base_url: state.base_url.trim(),
        openai_chat_completion_path: state.openai_chat_completion_path.trim(),
        openai_response_path: state.openai_response_path.trim(),
        anthropic_message_path: state.anthropic_message_path.trim(),
        openai_image_generation_path: state.openai_image_generation_path.trim(),
        openai_image_edit_path: state.openai_image_edit_path.trim(),
        openai_image_variation_path: state.openai_image_variation_path.trim(),
        auto_group: state.auto_group,
        proxy: state.proxy_mode !== 'direct',
        custom_header: state.custom_header.filter((h) => h.header_key.trim() && h.header_value !== ''),
        channel_proxy: state.channel_proxy.trim(),
        proxy_mode: state.proxy_mode || 'direct',
        proxy_target: state.proxy_target.trim(),
        proxy_fallback: state.proxy_fallback || 'fail',
        param_override: state.param_override.trim(),
        match_regex: state.match_regex.trim(),
        schedule_enabled: state.schedule_enabled,
        schedule_start: state.schedule_start.trim(),
        schedule_end: state.schedule_end.trim(),
        schedule_days: normalizeScheduleDays(state.schedule_days),
        schedule_timezone: state.schedule_timezone.trim(),
        route_policy: routePolicyToPayload(state.route_policy) ?? {},
    };
}

// toChannelDetail 把表单状态还原为提交用的完整配置; 创建时 id 取 0, 由后端分配。
// 读写同构, 提交即全量: 无需与原渠道逐字段比对, 表单本就一次给出完整配置。
// 协议位为空的条目不是授权, 在此丢弃。
export function toChannelDetail(state: ChannelFormState, id: number): ChannelDetail {
    const detail: ChannelDetail = {
        ...toChannelConfig(state),
        id,
        keys: state.keys.map(({ name, key, enabled, max_concurrency, proxy_mode, proxy_url, proxy_target, proxy_fallback }) => ({
            name: name.trim(),
            key: key.trim(),
            enabled,
            max_concurrency: Math.max(0, Math.trunc(Number(max_concurrency) || 0)),
            proxy_mode: proxy_mode || 'inherit',
            proxy_url: proxy_url.trim(),
            proxy_target: proxy_target.trim(),
            proxy_fallback: proxy_fallback || 'inherit',
        })),
        models: [...state.models],
        grants: [...state.grants]
            .filter(([, protocols]) => protocols !== 0)
            .map(([mapKey, protocols]) => {
                const [model_name, key_name] = mapKey.split('\0');
                return { model_name, key_name, protocols };
            }),
    };

    // 元数据只保留仍存在于模型集合里的条目；零值条目会清空该模型的元数据。
    // 从未带过元数据且用户也未填写时不发送该字段，避免旧客户端语义下误清空；
    // 读取时原本有元数据则始终发送对象（即使已清空全部条目），以允许用户主动清除。
    const modelSet = new Set(state.models);
    const modelMeta: Record<string, ChannelModelMeta> = {};
    for (const [modelName, entry] of Object.entries(state.model_meta)) {
        if (!modelSet.has(modelName)) continue;
        modelMeta[modelName] = {
            max_context_tokens: Math.max(0, Math.trunc(entry.max_context_tokens || 0)),
            max_output_tokens: Math.max(0, Math.trunc(entry.max_output_tokens || 0)),
            capabilities: normalizeCapabilities(entry.capabilities),
        };
    }
    if (Object.keys(modelMeta).length > 0 || state.model_meta_loaded) {
        detail.model_meta = modelMeta;
    }

    return detail;
}
