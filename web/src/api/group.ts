import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useEffect } from 'react';
import { apiRequest } from './client';
import { queryClient } from './client';
import { groupListQueryOptions } from './queries';

// GroupMode 表示分组的路由模式：手动、故障转移或负载均衡。
export type GroupMode = 'manual' | 'failover' | 'load_balance';

// GroupRoutePolicyMode 表示分组路由策略的来源：自定义使用分组自身配置，继承使用全局默认并叠加渠道覆盖。
export const GroupRoutePolicyMode = {
    Custom: 'custom',
    Inherit: 'inherit',
} as const;
export type GroupRoutePolicyMode = (typeof GroupRoutePolicyMode)[keyof typeof GroupRoutePolicyMode];

// AutoGroupType 与后端 model.AutoGroupType 一致：0 关闭, 1 模糊, 2 精确, 3 正则。
export const AutoGroupType = {
    None: 0,
    Fuzzy: 1,
    Exact: 2,
    Regex: 3,
} as const;
export type AutoGroupType = (typeof AutoGroupType)[keyof typeof AutoGroupType];

// GroupRelayConfig 保存分组 Relay 配置。
export interface GroupRelayConfig {
    member_max_attempts: number;
    member_retry_interval_seconds: number;
    member_non_stream_response_timeout_seconds: number;
    member_stream_first_event_timeout_seconds: number;
    member_cooldown_seconds: number;
    member_affinity_seconds: number;
    max_total_attempts: number;
}

// MAX_GROUP_TOTAL_ATTEMPTS 是单次请求总尝试次数上限，与后端 model.MaxGroupTotalAttempts 一致。
export const MAX_GROUP_TOTAL_ATTEMPTS = 1000;

// DEFAULT_GROUP_RELAY_CONFIG 与后端 model.DefaultGroupRelayConfig 保持一致。
export const DEFAULT_GROUP_RELAY_CONFIG: GroupRelayConfig = {
    member_max_attempts: 2,
    member_retry_interval_seconds: 3,
    member_non_stream_response_timeout_seconds: 120,
    member_stream_first_event_timeout_seconds: 30,
    member_cooldown_seconds: 60,
    member_affinity_seconds: 300,
    max_total_attempts: 8,
};

// GROUP_RELAY_CONFIG_FIELDS 描述各策略字段的取值范围，供分组编辑与全局路由策略设置共用。
export interface GroupRelayConfigField {
    key: keyof GroupRelayConfig;
    min: number;
    max?: number;
}

export const GROUP_RELAY_CONFIG_FIELDS: GroupRelayConfigField[] = [
    { key: 'member_max_attempts', min: 1 },
    { key: 'member_retry_interval_seconds', min: 1 },
    { key: 'member_non_stream_response_timeout_seconds', min: 1 },
    { key: 'member_stream_first_event_timeout_seconds', min: 1 },
    { key: 'member_cooldown_seconds', min: 1 },
    { key: 'member_affinity_seconds', min: 0 },
    { key: 'max_total_attempts', min: 1, max: MAX_GROUP_TOTAL_ATTEMPTS },
];

const relayConfigMinima: Record<keyof GroupRelayConfig, number> = {
    member_max_attempts: 1,
    member_retry_interval_seconds: 1,
    member_non_stream_response_timeout_seconds: 1,
    member_stream_first_event_timeout_seconds: 1,
    member_cooldown_seconds: 1,
    member_affinity_seconds: 0,
    max_total_attempts: 1,
};

