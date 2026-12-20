import { useId, useState, type FormEvent } from 'react';
import { useTranslations } from 'use-intl';
import { Loader2, Plus, Wand2, X } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Switch } from '@/components/ui/switch';
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from '@/components/ui/accordion';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import {
    SitePlatform,
    useCreateSite,
    useDetectSitePlatform,
    useUpdateSite,
    type CustomHeader,
    type Site,
    type SiteCreateRequest,
    type SiteModelRouteType,
    type SiteRouteBaseURL,
} from '@/api/site';
import { Modal } from './Modal';
import { TagInput } from './TagInput';
import { translateSiteMessage } from './site-message';
import {
    PLATFORM_OPTIONS,
    ROUTE_TYPE_OPTIONS,
    getErrorMessage,
    platformLabelKey,
} from './site-utils';

type SiteFormState = {
    name: string;
    platform: SitePlatform | '';
    base_url: string;
    enabled: boolean;
    external_checkin_url: string;
    is_pinned: boolean;
    sort_order: string;
    global_weight: string;
    custom_header: CustomHeader[];
    route_base_urls: SiteRouteBaseURL[];
    tags: string[];
    default_route_type: SiteModelRouteType | '';
};

function createEmptyForm(): SiteFormState {
    return {
        name: '',
        platform: '',
        base_url: '',
        enabled: true,
        external_checkin_url: '',
        is_pinned: false,
        sort_order: '0',
        global_weight: '1',
        custom_header: [],
        route_base_urls: [],
        tags: [],
        default_route_type: '',
    };
}

function createFormFromSite(site: Site): SiteFormState {
    const defaultRouteType =
        site.default_route_type &&
        ROUTE_TYPE_OPTIONS.some((option) => option.value === site.default_route_type)
            ? (site.default_route_type as SiteModelRouteType)
            : '';
    return {
        name: site.name,
        platform: site.platform,
        base_url: site.base_url,
        enabled: site.enabled,
        external_checkin_url: site.external_checkin_url ?? '',
        is_pinned: site.is_pinned,
        sort_order: String(site.sort_order ?? 0),
        global_weight: String(site.global_weight > 0 ? site.global_weight : 1),
        custom_header: (site.custom_header ?? []).map((item) => ({ ...item })),
        route_base_urls: (site.route_base_urls ?? []).map((item) => ({ ...item })),
        tags: [...(site.tags ?? [])],
        default_route_type: defaultRouteType,
    };
}

function isValidHttpUrl(value: string): boolean {
    try {
        const parsed = new URL(value);
        return (parsed.protocol === 'http:' || parsed.protocol === 'https:') && !!parsed.host;
    } catch {
        return false;
    }
}

type SiteDialogProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    site: Site | null;
    allTags: string[];
};

