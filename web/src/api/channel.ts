import { queryOptions, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiRequest } from './client';
import { channelStatsQueryOptions, groupListQueryOptions, modelListQueryOptions } from './queries';
import { formatStatsMetrics, type StatsMetrics, type StatsMetricsFormatted } from './stats';

// Protocol 是渠道支持的上游线协议位掩码，位值与后端 model.Protocol 一致，不可变更。
// 一条授权可同时支持多个协议，按位或组合；1 << 0 由后端保留待用。
export const Protocol = {
    OpenAIChatCompletion: 1 << 1,
    OpenAIResponse: 1 << 2,
    AnthropicMessage: 1 << 3,
    OpenAIImage: 1 << 4,
} as const;

// Dialect 是上游在标准协议之上的方言，决定出站转换器的厂商特化配置。
// 地址与路径不属于方言范畴，由前端按服务商预填到渠道字段上。
export type Dialect = 'generic';

type CustomHeader = {
    header_key: string;
    header_value: string;
};

// ChannelKey 是渠道下的一份上游凭据；名称在渠道内唯一，读写都按它引用。
export type ChannelKey = {
    name: string;
    key: string;
    enabled: boolean;
    max_concurrency?: number; // 单 Key 并发上限；0 表示不限。
    proxy_mode?: string;      // inherit | direct | system | manual | node
    proxy_url?: string;       // Key 级手动代理地址
    proxy_target?: string;    // node:<key> | group:<key>
    proxy_fallback?: string;  // inherit | fail | group | direct
};

// ChannelGrant 是渠道内的一条上游授权：指定模型使用指定凭据时支持的协议集合，也是转发的最小单位。
// 两侧按名称引用，读写同构：名称在渠道内唯一，新增的模型与凭据在后端同一事务内才分配主键，
// 故提交侧只能按名称引用，读侧也随之给名称，页面无需在主键与名称之间翻译。
// 授权本身没有启用状态: 不再授权即删掉该组合, 临时收回则停用凭据或摘掉协议位。
export type ChannelGrant = {
    model_name: string;
    key_name: string;
    protocols: number; // Protocol 位掩码。
};

// ChannelRoutePolicy 是渠道级路由策略覆盖；未填写字段继承全局默认，仅在分组路由策略为 inherit 时生效。
export type ChannelRoutePolicy = {
    member_max_attempts?: number;
    member_retry_interval_seconds?: number;
    member_non_stream_response_timeout_seconds?: number;
    member_stream_first_event_timeout_seconds?: number;
    member_cooldown_seconds?: number;
    member_affinity_seconds?: number;
    max_total_attempts?: number;
};

// ChannelGrantCandidate 是分组页可选取的一条授权，字段与 GroupItem 的展示字段一一对应。
// 分组页由此不必拉整份渠道列表：那里带着统计、路径、代理与凭据明文，与选取成员无关。
// available 与分组成员同一口径，均由后端定稿，前后端不会各判一套。
export type ChannelGrantCandidate = {
    id: number; // 授权主键，分组成员按它引用。
    channel_id: number;
    channel_name: string;
    model_name: string;
    key_name: string;
    protocols: number; // Protocol 位掩码。
    max_context_tokens?: number; // 授权引用模型的最大上下文窗口 token 数；0 表示未配置。
    max_output_tokens?: number; // 授权引用模型的最大输出 token 数；0 表示未配置。
    capabilities?: string[]; // 授权引用模型的能力标记集合；未配置时省略。
    available: boolean;
};

// ChannelModelMeta 是单个渠道模型的上下文窗口、输出上限与能力标记。
// 零值表示未配置；后端写入时会把能力标记去空白、转小写并去重，上限 32 项、每项 64 字符。
export type ChannelModelMeta = {
    max_context_tokens: number;
    max_output_tokens: number;
    capabilities: string[];
};

