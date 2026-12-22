import type {
    AccountTestTarget,
    CapabilityResult,
    FingerprintResult,
} from '@/api/account-test';
import type { useTranslations } from 'use-intl';

export type TFunction = ReturnType<typeof useTranslations>;

export type TestMode = 'capability' | 'fingerprint';

export type RunStatus = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';

export type RunItem = {
    key: string;
    target: AccountTestTarget;
    status: RunStatus;
    result?: FingerprintResult;
    capabilityRun?: CapabilityResult;
    error?: string;
    startedAt?: number;
    finishedAt?: number;
};

export function accountKey(target: Pick<AccountTestTarget, 'channel_id' | 'key_name'>): string {
    return `${target.channel_id}::${target.key_name}`;
}

export function targetKey(target: AccountTestTarget): string {
    return `${target.channel_id}::${target.key_name}::${target.model}`;
}

export function formatPercent(value?: number | null): string {
    if (value == null || !Number.isFinite(value)) return '—';
    const pct = value * 100;
    if (pct > 0 && pct < 0.1) return '<0.1%';
    return `${pct.toFixed(1)}%`;
}

export function formatLatency(ms?: number | null): string {
    if (ms == null || !Number.isFinite(ms)) return '—';
    if (ms < 1000) return `${Math.round(ms)} ms`;
    return `${(ms / 1000).toFixed(2)} s`;
}

export function formatDurationMs(ms?: number | null): string {
    if (ms == null || !Number.isFinite(ms)) return '—';
    if (ms < 1000) return `${Math.max(0, Math.round(ms))} ms`;
    return `${(ms / 1000).toFixed(2)} s`;
}

export function formatNumber(value: number, digits = 0): string {
    if (!Number.isFinite(value)) return '—';
    return value.toFixed(digits);
}

export function formatDate(value?: string | number | null): string {
    if (value == null || value === '') return '—';
    const date = typeof value === 'number' ? new Date(value) : new Date(value);
    if (Number.isNaN(date.getTime())) return '—';
    return date.toLocaleString(undefined, {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
        hour: '2-digit',
        minute: '2-digit',
        hour12: false,
    });
}

export function formatDateOnly(value?: string | number | null): string {
    if (value == null || value === '') return '—';
    const date = typeof value === 'number' ? new Date(value) : new Date(value);
    if (Number.isNaN(date.getTime())) return '—';
    return date.toLocaleDateString(undefined, {
        year: 'numeric',
        month: '2-digit',
        day: '2-digit',
    });
}

export const PROTOCOL_BITS = {
    chat: 1 << 1,
    responses: 1 << 2,
    anthropic: 1 << 3,
    image: 1 << 4,
} as const;

export type ProtocolBadge = {
    key: 'chat' | 'responses' | 'anthropic' | 'image';
    label: string;
    className: string;
};

export function protocolBadges(mask: number): ProtocolBadge[] {
    const items: ProtocolBadge[] = [];
    if (mask & PROTOCOL_BITS.chat) {
        items.push({
            key: 'chat',
            label: 'Chat',
            className: 'border-emerald-500/25 bg-emerald-500/12 text-emerald-600 dark:text-emerald-300',
        });
    }
    if (mask & PROTOCOL_BITS.responses) {
        items.push({
            key: 'responses',
            label: 'Responses',
            className: 'border-sky-500/25 bg-sky-500/12 text-sky-600 dark:text-sky-300',
        });
    }
    if (mask & PROTOCOL_BITS.anthropic) {
        items.push({
            key: 'anthropic',
            label: 'Anthropic',
            className: 'border-amber-500/25 bg-amber-500/12 text-amber-600 dark:text-amber-300',
        });
    }
    if (mask & PROTOCOL_BITS.image) {
        items.push({
            key: 'image',
            label: 'Image',
            className: 'border-violet-500/25 bg-violet-500/12 text-violet-600 dark:text-violet-300',
        });
    }
    return items;
}

export type VerdictTone = 'ok' | 'warn' | 'danger' | 'neutral';

export function verdictTone(verdict?: string): VerdictTone {
    switch (verdict) {
        case 'match':
            return 'ok';
        case 'same_family':
        case 'low_confidence':
            return 'warn';
        case 'mismatch':
        case 'not_model':
            return 'danger';
        default:
            return 'neutral';
    }
}

export const toneChipClass: Record<VerdictTone, string> = {
    ok: 'border-emerald-500/30 bg-emerald-500/12 text-emerald-600 dark:text-emerald-300',
    warn: 'border-amber-500/30 bg-amber-500/12 text-amber-600 dark:text-amber-300',
    danger: 'border-rose-500/30 bg-rose-500/12 text-rose-600 dark:text-rose-300',
    neutral: 'border-border/70 bg-muted/50 text-muted-foreground',
};

export const toneBarClass: Record<VerdictTone, string> = {
    ok: 'bg-emerald-500',
    warn: 'bg-amber-500',
    danger: 'bg-rose-500',
    neutral: 'bg-muted-foreground/60',
};

export const toneTextClass: Record<VerdictTone, string> = {
    ok: 'text-emerald-600 dark:text-emerald-300',
    warn: 'text-amber-600 dark:text-amber-300',
    danger: 'text-rose-600 dark:text-rose-300',
    neutral: 'text-muted-foreground',
};

export function errorMessage(error: unknown): string {
    if (error instanceof Error && error.message) return error.message;
    if (typeof error === 'string' && error) return error;
    return 'Request failed';
}

export const CAPABILITY_SUITE_ORDER = ['IFEval', 'SimpleBench', 'LiveBench', 'Cockpit', 'Manual'] as const;

export function capabilitySuiteTone(suite: string): string {
    switch (suite) {
        case 'IFEval':
            return 'border-sky-500/25 bg-sky-500/10 text-sky-600 dark:text-sky-300';
        case 'SimpleBench':
            return 'border-violet-500/25 bg-violet-500/10 text-violet-600 dark:text-violet-300';
        case 'LiveBench':
            return 'border-emerald-500/25 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300';
        case 'Cockpit':
            return 'border-amber-500/25 bg-amber-500/10 text-amber-600 dark:text-amber-300';
        default:
            return 'border-border/70 bg-muted/40 text-muted-foreground';
    }
}

export function capabilityVerdictTone(verdict?: string): VerdictTone {
    switch (verdict) {
        case 'excellent':
            return 'ok';
        case 'good':
            return 'ok';
        case 'average':
            return 'warn';
        case 'weak':
            return 'warn';
        case 'poor':
            return 'danger';
        default:
            return 'neutral';
    }
}

export function capabilityScoreTone(status?: string): VerdictTone {
    switch (status) {
        case 'passed':
            return 'ok';
        case 'partial':
            return 'warn';
        case 'failed':
        case 'invalid':
        case 'tooLong':
            return 'danger';
        default:
            return 'neutral';
    }
}
