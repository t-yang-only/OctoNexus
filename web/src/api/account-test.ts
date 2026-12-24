import { queryOptions } from '@tanstack/react-query';
import { apiRequest } from './client';

// FingerprintStatus describes the backend's cached Dubias reference bank.
export type FingerprintStatus = {
    ready: boolean;
    detector_sha256?: string;
    built_at?: string;
    model_count?: number;
    reference_models?: string[];
    sample_count?: number;
    last_checked_at?: number;
    stale: boolean;
    source_url: string;
    error?: string;
};

// AccountTestTarget is one channel-key-model grant available for testing.
export type AccountTestTarget = {
    channel_id: number;
    channel_name: string;
    key_name: string;
    model: string;
    protocols: number;
    available: boolean;
};

export type AccountTestTargetList = {
    accounts: AccountTestTarget[];
    models: string[];
};

export type FingerprintCandidate = {
    model_id: string;
    name: string;
    family: string;
    score: number;
    probability: number | null;
};

export type FingerprintSample = {
    index: number;
    status: string;
    expected_count: number;
    accepted_count: number;
    lang?: string;
    prompt?: string;
    raw_reply?: string;
    text?: string;
    response_model?: string;
    response_id?: string;
    ttft_ms?: number;
    tokens_per_second?: number;
    speed_estimated?: boolean;
    error?: string;
};

export type FingerprintResult = {
    id: string;
    batch_id: string;
    channel_id: number;
    channel_name: string;
    key_name: string;
    model: string;
    protocol: number;
    effort?: string;
    status: 'completed' | 'failed' | 'cancelled' | string;
    started_at: string;
    finished_at: string;
    duration_ms: number;
    decision?: string;
    match_verdict?: string;
    prediction_id?: string;
    prediction_name?: string;
    family_prediction?: string;
    family_prediction_name?: string;
    probability?: number;
    probability_status?: string;
    candidates: FingerprintCandidate[];
    response_models: string[];
    used_outputs: number;
    samples: FingerprintSample[];
    warnings: string[];
    median_ttft_ms?: number;
    median_tokens_per_second?: number;
    speed_estimated?: boolean;
    detector_built_at?: string;
    detector_model_count?: number;
    error?: string;
    sequence_autocorrelation?: number;
    sequence_small_step_share?: number;
};

export type FingerprintRunRequest = {
    batch_id?: string;
    channel_id: number;
    key_name: string;
    model: string;
    protocol?: number;
    effort?: string;
};

export type HistoryBatch = {
    id: string;
    created_at: string;
    effort?: string;
    items: FingerprintResult[];
};

export type FingerprintHistory = {
    batches: HistoryBatch[];
};

export type CapabilityRule = {
    kind: string;
    count?: number;
    answer?: string;
    answers?: string[];
    fields?: { name: string; value: unknown }[];
};

export type CapabilityCatalogCase = {
    id: string;
    suite: string;
    label_key: string;
    label_number?: number | null;
    source_id: string;
    source_url: string;
    source_revision: string;
    release: string;
    grader_version: string;
    prompt: string;
    rules: CapabilityRule[];
    reference?: string | null;
    selectable: boolean;
    legacy: boolean;
    grader: string;
    custom?: boolean;
};

export type CapabilityCatalog = {
    schema: string;
    upstream: Record<string, unknown>;
    delivery_instructions: string;
    cases: CapabilityCatalogCase[];
    default_case_ids: string[];
    full_case_ids: string[];
    manual_case_ids: string[];
    notices: Record<string, string>;
};

export type CapabilityScoreCheck = {
    kind: string;
    passed: boolean;
    dimension: 'format' | 'answer' | string;
    field?: string;
    count?: number;
    expected?: string;
    actual?: string;
};

export type CapabilityScore = {
    version: string;
    format: 'passed' | 'failed' | null;
    answer: 'passed' | 'partial' | 'failed' | 'unavailable' | null;
    status: 'passed' | 'failed' | 'partial' | 'invalid' | 'tooLong' | string;
    passed: number;
    total: number;
    checks: CapabilityScoreCheck[];
};

export type CapabilityUsage = {
    input_tokens: number;
    output_tokens: number;
    total_tokens: number;
};

export type CapabilityCaseResult = {
    case_id: string;
    suite: string;
    label_key?: string;
    prompt?: string;
    graded: boolean;
    status: string;
    score?: CapabilityScore;
    reply?: string;
    response_model?: string;
    response_id?: string;
    usage?: CapabilityUsage;
    duration_ms: number;
    error?: string;
};

