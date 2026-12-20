import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { ApiError, apiRequest, apiUnauthorizedEvent } from './client';
import { useAuthStore } from './user';

export enum SitePlatform {
    NewAPI = 'new-api',
    AnyRouter = 'anyrouter',
    AgentRouter = 'agentrouter',
    OneAPI = 'one-api',
    OneHub = 'one-hub',
    DoneHub = 'done-hub',
    Sub2API = 'sub2api',
    API = 'api',
}

export enum SiteCredentialType {
    UsernamePassword = 'username_password',
    AccessToken = 'access_token',
    APIKey = 'api_key',
}

export type SiteExecutionStatus = 'idle' | 'success' | 'partial' | 'failed' | 'skipped';

export type SiteGroupModelSyncStatus =
    | 'idle'
    | 'synced'
    | 'empty'
    | 'stale'
    | 'failed'
    | 'unresolved'
    | 'missing_key'
    | 'removed';

export type SiteModelRouteType =
    | 'openai_chat'
    | 'openai_response'
    | 'anthropic'
    | 'gemini'
    | 'volcengine'
    | 'openai_embedding'
    | 'unknown';

export type CustomHeader = {
    header_key: string;
    header_value: string;
};

export type SiteRouteBaseURL = {
    route_type: string;
    base_url: string;
};

export type SiteToken = {
    id: number;
    site_account_id: number;
    name: string;
    token: string;
    value_status?: string;
    group_key: string;
    group_name: string;
    enabled: boolean;
    source: string;
    is_default: boolean;
    last_sync_at?: string | null;
};

export type SiteUserGroup = {
    id: number;
    site_account_id: number;
    group_key: string;
    name: string;
    raw_payload?: string | null;
    projection_disabled?: boolean;
    projection_suspended?: boolean;
    projection_suspend_reason?: string;
    projection_suspended_at?: string | null;
    model_sync_status?: SiteGroupModelSyncStatus;
    model_sync_message?: string;
    model_sync_authoritative?: boolean;
    model_sync_model_count?: number;
    last_model_sync_at?: string | null;
    last_model_sync_success_at?: string | null;
    model_sync_failure_count?: number;
};

export type SiteModel = {
    id: number;
    site_account_id: number;
    group_key: string;
    model_name: string;
    source: string;
    route_type?: SiteModelRouteType;
    route_source?: string;
    manual_override?: boolean;
    disabled?: boolean;
};

export type SiteChannelBinding = {
    id: number;
    site_id: number;
    site_account_id: number;
    site_user_group_id?: number | null;
    group_key: string;
    channel_id: number;
};

export type SiteAccount = {
    id: number;
    site_id: number;
    name: string;
    credential_type: SiteCredentialType;
    username: string;
    password: string;
    access_token: string;
    api_key: string;
    refresh_token: string;
    token_expires_at: number;
    platform_user_id?: number | null;
    enabled: boolean;
    auto_sync: boolean;
    auto_checkin: boolean;
    random_checkin: boolean;
    checkin_interval_hours: number;
    checkin_random_window_minutes: number;
    next_auto_checkin_at?: string | null;
    last_sync_at?: string | null;
    last_checkin_at?: string | null;
    last_sync_status: SiteExecutionStatus;
    last_checkin_status: SiteExecutionStatus;
    last_sync_message: string;
    last_checkin_message: string;
    balance: number;
    balance_used: number;
    today_income: number;
    tokens: SiteToken[];
    user_groups: SiteUserGroup[];
    models: SiteModel[];
    channel_bindings: SiteChannelBinding[];
};

export type Site = {
    id: number;
    name: string;
    platform: SitePlatform;
    base_url: string;
    enabled: boolean;
    external_checkin_url?: string | null;
    is_pinned: boolean;
    sort_order: number;
    global_weight: number;
    custom_header: CustomHeader[];
    route_base_urls: SiteRouteBaseURL[];
    default_route_type?: string;
    tags: string[];
    archived: boolean;
    archived_at?: string | null;
    accounts: SiteAccount[];
};

export type SiteSyncResult = {
    account_id: number;
    site_id: number;
    status: SiteExecutionStatus;
    channel_count: number;
    group_count: number;
    token_count: number;
    model_count: number;
    managed_channels?: number[];
    models?: string[];
    group_results?: Array<{
        group_key: string;
        group_name: string;
        has_key: boolean;
        status: string;
        authoritative: boolean;
        model_count: number;
        message?: string;
        projection_suspended?: boolean;
        projection_suspend_reason?: string;
    }>;
    message: string;
};

export type SiteCheckinResult = {
    account_id: number;
    site_id: number;
    status: SiteExecutionStatus;
    message: string;
    reward?: string;
};

