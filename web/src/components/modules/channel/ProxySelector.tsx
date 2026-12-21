import { useMemo, useState } from 'react';
import { AlertTriangle, Check, ChevronDown, Globe, Layers, Search, Server, X } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useProxyNodes, type ProxyGroup, type ProxyNode } from '@/api/proxy';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { cn } from '@/lib/utils';

export interface ProxyTargetSummary {
    label: string;
    missing: boolean;
    kind: 'node' | 'group' | 'unknown';
    region?: string;
    exitIp?: string;
    latencyMs?: number;
}

// resolveProxyTargetSummary 在渠道/Key 列表中把 proxy_target 解析为人类可读名称与失效标记。
export function resolveProxyTargetSummary(
    target: string | undefined,
    nodes: ProxyNode[],
    groups: ProxyGroup[],
): ProxyTargetSummary | null {
    const trimmed = (target ?? '').trim();
    if (!trimmed) return null;
    if (trimmed.startsWith('group:')) {
        const grp = groups.find((g) => g.target === trimmed);
        if (!grp) {
            return { label: trimmed.replace(/^group:/, ''), missing: true, kind: 'group' };
        }
        return { label: grp.name, missing: false, kind: 'group', region: grp.region };
    }
    if (trimmed.startsWith('node:')) {
        const node = nodes.find((n) => n.target === trimmed);
        if (!node) {
            return { label: trimmed.replace(/^node:/, ''), missing: true, kind: 'node' };
        }
        return {
            label: node.name,
            missing: node.status !== 'active',
            kind: 'node',
            region: node.region,
            exitIp: node.last_exit_ip,
            latencyMs: node.last_latency_ms,
        };
    }
    return { label: trimmed, missing: true, kind: 'unknown' };
}

interface ProxySelectorProps {
    level: 'channel' | 'key';
    mode: string;
    manualUrl: string;
    target: string;
    fallback: string;
    onChange: (patch: {
        proxy_mode?: string;
        proxy_url?: string;
        proxy_target?: string;
        proxy_fallback?: string;
    }) => void;
    compact?: boolean;
}

