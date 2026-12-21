import { useMemo, useState } from 'react';
import {
    ArrowLeftRight,
    BookOpen,
    Check,
    Code2,
    Cpu,
    Film,
    Gauge,
    Globe,
    KeyRound,
    Layers,
    Radio,
    ShieldAlert,
    Sparkles,
    Terminal,
} from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useAPIKeyList } from '@/api/apikey';
import { useGroupList } from '@/api/group';
import { CopyIconButton } from '@/components/common/CopyButton';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';

type CodeBlockProps = {
    title: string;
    lang?: string;
    code: string;
};

function CodeBlock({ title, lang, code }: CodeBlockProps) {
    return (
        <div className="overflow-hidden rounded-2xl border border-border/70 bg-zinc-950/90 text-zinc-100 shadow-inner">
            <div className="flex items-center justify-between gap-2 border-b border-white/10 bg-white/[0.03] px-3.5 py-2">
                <div className="flex min-w-0 items-center gap-2">
                    <span className="truncate text-xs font-medium text-zinc-200">{title}</span>
                    {lang && (
                        <span className="rounded-md bg-white/8 px-1.5 py-0.5 font-mono text-[10px] text-zinc-400">
                            {lang}
                        </span>
                    )}
                </div>
                <CopyIconButton
                    text={code}
                    className="flex size-7 shrink-0 items-center justify-center rounded-lg text-zinc-400 transition-colors hover:bg-white/10 hover:text-white"
                    copyIconClassName="size-3.5"
                    checkIconClassName="size-3.5 text-emerald-400"
                />
            </div>
            <pre className="overflow-x-auto p-3.5 font-mono text-xs leading-relaxed text-zinc-200">
                <code>{code}</code>
            </pre>
        </div>
    );
}

type ApiDocsContentProps = {
    defaultApiKey?: string;
    availableModels?: string[];
    apiKeys?: { name: string; api_key: string }[];
    embedded?: boolean;
};

