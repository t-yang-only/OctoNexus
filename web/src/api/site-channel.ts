import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { apiRequest } from './client';

// 站点平台取值与后端 model.SitePlatform 一致。
export type SitePlatform =
    | 'new-api'
    | 'anyrouter'
    | 'agentrouter'
    | 'one-api'
    | 'one-hub'
    | 'done-hub'
    | 'sub2api'
    | 'api';

export type SiteModelRouteType =
    | 'unknown'
    | 'openai_chat'
    | 'openai_response'
    | 'anthropic'
    | 'gemini'
    | 'volcengine'
    | 'openai_embedding';

export type SiteModelRouteSource =
    | 'sync_inferred'
    | 'manual_override'
    | 'runtime_learned'
    | 'default_assigned';

export type SiteGroupModelSyncStatus =
    | 'idle'
    | 'synced'
    | 'empty'
    | 'stale'
    | 'failed'
    | 'unresolved'
    | 'missing_key'
    | 'removed';

export type SiteTokenValueStatus = 'ready' | 'masked_pending';

export type SiteRouteSummary = {
    route_type: SiteModelRouteType;
    count: number;
};

export type SiteModelHistoryBucket = {
    time: number;
    success: number;
    failure: number;
};

export type SiteModelHistorySummary = {
    success_count: number;
    failure_count: number;
    last_request_at?: number | null;
    bucket_span?: number;
    buckets?: SiteModelHistoryBucket[];
};

export type SiteModelRouteMetadata = {
    kind?: string;
    version?: number;
    source?: string;
    route_supported: boolean;
    route_guessed?: boolean;
    route_type?: SiteModelRouteType;
    enable_groups?: string[];
    supported_endpoint_types?: string[];
    heuristic_endpoint_types?: string[];
    normalized_endpoint_types?: string[];
    unsupported_reason?: string;
};

export type SiteChannelModel = {
    model_name: string;
    source: string;
    route_type: SiteModelRouteType;
    route_source: SiteModelRouteSource;
    manual_override: boolean;
    disabled: boolean;
    projected_channel_id?: number | null;
    route_metadata?: SiteModelRouteMetadata | null;
    history?: SiteModelHistorySummary | null;
};

export type SiteProjectedChannelSettings = {
    channel_id: number;
    channel_name: string;
    route_type: SiteModelRouteType;
    auto_group: number;
    effective_auto_group: number;
    param_override: string;
    global_override: boolean;
};

export type SiteSourceKey = {
    id: number;
    enabled: boolean;
    token: string;
    token_masked: string;
    name: string;
    group_key: string;
    group_name: string;
    value_status: SiteTokenValueStatus;
    last_sync_at?: number | null;
};

export type SiteProjectedKey = {
    id: number;
    channel_id: number;
    channel_name: string;
    enabled: boolean;
    channel_key: string;
    channel_key_masked: string;
    remark: string;
    status_code: number;
    last_use_time_stamp: number;
    total_cost: number;
};

export type SiteChannelGroup = {
    group_key: string;
    group_name: string;
    projection_disabled: boolean;
    projection_suspended: boolean;
    projection_suspend_reason?: string;
    projection_suspended_at?: number | null;
    model_sync_status: SiteGroupModelSyncStatus;
    model_sync_message?: string;
    model_sync_authoritative: boolean;
    model_sync_model_count: number;
    last_model_sync_at?: number | null;
    last_model_sync_success_at?: number | null;
    model_sync_failure_count: number;
    key_count: number;
    enabled_key_count: number;
    masked_pending_key_count: number;
    has_keys: boolean;
    has_projected_channel: boolean;
    projected_channel_ids: number[];
    projected_channels?: SiteProjectedChannelSettings[];
    source_keys?: SiteSourceKey[];
    projected_keys?: SiteProjectedKey[];
    models: SiteChannelModel[];
};

export type SiteChannelAccount = {
    site_id: number;
    account_id: number;
    account_name: string;
    enabled: boolean;
    auto_sync: boolean;
    group_count: number;
    model_count: number;
    groups: SiteChannelGroup[];
    route_summaries: SiteRouteSummary[];
};