/**
 * 渠道完整配置（与后端 model.ChannelDetail 对齐）
 * 读写同构：编辑表单读到什么形状就提交什么形状，故创建与更新共用此类型，无需另建提交类型。
 * 提交即全量，未列出的凭据与模型会被删除并级联删除其授权；创建时 id 取 0，由后端分配。
 * keys、models、grants 和 custom_header 恒为数组，后端读取侧承诺不为 null。
 */
export type ChannelDetail = {
    id: number;
    name: string;
    dialect: Dialect;
    enabled: boolean;
    base_url: string; // 上游地址，各协议共用。
    openai_chat_completion_path: string;
    openai_response_path: string;
    anthropic_message_path: string;
    openai_image_generation_path?: string;
    openai_image_edit_path?: string;
    openai_image_variation_path?: string;
    keys: ChannelKey[];
    models: string[]; // 上游模型名称；模型除名称外没有界面用得上的字段。
    grants: ChannelGrant[];
    proxy: boolean;
    custom_header: CustomHeader[];
    param_override: string;
    channel_proxy: string;
    proxy_mode?: string;      // '' | direct | system | manual | node
    proxy_target?: string;    // node:<key> | group:<key>
    proxy_fallback?: string;  // fail | group | direct
    match_regex: string;
    auto_group?: number;
    // 定时可用窗口：总开关 enabled 仍是主开关，窗口只在其打开时进一步限制可用性。
    schedule_enabled: boolean;
    schedule_start: string; // HH:MM。
    schedule_end: string; // HH:MM；与开始相同表示全天。
    schedule_days: number[]; // 0 = 周日 .. 6 = 周六；空数组表示每天。
    schedule_timezone: string; // IANA 时区名；空串表示服务器本地时区。
    // 按模型名索引的元数据：读取时只返回确实配置了元数据的模型；提交时省略或 null 保留已有元数据，
    // 提交对象（含空对象）则以提交为准，未列出的模型与零值条目都会清空该模型的元数据。
    model_meta?: Record<string, ChannelModelMeta>;
    // 渠道级路由策略覆盖；未填字段沿用全局默认，仅对 inherit 模式的分组生效。
    route_policy?: ChannelRoutePolicy;
};

// ChannelModelStats 是单个渠道模型的累计统计，自带名称。
export type ChannelModelStats = StatsMetrics & {
    model_id: number;
    model_name: string;
    max_context_tokens?: number; // 最大上下文窗口 token 数；0 表示未配置。
    max_output_tokens?: number; // 最大输出 token 数；0 表示未配置。
    capabilities?: string[]; // 能力标记集合；未配置时省略。
};

// ChannelStats 是单个渠道及其模型的累计统计，自带名称与启停状态。
// 这一份同时充当渠道列表项：列表页要展示的名称、启停与模型个数（即 models.length）都在此，
// 故没有单独的渠道概览接口，整份配置在点开编辑时由 useChannelDetail 单独取。
export type ChannelStats = StatsMetrics & {
    channel_id: number;
    channel_name: string;
    enabled: boolean;
    schedule_enabled: boolean;
    schedule_start: string;
    schedule_end: string;
    schedule_days: number[];
    schedule_timezone: string;
    in_schedule: boolean; // 当前时刻是否处于定时窗口内，不考虑总开关。
    effective_enabled: boolean; // 当前时刻实际是否可用：总开关启用且处于定时窗口内。
    next_schedule_change_at: number | null; // 下一次定时窗口开闭切换时间，Unix 毫秒；未启用或配置非法时为 null。
    proxy_missing?: boolean; // 渠道或启用凭据绑定的订阅节点/容灾组已失效。
    models: ChannelModelStats[];
};

// ChannelModelStatsFormatted 是单个渠道模型的展示用统计。
export type ChannelModelStatsFormatted = {
    model_id: number;
    model_name: string;
    max_context_tokens?: number;
    max_output_tokens?: number;
    capabilities?: string[];
    formatted: StatsMetricsFormatted;
};

