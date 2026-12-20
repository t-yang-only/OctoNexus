import { useId, useMemo, useState, type FormEvent } from 'react';
import { useTranslations } from 'use-intl';
import { CalendarCheck2, RefreshCw, UserRound } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import {
    SiteCredentialType,
    SitePlatform,
    useCreateSiteAccount,
    useUpdateSiteAccount,
    type Site,
    type SiteAccount,
    type SiteAccountCreateRequest,
} from '@/api/site';
import { Modal } from './Modal';
import { translateSiteMessage } from './site-message';
import {
    credentialLabelKey,
    credentialOptionsForPlatform,
    getErrorMessage,
    platformLabelKey,
    sitePlatformSupportsCheckin,
} from './site-utils';

type AccountFormState = {
    name: string;
    credential_type: SiteCredentialType;
    username: string;
    password: string;
    access_token: string;
    api_key: string;
    refresh_token: string;
    token_expires_at: string;
    enabled: boolean;
    auto_sync: boolean;
    auto_checkin: boolean;
    random_checkin: boolean;
    checkin_interval_hours: string;
    checkin_random_window_minutes: string;
};

function createEmptyAccountForm(site: Site): AccountFormState {
    const options = credentialOptionsForPlatform(site.platform);
    return {
        name: '',
        credential_type: options[0] ?? SiteCredentialType.AccessToken,
        username: '',
        password: '',
        access_token: '',
        api_key: '',
        refresh_token: '',
        token_expires_at: '',
        enabled: true,
        auto_sync: true,
        auto_checkin: sitePlatformSupportsCheckin(site.platform),
        random_checkin: false,
        checkin_interval_hours: '24',
        checkin_random_window_minutes: '120',
    };
}

function createAccountForm(account: SiteAccount): AccountFormState {
    return {
        name: account.name,
        credential_type: account.credential_type,
        username: account.username ?? '',
        password: account.password ?? '',
        access_token: account.access_token ?? '',
        api_key: account.api_key ?? '',
        refresh_token: account.refresh_token ?? '',
        token_expires_at: account.token_expires_at > 0 ? String(account.token_expires_at) : '',
        enabled: account.enabled,
        auto_sync: account.auto_sync,
        auto_checkin: account.auto_checkin,
        random_checkin: account.random_checkin,
        checkin_interval_hours: String(account.checkin_interval_hours || 24),
        checkin_random_window_minutes: String(
            account.checkin_random_window_minutes >= 0
                ? account.checkin_random_window_minutes
                : 120,
        ),
    };
}

function parseTokenExpiresAt(value: string): number | null {
    const trimmed = value.trim();
    if (!trimmed) return 0;
    if (/^\d+$/.test(trimmed)) {
        const parsed = Number(trimmed);
        if (!Number.isFinite(parsed) || parsed <= 0) return null;
        return parsed < 1_000_000_000_000 ? Math.trunc(parsed * 1000) : Math.trunc(parsed);
    }
    const parsed = Date.parse(trimmed);
    if (!Number.isFinite(parsed) || parsed <= 0) return null;
    return Math.trunc(parsed);
}

type AccountDialogProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    site: Site;
    account: SiteAccount | null;
};

