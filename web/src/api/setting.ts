import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError, apiRequest } from './client';

/**
 * Setting 数据
 */
export interface Setting {
    key: string;
    value: string;
}

export const SettingKey = {
    ProxyURL: 'proxy_url',
    StatsSaveInterval: 'stats_save_interval',
    ModelInfoUpdateInterval: 'model_info_update_interval',
    CORSAllowOrigins: 'cors_allow_origins',
    ModelFilter: 'model_filter',
    LogRetentionDays: 'log_retention_days',
    SiteSyncInterval: 'site_sync_interval',
    SiteCheckinInterval: 'site_checkin_interval',
    RoutePolicyDefaults: 'route_policy_defaults',
    SearchAPIEnabled: 'search_api_enabled',
    SearchAPIFORCEReplace: 'search_api_force_replace',
    SearchAPIKeys: 'search_api_keys',
    SearchAPIBaseURL: 'search_api_base_url',
    SearchAPIMaxResults: 'search_api_max_results',
    SearchAPIMaxRounds: 'search_api_max_rounds',
    SearchAPIToolAliases: 'search_api_tool_aliases',
} as const;

/**
 * 获取 Setting 列表 Hook
 * 
 * @example
 * const { data: settings, isLoading, error } = useSettingList();
 * 
 * if (isLoading) return <Loading />;
 * if (error) return <Error message={error.message} />;
 * 
 * settings?.forEach(setting => console.log(setting.key, setting.value));
 */
export function useSettingList() {
    return useQuery({
        queryKey: ['settings', 'list'],
        queryFn: () => apiRequest<Setting[]>('/api/v1/setting/list'),
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}

/**
 * 设置 Setting Hook
 * 
 * @example
 * const setSetting = useSetSetting();
 * 
 * setSetting.mutate({
 *   key: 'theme',
 *   value: 'dark',
 * });
 */
export function useSetSetting() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: Setting) =>
            apiRequest<Setting>('/api/v1/setting/set', { method: 'POST', body: data }),
        onSuccess: () => queryClient.invalidateQueries({ queryKey: ['settings', 'list'] }),
    });
}

export interface SearchTestResult {
    object?: string;
    provider?: string;
    query?: string;
    results?: Array<{ title?: string; url?: string; content?: string }>;
    sources?: Array<{ title?: string; url?: string; content?: string }>;
    answer?: string;
}

export function useSearchTest() {
    return useMutation({
        mutationFn: (query: string) =>
            apiRequest<SearchTestResult>('/api/v1/setting/search-test', {
                method: 'POST',
                body: { query },
            }),
    });
}

/**
 * 数据库导入/导出
 */
export interface DBImportResult {
    rows_affected: Record<string, number>;
}

export interface DBExportOptions {
    format?: 'json' | 'zip';
    include_logs?: boolean;
    include_stats?: boolean;
}

function parseFilename(contentDisposition: string | null): string | null {
    if (!contentDisposition) return null;
    const utf8Match = contentDisposition.match(/filename\*\s*=\s*(?:UTF-8'')?([^;]+)/i);
    if (utf8Match?.[1]) {
        const raw = utf8Match[1].trim().replace(/^"|"$/g, '');
        try {
            return decodeURIComponent(raw);
        } catch {
            return raw;
        }
    }
    // e.g. attachment; filename="octopus-export-20250101120000.json"
    const match = contentDisposition.match(/filename\s*=\s*"([^"]+)"|filename\s*=\s*([^;]+)/i);
    const value = match?.[1] ?? match?.[2]?.trim();
    return value ? value.replace(/^"|"$/g, '') : null;
}

function exportFallbackFilename(format: 'json' | 'zip') {
    const d = new Date();
    const pad = (n: number) => String(n).padStart(2, '0');
    const ts = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
    return `octopus-export-${ts}.${format}`;
}

async function downloadBlob(blob: Blob, filename: string) {
    const url = URL.createObjectURL(blob);
    try {
        const a = document.createElement('a');
        a.href = url;
        a.download = filename;
        document.body.appendChild(a);
        a.click();
        a.remove();
    } finally {
        URL.revokeObjectURL(url);
    }
}

/**
 * 导出数据库（JSON 配置或含日志的 ZIP 归档）
 */
export function useExportDB() {
    return useMutation({
        mutationFn: async (options: DBExportOptions = {}) => {
            const format: 'json' | 'zip' = options.format ?? 'json';
            const params = new URLSearchParams({
                format,
                include_logs: String(options.include_logs ?? false),
                include_stats: String(options.include_stats ?? false),
            });

            const res = await fetch(`./api/v1/setting/export?${params.toString()}`, {
                method: 'GET',
                credentials: 'include',
            });

            if (!res.ok) {
                const text = await res.text().catch(() => '');
                let message = `Request failed: ${res.status}`;
                if (text) {
                    try {
                        const data = JSON.parse(text) as { message?: string };
                        message = data.message || text;
                    } catch {
                        message = text;
                    }
                }
                throw new ApiError(res.status, message);
            }

            const blob = await res.blob();
            const filename = parseFilename(res.headers.get('content-disposition')) || exportFallbackFilename(format);
            await downloadBlob(blob, filename);
            return { filename };
        },
    });
}

/**
 * 导入数据库（上传 JSON 文件）
 */
export function useImportDB() {
    return useMutation({
        mutationFn: async (file: File) => {
            const form = new FormData();
            form.append('file', file);

            const res = await fetch('./api/v1/setting/import', {
                method: 'POST',
                body: form,
                credentials: 'include',
            });

            const contentType = res.headers.get('content-type') || '';
            const isJson = contentType.includes('application/json');
            const data = isJson
                ? await res.json() as Partial<DBImportResult> & { message?: string; data?: DBImportResult } | string
                : await res.text();

            if (!res.ok) {
                const message = typeof data === 'string' ? data : data.message;
                throw new ApiError(res.status, message || `Request failed: ${res.status}`);
            }

            // 支持后端标准 ApiResponse：{code,message,data:{...}}
            if (typeof data === 'string') return data as unknown as DBImportResult;
            if (data.data) return data.data;
            if (data.rows_affected) return { rows_affected: data.rows_affected };
            return { rows_affected: {} };
        },
    });
}