export type CapabilityCategory = {
    suite: string;
    total_cases: number;
    completed_cases: number;
    failed_cases: number;
    manual_cases: number;
    graded_cases: number;
    passed_cases: number;
    partial_cases: number;
    failed_score_cases: number;
    invalid_cases: number;
    too_long_cases: number;
    passed_checks: number;
    total_checks: number;
    format_passed: number;
    format_total: number;
    answer_passed: number;
    answer_total: number;
    score: number | null;
    verdict: string;
};

export type CapabilityAggregate = {
    total_cases: number;
    completed_cases: number;
    failed_cases: number;
    graded_cases: number;
    manual_cases: number;
    passed_cases: number;
    partial_cases: number;
    failed_score_cases: number;
    invalid_cases: number;
    too_long_cases: number;
    passed_checks: number;
    total_checks: number;
    format_passed: number;
    format_total: number;
    answer_passed: number;
    answer_total: number;
    score: number | null;
    verdict: string;
    categories: CapabilityCategory[];
};

export type CapabilityResult = {
    id: string;
    batch_id: string;
    channel_id: number;
    channel_name: string;
    key_name: string;
    model: string;
    protocol: number;
    effort?: string;
    case_ids: string[];
    custom_prompt?: string;
    status: 'completed' | 'failed' | 'cancelled' | string;
    started_at: string;
    finished_at: string;
    duration_ms: number;
    aggregate: CapabilityAggregate;
    cases: CapabilityCaseResult[];
    error?: string;
};

export type CapabilityRunRequest = {
    batch_id?: string;
    channel_id: number;
    key_name: string;
    model: string;
    protocol?: number;
    effort?: string;
    case_ids?: string[];
    custom_prompt?: string;
};

export type CapabilityHistoryBatch = {
    id: string;
    created_at: string;
    effort?: string;
    case_ids: string[];
    custom_prompt?: string;
    items: CapabilityResult[];
};

export type CapabilityHistory = {
    batches: CapabilityHistoryBatch[];
};

export const accountTestTargetsQueryOptions = queryOptions({
    queryKey: ['account-test', 'targets'],
    queryFn: () => apiRequest<AccountTestTargetList>('/api/v1/account-test/targets'),
});

export const fingerprintStatusQueryOptions = queryOptions({
    queryKey: ['account-test', 'fingerprint', 'status'],
    queryFn: () => apiRequest<FingerprintStatus>('/api/v1/account-test/fingerprint/status'),
    staleTime: 30 * 1000,
});

export const fingerprintHistoryQueryOptions = queryOptions({
    queryKey: ['account-test', 'history'],
    queryFn: () => apiRequest<FingerprintHistory>('/api/v1/account-test/history'),
});

export const capabilityCatalogQueryOptions = queryOptions({
    queryKey: ['account-test', 'capability', 'catalog'],
    queryFn: () => apiRequest<CapabilityCatalog>('/api/v1/account-test/capability/catalog'),
    staleTime: 5 * 60 * 1000,
});

export const capabilityHistoryQueryOptions = queryOptions({
    queryKey: ['account-test', 'capability', 'history'],
    queryFn: () => apiRequest<CapabilityHistory>('/api/v1/account-test/capability/history'),
});

export function refreshFingerprintData(signal?: AbortSignal) {
    return apiRequest<FingerprintStatus>('/api/v1/account-test/fingerprint/refresh', {
        method: 'POST',
        body: {},
        signal,
    });
}

export function runFingerprintTarget(request: FingerprintRunRequest, signal?: AbortSignal) {
    return apiRequest<FingerprintResult>('/api/v1/account-test/fingerprint/run', {
        method: 'POST',
        body: request,
        signal,
    });
}

export function clearFingerprintHistory() {
    return apiRequest<void>('/api/v1/account-test/history', { method: 'DELETE' });
}

export function deleteFingerprintHistoryBatch(batchId: string) {
    return apiRequest<void>(`/api/v1/account-test/history/${encodeURIComponent(batchId)}`, {
        method: 'DELETE',
    });
}

export function runCapabilityBenchmark(request: CapabilityRunRequest, signal?: AbortSignal) {
    return apiRequest<CapabilityResult>('/api/v1/account-test/capability/run', {
        method: 'POST',
        body: request,
        signal,
    });
}

export function clearCapabilityHistory() {
    return apiRequest<void>('/api/v1/account-test/capability/history', { method: 'DELETE' });
}

export function deleteCapabilityHistoryBatch(batchId: string) {
    return apiRequest<void>(`/api/v1/account-test/capability/history/${encodeURIComponent(batchId)}`, {
        method: 'DELETE',
    });
}