export type AllAPIHubImportResult = {
    created_sites: number;
    reused_sites: number;
    created_accounts: number;
    updated_accounts: number;
    skipped_accounts: number;
    scheduled_sync_accounts: number;
    warnings: string[];
};

export type MetAPIImportResult = {
    created_sites: number;
    reused_sites: number;
    created_accounts: number;
    updated_accounts: number;
    skipped_accounts: number;
    imported_tokens: number;
    imported_groups: number;
    imported_models: number;
    disabled_models: number;
    warnings: string[];
};

export type SiteImportPayload = {
    file?: File | null;
    text?: string;
};

export type SiteBatchAction = 'enable' | 'disable' | 'delete';

export type SiteBatchResult = {
    success_ids: number[];
    failed_items: Array<{ id: number; message: string }>;
};

export type SiteDetectResult = {
    platform: SitePlatform;
    default_route_type?: SiteModelRouteType;
};

export type SiteAvailableModelsResult = {
    site_id: number;
    models: string[];
};

export type SiteCreateRequest = {
    name: string;
    platform: SitePlatform;
    base_url: string;
    enabled: boolean;
    external_checkin_url: string | null;
    is_pinned: boolean;
    sort_order: number;
    global_weight: number;
    custom_header: CustomHeader[];
    route_base_urls: SiteRouteBaseURL[];
    default_route_type: SiteModelRouteType | '';
    tags: string[];
};

export type SiteUpdateRequest = Partial<SiteCreateRequest> & {
    id: number;
};

export type SiteAccountCreateRequest = {
    site_id: number;
    name: string;
    credential_type: SiteCredentialType;
    username: string;
    password: string;
    access_token: string;
    api_key: string;
    refresh_token: string;
    token_expires_at: number;
    enabled: boolean;
    auto_sync: boolean;
    auto_checkin: boolean;
    random_checkin: boolean;
    checkin_interval_hours: number;
    checkin_random_window_minutes: number;
};

export type SiteAccountUpdateRequest = Partial<Omit<SiteAccountCreateRequest, 'site_id'>> & {
    id: number;
};

type SiteAccountServer = Omit<
    SiteAccount,
    | 'username'
    | 'password'
    | 'access_token'
    | 'api_key'
    | 'refresh_token'
    | 'token_expires_at'
    | 'platform_user_id'
    | 'random_checkin'
    | 'checkin_interval_hours'
    | 'checkin_random_window_minutes'
    | 'balance'
    | 'balance_used'
    | 'today_income'
    | 'last_sync_status'
    | 'last_checkin_status'
    | 'last_sync_message'
    | 'last_checkin_message'
    | 'tokens'
    | 'user_groups'
    | 'models'
    | 'channel_bindings'
> & {
    username?: string | null;
    password?: string | null;
    access_token?: string | null;
    api_key?: string | null;
    refresh_token?: string | null;
    token_expires_at?: number | null;
    platform_user_id?: number | null;
    random_checkin?: boolean;
    checkin_interval_hours?: number;
    checkin_random_window_minutes?: number;
    balance?: number;
    balance_used?: number;
    today_income?: number;
    last_sync_status?: string | null;
    last_checkin_status?: string | null;
    last_sync_message?: string | null;
    last_checkin_message?: string | null;
    tokens?: SiteToken[] | null;
    user_groups?: SiteUserGroup[] | null;
    models?: SiteModel[] | null;
    channel_bindings?: SiteChannelBinding[] | null;
};

type SiteServer = Omit<
    Site,
    | 'accounts'
    | 'custom_header'
    | 'route_base_urls'
    | 'tags'
    | 'external_checkin_url'
    | 'is_pinned'
    | 'sort_order'
    | 'global_weight'
    | 'default_route_type'
    | 'archived'
    | 'archived_at'
> & {
    accounts?: SiteAccountServer[] | null;
    custom_header?: CustomHeader[] | null;
    route_base_urls?: SiteRouteBaseURL[] | null;
    tags?: string[] | null;
    external_checkin_url?: string | null;
    is_pinned?: boolean;
    sort_order?: number;
    global_weight?: number;
    default_route_type?: string | null;
    archived?: boolean;
    archived_at?: string | null;
};

function normalizeExecutionStatus(value?: string | null): SiteExecutionStatus {
    switch (value) {
        case 'success':
        case 'partial':
        case 'failed':
        case 'skipped':
            return value;
        default:
            return 'idle';
    }
}