// normalizeGroupRelayConfig 用默认值补齐缺失或越界字段，与后端 NormalizeGroupRelayConfig 相同口径。
export function normalizeGroupRelayConfig(config?: Partial<GroupRelayConfig>): GroupRelayConfig {
    const pick = (key: keyof GroupRelayConfig): number => {
        const value = config?.[key];
        if (typeof value !== 'number' || !Number.isFinite(value) || value < relayConfigMinima[key]) {
            return DEFAULT_GROUP_RELAY_CONFIG[key];
        }
        const integer = Math.trunc(value);
        return key === 'max_total_attempts' ? Math.min(integer, MAX_GROUP_TOTAL_ATTEMPTS) : integer;
    };
    return {
        member_max_attempts: pick('member_max_attempts'),
        member_retry_interval_seconds: pick('member_retry_interval_seconds'),
        member_non_stream_response_timeout_seconds: pick('member_non_stream_response_timeout_seconds'),
        member_stream_first_event_timeout_seconds: pick('member_stream_first_event_timeout_seconds'),
        member_cooldown_seconds: pick('member_cooldown_seconds'),
        member_affinity_seconds: pick('member_affinity_seconds'),
        max_total_attempts: pick('max_total_attempts'),
    };
}

// GroupItem 是分组内一条可路由的成员：直接引用渠道授权，或引用另一个分组作为子分组。
// 名称、所属渠道与可用性由后端补齐：授权是 (模型, 凭据) 的组合，界面只需展示与排序，无需再按主键回查。
export interface GroupItem {
    id: number;
    group_id: number;
    channel_grant_id: number; // 子分组成员固定为 0。
    child_group_id?: number; // 引用的子分组 ID；直接引用渠道授权时为空。
    child_group_name?: string; // 子分组名称；仅子分组引用时补齐。
    priority: number;
    channel_id: number;
    channel_name: string;
    model_name: string;
    key_name: string;
    protocols: number; // 该授权支持的 Protocol 位掩码。
    max_context_tokens?: number; // 授权引用模型的最大上下文窗口 token 数；未配置时省略。
    max_output_tokens?: number; // 授权引用模型的最大输出 token 数；未配置时省略。
    capabilities?: string[]; // 授权引用模型的能力标记集合；未配置时省略。
    available: boolean; // 为假表示该成员当前无法转发，但仍会列出以便移除。
}

// GroupRuntime 是分组的实时路由状态。
// current_item_id 两种模式共用：手动模式下即人工指定的成员，故障转移模式下由 Relay 的路由决定。
export interface GroupRuntime {
    group_id: number;
    current_item_id: number;
    probe_item_id: number;
    affinity_until: number;
    cooldowns: Record<number, number>;
}

// Group 是客户端模型名称对应的渠道分组。
export interface Group {
    id: number;
    name: string;
    match_regex?: string;
    mode: GroupMode;
    relay_config: GroupRelayConfig;
    route_policy_mode?: GroupRoutePolicyMode; // 路由策略来源，读取时后端保证为 custom 或 inherit。
    items: GroupItem[]; // 恒为数组，后端读取侧承诺不为 null。
    runtime: GroupRuntime; // 随分组一并返回；当前成员一律读 runtime.current_item_id。
}

// GroupItemInput 是提交的成员，按渠道授权主键或子分组主键二选一引用；提交顺序即优先级顺序。
export interface GroupItemInput {
    channel_grant_id?: number;
    child_group_id?: number;
}

// GroupCreateRequest 是创建分组的请求。
export interface GroupCreateRequest {
    name: string;
    match_regex?: string;
    mode: GroupMode;
    relay_config: GroupRelayConfig;
    route_policy_mode?: GroupRoutePolicyMode;
    items: GroupItemInput[];
}

// GroupUpdateRequest 是分组配置、成员与当前成员的变更；items 为整体替换，按授权主键匹配保留已有成员。
// 只提交发生变化的字段；当前成员是分组的普通字段，与其余变更共用本请求。
export interface GroupUpdateRequest {
    name?: string;
    match_regex?: string;
    mode?: GroupMode;
    relay_config?: GroupRelayConfig;
    route_policy_mode?: GroupRoutePolicyMode;
    items?: GroupItemInput[];
    active_item_id?: number; // 手动模式指定的当前成员，0 表示取消选择。
}

