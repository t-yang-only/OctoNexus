import { queryOptions } from '@tanstack/react-query';
import { apiRequest } from './client';
import type { ChannelTestResult } from './channel';

// FingerprintStatus describes the backend's cached Dubias reference bank.
export type FingerprintStatus = {
    ready: boolean;
    detector_sha256?: string;
    built_at?: string;
    model_count?: number;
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

export type CapabilityProbeRequest = {
    channel_id: number;
    key_name: string;
    model: string;
};

export function runCapabilityProbe(request: CapabilityProbeRequest, signal?: AbortSignal) {
    return apiRequest<ChannelTestResult>('/api/v1/channel/test', {
        method: 'POST',
        body: request,
        signal,
    });
}