export function AccountDialog({ open, onOpenChange, site, account }: AccountDialogProps) {
    const t = useTranslations('site.accountForm');
    const tSite = useTranslations('site');
    const createSiteAccount = useCreateSiteAccount();
    const updateSiteAccount = useUpdateSiteAccount();
    const formId = useId();

    const [form, setForm] = useState<AccountFormState>(() =>
        account ? createAccountForm(account) : createEmptyAccountForm(site),
    );

    const isPending = createSiteAccount.isPending || updateSiteAccount.isPending;
    const supportsCheckin = sitePlatformSupportsCheckin(site.platform);
    const credentialOptions = useMemo(() => {
        const base = credentialOptionsForPlatform(site.platform);
        if (account && !base.includes(account.credential_type)) {
            return [account.credential_type, ...base];
        }
        if (!base.includes(form.credential_type)) {
            return [form.credential_type, ...base];
        }
        return base;
    }, [account, form.credential_type, site.platform]);

    const isUsernamePassword = form.credential_type === SiteCredentialType.UsernamePassword;
    const isAccessToken = form.credential_type === SiteCredentialType.AccessToken;
    const isAPIKey = form.credential_type === SiteCredentialType.APIKey;
    const isAgentRouter = site.platform === SitePlatform.AgentRouter;
    const showLoginFields = isUsernamePassword || (isAccessToken && isAgentRouter);

    const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
        event.preventDefault();

        const name = form.name.trim();
        if (!name) {
            toast.error(t('errors.nameRequired'));
            return;
        }

        const keepLogin = showLoginFields;
        const username = keepLogin ? form.username.trim() : '';
        const password = keepLogin ? form.password.trim() : '';
        if (isUsernamePassword && (!username || !password)) {
            toast.error(t('errors.usernamePasswordRequired'));
            return;
        }
        if (isAccessToken && !form.access_token.trim()) {
            toast.error(t('errors.accessTokenRequired'));
            return;
        }
        if (isAPIKey && !form.api_key.trim()) {
            toast.error(t('errors.apiKeyRequired'));
            return;
        }

        let tokenExpiresAt = 0;
        if (isAccessToken) {
            const parsedExpiresAt = parseTokenExpiresAt(form.token_expires_at);
            if (parsedExpiresAt === null) {
                toast.error(t('errors.tokenExpiresAtInvalid'));
                return;
            }
            tokenExpiresAt = parsedExpiresAt;
        }

        const intervalHours = Number(form.checkin_interval_hours);
        if (
            !Number.isInteger(intervalHours) ||
            intervalHours < 1 ||
            intervalHours > 720
        ) {
            toast.error(t('errors.intervalInvalid'));
            return;
        }
        const randomWindowMinutes = Number(form.checkin_random_window_minutes);
        if (
            !Number.isInteger(randomWindowMinutes) ||
            randomWindowMinutes < 0 ||
            randomWindowMinutes > 1440
        ) {
            toast.error(t('errors.windowInvalid'));
            return;
        }

        const payload: SiteAccountCreateRequest = {
            site_id: site.id,
            name,
            credential_type: form.credential_type,
            username,
            password,
            access_token: isAccessToken ? form.access_token.trim() : '',
            api_key: isAPIKey ? form.api_key.trim() : '',
            refresh_token: isAccessToken ? form.refresh_token.trim() : '',
            token_expires_at: tokenExpiresAt,
            enabled: form.enabled,
            auto_sync: form.auto_sync,
            auto_checkin: supportsCheckin ? form.auto_checkin : false,
            random_checkin: supportsCheckin ? form.random_checkin && form.auto_checkin : false,
            checkin_interval_hours: intervalHours,
            checkin_random_window_minutes: randomWindowMinutes,
        };

        try {
            if (account) {
                const { site_id: _siteId, ...updatePayload } = payload;
                void _siteId;
                await updateSiteAccount.mutateAsync({ id: account.id, ...updatePayload });
                toast.success(tSite('toast.accountUpdated'));
            } else {
                await createSiteAccount.mutateAsync(payload);
                toast.success(tSite('toast.accountCreated'));
            }
            onOpenChange(false);
        } catch (error) {
            const message = translateSiteMessage(tSite, getErrorMessage(error, tSite('errors.generic')));
            toast.error(message || tSite('errors.generic'));
        }
    };

    return (
        <Modal
            open={open}
            onOpenChange={onOpenChange}
            title={account ? t('editTitle') : t('createTitle')}
            description={`${site.name} · ${tSite(platformLabelKey(site.platform))}`}
            closeLabel={tSite('actions.close')}
            footer={
                <>
                    <Button
                        type="button"
                        variant="outline"
                        className="rounded-xl sm:min-w-24"
                        onClick={() => onOpenChange(false)}
                    >
                        {tSite('actions.cancel')}
                    </Button>
                    <Button
                        type="submit"
                        form={formId}
                        className="rounded-xl sm:min-w-28"
                        disabled={isPending}
                    >
                        {isPending
                            ? tSite('actions.saving')
                            : account
                                ? tSite('actions.save')
                                : tSite('actions.create')}
                    </Button>
                </>
            }
        >
            <form id={formId} onSubmit={handleSubmit} className="space-y-5">
                <div className="grid gap-4 md:grid-cols-2">
                    <label className="grid gap-2 text-sm">
                        <span className="font-medium">{t('name')}</span>
                        <Input
                            value={form.name}
                            onChange={(event) =>
                                setForm((current) => ({ ...current, name: event.target.value }))
                            }
                            placeholder={t('namePlaceholder')}
                            className="rounded-xl"
                            disabled={isPending}
                        />
                    </label>

                    <div className="grid gap-2 text-sm">
                        <span className="font-medium">{t('credentialType')}</span>
                        <Select
                            value={form.credential_type}
                            onValueChange={(value) =>
                                setForm((current) => ({
                                    ...current,
                                    credential_type: value as SiteCredentialType,
                                }))
                            }
                            disabled={isPending}
                        >
                            <SelectTrigger className="w-full rounded-xl">
                                <SelectValue />
                            </SelectTrigger>
                            <SelectContent className="rounded-xl">
                                {credentialOptions.map((option) => (
                                    <SelectItem key={option} value={option} className="rounded-lg">
                                        {tSite(credentialLabelKey(option))}
                                    </SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                    </div>
                </div>

                {showLoginFields ? (
                    <div className="space-y-3">
                        <div className="grid gap-4 md:grid-cols-2">
                            <label className="grid gap-2 text-sm">
                                <span className="font-medium">{t('username')}</span>
                                <Input
                                    value={form.username}
                                    onChange={(event) =>
                                        setForm((current) => ({
                                            ...current,
                                            username: event.target.value,
                                        }))
                                    }
                                    placeholder={t('usernamePlaceholder')}
                                    className="rounded-xl"
                                    disabled={isPending}
                                    autoComplete="off"
                                />
                            </label>
                            <label className="grid gap-2 text-sm">
                                <span className="font-medium">{t('password')}</span>
                                <Input
                                    type="password"
                                    value={form.password}
                                    onChange={(event) =>
                                        setForm((current) => ({
                                            ...current,
                                            password: event.target.value,
                                        }))
                                    }
                                    placeholder={t('passwordPlaceholder')}
                                    className="rounded-xl"
                                    disabled={isPending}
                                    autoComplete="new-password"
                                />
                            </label>
                        </div>
                        {isAccessToken && isAgentRouter ? (
                            <p className="text-xs text-muted-foreground">{t('agentRouterHint')}</p>
                        ) : null}
                    </div>
                ) : null}

                {isAccessToken ? (
                    <div className="space-y-3">
                        <label className="grid gap-2 text-sm">
                            <span className="font-medium">{t('accessToken')}</span>
                            <Input
                                value={form.access_token}
                                onChange={(event) =>
                                    setForm((current) => ({
                                        ...current,
                                        access_token: event.target.value,
                                    }))
                                }
                                placeholder={t('accessTokenPlaceholder')}
                                className="rounded-xl"
                                disabled={isPending}
                                autoComplete="off"
                            />
                        </label>
                        <div className="grid gap-4 md:grid-cols-2">
                            <label className="grid gap-2 text-sm">
                                <span className="font-medium">{t('refreshToken')}</span>
                                <Input
                                    value={form.refresh_token}
                                    onChange={(event) =>
                                        setForm((current) => ({
                                            ...current,
                                            refresh_token: event.target.value,
                                        }))
                                    }
                                    placeholder={t('refreshTokenPlaceholder')}
                                    className="rounded-xl"
                                    disabled={isPending}
                                    autoComplete="off"
                                />
                            </label>
                            <label className="grid gap-2 text-sm">
                                <span className="font-medium">{t('tokenExpiresAt')}</span>
                                <Input
                                    value={form.token_expires_at}
                                    onChange={(event) =>
                                        setForm((current) => ({
                                            ...current,
                                            token_expires_at: event.target.value,
                                        }))
                                    }
                                    placeholder={t('tokenExpiresAtPlaceholder')}
                                    className="rounded-xl"
                                    disabled={isPending}
                                    autoComplete="off"
                                />
                            </label>
                        </div>
                        <p className="text-xs text-muted-foreground">
                            {t('refreshTokenHint')} {t('tokenExpiresAtHint')}
                        </p>
                    </div>
                ) : null}

                {isAPIKey ? (
                    <label className="grid gap-2 text-sm">
                        <span className="font-medium">{t('apiKey')}</span>
                        <Input
                            value={form.api_key}
                            onChange={(event) =>
                                setForm((current) => ({
                                    ...current,
                                    api_key: event.target.value,
                                }))
                            }
                            placeholder={t('apiKeyPlaceholder')}
                            className="rounded-xl"
                            disabled={isPending}
                            autoComplete="off"
                        />
                    </label>
                ) : null}

                <div className="space-y-4 rounded-xl border border-border/50 bg-muted/20 p-4">
                    <div className="text-sm font-medium">{t('flags')}</div>
                    <div className="grid gap-x-6 gap-y-3 md:grid-cols-2">
                        <label className="flex cursor-pointer items-center justify-between gap-3">
                            <span className="flex items-center gap-2 text-sm text-card-foreground">
                                <UserRound className="size-4 text-muted-foreground" />
                                {t('enabled')}
                            </span>
                            <Switch
                                checked={form.enabled}
                                onCheckedChange={(checked) =>
                                    setForm((current) => ({ ...current, enabled: checked }))
                                }
                                disabled={isPending}
                            />
                        </label>
                        <label className="flex cursor-pointer items-center justify-between gap-3">
                            <span className="flex items-center gap-2 text-sm text-card-foreground">
                                <RefreshCw className="size-4 text-muted-foreground" />
                                {t('autoSync')}
                            </span>
                            <Switch
                                checked={form.auto_sync}
                                onCheckedChange={(checked) =>
                                    setForm((current) => ({ ...current, auto_sync: checked }))
                                }
                                disabled={isPending}
                            />
                        </label>
                        <label className="flex cursor-pointer items-center justify-between gap-3">
                            <span className="flex items-center gap-2 text-sm text-card-foreground">
                                <CalendarCheck2 className="size-4 text-muted-foreground" />
                                {t('autoCheckin')}
                            </span>
                            <Switch
                                checked={form.auto_checkin}
                                onCheckedChange={(checked) =>
                                    setForm((current) => ({
                                        ...current,
                                        auto_checkin: checked,
                                        random_checkin: checked ? current.random_checkin : false,
                                    }))
                                }
                                disabled={isPending || !supportsCheckin}
                            />
                        </label>
                        <label className="flex cursor-pointer items-center justify-between gap-3">
                            <span className="flex items-center gap-2 text-sm text-card-foreground">
                                <CalendarCheck2 className="size-4 text-muted-foreground" />
                                <span>
                                    {t('randomCheckin')}
                                    <span className="block text-xs text-muted-foreground">
                                        {t('randomCheckinHint')}
                                    </span>
                                </span>
                            </span>
                            <Switch
                                checked={form.random_checkin}
                                onCheckedChange={(checked) =>
                                    setForm((current) => ({ ...current, random_checkin: checked }))
                                }
                                disabled={isPending || !supportsCheckin || !form.auto_checkin}
                            />
                        </label>
                    </div>

                    {!supportsCheckin ? (
                        <p className="text-xs text-muted-foreground">
                            {tSite('status.checkinUnsupported')}
                        </p>
                    ) : null}

                    {form.auto_checkin && supportsCheckin ? (
                        <div className="grid gap-4 border-t border-border/50 pt-4 md:grid-cols-2">
                            <label className="grid gap-2 text-sm">
                                <span className="font-medium">{t('intervalHours')}</span>
                                <Input
                                    type="number"
                                    min={1}
                                    max={720}
                                    step={1}
                                    value={form.checkin_interval_hours}
                                    onChange={(event) =>
                                        setForm((current) => ({
                                            ...current,
                                            checkin_interval_hours: event.target.value,
                                        }))
                                    }
                                    placeholder="24"
                                    className="rounded-xl"
                                    disabled={isPending}
                                />
                                <span className="text-xs text-muted-foreground">
                                    {t('intervalHint')}
                                </span>
                            </label>
                            <label className="grid gap-2 text-sm">
                                <span className="font-medium">{t('randomWindowMinutes')}</span>
                                <Input
                                    type="number"
                                    min={0}
                                    max={1440}
                                    step={1}
                                    value={form.checkin_random_window_minutes}
                                    onChange={(event) =>
                                        setForm((current) => ({
                                            ...current,
                                            checkin_random_window_minutes: event.target.value,
                                        }))
                                    }
                                    placeholder="120"
                                    className="rounded-xl"
                                    disabled={isPending || !form.random_checkin}
                                />
                                <span className="text-xs text-muted-foreground">
                                    {t('windowHint')}
                                </span>
                            </label>
                        </div>
                    ) : null}
                </div>
            </form>
        </Modal>
    );
}