function normalizeSiteAccount(account: SiteAccountServer): SiteAccount {
    return {
        ...account,
        username: account.username ?? '',
        password: account.password ?? '',
        access_token: account.access_token ?? '',
        api_key: account.api_key ?? '',
        refresh_token: account.refresh_token ?? '',
        token_expires_at:
            typeof account.token_expires_at === 'number' && account.token_expires_at > 0
                ? account.token_expires_at
                : 0,
        platform_user_id: account.platform_user_id ?? null,
        random_checkin: account.random_checkin ?? false,
        checkin_interval_hours:
            typeof account.checkin_interval_hours === 'number' && account.checkin_interval_hours > 0
                ? account.checkin_interval_hours
                : 24,
        checkin_random_window_minutes:
            typeof account.checkin_random_window_minutes === 'number' && account.checkin_random_window_minutes >= 0
                ? account.checkin_random_window_minutes
                : 120,
        balance: typeof account.balance === 'number' ? account.balance : 0,
        balance_used: typeof account.balance_used === 'number' ? account.balance_used : 0,
        today_income: typeof account.today_income === 'number' ? account.today_income : 0,
        last_sync_at: account.last_sync_at ?? null,
        last_checkin_at: account.last_checkin_at ?? null,
        next_auto_checkin_at: account.next_auto_checkin_at ?? null,
        last_sync_status: normalizeExecutionStatus(account.last_sync_status),
        last_checkin_status: normalizeExecutionStatus(account.last_checkin_status),
        last_sync_message: account.last_sync_message ?? '',
        last_checkin_message: account.last_checkin_message ?? '',
        tokens: account.tokens ?? [],
        user_groups: account.user_groups ?? [],
        models: account.models ?? [],
        channel_bindings: account.channel_bindings ?? [],
    };
}

function normalizeSiteList(data: SiteServer[] | null | undefined): Site[] {
    return (data ?? []).map((site) => ({
        ...site,
        external_checkin_url: site.external_checkin_url ?? null,
        is_pinned: site.is_pinned ?? false,
        sort_order: typeof site.sort_order === 'number' ? site.sort_order : 0,
        global_weight:
            typeof site.global_weight === 'number' && site.global_weight > 0 ? site.global_weight : 1,
        custom_header: site.custom_header ?? [],
        route_base_urls: site.route_base_urls ?? [],
        default_route_type: site.default_route_type ?? undefined,
        tags: site.tags ?? [],
        archived: site.archived ?? false,
        archived_at: site.archived_at ?? null,
        accounts: (site.accounts ?? []).map(normalizeSiteAccount),
    }));
}

const siteListQueryKey = ['sites', 'list'] as const;
const archivedSiteListQueryKey = ['sites', 'archived'] as const;
const siteLastSyncQueryKey = ['sites', 'last-sync-time'] as const;
const siteLastCheckinQueryKey = ['sites', 'last-checkin-time'] as const;

// invalidateSiteQueries 在站点、账号或投影数据变更后刷新站点列表与投影相关缓存。
function invalidateSiteQueries(queryClient: QueryClient) {
    void queryClient.invalidateQueries({ queryKey: ['sites'] });
    void queryClient.invalidateQueries({ queryKey: ['site-channel'] });
    void queryClient.invalidateQueries({ queryKey: ['channels'] });
    void queryClient.invalidateQueries({ queryKey: ['groups'] });
}

// sync-all / checkin-all 由后端异步执行，返回后再补一次刷新以吸收后台结果。
function scheduleDeferredSiteRefresh(queryClient: QueryClient) {
    if (typeof window === 'undefined') return;
    window.setTimeout(() => {
        void queryClient.invalidateQueries({ queryKey: ['sites'] });
        void queryClient.invalidateQueries({ queryKey: ['site-channel'] });
        void queryClient.invalidateQueries({ queryKey: ['channels'] });
        void queryClient.invalidateQueries({ queryKey: ['groups'] });
    }, 3000);
}

async function uploadSiteImport<T>(path: string, file: File): Promise<T> {
    const form = new FormData();
    form.append('file', file);
    const headers = new Headers();
    const { isAPIKeyAuth, token } = useAuthStore.getState();
    if (isAPIKeyAuth && token) {
        headers.set('Authorization', `Bearer ${token}`);
    }

    const response = await fetch(new URL(`.${path}`, document.baseURI), {
        method: 'POST',
        headers,
        body: form,
        credentials: 'include',
    });
    const payload = (await response.json().catch(() => null)) as { message?: string; data?: T } | null;
    if (!response.ok) {
        if (response.status === 401 && typeof window !== 'undefined') {
            window.dispatchEvent(new Event(apiUnauthorizedEvent));
        }
        throw new ApiError(response.status, payload?.message || `Request failed: ${response.status}`);
    }
    return payload?.data as T;
}

function parseImportText(text: string): unknown {
    const trimmed = text.trim();
    if (!trimmed) {
        throw new Error('site import empty payload');
    }
    try {
        return JSON.parse(trimmed) as unknown;
    } catch {
        throw new Error('site import invalid json');
    }
}