// ApiDocsContent 是共享的交互式 API 接入文档正文, 供管理员导航页、API Key 看板与登录页弹窗共用。
export function ApiDocsContent({
    defaultApiKey,
    availableModels,
    apiKeys,
    embedded = false,
}: ApiDocsContentProps) {
    const t = useTranslations('docs');
    const origin = useMemo(() => {
        if (typeof window === 'undefined') return 'https://your-gateway-domain';
        return window.location.origin.replace(/\/+$/, '');
    }, []);
    const baseV1 = `${origin}/v1`;
    const wsBase = origin.replace(/^http/i, 'ws');

    const modelList = useMemo(() => {
        const list = (availableModels ?? []).filter((m) => m.trim() !== '');
        return list.length > 0 ? list : ['gpt-4o', 'claude-sonnet-4-5', 'deepseek-chat'];
    }, [availableModels]);

    const [selectedModel, setSelectedModel] = useState<string>(() => modelList[0] ?? 'gpt-4o');
    const [customKey, setCustomKey] = useState<string>(() => defaultApiKey ?? '');

    const activeModel = modelList.includes(selectedModel) ? selectedModel : (modelList[0] ?? 'gpt-4o');
    const activeKey = customKey.trim() || defaultApiKey?.trim() || 'sk-octopus-YOUR_API_KEY';

    const endpoints = [
        {
            protocol: 'OpenAI Chat',
            method: 'POST',
            path: '/v1/chat/completions',
            auth: 'Authorization: Bearer <KEY>',
            tone: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300',
            note: t('endpoints.chatNote'),
        },
        {
            protocol: 'OpenAI Responses',
            method: 'POST / WSS',
            path: '/v1/responses',
            auth: 'Authorization: Bearer <KEY>',
            tone: 'border-sky-500/30 bg-sky-500/10 text-sky-600 dark:text-sky-300',
            note: t('endpoints.responsesNote'),
        },
        {
            protocol: 'Anthropic Messages',
            method: 'POST',
            path: '/v1/messages',
            auth: 'x-api-key: <KEY>',
            tone: 'border-violet-500/30 bg-violet-500/10 text-violet-600 dark:text-violet-300',
            note: t('endpoints.anthropicNote'),
        },
        {
            protocol: 'OpenAI Images',
            method: 'POST',
            path: '/v1/images/generations',
            auth: 'Authorization: Bearer <KEY>',
            tone: 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-300',
            note: t('endpoints.imageNote'),
        },
        {
            protocol: 'Models',
            method: 'GET',
            path: '/v1/models',
            auth: 'Authorization: Bearer <KEY>',
            tone: 'border-border bg-muted/50 text-muted-foreground',
            note: t('endpoints.modelsNote'),
        },
    ];

    const features = [
        {
            icon: ArrowLeftRight,
            iconClass: 'bg-emerald-500/12 text-emerald-600 ring-emerald-500/20 dark:text-emerald-300',
            title: t('features.protocolTitle'),
            desc: t('features.protocolDesc'),
        },
        {
            icon: Radio,
            iconClass: 'bg-sky-500/12 text-sky-600 ring-sky-500/20 dark:text-sky-300',
            title: t('features.wsTitle'),
            desc: t('features.wsDesc'),
        },
        {
            icon: Film,
            iconClass: 'bg-violet-500/12 text-violet-600 ring-violet-500/20 dark:text-violet-300',
            title: t('features.videoTitle'),
            desc: t('features.videoDesc'),
        },
        {
            icon: Gauge,
            iconClass: 'bg-amber-500/12 text-amber-600 ring-amber-500/20 dark:text-amber-300',
            title: t('features.concurrencyTitle'),
            desc: t('features.concurrencyDesc'),
        },
    ];

    const claudeCodeBash = `export ANTHROPIC_BASE_URL="${origin}"
export ANTHROPIC_AUTH_TOKEN="${activeKey}"
export ANTHROPIC_MODEL="${activeModel}"
claude`;

    const claudeCodePowershell = `$env:ANTHROPIC_BASE_URL="${origin}"
$env:ANTHROPIC_AUTH_TOKEN="${activeKey}"
$env:ANTHROPIC_MODEL="${activeModel}"
claude`;

    const claudeCodeSettings = `{
  "env": {
    "ANTHROPIC_BASE_URL": "${origin}",
    "ANTHROPIC_AUTH_TOKEN": "${activeKey}",
    "ANTHROPIC_MODEL": "${activeModel}"
  }
}`;

    const codexConfigToml = `model_provider = "octonexus"
model = "${activeModel}"

[model_providers.octonexus]
name = "OctoNexus"
base_url = "${baseV1}"
wire_api = "responses"
env_key = "OCTONEXUS_API_KEY"`;

    const codexEnv = `# macOS / Linux
export OCTONEXUS_API_KEY="${activeKey}"
codex

# Windows PowerShell
$env:OCTONEXUS_API_KEY="${activeKey}"
codex`;

    const openaiPython = `from openai import OpenAI

client = OpenAI(
    base_url="${baseV1}",
    api_key="${activeKey}",
)

# 1) Chat Completions
chat = client.chat.completions.create(
    model="${activeModel}",
    messages=[{"role": "user", "content": "Hello!"}],
    stream=False,
)
print(chat.choices[0].message.content)

# 2) Responses API
resp = client.responses.create(
    model="${activeModel}",
    input="Hello from Responses API!",
)
print(resp.output_text)`;

    const openaiNode = `import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "${baseV1}",
  apiKey: "${activeKey}",
});

const stream = await client.chat.completions.create({
  model: "${activeModel}",
  messages: [{ role: "user", content: "Hello!" }],
  stream: true,
});

for await (const chunk of stream) {
  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");
}`;

    const anthropicPython = `import anthropic

client = anthropic.Anthropic(
    base_url="${origin}",
    api_key="${activeKey}",
)

message = client.messages.create(
    model="${activeModel}",
    max_tokens=1024,
    messages=[{"role": "user", "content": "Hello via Anthropic Messages!"}],
)
print(message.content[0].text)`;

    const anthropicTs = `import Anthropic from "@anthropic-ai/sdk";

const client = new Anthropic({
  baseURL: "${origin}",
  apiKey: "${activeKey}",
});

const msg = await client.messages.create({
  model: "${activeModel}",
  max_tokens: 1024,
  messages: [{ role: "user", content: "Hello via Anthropic Messages!" }],
});
console.log(msg.content);`;

    const curlChat = `curl -sS "${baseV1}/chat/completions" \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${activeKey}" \\
  -d '{
    "model": "${activeModel}",
    "stream": true,
    "messages": [{"role": "user", "content": "Hello!"}]
  }'`;

    const curlResponses = `curl -sS "${baseV1}/responses" \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${activeKey}" \\
  -d '{
    "model": "${activeModel}",
    "input": "Hello from Responses API!"
  }'`;

    const curlAnthropic = `curl -sS "${baseV1}/messages" \\
  -H "Content-Type: application/json" \\
  -H "x-api-key: ${activeKey}" \\
  -H "anthropic-version: 2023-06-01" \\
  -d '{
    "model": "${activeModel}",
    "max_tokens": 256,
    "messages": [{"role": "user", "content": "Hello via Anthropic Messages!"}]
  }'`;

    const curlModels = `curl -sS "${baseV1}/models" \\
  -H "Authorization: Bearer ${activeKey}"`;

    const errorRows = [
        { code: '401', desc: t('errors.e401') },
        { code: '403', desc: t('errors.e403') },
        { code: '404', desc: t('errors.e404') },
        { code: '429', desc: t('errors.e429') },
        { code: '502', desc: t('errors.e502') },
        { code: '503', desc: t('errors.e503') },
        { code: '504', desc: t('errors.e504') },
    ];

    return (
        <div className={cn('space-y-4', !embedded && 'pb-24 md:pb-6')}>
            {/* Hero + 实时配置生成器 */}
            <section className="relative overflow-hidden rounded-3xl border border-border bg-card p-5 text-card-foreground sm:p-6">
                <div
                    aria-hidden="true"
                    className="pointer-events-none absolute -top-20 right-0 size-64 rounded-full bg-primary/14 blur-3xl"
                />
                <div className="relative flex flex-col gap-5">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                        <div className="flex items-start gap-3">
                            <span className="flex size-10 shrink-0 items-center justify-center rounded-2xl bg-primary/12 text-primary ring-1 ring-primary/25">
                                <BookOpen className="size-5" />
                            </span>
                            <div className="min-w-0">
                                <h2 className="text-lg font-bold tracking-tight sm:text-xl">{t('title')}</h2>
                                <p className="mt-1 text-xs leading-relaxed text-muted-foreground sm:text-sm">
                                    {t('subtitle')}
                                </p>
                            </div>
                        </div>
                        <Badge variant="outline" className="border-primary/30 bg-primary/10 text-primary">
                            <Sparkles className="size-3" />
                            OpenAI · Responses · Anthropic
                        </Badge>
                    </div>

                    {/* 动态端点 & 实时代码变量栏 */}
                    <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
                        <div className="space-y-1.5 rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.03]">
                            <span className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                                <Globe className="size-3.5 text-primary" />
                                {t('builder.baseUrl')}
                            </span>
                            <div className="flex items-center gap-1.5">
                                <code className="min-w-0 flex-1 truncate font-mono text-xs font-medium text-foreground">
                                    {baseV1}
                                </code>
                                <CopyIconButton
                                    text={baseV1}
                                    className="flex size-7 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary transition-colors hover:bg-primary hover:text-primary-foreground"
                                    copyIconClassName="size-3.5"
                                    checkIconClassName="size-3.5"
                                />
                            </div>
                            <p className="truncate font-mono text-[10px] text-muted-foreground">
                                Anthropic / Root: {origin} · WS: {wsBase}/v1/responses
                            </p>
                        </div>

                        <div className="space-y-1.5 rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.03]">
                            <span className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                                <Layers className="size-3.5 text-sky-500" />
                                {t('builder.model')}
                            </span>
                            <Select value={activeModel} onValueChange={setSelectedModel}>
                                <SelectTrigger className="h-8 w-full rounded-xl font-mono text-xs">
                                    <SelectValue />
                                </SelectTrigger>
                                <SelectContent className="max-h-60 rounded-xl">
                                    {modelList.map((m) => (
                                        <SelectItem key={m} value={m} className="rounded-lg font-mono text-xs">
                                            {m}
                                        </SelectItem>
                                    ))}
                                </SelectContent>
                            </Select>
                        </div>

                        <div className="space-y-1.5 rounded-2xl border border-border/60 bg-background/50 p-3 dark:bg-white/[0.03]">
                            <span className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                                <KeyRound className="size-3.5 text-amber-500" />
                                {t('builder.apiKey')}
                            </span>
                            {apiKeys && apiKeys.length > 0 ? (
                                <Select
                                    value={customKey || '__placeholder__'}
                                    onValueChange={(v) => setCustomKey(v === '__placeholder__' ? '' : v)}
                                >
                                    <SelectTrigger className="h-8 w-full rounded-xl font-mono text-xs">
                                        <SelectValue />
                                    </SelectTrigger>
                                    <SelectContent className="max-h-60 rounded-xl">
                                        <SelectItem value="__placeholder__" className="rounded-lg text-xs">
                                            {t('builder.placeholderKey')}
                                        </SelectItem>
                                        {apiKeys.map((k) => (
                                            <SelectItem key={k.api_key} value={k.api_key} className="rounded-lg text-xs">
                                                {k.name} ({k.api_key.slice(0, 14)}...)
                                            </SelectItem>
                                        ))}
                                    </SelectContent>
                                </Select>
                            ) : (
                                <Input
                                    value={customKey}
                                    onChange={(e) => setCustomKey(e.target.value)}
                                    placeholder={defaultApiKey || 'sk-octopus-YOUR_API_KEY'}
                                    className="h-8 rounded-xl font-mono text-xs md:text-xs"
                                />
                            )}
                        </div>
                    </div>
                </div>
            </section>

            {/* 网关核心能力 */}
            <section className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                {features.map((feat) => (
                    <div
                        key={feat.title}
                        className="glass-card-interactive flex flex-col gap-2.5 rounded-3xl border border-border bg-card p-4 text-card-foreground"
                    >
                        <span className={cn('flex size-9 items-center justify-center rounded-xl ring-1', feat.iconClass)}>
                            <feat.icon className="size-4.5" />
                        </span>
                        <h3 className="text-sm font-semibold">{feat.title}</h3>
                        <p className="text-xs leading-relaxed text-muted-foreground">{feat.desc}</p>
                    </div>
                ))}
            </section>

            {/* 支持的协议与接口路径一览 */}
            <section className="rounded-3xl border border-border bg-card p-5 text-card-foreground">
                <div className="mb-3.5 flex items-center gap-2">
                    <Cpu className="size-4.5 text-primary" />
                    <h3 className="text-base font-semibold">{t('endpoints.title')}</h3>
                </div>
                <div className="overflow-x-auto">
                    <table className="w-full min-w-[640px] border-collapse text-xs">
                        <thead>
                            <tr className="border-b border-border/60 bg-muted/30 text-left text-muted-foreground dark:bg-white/[0.03]">
                                <th className="px-3 py-2 font-medium">{t('endpoints.colProtocol')}</th>
                                <th className="px-3 py-2 font-medium">{t('endpoints.colEndpoint')}</th>
                                <th className="px-3 py-2 font-medium">{t('endpoints.colAuth')}</th>
                                <th className="px-3 py-2 font-medium">{t('endpoints.colNote')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {endpoints.map((ep) => (
                                <tr key={ep.path} className="border-b border-border/40 last:border-0 hover:bg-muted/25 dark:hover:bg-white/[0.03]">
                                    <td className="px-3 py-2.5 whitespace-nowrap">
                                        <Badge variant="outline" className={cn('text-[11px] font-medium', ep.tone)}>
                                            {ep.protocol}
                                        </Badge>
                                    </td>
                                    <td className="px-3 py-2.5 font-mono whitespace-nowrap">
                                        <span className="mr-1.5 text-[10px] font-semibold text-primary">{ep.method}</span>
                                        <span>{ep.path}</span>
                                    </td>
                                    <td className="px-3 py-2.5 font-mono text-muted-foreground whitespace-nowrap">
                                        {ep.auth}
                                    </td>
                                    <td className="px-3 py-2.5 text-muted-foreground">{ep.note}</td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            </section>

            {/* 主流客户端与 SDK 一键接入代码 */}
            <section className="rounded-3xl border border-border bg-card p-5 text-card-foreground">
                <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                        <Code2 className="size-4.5 text-primary" />
                        <h3 className="text-base font-semibold">{t('guides.title')}</h3>
                    </div>
                    <span className="text-xs text-muted-foreground">{t('guides.liveHint')}</span>
                </div>

                <Tabs defaultValue="claude-code" className="gap-4">
                    <TabsList className="h-auto w-full flex-wrap justify-start gap-1 rounded-2xl p-1">
                        <TabsTrigger value="claude-code" className="flex-none px-3 py-1.5 text-xs">Claude Code</TabsTrigger>
                        <TabsTrigger value="codex" className="flex-none px-3 py-1.5 text-xs">Codex CLI</TabsTrigger>
                        <TabsTrigger value="openai-sdk" className="flex-none px-3 py-1.5 text-xs">OpenAI SDK</TabsTrigger>
                        <TabsTrigger value="anthropic-sdk" className="flex-none px-3 py-1.5 text-xs">Anthropic SDK</TabsTrigger>
                        <TabsTrigger value="curl" className="flex-none px-3 py-1.5 text-xs">cURL</TabsTrigger>
                        <TabsTrigger value="clients" className="flex-none px-3 py-1.5 text-xs">{t('guides.guiClients')}</TabsTrigger>
                    </TabsList>

                    <TabsContent value="claude-code" className="space-y-3">
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('guides.claudeCodeNote')}</p>
                        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                            <CodeBlock title="macOS / Linux (Bash / Zsh)" lang="bash" code={claudeCodeBash} />
                            <CodeBlock title="Windows (PowerShell)" lang="powershell" code={claudeCodePowershell} />
                        </div>
                        <CodeBlock title="~/.claude/settings.json" lang="json" code={claudeCodeSettings} />
                    </TabsContent>

                    <TabsContent value="codex" className="space-y-3">
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('guides.codexNote')}</p>
                        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                            <CodeBlock title="~/.codex/config.toml" lang="toml" code={codexConfigToml} />
                            <CodeBlock title={t('guides.codexRun')} lang="shell" code={codexEnv} />
                        </div>
                    </TabsContent>

                    <TabsContent value="openai-sdk" className="space-y-3">
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('guides.openaiNote')}</p>
                        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                            <CodeBlock title="Python (pip install openai)" lang="python" code={openaiPython} />
                            <CodeBlock title="Node.js / TypeScript (npm i openai)" lang="typescript" code={openaiNode} />
                        </div>
                    </TabsContent>

                    <TabsContent value="anthropic-sdk" className="space-y-3">
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('guides.anthropicNote')}</p>
                        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                            <CodeBlock title="Python (pip install anthropic)" lang="python" code={anthropicPython} />
                            <CodeBlock title="TypeScript (npm i @anthropic-ai/sdk)" lang="typescript" code={anthropicTs} />
                        </div>
                    </TabsContent>

                    <TabsContent value="curl" className="space-y-3">
                        <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                            <CodeBlock title="OpenAI Chat Completions (Stream)" lang="bash" code={curlChat} />
                            <CodeBlock title="OpenAI Responses API" lang="bash" code={curlResponses} />
                            <CodeBlock title="Anthropic Messages API" lang="bash" code={curlAnthropic} />
                            <CodeBlock title="List Available Models" lang="bash" code={curlModels} />
                        </div>
                    </TabsContent>

                    <TabsContent value="clients" className="space-y-3">
                        <p className="text-xs leading-relaxed text-muted-foreground">{t('guides.guiNote')}</p>
                        <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
                            {[
                                {
                                    name: 'Cherry Studio / ChatBox / NextChat / Open WebUI',
                                    base: baseV1,
                                    proto: 'OpenAI Compatible',
                                    tip: t('guides.guiOpenAITip'),
                                },
                                {
                                    name: 'Cursor / Cline / Roo Code / Kilo Code',
                                    base: baseV1,
                                    proto: 'OpenAI Compatible / Anthropic',
                                    tip: t('guides.guiIdeTip', { root: origin }),
                                },
                            ].map((item) => (
                                <div key={item.name} className="space-y-2 rounded-2xl border border-border/60 bg-background/45 p-4 dark:bg-white/[0.03]">
                                    <div className="flex items-center justify-between gap-2">
                                        <span className="text-sm font-semibold">{item.name}</span>
                                        <Badge variant="secondary" className="text-[10px]">{item.proto}</Badge>
                                    </div>
                                    <div className="space-y-1.5 text-xs">
                                        <div className="flex items-center justify-between gap-2 rounded-xl border border-border/60 bg-muted/40 px-2.5 py-1.5">
                                            <span className="truncate font-mono">{item.base}</span>
                                            <CopyIconButton
                                                text={item.base}
                                                className="flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:text-foreground"
                                                copyIconClassName="size-3.5"
                                                checkIconClassName="size-3.5 text-primary"
                                            />
                                        </div>
                                        <div className="flex items-center justify-between gap-2 rounded-xl border border-border/60 bg-muted/40 px-2.5 py-1.5">
                                            <span className="truncate font-mono">model: {activeModel}</span>
                                            <CopyIconButton
                                                text={activeModel}
                                                className="flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:text-foreground"
                                                copyIconClassName="size-3.5"
                                                checkIconClassName="size-3.5 text-primary"
                                            />
                                        </div>
                                    </div>
                                    <p className="text-[11px] leading-relaxed text-muted-foreground">{item.tip}</p>
                                </div>
                            ))}
                        </div>
                    </TabsContent>
                </Tabs>
            </section>

            {/* 常见状态码与排查 */}
            <section className="rounded-3xl border border-border bg-card p-5 text-card-foreground">
                <div className="mb-3 flex items-center gap-2">
                    <ShieldAlert className="size-4.5 text-amber-500" />
                    <h3 className="text-base font-semibold">{t('errors.title')}</h3>
                </div>
                <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
                    {errorRows.map((row) => (
                        <div key={row.code} className="flex items-start gap-2.5 rounded-2xl border border-border/60 bg-background/45 p-3 dark:bg-white/[0.03]">
                            <span className="shrink-0 rounded-lg bg-destructive/12 px-2 py-0.5 font-mono text-xs font-bold text-destructive">
                                {row.code}
                            </span>
                            <span className="text-xs leading-relaxed text-muted-foreground">{row.desc}</span>
                        </div>
                    ))}
                </div>
                <div className="mt-3 flex items-center gap-2 rounded-2xl border border-primary/20 bg-primary/8 px-3.5 py-2.5 text-xs text-primary">
                    <Terminal className="size-4 shrink-0" />
                    <span>{t('errors.tip')}</span>
                    <Check className="ml-auto size-4 shrink-0 opacity-70" />
                </div>
            </section>
        </div>
    );
}

// Docs 渲染管理员后台的独立 API 接入文档页, 自动加载站点当前分组名与 API Key 列表供下拉替换。
export function Docs() {
    const { data: groups } = useGroupList();
    const { data: apiKeys } = useAPIKeyList();

    const availableModels = useMemo(
        () => (groups ?? []).map((g) => g.name).filter(Boolean),
        [groups],
    );
    const keyOptions = useMemo(
        () => (apiKeys ?? []).map((k) => ({ name: k.name || `#${k.id}`, api_key: k.api_key })),
        [apiKeys],
    );

    return (
        <div className="h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl">
            <ApiDocsContent availableModels={availableModels} apiKeys={keyOptions} />
        </div>
    );
}
