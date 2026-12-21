import {
    AudioLines,
    Brain,
    Braces,
    CodeXml,
    Eye,
    FileText,
    Globe,
    Image as ImageIcon,
    Sparkles,
    TextCursorInput,
    Video,
    Wrench,
    type LucideIcon,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { cn } from '@/lib/utils';
import { formatTokenCount } from './utils';

type CapabilityKey = 'reasoning' | 'vision' | 'video' | 'tools' | 'image' | 'audio' | 'file' | 'web' | 'code' | 'json';

const CAPABILITY_ALIASES: Record<string, CapabilityKey> = {
    reason: 'reasoning',
    reasoning: 'reasoning',
    vision: 'vision',
    visual: 'vision',
    video: 'video',
    tool: 'tools',
    tools: 'tools',
    function_calling: 'tools',
    function_call: 'tools',
    image: 'image',
    images: 'image',
    audio: 'audio',
    file: 'file',
    files: 'file',
    pdf: 'file',
    document: 'file',
    web: 'web',
    search: 'web',
    web_search: 'web',
    code: 'code',
    coding: 'code',
    json: 'json',
    structured_output: 'json',
};

const CAPABILITY_ICONS: Record<CapabilityKey, LucideIcon> = {
    reasoning: Brain,
    vision: Eye,
    video: Video,
    tools: Wrench,
    image: ImageIcon,
    audio: AudioLines,
    file: FileText,
    web: Globe,
    code: CodeXml,
    json: Braces,
};

// normalizeCapabilities 把后端能力标记归一化为图标 + 翻译键或原始标签，并去重。
function normalizeCapabilities(capabilities?: string[]) {
    if (!capabilities || capabilities.length === 0) return [];
    const seen = new Set<string>();
    const result: { key: string; kind: CapabilityKey | null; raw: string }[] = [];
    for (const rawValue of capabilities) {
        const normalized = rawValue.trim().toLowerCase();
        if (!normalized) continue;
        const kind = CAPABILITY_ALIASES[normalized] ?? null;
        const key = kind ?? `raw:${normalized}`;
        if (seen.has(key)) continue;
        seen.add(key);
        result.push({ key, kind, raw: rawValue.trim() });
    }
    return result;
}

// ModelMetaBadges 在分组候选项与成员列表中紧凑展示上下文窗口与能力图标。
export function ModelMetaBadges({
    maxContextTokens,
    maxOutputTokens,
    capabilities,
    className,
    iconOnly = true,
}: {
    maxContextTokens?: number;
    maxOutputTokens?: number;
    capabilities?: string[];
    className?: string;
    iconOnly?: boolean;
}) {
    const t = useTranslations('group.meta');
    const contextLabel = formatTokenCount(maxContextTokens);
    const capabilitiesList = normalizeCapabilities(capabilities);
    if (!contextLabel && capabilitiesList.length === 0) return null;

    const contextTitle = maxOutputTokens
        ? t('contextTooltipWithOutput', {
            tokens: (maxContextTokens ?? 0).toLocaleString(),
            output: maxOutputTokens.toLocaleString(),
        })
        : t('contextTooltip', { tokens: (maxContextTokens ?? 0).toLocaleString() });

    return (
        <span className={cn('inline-flex flex-wrap items-center gap-1', className)}>
            {contextLabel && (
                <span
                    title={contextTitle}
                    aria-label={t('context')}
                    className="inline-flex items-center gap-0.5 rounded border border-border/60 bg-background/70 px-1 text-[10px] leading-4 text-muted-foreground tabular-nums"
                >
                    <TextCursorInput aria-hidden="true" className="size-2.5" />
                    {contextLabel}
                </span>
            )}
            {capabilitiesList.map((capability) => {
                if (capability.kind) {
                    const Icon = CAPABILITY_ICONS[capability.kind];
                    const label = t(`capability.${capability.kind}`);
                    return (
                        <span
                            key={capability.key}
                            title={label}
                            aria-label={label}
                            className="inline-flex items-center gap-0.5 rounded border border-border/60 bg-background/70 px-1 text-[10px] leading-4 text-muted-foreground"
                        >
                            <Icon aria-hidden="true" className="size-2.5" />
                            {!iconOnly && <span>{label}</span>}
                        </span>
                    );
                }
                const label = capability.raw;
                return (
                    <span
                        key={capability.key}
                        title={label}
                        className="inline-flex max-w-20 items-center gap-0.5 rounded border border-border/60 bg-background/70 px-1 text-[10px] leading-4 text-muted-foreground"
                    >
                        <Sparkles aria-hidden="true" className="size-2.5 shrink-0" />
                        <span className="truncate">{label}</span>
                    </span>
                );
            })}
        </span>
    );
}