// ChannelStatsFormatted 是单个渠道及其模型的展示用统计，同时充当渠道列表项。
// 名称与启停随统计一并给出，列表页由此只消费这一条查询：模型个数即 models.length，
// 整份配置在点开编辑时由 useChannelDetail 单独取。
export type ChannelStatsFormatted = {
    channel_id: number;
    channel_name: string;
    enabled: boolean;
    schedule_enabled: boolean;
    schedule_start: string;
    schedule_end: string;
    schedule_days: number[];
    schedule_timezone: string;
    in_schedule: boolean;
    effective_enabled: boolean;
    next_schedule_change_at: number | null;
    proxy_missing: boolean;
    models: ChannelModelStatsFormatted[];
    formatted: StatsMetricsFormatted;
};

// ChannelBalance 是渠道下单个凭据的余额查询结果，不含凭据明文。
export type ChannelBalance = {
    key_id: number;
    key_name: string;
    enabled: boolean; // 凭据是否启用；禁用的凭据不发网络请求。
    supported: boolean; // 当前渠道服务商是否支持余额查询。
    provider: string; // 识别出的服务商标识；不支持时为空。
    currency: string; // 余额币种。
    balance: number; // 当前余额。
    used: number; // 已使用金额；上游未提供时为 0。
    total: number; // 总额度；上游未区分总额与余额时等于余额。
    message: string; // 未查询或查询失败的原因；成功时为空。
    checked_at: number; // 结果生成时间，Unix 秒。
};

// ChannelTestRequest 是对单个渠道模型发起最小上游探测的请求。
// key_name 留空时由后端自动选择第一个启用凭据，protocol 为 0 时自动选择授权内协议。
export type ChannelTestRequest = {
    channel_id: number;
    model: string;
    key_name?: string;
    protocol?: number;
};

// ChannelTestResult 是模型探测结果；上游失败也以 ok=false 返回，校验错误则走 ApiError。
export type ChannelTestResult = {
    ok: boolean;
    channel_id: number;
    model: string;
    key_name: string;
    protocol: number; // 本次探测使用的 Protocol 位。
    status_code: number; // 上游 HTTP 状态码；未取得响应时为 0。
    latency_ms: number;
    message: string; // 失败原因；成功时为空字符串。
    checked_at: string; // 探测完成时间，UTC RFC3339。
};

// ChannelConcurrencyProbeRequest 是单 Key 并发上限探测请求；支持已保存渠道与表单草稿态直接探测。
export type ChannelConcurrencyProbeRequest = {
    channel_id?: number;
    channel?: Omit<ChannelDetail, 'id' | 'keys' | 'models' | 'grants'>;
    key?: string;
    key_name?: string;
    model?: string;
    protocol?: number;
    max_probe?: number;
};

// ChannelConcurrencyProbeWave 记录单轮并发探测明细。
export type ChannelConcurrencyProbeWave = {
    concurrency: number;
    succeeded: number;
    rate_limited: number;
    failed: number;
    avg_latency_ms: number;
    max_latency_ms: number;
    sample_error?: string;
};

// ChannelConcurrencyProbeResult 是单 Key 自动并发探测汇总结果。
export type ChannelConcurrencyProbeResult = {
    ok: boolean;
    channel_id: number;
    model: string;
    key_name: string;
    protocol: number;
    max_probe: number;
    recommended_concurrency: number;
    reached_ceiling: boolean;
    elapsed_ms: number;
    message: string;
    waves: ChannelConcurrencyProbeWave[];
    checked_at: string;
};

// FetchModelRequest 按指定凭据试拉上游模型列表。
// 渠道尚未保存时也可试拉，故随请求携带整份渠道配置：探测用的地址、协议路径、代理、Header 与过滤表达式
// 必须和保存后生效的完全一致，直接给编辑态即可，探测用不上的字段后端忽略。
// 名称可为空：探测常发生在渠道尚未命名时，后端只要求地址非空。
// 不带协议：后端一次同时探 OpenAI 与 Anthropic 两侧，协议支持由各侧响应决定。
type FetchModelRequest = {
    channel: Omit<ChannelDetail, 'id' | 'keys' | 'models' | 'grants'>;
    key: string;
};