export type SiteChannelCard = {
    site_id: number;
    site_name: string;
    base_url: string;
    platform: SitePlatform;
    enabled: boolean;
    account_count: number;
    accounts: SiteChannelAccount[];
};

// ---- 请求体（与后端 model/site_channel.go 的 JSON 形状一致） ----

export type SiteModelRouteUpdateRequest = {
    group_key: string;
    model_name: string;
    route_type: SiteModelRouteType;
    route_raw_payload?: string;
};

export type SiteModelDisableUpdateRequest = {
    group_key: string;
    model_name: string;
    disabled: boolean;
};

export type SiteProjectedChannelSettingsUpdateRequest = {
    channel_id: number;
    auto_group: number;
    param_override: string;
};

export type SiteManualModelAddEntry = {
    model_name: string;
    route_type: SiteModelRouteType;
};

export type SiteManualModelAddRequest = {
    group_key: string;
    models: SiteManualModelAddEntry[];
};

export type SiteManualModelDeleteRequest = {
    group_key: string;
    model_name: string;
};

export type SiteChannelKeyCreateRequest = {
    group_key: string;
    name?: string;
};

export type SiteSourceKeyAddRequest = {
    enabled: boolean;
    token: string;
    name?: string;
};

export type SiteSourceKeyUpdateItem = {
    id: number;
    enabled?: boolean;
    token?: string;
    name?: string;
};

export type SiteSourceKeyUpdateRequest = {
    group_key: string;
    keys_to_add?: SiteSourceKeyAddRequest[];
    keys_to_update?: SiteSourceKeyUpdateItem[];
    keys_to_delete?: number[];
};

export type SiteGroupProjectionUpdateRequest = {
    group_key: string;
    projection_disabled: boolean;
};

export type SiteChannelModelDisabledInput = {
    siteId: number;
    accountId: number;
    payload: SiteModelDisableUpdateRequest[];
};

export type SiteChannelSourceKeysAnyInput = {
    siteId: number;
    accountId: number;
    payload: SiteSourceKeyUpdateRequest;
};

const siteChannelRootKey = ['site-channel'] as const;

export function siteChannelAccountKey(siteId: number, accountId: number) {
    return ['site-channel', siteId, 'account', accountId] as const;
}

function accountPath(siteId: number, accountId: number, suffix: string) {
    return `/api/v1/site-channel/${siteId}/account/${accountId}${suffix}`;
}

function invalidateRelatedQueries(queryClient: QueryClient, rootOnly = false) {
    queryClient.invalidateQueries({ queryKey: siteChannelRootKey });
    if (rootOnly) return;
    // 投影变更会影响渠道列表/统计、渠道授权（分组页）以及站点视图。
    queryClient.invalidateQueries({ queryKey: ['channels'] });
    queryClient.invalidateQueries({ queryKey: ['groups'] });
    queryClient.invalidateQueries({ queryKey: ['site'] });
    queryClient.invalidateQueries({ queryKey: ['models'] });
}

function writeAccountCache(
    queryClient: QueryClient,
    siteId: number,
    accountId: number,
    account: SiteChannelAccount | undefined,
) {
    if (account) {
        queryClient.setQueryData(siteChannelAccountKey(siteId, accountId), account);
    }
}

// useSiteChannelList 获取站点渠道投影卡片列表；includeHistory 控制是否附带模型历史统计。
export function useSiteChannelList(options: { includeHistory?: boolean } = {}) {
    const includeHistory = options.includeHistory ?? true;
    return useQuery({
        queryKey: ['site-channel', 'list', { includeHistory }],
        queryFn: () =>
            apiRequest<SiteChannelCard[]>(`/api/v1/site-channel/list?include_history=${includeHistory}`),
        refetchOnMount: 'always',
        refetchInterval: 30000,
    });
}

// useSiteChannel 获取单个站点卡片。
export function useSiteChannel(siteId: number | undefined) {
    return useQuery({
        queryKey: ['site-channel', siteId],
        queryFn: () => apiRequest<SiteChannelCard>(`/api/v1/site-channel/${siteId}`),
        enabled: siteId !== undefined && siteId > 0,
        refetchOnMount: 'always',
    });
}