// writeGroupCache 把一份分组写回列表与详情两处缓存，已存在则替换，不存在则插入。
// 写操作的响应与事件流都经由此处收敛，两处读的是同一份数据，无需再重新拉取列表。
function writeGroupCache(group: Group) {
    queryClient.setQueryData(groupListQueryOptions.queryKey, (current: Group[] | undefined) => {
        if (!current) return current;
        const next = current.filter((item) => item.id !== group.id);
        next.push(group);
        // 与后端 op.GroupList 的定序保持一致：API Key 表单的模型选择器没有排序开关，依赖列表自带的名称顺序。
        next.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
        return next;
    });
    queryClient.setQueryData(['groups', 'detail', group.id], group);
}

// removeGroupCache 从列表与详情两处缓存移除一个分组。
function removeGroupCache(id: number) {
    queryClient.setQueryData(groupListQueryOptions.queryKey, (current: Group[] | undefined) =>
        current?.filter((item) => item.id !== id)
    );
    queryClient.removeQueries({ queryKey: ['groups', 'detail', id] });
}

// useGroupList 获取全部分组，并由明确需要实时状态的页面控制是否订阅事件流。
export function useGroupList(enabled = true, eventsEnabled = false) {
    const query = useQuery({ ...groupListQueryOptions, enabled });

    useGroupEventStream(enabled && eventsEnabled);

    return query;
}

// useGroup 获取单个分组，供只关心一个分组的页面使用；实时状态按需订阅。
export function useGroup(id: number | undefined, enabled = true, eventsEnabled = false) {
    const query = useQuery({
        queryKey: ['groups', 'detail', id],
        queryFn: () => apiRequest<Group>(`/api/v1/group/get/${id}`),
        enabled: enabled && id !== undefined,
    });

    useGroupEventStream(enabled && eventsEnabled);

    return query;
}

// groupEventSource 是全应用共享的一条分组事件连接，由订阅方引用计数维持。
// 列表页与日志详情可能同时订阅，各自建连会白占浏览器对同域的连接数。
let groupEventSource: EventSource | null = null;
let groupEventRefCount = 0; // 当前订阅该连接的组件数量，归零时关闭连接。

// useGroupEventStream 订阅分组的变更事件与运行状态增量，并写回列表与详情两处缓存。
function useGroupEventStream(enabled: boolean) {
    useEffect(() => {
        if (!enabled) return;

        groupEventRefCount++;
        if (!groupEventSource) {
            const source = new EventSource('./api/v1/group/events', { withCredentials: true });
            groupEventSource = source;
            source.addEventListener('changed', (event) => {
                writeGroupCache(JSON.parse((event as MessageEvent<string>).data) as Group);
            });
            source.addEventListener('deleted', (event) => {
                removeGroupCache(Number((event as MessageEvent<string>).data));
            });
            source.addEventListener('runtime', (event) => {
                const update = JSON.parse((event as MessageEvent<string>).data) as GroupRuntime;
                queryClient.setQueryData(groupListQueryOptions.queryKey, (current: Group[] | undefined) =>
                    current?.map((group) => group.id === update.group_id ? { ...group, runtime: update } : group)
                );
                queryClient.setQueryData(['groups', 'detail', update.group_id], (current: Group | undefined) =>
                    current && { ...current, runtime: update }
                );
            });
            // 后端不留事件历史，连接断开期间的变更无从补发，故每次连上都重新拉取一次对齐。
            // 拉取放在 onopen 而非 onerror: EventSource 自行重连，onerror 在每次失败时都会触发，
            // 写在那里会让断网期间反复全量重拉。
            source.onopen = () => {
                queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
                queryClient.invalidateQueries({ queryKey: ['groups', 'detail'] });
            };
        }

        return () => {
            groupEventRefCount--;
            if (groupEventRefCount > 0) return;
            groupEventSource?.close();
            groupEventSource = null;
        };
    }, [enabled]);
}

