import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiRequest } from './client';

export type ProxyMode = 'inherit' | 'direct' | 'system' | 'manual' | 'node';
export type ProxyFallback = 'inherit' | 'fail' | 'group' | 'direct';

export interface ProxyEngineStatus {
    enabled: boolean;
    running: boolean;
    binary_path: string;
    binary_found: boolean;
    version: string;
    pid: number;
    listen_addr: string;
    listen_port: number;
    config_hash: string;
    active_node_count: number;
    group_count: number;
    started_at?: string;
    last_reload_at?: string;
    last_reload_mode?: string;
    restart_count: number;
    last_error?: string;
    recent_logs: string[];
}

export interface ProxyEngineStatusPayload {
    status: ProxyEngineStatus;
    configured_path: string;
    urltest_interval: string;
    reload_action?: string;
}

export interface ProxySubscription {
    id: number;
    name: string;
    masked_url: string;
    enabled: boolean;
    fetch_via_proxy: boolean;
    user_agent: string;
    update_interval_minutes: number;
    node_count: number;
    skipped_count: number;
    upload_bytes: number;
    download_bytes: number;
    total_bytes: number;
    expire_at: number;
    last_synced_at?: string;
    last_error?: string;
    referenced_channels: number;
    referenced_keys: number;
    created_at: string;
    updated_at: string;
}

export interface ProxySubscriptionInput {
    name: string;
    url?: string;
    enabled?: boolean;
    fetch_via_proxy?: boolean;
    user_agent?: string;
    update_interval_minutes?: number;
    refresh_now?: boolean;
}

export interface ProxyNode {
    id: number;
    subscription_id: number;
    subscription_name: string;
    node_key: string;
    target: string; // node:<node_key>
    name: string;
    protocol: string;
    server: string;
    port: number;
    region: string;
    status: 'active' | 'missing' | string;
    last_latency_ms: number;
    last_exit_ip?: string;
    last_checked_at?: string;
}

export interface ProxyGroup {
    target: string; // group:<auth_user>
    auth_user: string;
    subscription_id: number;
    name: string;
    region: string;
    node_keys: string[];
    node_count: number;
}

export interface ProxyNodesPayload {
    nodes: ProxyNode[];
    groups: ProxyGroup[];
}

export interface ProxyRefreshResult {
    subscription: ProxySubscription;
    parsed_count: number;
    skipped_count: number;
    reload_action: string;
    warning?: string;
}

export interface ProxyNodeTestResult {
    ok: boolean;
    auth_user: string;
    exit_ip?: string;
    latency_ms: number;
    endpoint?: string;
    error?: string;
}

export function useProxyEngineStatus(enabled = true) {
    return useQuery({
        queryKey: ['proxy', 'engine', 'status'],
        queryFn: () => apiRequest<ProxyEngineStatusPayload>('/api/v1/proxy/engine/status'),
        enabled,
        refetchInterval: 15_000,
        refetchOnWindowFocus: false,
    });
}

export function useUpdateProxyEngineConfig() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (body: {
            enabled?: boolean;
            binary_path?: string;
            listen_port?: number;
            urltest_interval?: string;
        }) => apiRequest<ProxyEngineStatusPayload>('/api/v1/proxy/engine/config', {
            method: 'PUT',
            body,
        }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy'] });
        },
    });
}

export function useRestartProxyEngine() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: () => apiRequest<ProxyEngineStatusPayload>('/api/v1/proxy/engine/restart', {
            method: 'POST',
        }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy'] });
        },
    });
}

export function useProxySubscriptions(enabled = true) {
    return useQuery({
        queryKey: ['proxy', 'subscriptions'],
        queryFn: () => apiRequest<ProxySubscription[]>('/api/v1/proxy/subscriptions'),
        enabled,
        refetchOnWindowFocus: false,
    });
}

export function useCreateProxySubscription() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (body: ProxySubscriptionInput) =>
            apiRequest<ProxyRefreshResult>('/api/v1/proxy/subscriptions', {
                method: 'POST',
                body,
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy'] });
        },
    });
}

export function useUpdateProxySubscription() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: ({ id, data }: { id: number; data: ProxySubscriptionInput }) =>
            apiRequest<ProxySubscription>(`/api/v1/proxy/subscriptions/${id}`, {
                method: 'PUT',
                body: data,
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy'] });
        },
    });
}

export function useDeleteProxySubscription() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<{ affected_channels: number; affected_keys: number }>(`/api/v1/proxy/subscriptions/${id}`, {
                method: 'DELETE',
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy'] });
        },
    });
}

export function useRefreshProxySubscription() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<ProxyRefreshResult>(`/api/v1/proxy/subscriptions/${id}/refresh`, {
                method: 'POST',
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy'] });
        },
    });
}

export function useProxyNodes(enabled = true) {
    return useQuery({
        queryKey: ['proxy', 'nodes'],
        queryFn: () => apiRequest<ProxyNodesPayload>('/api/v1/proxy/nodes'),
        enabled,
        staleTime: 20_000,
        refetchOnWindowFocus: false,
    });
}

export function useTestProxyNodes() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (targets: string[]) =>
            apiRequest<{ results: ProxyNodeTestResult[] }>('/api/v1/proxy/nodes/test', {
                method: 'POST',
                body: { targets },
            }),
        onSuccess: () => {
            void queryClient.invalidateQueries({ queryKey: ['proxy', 'nodes'] });
        },
    });
}