// FetchModel 是探测到的单个上游模型及其支持的协议集合。
// OpenAI 侧记为 Responses 而非 Chat：Chat Completions 已被官方标记弃用，需要 Chat 的渠道由用户手动勾选。
export type FetchModel = {
    name: string;
    protocols: number; // Protocol 位掩码。
};

// channelGrantListQueryOptions 供分组页查询可选授权。
// 与渠道列表分开: 选取成员只需名称与可用性, 拉整份渠道会连带路径, 代理与凭据明文。
export const channelGrantListQueryOptions = queryOptions({
    queryKey: ['channels', 'grants'],
    queryFn: () => apiRequest<ChannelGrantCandidate[]>('/api/v1/channel/grants'),
});

// useChannelGrantList 获取分组页可选的全部渠道授权。
export function useChannelGrantList(enabled = true) {
    return useQuery({ ...channelGrantListQueryOptions, enabled, refetchOnMount: 'always' });
}

// channelStatsFormattedQueryOptions 统一渠道统计查询, 格式化和刷新策略。
// 与配置分开刷新: 统计每次转发都在变, 配置只在人工改动后由 mutation 失效。
const channelStatsFormattedQueryOptions = queryOptions({
    ...channelStatsQueryOptions,
    select: (data) => data.map((item): ChannelStatsFormatted => ({
        channel_id: item.channel_id,
        channel_name: item.channel_name,
        enabled: item.enabled,
        schedule_enabled: item.schedule_enabled ?? false,
        schedule_start: item.schedule_start ?? '',
        schedule_end: item.schedule_end ?? '',
        schedule_days: item.schedule_days ?? [],
        schedule_timezone: item.schedule_timezone ?? '',
        in_schedule: item.in_schedule ?? true,
        effective_enabled: item.effective_enabled ?? item.enabled,
        next_schedule_change_at: item.next_schedule_change_at ?? null,
        proxy_missing: item.proxy_missing ?? false,
        models: item.models.map((channelModel) => ({
            model_id: channelModel.model_id,
            model_name: channelModel.model_name,
            max_context_tokens: channelModel.max_context_tokens,
            max_output_tokens: channelModel.max_output_tokens,
            capabilities: channelModel.capabilities,
            formatted: formatStatsMetrics(channelModel),
        })),
        formatted: formatStatsMetrics(item),
    })),
    refetchInterval: 30000,
    refetchOnMount: 'always',
});

// useChannelStats 获取全部渠道及其模型的展示用统计, 也是渠道列表页的数据来源。
export function useChannelStats(enabled = true) {
    return useQuery({ ...channelStatsFormattedQueryOptions, enabled });
}

/**
 * 获取单个渠道完整配置 Hook, 供编辑表单打开时读取; id 为空时不发请求。
 * 不随统计一并取回: 整份配置带着路径、代理与凭据明文, 只有正在编辑的那一个渠道用得上。
 *
 * @example
 * const { data: detail } = useChannelDetail(channelId);
 */
export function useChannelDetail(id?: number) {
    return useQuery({
        queryKey: ['channels', 'detail', id],
        queryFn: () => apiRequest<ChannelDetail>(`/api/v1/channel/detail/${id}`),
        enabled: id !== undefined,
        refetchOnMount: 'always',
    });
}

/**
 * 获取渠道下各凭据的服务商余额，id 为空或未启用时不发请求。
 * 余额查询会访问上游网络，仅在凭据页打开且服务商受支持时启用；刷新由调用方手动触发 refetch。
 */
export function useChannelBalances(channelId: number | undefined, enabled = true) {
    const id = channelId ?? 0;
    return useQuery({
        queryKey: ['channels', 'balance', channelId],
        queryFn: () => apiRequest<ChannelBalance[]>(`/api/v1/channel/balance?channel_id=${id}`),
        enabled: enabled && channelId !== undefined && channelId > 0,
        staleTime: 60 * 1000,
        refetchOnWindowFocus: false,
    });
}

/**
 * 对已保存渠道的单个模型发起一次最小上游探测。
 * 上游失败以 ok=false 的结果返回；参数或配置校验错误抛出 ApiError（HTTP 400/404）。
 */