// useCreateGroup 创建分组。
export function useCreateGroup() {
    return useMutation({
        mutationFn: (data: GroupCreateRequest) =>
            apiRequest<Group>('/api/v1/group/create', { method: 'POST', body: data }),
        onSuccess: writeGroupCache,
    });
}

// useUpdateGroup 更新分组配置、成员或当前成员，响应即变更后的完整分组。
export function useUpdateGroup() {
    return useMutation({
        mutationFn: ({ id, ...data }: GroupUpdateRequest & { id: number }) =>
            apiRequest<Group>(`/api/v1/group/update/${id}`, { method: 'POST', body: data }),
        onSuccess: writeGroupCache,
    });
}

// useDeleteGroup 删除分组。
export function useDeleteGroup() {
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/group/delete/${id}`, { method: 'DELETE' }),
        onSuccess: (_, id) => removeGroupCache(id),
    });
}

// ---- 自动分组配置 ----

export interface GroupAutoGroupSource {
    channel_id: number;
    channel_name: string;
    enabled: boolean;
    managed: boolean;
    auto_group: AutoGroupType;
    effective_auto_group: AutoGroupType;
    global_override: boolean;
    model_count: number;
    models: string[];
    site_id?: number | null;
    site_name?: string;
    site_account_id?: number | null;
    site_account_name?: string;
    site_group_key?: string;
    site_group_name?: string;
    endpoint_type?: string;
}

export interface GroupAutoGroupConfig {
    projected_global_auto_group: AutoGroupType;
    sources: GroupAutoGroupSource[];
}

export interface GroupAutoGroupSourceUpdateRequest {
    channel_id: number;
    auto_group?: AutoGroupType;
}

export interface GroupAutoGroupConfigUpdateRequest {
    projected_global_auto_group?: AutoGroupType;
    items?: GroupAutoGroupSourceUpdateRequest[];
    run_now?: boolean;
}

export interface GroupAutoGroupRunRequest {
    channel_ids?: number[];
}

export const groupAutoGroupConfigQueryKey = ['groups', 'auto-group', 'config'] as const;

function invalidateAutoGroupRelated(queryClient: QueryClient) {
    queryClient.invalidateQueries({ queryKey: ['groups'] });
    queryClient.invalidateQueries({ queryKey: ['channels'] });
    queryClient.invalidateQueries({ queryKey: ['site-channel'] });
    queryClient.invalidateQueries({ queryKey: ['site'] });
}

// useGroupAutoGroupConfig 获取全局投影自动分组模式与各渠道自动分组配置。
export function useGroupAutoGroupConfig(enabled = true) {
    return useQuery({
        queryKey: groupAutoGroupConfigQueryKey,
        queryFn: () => apiRequest<GroupAutoGroupConfig>('/api/v1/group/auto-group/config'),
        enabled,
        refetchOnMount: 'always',
    });
}

// useUpdateGroupAutoGroupConfig 更新全局/单渠道自动分组配置，可选立即执行一次分组。
export function useUpdateGroupAutoGroupConfig() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: GroupAutoGroupConfigUpdateRequest) =>
            apiRequest<GroupAutoGroupConfig>('/api/v1/group/auto-group/config', {
                method: 'PUT',
                body: data,
            }),
        onSuccess: (config) => {
            queryClient.setQueryData(groupAutoGroupConfigQueryKey, config);
            invalidateAutoGroupRelated(queryClient);
        },
    });
}

// useRunGroupAutoGroup 立即按当前配置执行自动分组；channel_ids 为空表示全部渠道。
export function useRunGroupAutoGroup() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: GroupAutoGroupRunRequest = {}) =>
            apiRequest<null>('/api/v1/group/auto-group/run', {
                method: 'POST',
                body: data,
            }),
        onSuccess: () => {
            invalidateAutoGroupRelated(queryClient);
        },
    });
}