// useSiteChannelAccount 获取单个站点账号的完整投影视图。
export function useSiteChannelAccount(siteId: number | undefined, accountId: number | undefined) {
    return useQuery({
        queryKey: [...siteChannelAccountKey(siteId ?? 0, accountId ?? 0)],
        queryFn: () => apiRequest<SiteChannelAccount>(accountPath(siteId!, accountId!, '')),
        enabled: siteId !== undefined && accountId !== undefined && siteId > 0 && accountId > 0,
        refetchOnMount: 'always',
    });
}

// useSiteChannelModelHistory 获取账号下按 (group_key, model_name) 索引的模型历史统计。
export function useSiteChannelModelHistory(siteId: number | undefined, accountId: number | undefined) {
    return useQuery({
        queryKey: [...siteChannelAccountKey(siteId ?? 0, accountId ?? 0), 'model-history'],
        queryFn: () =>
            apiRequest<Record<string, SiteModelHistorySummary>>(
                accountPath(siteId!, accountId!, '/model-history'),
            ),
        enabled: siteId !== undefined && accountId !== undefined && siteId > 0 && accountId > 0,
    });
}

// useUpdateSiteChannelModelRoutes 批量修改模型路由类型；请求体为数组。
export function useUpdateSiteChannelModelRoutes(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteModelRouteUpdateRequest[]) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/model-routes'), {
                method: 'PUT',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useResetSiteChannelModelRoutes 重置账号下全部模型路由为推断值。
export function useResetSiteChannelModelRoutes(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/model-routes/reset'), {
                method: 'POST',
                // 路由组启用了 RequireJSON，空对象用于携带 application/json 请求头。
                body: {},
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useUpdateSiteChannelModelDisabled 批量启停模型；请求体为数组，变量中携带站点与账号 ID。
export function useUpdateSiteChannelModelDisabled() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: ({ siteId, accountId, payload }: SiteChannelModelDisabledInput) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/model-disabled'), {
                method: 'PUT',
                body: payload,
            }),
        onSuccess: (account, variables) => {
            writeAccountCache(queryClient, variables.siteId, variables.accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useUpdateSiteSourceKeys 更新指定账号分组的源 Key（整体增量：add/update/delete）。
export function useUpdateSiteSourceKeys(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteSourceKeyUpdateRequest) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/source-keys'), {
                method: 'PUT',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useUpdateAnySiteSourceKeys 同上，站点与账号 ID 随变量传入。
export function useUpdateAnySiteSourceKeys() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: ({ siteId, accountId, payload }: SiteChannelSourceKeysAnyInput) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/source-keys'), {
                method: 'PUT',
                body: payload,
            }),
        onSuccess: (account, variables) => {
            writeAccountCache(queryClient, variables.siteId, variables.accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useUpdateSiteGroupProjection 启用/禁用分组投影。
export function useUpdateSiteGroupProjection(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteGroupProjectionUpdateRequest) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/group-projection'), {
                method: 'PUT',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useUpdateSiteProjectedChannelSettings 批量更新投影渠道的自动分组模式与参数覆盖；请求体为数组。
export function useUpdateSiteProjectedChannelSettings(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteProjectedChannelSettingsUpdateRequest[]) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/projected-channel-settings'), {
                method: 'PUT',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useAddSiteManualModels 向分组添加手动模型。
export function useAddSiteManualModels(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteManualModelAddRequest) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/manual-models'), {
                method: 'POST',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useDeleteSiteManualModel 删除分组下的手动模型。
export function useDeleteSiteManualModel(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteManualModelDeleteRequest) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/manual-models/delete'), {
                method: 'POST',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}

// useCreateSiteChannelKey 在上游站点快捷创建 Key 并同步账号。
export function useCreateSiteChannelKey(siteId: number, accountId: number) {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteChannelKeyCreateRequest) =>
            apiRequest<SiteChannelAccount>(accountPath(siteId, accountId, '/keys'), {
                method: 'POST',
                body: payload,
            }),
        onSuccess: (account) => {
            writeAccountCache(queryClient, siteId, accountId, account);
            invalidateRelatedQueries(queryClient);
        },
    });
}