// ProxySelector 为渠道和单个 Key 提供统一的代理配置控件（支持直连/系统代理/手动 URL/订阅节点与自动容灾组）。
export function ProxySelector({
    level,
    mode,
    manualUrl,
    target,
    fallback,
    onChange,
    compact = false,
}: ProxySelectorProps) {
    const t = useTranslations('proxy.selector');
    const { data: pool } = useProxyNodes(true);
    const nodes = useMemo(() => pool?.nodes ?? [], [pool]);
    const groups = useMemo(() => pool?.groups ?? [], [pool]);

    const [pickerOpen, setPickerOpen] = useState(false);
    const [search, setSearch] = useState('');

    const normalizedMode = mode || (level === 'key' ? 'inherit' : 'direct');
    const normalizedFallback = fallback || (level === 'key' ? 'inherit' : 'fail');

    const activeNodes = useMemo(
        () => nodes.filter((n) => n.status === 'active'),
        [nodes],
    );

    const filteredGroups = useMemo(() => {
        const q = search.trim().toLowerCase();
        if (!q) return groups;
        return groups.filter((g) => `${g.name} ${g.region} ${g.auth_user}`.toLowerCase().includes(q));
    }, [groups, search]);

    const filteredNodes = useMemo(() => {
        const q = search.trim().toLowerCase();
        if (!q) return activeNodes;
        return activeNodes.filter((n) =>
            `${n.name} ${n.region} ${n.protocol} ${n.subscription_name} ${n.last_exit_ip ?? ''} ${n.node_key}`
                .toLowerCase()
                .includes(q),
        );
    }, [activeNodes, search]);

    const selectedSummary = useMemo(
        () => resolveProxyTargetSummary(target, nodes, groups),
        [target, nodes, groups],
    );

    const modeOptions = level === 'key'
        ? [
            { value: 'inherit', label: t('mode.inherit') },
            { value: 'direct', label: t('mode.direct') },
            { value: 'system', label: t('mode.system') },
            { value: 'manual', label: t('mode.manual') },
            { value: 'node', label: t('mode.node') },
        ]
        : [
            { value: 'direct', label: t('mode.direct') },
            { value: 'system', label: t('mode.system') },
            { value: 'manual', label: t('mode.manual') },
            { value: 'node', label: t('mode.node') },
        ];

    const fallbackOptions = level === 'key'
        ? [
            { value: 'inherit', label: t('fallback.inherit') },
            { value: 'fail', label: t('fallback.fail') },
            { value: 'group', label: t('fallback.group') },
            { value: 'direct', label: t('fallback.direct') },
        ]
        : [
            { value: 'fail', label: t('fallback.fail') },
            { value: 'group', label: t('fallback.group') },
            { value: 'direct', label: t('fallback.direct') },
        ];

    return (
        <div className={cn('space-y-2.5 rounded-2xl border border-border/70 bg-muted/20', compact ? 'p-2.5' : 'p-3.5')}>
            <div className="flex flex-wrap items-center justify-between gap-2">
                <Label className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                    <Globe aria-hidden="true" className="size-3.5 text-primary" />
                    {level === 'key' ? t('keyTitle') : t('channelTitle')}
                </Label>
                <Select
                    value={normalizedMode}
                    onValueChange={(nextMode) => onChange({ proxy_mode: nextMode })}
                >
                    <SelectTrigger size="sm" className="h-8 min-w-36 rounded-xl text-xs">
                        <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                        {modeOptions.map((opt) => (
                            <SelectItem key={opt.value} value={opt.value} className="text-xs">
                                {opt.label}
                            </SelectItem>
                        ))}
                    </SelectContent>
                </Select>
            </div>

            {normalizedMode === 'manual' && (
                <div className="space-y-1">
                    <Input
                        value={manualUrl}
                        onChange={(e) => onChange({ proxy_url: e.target.value })}
                        placeholder="http://127.0.0.1:7890 或 socks5h://user:pass@host:port"
                        className="h-8 rounded-xl font-mono text-xs"
                    />
                </div>
            )}

            {normalizedMode === 'node' && (
                <div className="space-y-2.5">
                    <div className="space-y-1">
                        <span className="text-[11px] text-muted-foreground">{t('targetLabel')}</span>
                        <Popover open={pickerOpen} onOpenChange={setPickerOpen}>
                            <PopoverTrigger asChild>
                                <button
                                    type="button"
                                    className={cn(
                                        'flex h-9 w-full items-center justify-between gap-2 rounded-xl border bg-background/60 px-3 text-left text-xs transition-colors hover:border-foreground/20 dark:bg-white/[0.04]',
                                        selectedSummary?.missing
                                            ? 'border-amber-500/60 text-amber-600 dark:text-amber-300'
                                            : 'border-input text-foreground',
                                    )}
                                >
                                    <span className="flex min-w-0 items-center gap-1.5">
                                        {selectedSummary?.missing ? (
                                            <AlertTriangle aria-hidden="true" className="size-3.5 shrink-0 text-amber-500" />
                                        ) : selectedSummary?.kind === 'group' ? (
                                            <Layers aria-hidden="true" className="size-3.5 shrink-0 text-primary" />
                                        ) : (
                                            <Server aria-hidden="true" className="size-3.5 shrink-0 text-sky-400" />
                                        )}
                                        <span className="truncate font-medium">
                                            {selectedSummary ? selectedSummary.label : t('selectTarget')}
                                        </span>
                                        {selectedSummary?.missing && (
                                            <Badge variant="outline" className="h-4 border-amber-500/40 bg-amber-500/15 px-1 text-[10px] text-amber-600 dark:text-amber-300">
                                                {t('missingBadge')}
                                            </Badge>
                                        )}
                                        {selectedSummary?.exitIp && !selectedSummary.missing && (
                                            <span className="hidden font-mono text-[10px] text-muted-foreground sm:inline">
                                                {selectedSummary.exitIp}
                                            </span>
                                        )}
                                    </span>
                                    <ChevronDown
                                        aria-hidden="true"
                                        className={cn('size-3.5 shrink-0 text-muted-foreground transition-transform', pickerOpen && 'rotate-180')}
                                    />
                                </button>
                            </PopoverTrigger>
                            <PopoverContent align="start" sideOffset={6} className="w-[var(--radix-popover-trigger-width)] min-w-72 p-2">
                                <div className="relative mb-2">
                                    <Search aria-hidden="true" className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
                                    <Input
                                        value={search}
                                        onChange={(e) => setSearch(e.target.value)}
                                        placeholder={t('searchPlaceholder')}
                                        className="h-8 rounded-xl pl-8 pr-7 text-xs"
                                    />
                                    {search && (
                                        <button
                                            type="button"
                                            onClick={() => setSearch('')}
                                            className="absolute right-2 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                                        >
                                            <X aria-hidden="true" className="size-3" />
                                        </button>
                                    )}
                                </div>

                                <div className="max-h-64 space-y-2 overflow-y-auto pr-0.5">
                                    {filteredGroups.length > 0 && (
                                        <div className="space-y-0.5">
                                            <div className="px-2 py-1 text-[10px] font-semibold tracking-wider text-muted-foreground uppercase">
                                                {t('groupsHeading')}
                                            </div>
                                            {filteredGroups.map((grp) => {
                                                const active = target === grp.target;
                                                return (
                                                    <button
                                                        key={grp.target}
                                                        type="button"
                                                        onClick={() => {
                                                            onChange({ proxy_target: grp.target });
                                                            setPickerOpen(false);
                                                        }}
                                                        className={cn(
                                                            'flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-left text-xs transition-colors',
                                                            active
                                                                ? 'bg-primary/14 font-medium text-primary'
                                                                : 'text-popover-foreground hover:bg-muted/70',
                                                        )}
                                                    >
                                                        <span className="flex min-w-0 items-center gap-1.5">
                                                            <Layers aria-hidden="true" className="size-3 shrink-0 text-primary" />
                                                            <span className="truncate">{grp.name}</span>
                                                        </span>
                                                        <span className="flex shrink-0 items-center gap-1.5 text-[10px] text-muted-foreground">
                                                            <span className="rounded bg-muted/80 px-1 py-0.5 tabular-nums">{grp.node_count}</span>
                                                            {active && <Check aria-hidden="true" className="size-3.5 text-primary" />}
                                                        </span>
                                                    </button>
                                                );
                                            })}
                                        </div>
                                    )}

                                    <div className="space-y-0.5">
                                        <div className="px-2 py-1 text-[10px] font-semibold tracking-wider text-muted-foreground uppercase">
                                            {t('nodesHeading')}
                                        </div>
                                        {filteredNodes.length === 0 ? (
                                            <div className="py-4 text-center text-xs text-muted-foreground">
                                                {activeNodes.length === 0 ? t('noNodesHint') : t('noMatch')}
                                            </div>
                                        ) : (
                                            filteredNodes.slice(0, 120).map((node) => {
                                                const active = target === node.target;
                                                return (
                                                    <button
                                                        key={node.target}
                                                        type="button"
                                                        onClick={() => {
                                                            onChange({ proxy_target: node.target });
                                                            setPickerOpen(false);
                                                        }}
                                                        className={cn(
                                                            'flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-left text-xs transition-colors',
                                                            active
                                                                ? 'bg-primary/14 font-medium text-primary'
                                                                : 'text-popover-foreground hover:bg-muted/70',
                                                        )}
                                                    >
                                                        <span className="flex min-w-0 items-center gap-1.5">
                                                            <span className="shrink-0 rounded bg-muted px-1 py-0.5 font-mono text-[9px] text-muted-foreground">
                                                                {node.region}
                                                            </span>
                                                            <span className="truncate" title={node.name}>{node.name}</span>
                                                        </span>
                                                        <span className="flex shrink-0 items-center gap-1.5 font-mono text-[10px] tabular-nums text-muted-foreground">
                                                            {node.last_latency_ms > 0 && (
                                                                <span className="text-emerald-500">{node.last_latency_ms}ms</span>
                                                            )}
                                                            {node.last_exit_ip && (
                                                                <span className="hidden sm:inline">{node.last_exit_ip}</span>
                                                            )}
                                                            {active && <Check aria-hidden="true" className="size-3.5 text-primary" />}
                                                        </span>
                                                    </button>
                                                );
                                            })
                                        )}
                                    </div>
                                </div>
                            </PopoverContent>
                        </Popover>
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="text-[11px] text-muted-foreground">{t('fallbackLabel')}</span>
                        <Select
                            value={normalizedFallback}
                            onValueChange={(nextFb) => onChange({ proxy_fallback: nextFb })}
                        >
                            <SelectTrigger size="sm" className="h-7 min-w-40 rounded-lg text-[11px]">
                                <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                                {fallbackOptions.map((opt) => (
                                    <SelectItem key={opt.value} value={opt.value} className="text-xs">
                                        {opt.label}
                                    </SelectItem>
                                ))}
                            </SelectContent>
                        </Select>
                    </div>

                    {selectedSummary?.missing && (
                        <div className="flex items-start gap-1.5 rounded-xl border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5 text-[11px] text-amber-600 dark:text-amber-300">
                            <AlertTriangle aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
                            <span>{t('missingHint')}</span>
                        </div>
                    )}
                </div>
            )}
        </div>
    );
}