export function SiteDialog({ open, onOpenChange, site, allTags }: SiteDialogProps) {
    const t = useTranslations('site.form');
    const tSite = useTranslations('site');
    const createSite = useCreateSite();
    const updateSite = useUpdateSite();
    const detectPlatform = useDetectSitePlatform();
    const formId = useId();

    const [form, setForm] = useState<SiteFormState>(() =>
        site ? createFormFromSite(site) : createEmptyForm(),
    );

    const isPending = createSite.isPending || updateSite.isPending;
    const detectPending = detectPlatform.isPending;

    const handleDetect = async () => {
        const url = form.base_url.trim();
        if (!url) {
            toast.error(t('errors.baseUrlRequired'));
            return;
        }
        if (!isValidHttpUrl(url)) {
            toast.error(t('errors.baseUrlInvalid'));
            return;
        }
        try {
            const result = await detectPlatform.mutateAsync(url);
            setForm((current) => ({
                ...current,
                platform: result.platform,
                default_route_type: result.default_route_type ?? current.default_route_type,
            }));
            toast.success(t('detected', { platform: tSite(platformLabelKey(result.platform)) }));
        } catch (error) {
            const message = translateSiteMessage(
                tSite,
                getErrorMessage(error, t('detectFailed')),
            );
            toast.error(message || t('detectFailed'));
        }
    };

    const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
        event.preventDefault();

        const name = form.name.trim();
        if (!name) {
            toast.error(t('errors.nameRequired'));
            return;
        }
        if (!form.platform) {
            toast.error(t('errors.platformRequired'));
            return;
        }
        const baseUrl = form.base_url.trim().replace(/\/+$/, '');
        if (!baseUrl) {
            toast.error(t('errors.baseUrlRequired'));
            return;
        }
        if (!isValidHttpUrl(baseUrl)) {
            toast.error(t('errors.baseUrlInvalid'));
            return;
        }

        const externalCheckinUrl = form.external_checkin_url.trim().replace(/\/+$/, '');
        if (externalCheckinUrl && !isValidHttpUrl(externalCheckinUrl)) {
            toast.error(t('errors.checkinUrlInvalid'));
            return;
        }

        const customHeader = form.custom_header
            .map((item) => ({
                header_key: item.header_key.trim(),
                header_value: item.header_value.trim(),
            }))
            .filter((item) => item.header_key || item.header_value);
        if (customHeader.some((item) => !item.header_key || !item.header_value)) {
            toast.error(t('errors.headerIncomplete'));
            return;
        }

        const routeBaseURLs = form.route_base_urls
            .map((item) => ({
                route_type: item.route_type.trim(),
                base_url: item.base_url.trim().replace(/\/+$/, ''),
            }))
            .filter((item) => item.route_type || item.base_url);
        if (routeBaseURLs.some((item) => !item.route_type || !item.base_url)) {
            toast.error(t('errors.routeIncomplete'));
            return;
        }
        const seenRouteTypes = new Set<string>();
        for (const item of routeBaseURLs) {
            if (seenRouteTypes.has(item.route_type)) {
                toast.error(t('errors.routeDuplicate'));
                return;
            }
            seenRouteTypes.add(item.route_type);
            if (!isValidHttpUrl(item.base_url)) {
                toast.error(t('errors.routeInvalid'));
                return;
            }
        }

        const parsedSortOrder = Math.trunc(Number(form.sort_order));
        const sortOrder = Number.isFinite(parsedSortOrder) ? Math.max(0, parsedSortOrder) : 0;
        const parsedWeight = Number(form.global_weight);
        const globalWeight = Number.isFinite(parsedWeight) && parsedWeight > 0 ? parsedWeight : 1;

        const payload: SiteCreateRequest = {
            name,
            platform: form.platform,
            base_url: baseUrl,
            enabled: form.enabled,
            external_checkin_url: externalCheckinUrl || null,
            is_pinned: form.is_pinned,
            sort_order: sortOrder,
            global_weight: globalWeight,
            custom_header: customHeader,
            route_base_urls: routeBaseURLs,
            default_route_type: form.default_route_type,
            tags: form.tags,
        };

        try {
            if (site) {
                await updateSite.mutateAsync({ id: site.id, ...payload });
                toast.success(tSite('toast.siteUpdated'));
            } else {
                await createSite.mutateAsync(payload);
                toast.success(tSite('toast.siteCreated'));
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
            title={site ? t('editTitle') : t('createTitle')}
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
                        disabled={isPending || detectPending}
                    >
                        {isPending
                            ? tSite('actions.saving')
                            : site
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
                        <span className="font-medium">{t('platform')}</span>
                        <Select
                            value={form.platform || ''}
                            onValueChange={(value) =>
                                setForm((current) => ({
                                    ...current,
                                    platform: value as SitePlatform,
                                }))
                            }
                            disabled={isPending}
                        >
                            <SelectTrigger className="w-full rounded-xl">
                                <SelectValue placeholder={t('platformPlaceholder')} />
                            </SelectTrigger>
                            <SelectContent className="rounded-xl">
                                {PLATFORM_OPTIONS.map((option) => (
                                    <SelectItem key={option} value={option} className="rounded-lg">
                                        {tSite(platformLabelKey(option))}
                                    </SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                    </div>
                </div>

                <div className="grid gap-2 text-sm">
                    <span className="font-medium">{t('baseUrl')}</span>
                    <div className="flex items-center gap-2">
                        <Input
                            value={form.base_url}
                            onChange={(event) =>
                                setForm((current) => ({
                                    ...current,
                                    base_url: event.target.value,
                                }))
                            }
                            placeholder={t('baseUrlPlaceholder')}
                            className="flex-1 rounded-xl"
                            disabled={isPending}
                        />
                        <Button
                            type="button"
                            variant="outline"
                            className="shrink-0 rounded-xl"
                            onClick={handleDetect}
                            disabled={isPending || detectPending}
                            title={t('detect')}
                        >
                            {detectPending ? (
                                <Loader2 className="size-4 animate-spin" />
                            ) : (
                                <Wand2 className="size-4" />
                            )}
                            <span className="hidden sm:inline">
                                {detectPending ? t('detecting') : t('detect')}
                            </span>
                        </Button>
                    </div>
                </div>

                <div className="grid gap-4 md:grid-cols-2">
                    <div className="grid gap-2 text-sm">
                        <span className="font-medium">{t('defaultRouteType')}</span>
                        <Select
                            value={form.default_route_type || 'auto'}
                            onValueChange={(value) =>
                                setForm((current) => ({
                                    ...current,
                                    default_route_type:
                                        value === 'auto' ? '' : (value as SiteModelRouteType),
                                }))
                            }
                            disabled={isPending}
                        >
                            <SelectTrigger className="w-full rounded-xl">
                                <SelectValue />
                            </SelectTrigger>
                            <SelectContent className="rounded-xl">
                                <SelectItem value="auto" className="rounded-lg">
                                    {t('defaultRouteTypeAuto')}
                                </SelectItem>
                                {ROUTE_TYPE_OPTIONS.map((option) => (
                                    <SelectItem
                                        key={option.value}
                                        value={option.value}
                                        className="rounded-lg"
                                    >
                                        {option.label}
                                    </SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                        <span className="text-xs text-muted-foreground">{t('defaultRouteTypeHint')}</span>
                    </div>

                    <label className="grid gap-2 text-sm">
                        <span className="font-medium">{t('externalCheckinUrl')}</span>
                        <Input
                            value={form.external_checkin_url}
                            onChange={(event) =>
                                setForm((current) => ({
                                    ...current,
                                    external_checkin_url: event.target.value,
                                }))
                            }
                            placeholder={t('externalCheckinUrlPlaceholder')}
                            className="rounded-xl"
                            disabled={isPending}
                        />
                        <span className="text-xs text-muted-foreground">
                            {t('externalCheckinUrlHint')}
                        </span>
                    </label>
                </div>

                <div className="grid gap-2 text-sm">
                    <span className="font-medium">{t('tags')}</span>
                    <TagInput
                        value={form.tags}
                        onChange={(tags) => setForm((current) => ({ ...current, tags }))}
                        suggestions={allTags}
                        placeholder={t('tagsPlaceholder')}
                    />
                    <span className="text-xs text-muted-foreground">{t('tagsHint')}</span>
                </div>

                <div className="flex items-center justify-between gap-4 rounded-xl border border-border/60 bg-muted/20 px-4 py-3">
                    <div>
                        <div className="text-sm font-medium">{t('enabled')}</div>
                        <div className="text-xs text-muted-foreground">{t('enabledHint')}</div>
                    </div>
                    <Switch
                        checked={form.enabled}
                        onCheckedChange={(checked) =>
                            setForm((current) => ({ ...current, enabled: checked }))
                        }
                        disabled={isPending}
                    />
                </div>

                <Accordion type="single" collapsible className="w-full rounded-xl border bg-card">
                    <AccordionItem value="advanced" className="border-none">
                        <AccordionTrigger className="rounded-xl px-4 py-3 text-sm font-medium hover:bg-muted/30 hover:no-underline">
                            {t('advanced')}
                        </AccordionTrigger>
                        <AccordionContent className="space-y-5 border-t px-4 pt-4 pb-4">
                            <div className="grid gap-4 md:grid-cols-3">
                                <label className="grid gap-2 text-sm">
                                    <span className="font-medium">{t('sortOrder')}</span>
                                    <Input
                                        type="number"
                                        min={0}
                                        step={1}
                                        value={form.sort_order}
                                        onChange={(event) =>
                                            setForm((current) => ({
                                                ...current,
                                                sort_order: event.target.value,
                                            }))
                                        }
                                        className="rounded-xl"
                                        disabled={isPending}
                                    />
                                </label>
                                <label className="grid gap-2 text-sm">
                                    <span className="font-medium">{t('globalWeight')}</span>
                                    <Input
                                        type="number"
                                        min={0}
                                        step="0.1"
                                        value={form.global_weight}
                                        onChange={(event) =>
                                            setForm((current) => ({
                                                ...current,
                                                global_weight: event.target.value,
                                            }))
                                        }
                                        className="rounded-xl"
                                        disabled={isPending}
                                    />
                                </label>
                                <div className="flex items-center justify-between gap-3 rounded-xl border border-border/60 bg-muted/20 px-3 py-2 md:self-end">
                                    <span className="text-sm font-medium">{t('pin')}</span>
                                    <Switch
                                        checked={form.is_pinned}
                                        onCheckedChange={(checked) =>
                                            setForm((current) => ({
                                                ...current,
                                                is_pinned: checked,
                                            }))
                                        }
                                        disabled={isPending}
                                    />
                                </div>
                            </div>

                            <div className="space-y-2">
                                <div className="flex items-center justify-between gap-2">
                                    <span className="text-sm font-medium">
                                        {t('customHeaders')}
                                        {form.custom_header.length > 0
                                            ? ` (${form.custom_header.length})`
                                            : ''}
                                    </span>
                                    <Button
                                        type="button"
                                        variant="ghost"
                                        size="sm"
                                        className="h-7 rounded-lg px-2 text-xs text-muted-foreground"
                                        onClick={() =>
                                            setForm((current) => ({
                                                ...current,
                                                custom_header: [
                                                    ...current.custom_header,
                                                    { header_key: '', header_value: '' },
                                                ],
                                            }))
                                        }
                                        disabled={isPending}
                                    >
                                        <Plus className="size-3.5" />
                                        {t('customHeadersAdd')}
                                    </Button>
                                </div>
                                <p className="text-xs text-muted-foreground">
                                    {t('customHeadersHint')}
                                </p>
                                {form.custom_header.length === 0 ? (
                                    <p className="rounded-xl border border-dashed border-border/70 px-3 py-2 text-xs text-muted-foreground">
                                        {t('customHeadersEmpty')}
                                    </p>
                                ) : (
                                    <div className="space-y-2">
                                        {form.custom_header.map((item, index) => (
                                            <div
                                                key={`site-hdr-${index}`}
                                                className="flex items-center gap-2"
                                            >
                                                <Input
                                                    value={item.header_key}
                                                    onChange={(event) =>
                                                        setForm((current) => ({
                                                            ...current,
                                                            custom_header:
                                                                current.custom_header.map(
                                                                    (header, headerIndex) =>
                                                                        headerIndex === index
                                                                            ? {
                                                                                  ...header,
                                                                                  header_key:
                                                                                      event.target.value,
                                                                              }
                                                                            : header,
                                                                ),
                                                        }))
                                                    }
                                                    placeholder={t('headerKeyPlaceholder')}
                                                    className="flex-1 rounded-xl"
                                                    disabled={isPending}
                                                />
                                                <Input
                                                    value={item.header_value}
                                                    onChange={(event) =>
                                                        setForm((current) => ({
                                                            ...current,
                                                            custom_header:
                                                                current.custom_header.map(
                                                                    (header, headerIndex) =>
                                                                        headerIndex === index
                                                                            ? {
                                                                                  ...header,
                                                                                  header_value:
                                                                                      event.target.value,
                                                                              }
                                                                            : header,
                                                                ),
                                                        }))
                                                    }
                                                    placeholder={t('headerValuePlaceholder')}
                                                    className="flex-1 rounded-xl"
                                                    disabled={isPending}
                                                />
                                                <Button
                                                    type="button"
                                                    variant="ghost"
                                                    size="icon-sm"
                                                    className="shrink-0 rounded-lg text-muted-foreground hover:text-destructive"
                                                    onClick={() =>
                                                        setForm((current) => ({
                                                            ...current,
                                                            custom_header:
                                                                current.custom_header.filter(
                                                                    (_, headerIndex) =>
                                                                        headerIndex !== index,
                                                                ),
                                                        }))
                                                    }
                                                    disabled={isPending}
                                                    aria-label={t('remove')}
                                                    title={t('remove')}
                                                >
                                                    <X className="size-4" />
                                                </Button>
                                            </div>
                                        ))}
                                    </div>
                                )}
                            </div>

                            <div className="space-y-2">
                                <div className="flex items-center justify-between gap-2">
                                    <span className="text-sm font-medium">
                                        {t('routeBaseUrls')}
                                        {form.route_base_urls.length > 0
                                            ? ` (${form.route_base_urls.length})`
                                            : ''}
                                    </span>
                                    <Button
                                        type="button"
                                        variant="ghost"
                                        size="sm"
                                        className="h-7 rounded-lg px-2 text-xs text-muted-foreground"
                                        onClick={() =>
                                            setForm((current) => ({
                                                ...current,
                                                route_base_urls: [
                                                    ...current.route_base_urls,
                                                    {
                                                        route_type: 'openai_chat',
                                                        base_url: '',
                                                    },
                                                ],
                                            }))
                                        }
                                        disabled={isPending}
                                    >
                                        <Plus className="size-3.5" />
                                        {t('routeBaseUrlsAdd')}
                                    </Button>
                                </div>
                                <p className="text-xs text-muted-foreground">
                                    {t('routeBaseUrlsHint')}
                                </p>
                                {form.route_base_urls.length === 0 ? (
                                    <p className="rounded-xl border border-dashed border-border/70 px-3 py-2 text-xs text-muted-foreground">
                                        {t('routeBaseUrlsEmpty')}
                                    </p>
                                ) : (
                                    <div className="space-y-2">
                                        {form.route_base_urls.map((item, index) => (
                                            <div
                                                key={`site-route-${index}`}
                                                className="flex items-center gap-2"
                                            >
                                                <Select
                                                    value={item.route_type || undefined}
                                                    onValueChange={(value) =>
                                                        setForm((current) => ({
                                                            ...current,
                                                            route_base_urls:
                                                                current.route_base_urls.map(
                                                                    (route, routeIndex) =>
                                                                        routeIndex === index
                                                                            ? {
                                                                                  ...route,
                                                                                  route_type: value,
                                                                              }
                                                                            : route,
                                                                ),
                                                        }))
                                                    }
                                                    disabled={isPending}
                                                >
                                                    <SelectTrigger className="w-36 shrink-0 rounded-xl sm:w-44">
                                                        <SelectValue
                                                            placeholder={t('routeTypePlaceholder')}
                                                        />
                                                    </SelectTrigger>
                                                    <SelectContent className="rounded-xl">
                                                        {ROUTE_TYPE_OPTIONS.map((option) => (
                                                            <SelectItem
                                                                key={option.value}
                                                                value={option.value}
                                                                className="rounded-lg"
                                                            >
                                                                {option.label}
                                                            </SelectItem>
                                                        ))}
                                                    </SelectContent>
                                                </Select>
                                                <Input
                                                    value={item.base_url}
                                                    onChange={(event) =>
                                                        setForm((current) => ({
                                                            ...current,
                                                            route_base_urls:
                                                                current.route_base_urls.map(
                                                                    (route, routeIndex) =>
                                                                        routeIndex === index
                                                                            ? {
                                                                                  ...route,
                                                                                  base_url:
                                                                                      event.target.value,
                                                                              }
                                                                            : route,
                                                                ),
                                                        }))
                                                    }
                                                    placeholder={t('routeBaseUrlPlaceholder')}
                                                    className="flex-1 rounded-xl"
                                                    disabled={isPending}
                                                />
                                                <Button
                                                    type="button"
                                                    variant="ghost"
                                                    size="icon-sm"
                                                    className="shrink-0 rounded-lg text-muted-foreground hover:text-destructive"
                                                    onClick={() =>
                                                        setForm((current) => ({
                                                            ...current,
                                                            route_base_urls:
                                                                current.route_base_urls.filter(
                                                                    (_, routeIndex) =>
                                                                        routeIndex !== index,
                                                                ),
                                                        }))
                                                    }
                                                    disabled={isPending}
                                                    aria-label={t('remove')}
                                                    title={t('remove')}
                                                >
                                                    <X className="size-4" />
                                                </Button>
                                            </div>
                                        ))}
                                    </div>
                                )}
                            </div>
                        </AccordionContent>
                    </AccordionItem>
                </Accordion>
            </form>
        </Modal>
    );
}
