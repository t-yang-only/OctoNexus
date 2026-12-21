import { AlertCircle, RefreshCw, Wallet } from 'lucide-react';
import { useLocale, useTranslations } from 'use-intl';
import { useChannelBalances, type ChannelBalance } from '@/api/channel';
import { IconButton } from '@/components/common/IconButton';
import { cn } from '@/lib/utils';

const KNOWN_PROVIDERS = new Set(['moonshot', 'deepseek', 'siliconflow', 'openrouter']);

// detectBalanceProvider 与后端 DetectProvider 同一口径：只按主机名后缀识别支持余额查询的服务商。
// 未识别为受支持服务商时不发起余额请求，避免对普通渠道产生无谓的网络调用。
export function detectBalanceProvider(baseUrl: string): string {
    const raw = baseUrl.trim().replace(/##$/, '').replace(/#$/, '');
    if (!raw) return '';
    let host = '';
    try {
        host = new URL(raw.includes('://') ? raw : `https://${raw}`).hostname.toLowerCase().replace(/\.$/, '');
    } catch {
        return '';
    }
    if (host === 'moonshot.cn' || host.endsWith('.moonshot.cn')) return 'moonshot';
    if (host === 'deepseek.com' || host.endsWith('.deepseek.com')) return 'deepseek';
    if (host === 'siliconflow.cn' || host.endsWith('.siliconflow.cn')) return 'siliconflow';
    if (host === 'openrouter.ai' || host.endsWith('.openrouter.ai')) return 'openrouter';
    return '';
}

// formatBalanceAmount 按币种与界面语言格式化金额；币种缺省或非法时退回数字加币种代码。
function formatBalanceAmount(value: number, currency: string, locale: string): string {
    const safe = Number.isFinite(value) ? value : 0;
    const code = currency.trim().toUpperCase();
    if (code) {
        try {
            return new Intl.NumberFormat(locale, {
                style: 'currency',
                currency: code,
                minimumFractionDigits: 2,
                maximumFractionDigits: 4,
            }).format(safe);
        } catch {
            // 非法币种代码走下方兜底。
        }
    }
    return code ? `${safe.toFixed(2)} ${code}` : safe.toFixed(2);
}

function formatCheckedAt(unixSeconds: number, locale: string): string {
    if (!unixSeconds) return '';
    try {
        return new Intl.DateTimeFormat(locale, {
            hour: '2-digit',
            minute: '2-digit',
            second: '2-digit',
            hourCycle: 'h23',
        }).format(new Date(unixSeconds * 1000));
    } catch {
        return '';
    }
}

// ChannelBalancePanel 展示已保存渠道下各凭据的服务商余额。
// 仅对支持余额查询的服务商发起请求；接口返回全部不支持或无凭据时整个面板隐藏。
export function ChannelBalancePanel({ channelId, baseUrl }: {
    channelId?: number;
    baseUrl: string;
}) {
    const supported = detectBalanceProvider(baseUrl) !== '';
    const enabled = supported && channelId !== undefined && channelId > 0;
    const query = useChannelBalances(channelId, enabled);
    const t = useTranslations('channel.balance');
    const locale = useLocale();

    if (!enabled) return null;

    const balances = query.data;
    if (balances && (balances.length === 0 || balances.every((item) => !item.supported))) {
        return null;
    }

    const provider = balances?.find((item) => item.provider)?.provider ?? detectBalanceProvider(baseUrl);
    const providerKey = `providers.${provider}`;
    const providerLabel = provider
        ? (KNOWN_PROVIDERS.has(provider) ? t(providerKey) : provider)
        : '';
    const checkedAt = balances?.reduce((latest, item) => Math.max(latest, item.checked_at), 0) ?? 0;
    const checkedAtLabel = formatCheckedAt(checkedAt, locale);
    const errorMessage = query.isError
        ? (query.error instanceof Error ? query.error.message : String(query.error))
        : '';

    return (
        <section className="shrink-0 space-y-2 rounded-xl border border-border bg-muted/20 p-2.5">
            <div className="flex items-center gap-2">
                <Wallet className="size-3.5 shrink-0 text-primary" />
                <span className="text-xs font-medium">{t('title')}</span>
                {providerLabel && (
                    <span className="rounded-full bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                        {providerLabel}
                    </span>
                )}
                {checkedAtLabel && (
                    <span className="truncate text-[10px] tabular-nums text-muted-foreground">
                        {t('checkedAt', { time: checkedAtLabel })}
                    </span>
                )}
                <IconButton
                    onClick={() => query.refetch()}
                    disabled={query.isFetching}
                    className="ml-auto size-6 shrink-0"
                    tip={t('refresh')}
                >
                    <RefreshCw className={cn('size-3.5', query.isFetching && 'animate-spin')} />
                </IconButton>
            </div>

            {query.isPending ? (
                <div className="space-y-1.5" aria-label={t('title')}>
                    <div className="h-7 animate-pulse rounded-lg bg-muted" />
                    <div className="h-7 animate-pulse rounded-lg bg-muted/70" />
                </div>
            ) : errorMessage ? (
                <p className="flex items-start gap-1.5 text-[11px] text-destructive break-all">
                    <AlertCircle className="mt-px size-3.5 shrink-0" />
                    <span>{errorMessage}</span>
                </p>
            ) : (
                <ul className="max-h-36 space-y-1 overflow-y-auto overscroll-contain">
                    {(balances ?? []).map((item) => (
                        <BalanceRow key={item.key_id} item={item} />
                    ))}
                </ul>
            )}
        </section>
    );
}

function BalanceRow({ item }: { item: ChannelBalance }) {
    const t = useTranslations('channel.balance');
    const locale = useLocale();
    const success = item.enabled && item.supported && item.message === '';
    const statusText = !item.enabled
        ? t('keyDisabled')
        : !item.supported
            ? t('unsupported')
            : item.message;

    return (
        <li className={cn(
            'flex flex-wrap items-center gap-x-2 gap-y-0.5 rounded-lg border border-border/70 bg-background/80 px-2 py-1 text-xs',
            !item.enabled && 'opacity-60',
        )}>
            <span className="max-w-36 truncate font-medium">{item.key_name}</span>
            {success ? (
                <>
                    <span className="ml-auto shrink-0 font-semibold tabular-nums">
                        {formatBalanceAmount(item.balance, item.currency, locale)}
                    </span>
                    {item.used > 0 && (
                        <span className="w-full text-right text-[10px] tabular-nums text-muted-foreground">
                            {t('usedOfTotal', {
                                used: formatBalanceAmount(item.used, item.currency, locale),
                                total: formatBalanceAmount(item.total, item.currency, locale),
                            })}
                        </span>
                    )}
                </>
            ) : (
                <span className={cn(
                    'ml-auto min-w-0 flex-1 text-right text-[11px] break-all',
                    item.enabled ? 'text-destructive' : 'text-muted-foreground',
                )}>
                    {statusText}
                </span>
            )}
        </li>
    );
}
