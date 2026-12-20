import { SiteCredentialType, SitePlatform, type SiteAccount } from '@/api/site';

export type DerivedCheckinStatus = 'success' | 'failed' | 'idle' | 'disabled';

export const PLATFORM_LABEL_KEYS: Record<SitePlatform, string> = {
    [SitePlatform.NewAPI]: 'platforms.newApi',
    [SitePlatform.AnyRouter]: 'platforms.anyRouter',
    [SitePlatform.AgentRouter]: 'platforms.agentRouter',
    [SitePlatform.OneAPI]: 'platforms.oneApi',
    [SitePlatform.OneHub]: 'platforms.oneHub',
    [SitePlatform.DoneHub]: 'platforms.doneHub',
    [SitePlatform.Sub2API]: 'platforms.sub2api',
    [SitePlatform.API]: 'platforms.api',
};

export const CREDENTIAL_LABEL_KEYS: Record<SiteCredentialType, string> = {
    [SiteCredentialType.UsernamePassword]: 'credential.usernamePassword',
    [SiteCredentialType.AccessToken]: 'credential.accessToken',
    [SiteCredentialType.APIKey]: 'credential.apiKey',
};

export const PLATFORM_OPTIONS: SitePlatform[] = [
    SitePlatform.NewAPI,
    SitePlatform.AnyRouter,
    SitePlatform.AgentRouter,
    SitePlatform.OneAPI,
    SitePlatform.OneHub,
    SitePlatform.DoneHub,
    SitePlatform.Sub2API,
    SitePlatform.API,
];

export const ROUTE_TYPE_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
    { value: 'openai_chat', label: 'OpenAI Chat' },
    { value: 'openai_response', label: 'OpenAI Responses' },
    { value: 'anthropic', label: 'Anthropic' },
    { value: 'gemini', label: 'Gemini' },
    { value: 'volcengine', label: 'Volcengine' },
    { value: 'openai_embedding', label: 'OpenAI Embedding' },
];

export function platformLabelKey(platform: string): string {
    return PLATFORM_LABEL_KEYS[platform as SitePlatform] ?? platform;
}

export function credentialLabelKey(credentialType: string): string {
    return CREDENTIAL_LABEL_KEYS[credentialType as SiteCredentialType] ?? credentialType;
}

export function credentialOptionsForPlatform(platform: SitePlatform): SiteCredentialType[] {
    switch (platform) {
        case SitePlatform.Sub2API:
        case SitePlatform.API:
            return [SiteCredentialType.AccessToken, SiteCredentialType.APIKey];
        default:
            return [
                SiteCredentialType.AccessToken,
                SiteCredentialType.UsernamePassword,
                SiteCredentialType.APIKey,
            ];
    }
}

export function sitePlatformSupportsCheckin(platform: SitePlatform): boolean {
    switch (platform) {
        case SitePlatform.DoneHub:
        case SitePlatform.Sub2API:
        case SitePlatform.API:
            return false;
        default:
            return true;
    }
}

export function getErrorMessage(error: unknown, fallback: string): string {
    if (error instanceof Error && error.message.trim()) return error.message.trim();
    if (error && typeof error === 'object' && 'message' in error) {
        const message = (error as { message?: unknown }).message;
        if (typeof message === 'string' && message.trim()) return message.trim();
    }
    return fallback;
}

export function formatCurrency(value: number | null | undefined): string {
    const safe = typeof value === 'number' && Number.isFinite(value) ? value : 0;
    return `$${safe.toFixed(2)}`;
}

export function formatDateTime(value: string | null | undefined, neverLabel: string): string {
    if (!value) return neverLabel;
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getFullYear() <= 1) return neverLabel;
    return date.toLocaleString();
}

function happenedToday(value: string | null | undefined, now: Date): boolean {
    if (!value) return false;
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getFullYear() <= 1) return false;
    return (
        date.getFullYear() === now.getFullYear() &&
        date.getMonth() === now.getMonth() &&
        date.getDate() === now.getDate()
    );
}

// deriveCheckinStatus 按站点平台、启停与当天签到结果归类账号，供总览统计使用。
export function deriveCheckinStatus(
    site: { enabled: boolean; platform: SitePlatform },
    account: Pick<
        SiteAccount,
        'enabled' | 'auto_checkin' | 'last_checkin_at' | 'last_checkin_status'
    >,
    now = new Date(),
): DerivedCheckinStatus | null {
    if (!site.enabled || !account.enabled) return 'disabled';
    if (!sitePlatformSupportsCheckin(site.platform) || !account.auto_checkin) return null;
    if (!happenedToday(account.last_checkin_at, now)) return 'idle';

    switch (account.last_checkin_status) {
        case 'success':
            return 'success';
        case 'failed':
        case 'skipped':
            return 'failed';
        default:
            return 'idle';
    }
}

export function statusLabelKey(status: string): string {
    switch (status) {
        case 'success':
            return 'status.success';
        case 'partial':
            return 'status.partial';
        case 'failed':
            return 'status.failed';
        case 'skipped':
            return 'status.skipped';
        default:
            return 'status.idle';
    }
}