export function useTestChannelModel() {
    return useMutation({
        mutationFn: (data: ChannelTestRequest) =>
            apiRequest<ChannelTestResult>('/api/v1/channel/test', { method: 'POST', body: data }),
    });
}

/**
 * 自动探测单个渠道 Key 的并发上限，支持传入 AbortSignal 随时中断。
 */
export function probeChannelKeyConcurrency(data: ChannelConcurrencyProbeRequest, signal?: AbortSignal) {
    return apiRequest<ChannelConcurrencyProbeResult>('/api/v1/channel/probe-concurrency', {
        method: 'POST',
        body: data,
        signal,
    });
}

/**
 * 创建渠道 Hook；提交整份配置，id 取 0 由后端分配。
 * 授权与凭据、模型在同一请求提交：授权按名称引用两侧，后端在同一事务内解析为主键。
 *
 * @example
 * const createChannel = useCreateChannel();
 *
 * createChannel.mutate({
 *   id: 0,
 *   name: 'OpenAI',
 *   base_url: 'https://api.openai.com',
 *   keys: [{ name: 'default', key: 'sk-xxx', enabled: true }],
 *   models: ['gpt-4o'],
 *   grants: [{ model_name: 'gpt-4o', key_name: 'default', protocols: Protocol.OpenAIResponse }],
 *   // ...其余配置字段
 * });
 */
export function useCreateChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: ChannelDetail) =>
            apiRequest<ChannelDetail>('/api/v1/channel/create', { method: 'POST', body: data }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            queryClient.invalidateQueries({ queryKey: modelListQueryOptions.queryKey });
        },
    });
}

/**
 * 更新渠道 Hook；提交整份配置，整体替换。
 * keys、models 和 grants 提交即覆盖：未列出的凭据和模型会被删除并级联删除其授权。
 * grants 的 protocols 不能为 0 或含未定义位，名称也必须属于同一渠道，否则后端整单拒绝。
 *
 * @example
 * const updateChannel = useUpdateChannel();
 *
 * updateChannel.mutate({ ...detail, enabled: false });
 */
export function useUpdateChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: ChannelDetail) =>
            apiRequest<ChannelDetail>('/api/v1/channel/update', { method: 'POST', body: data }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            queryClient.invalidateQueries({ queryKey: modelListQueryOptions.queryKey });
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

/**
 * 删除渠道 Hook
 * 
 * @example
 * const deleteChannel = useDeleteChannel();
 * 
 * deleteChannel.mutate(1); // 删除 ID 为 1 的渠道
 */
export function useDeleteChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/channel/delete/${id}`, { method: 'DELETE' }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            queryClient.invalidateQueries({ queryKey: modelListQueryOptions.queryKey });
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

/**
 * 启用/禁用渠道 Hook
 * 
 * @example
 * const enableChannel = useEnableChannel();
 * 
 * enableChannel.mutate({ id: 1, enabled: true }); // 启用 ID 为 1 的渠道
 * enableChannel.mutate({ id: 1, enabled: false }); // 禁用 ID 为 1 的渠道
 */
export function useEnableChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: { id: number; enabled: boolean }) =>
            apiRequest<null>('/api/v1/channel/enable', { method: 'POST', body: data }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            // 渠道启停会改变其授权在分组内的可用性，成员列表要跟着刷新。
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

/**
 * 获取渠道模型列表 Hook
 *
 * @example
 * const fetchModel = useFetchModel();
 *
 * fetchModel.mutate({
 *   channel: { base_url: 'https://api.openai.com', openai_response_path: '/v1/responses', ... },
 *   key: 'sk-xxx',
 * });
 *
 * // 在 onSuccess 中获取模型列表
 * fetchModel.data // [{ name: 'gpt-4o', protocols: 4 }, ...]
 */
export function useFetchModel() {
    return useMutation({
        mutationFn: (data: FetchModelRequest) =>
            apiRequest<FetchModel[]>('/api/v1/channel/fetch-model', { method: 'POST', body: data }),
    });
}