async function importSites<T extends { warnings?: string[] }>(
    path: string,
    payload: SiteImportPayload,
): Promise<T> {
    const hasFile = !!payload.file;
    const hasText = !!payload.text?.trim();
    if (!hasFile && !hasText) {
        throw new Error('site import empty payload');
    }

    const result = payload.file
        ? await uploadSiteImport<T>(path, payload.file)
        : await apiRequest<T>(path, { method: 'POST', body: parseImportText(payload.text ?? '') });

    return { ...result, warnings: result?.warnings ?? [] } as T;
}

export function useSiteList() {
    return useQuery({
        queryKey: siteListQueryKey,
        queryFn: () => apiRequest<SiteServer[]>('/api/v1/site/list'),
        select: normalizeSiteList,
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}

export function useArchivedSiteList(enabled = false) {
    return useQuery({
        queryKey: archivedSiteListQueryKey,
        queryFn: () => apiRequest<SiteServer[]>('/api/v1/site/archived'),
        select: normalizeSiteList,
        enabled,
        refetchOnMount: 'always',
    });
}

export function useCreateSite() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: SiteCreateRequest) =>
            apiRequest<Site>('/api/v1/site/create', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useUpdateSite() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: SiteUpdateRequest) =>
            apiRequest<Site>('/api/v1/site/update', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useEnableSite() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: { id: number; enabled: boolean }) =>
            apiRequest<null>('/api/v1/site/enable', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useDeleteSite() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/site/delete/${id}`, { method: 'DELETE' }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useArchiveSite() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/site/archive/${id}`, { method: 'POST' }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useRestoreSite() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/site/restore/${id}`, { method: 'POST' }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useCreateSiteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: SiteAccountCreateRequest) =>
            apiRequest<SiteAccount>('/api/v1/site/account/create', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useUpdateSiteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: SiteAccountUpdateRequest) =>
            apiRequest<SiteAccount>('/api/v1/site/account/update', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useEnableSiteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: { id: number; enabled: boolean }) =>
            apiRequest<null>('/api/v1/site/account/enable', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useDeleteSiteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/site/account/delete/${id}`, { method: 'DELETE' }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useSyncSiteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<SiteSyncResult>(`/api/v1/site/account/sync/${id}`, { method: 'POST' }),
        onSettled: () => invalidateSiteQueries(queryClient),
    });
}

export function useCheckinSiteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<SiteCheckinResult>(`/api/v1/site/account/checkin/${id}`, { method: 'POST' }),
        onSettled: () => invalidateSiteQueries(queryClient),
    });
}

export function useSyncAllSites() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () => apiRequest<null>('/api/v1/site/sync-all', { method: 'POST' }),
        onSuccess: () => {
            invalidateSiteQueries(queryClient);
            scheduleDeferredSiteRefresh(queryClient);
        },
    });
}

export function useCheckinAllSites() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () => apiRequest<null>('/api/v1/site/checkin-all', { method: 'POST' }),
        onSuccess: () => {
            invalidateSiteQueries(queryClient);
            scheduleDeferredSiteRefresh(queryClient);
        },
    });
}

export function useSiteLastSyncTime() {
    return useQuery({
        queryKey: siteLastSyncQueryKey,
        queryFn: () => apiRequest<string>('/api/v1/site/last-sync-time'),
        refetchInterval: 30000,
    });
}

export function useSiteLastCheckinTime() {
    return useQuery({
        queryKey: siteLastCheckinQueryKey,
        queryFn: () => apiRequest<string>('/api/v1/site/last-checkin-time'),
        refetchInterval: 30000,
    });
}

export function useImportAllAPIHub() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteImportPayload) =>
            importSites<AllAPIHubImportResult>('/api/v1/site/import/all-api-hub', payload),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useImportMetAPI() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (payload: SiteImportPayload) =>
            importSites<MetAPIImportResult>('/api/v1/site/import/metapi', payload),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useDetectSitePlatform() {
    return useMutation({
        mutationFn: (url: string) =>
            apiRequest<SiteDetectResult>('/api/v1/site/detect', { method: 'POST', body: { url } }),
    });
}

export function useSiteBatchAction() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: { ids: number[]; action: SiteBatchAction }) =>
            apiRequest<SiteBatchResult>('/api/v1/site/batch', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useSiteBatchEdit() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: {
            ids: number[];
            add_tags: string[];
            remove_tags: string[];
            upserts: CustomHeader[];
            delete_keys: string[];
        }) =>
            apiRequest<SiteBatchResult>('/api/v1/site/batch/edit', { method: 'POST', body: data }),
        onSuccess: () => invalidateSiteQueries(queryClient),
    });
}

export function useSiteAvailableModels(siteId: number | null) {
    return useQuery({
        queryKey: ['sites', 'available-models', siteId],
        queryFn: () => apiRequest<SiteAvailableModelsResult>(`/api/v1/site/${siteId}/available-models`),
        enabled: siteId != null && siteId > 0,
    });
}
