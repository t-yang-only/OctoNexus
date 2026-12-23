import type { ComponentType } from 'react';
import type { SvgIconProps } from '@thesvg/react';
import OpenAIIcon from '@thesvg/react/openai';
import ClaudeIcon from '@thesvg/react/claude';
import GeminiIcon from '@thesvg/react/gemini';
import DeepSeekIcon from '@thesvg/react/deepseek';
import MistralIcon from '@thesvg/react/mistral';
import QwenIcon from '@thesvg/react/qwen';
import MetaIcon from '@thesvg/react/meta';
import CohereIcon from '@thesvg/react/cohere';
import PerplexityIcon from '@thesvg/react/perplexity';
import ZhipuIcon from '@thesvg/react/zhipu';
import YiIcon from '@thesvg/react/yi';
import KimiIcon from '@thesvg/react/kimi';
import MinimaxIcon from '@thesvg/react/minimax';
import DoubaoIcon from '@thesvg/react/doubao';
import HunyuanIcon from '@thesvg/react/hunyuan';
import SparkIcon from '@thesvg/react/spark';
import WenxinIcon from '@thesvg/react/wenxin';
import NvidiaIcon from '@thesvg/react/nvidia-nemotron';
import GrokIcon from '@thesvg/react/grok-xai';
import GoogleIcon from '@thesvg/react/google';
import InternLMIcon from '@thesvg/react/internlm';
import StepfunIcon from '@thesvg/react/stepfun';
import GemmaIcon from '@thesvg/react/gemma-google';
import MicrosoftIcon from '@thesvg/react/microsoft';
import KwaiKATIcon from '@thesvg/react/kwaikat-kat-coder';
import XiaomiMimoIcon from '@thesvg/react/xiaomi-mimo';
import BaichuanIcon from '@thesvg/react/baichuan';
import ChatGLMIcon from '@thesvg/react/chatglm';
import CogVideoIcon from '@thesvg/react/cogvideo';
import FireworksIcon from '@thesvg/react/fireworks';
import FluxIcon from '@thesvg/react/flux';
import GroqIcon from '@thesvg/react/groq';
import HailuoIcon from '@thesvg/react/hailuo';
import IdeogramIcon from '@thesvg/react/ideogram';
import KlingIcon from '@thesvg/react/kling';
import LongCatIcon from '@thesvg/react/longcat';
import LumaIcon from '@thesvg/react/luma';
import MidjourneyIcon from '@thesvg/react/midjourney';
import OllamaIcon from '@thesvg/react/ollama';
import OpenRouterIcon from '@thesvg/react/openrouter';
import RunwayIcon from '@thesvg/react/runway';
import SenseNovaIcon from '@thesvg/react/sensenova';
import SkyworkIcon from '@thesvg/react/skywork';
import StabilityIcon from '@thesvg/react/stability-ai';
import SunoIcon from '@thesvg/react/suno';
import TogetherIcon from '@thesvg/react/together-ai';
import ViduIcon from '@thesvg/react/vidu';

type ModelIconConfig = {
    keywords: string[];
    Icon: ComponentType<SvgIconProps>;
    className?: string;
    color: string;
};

const MODEL_ICON_PATTERNS: ModelIconConfig[] = [
    { keywords: ['gpt', 'o1', 'o3', 'o4', 'o5', 'chatgpt', 'codex', 'sora', 'whisper', 'text-embedding', 'dall-e', 'openai'], Icon: OpenAIIcon, className: 'brightness-0 dark:invert', color: '#10A37F' },
    { keywords: ['claude', 'anthropic', 'sonnet', 'opus', 'haiku'], Icon: ClaudeIcon, color: '#D7765A' },
    { keywords: ['gemini'], Icon: GeminiIcon, color: '#4285F4' },
    { keywords: ['gemma'], Icon: GemmaIcon, color: '#4285F4' },
    { keywords: ['palm', 'google', 'veo', 'lyria', 'imagen', 'vertex'], Icon: GoogleIcon, color: '#4285F4' },
    { keywords: ['baichuan'], Icon: BaichuanIcon, color: '#FF6B00' },
    { keywords: ['xiaomi', 'mimo'], Icon: XiaomiMimoIcon, color: '#FF6900' },
    { keywords: ['deepseek'], Icon: DeepSeekIcon, color: '#4D6BFE' },
    { keywords: ['grok', 'xai'], Icon: GrokIcon, color: '#000000' },
    { keywords: ['qwen', 'qwq', 'alibaba', 'wan2', 'wan3', 'wanx'], Icon: QwenIcon, className: 'brightness-0 dark:invert', color: '#6B4EFF' },
    { keywords: ['chatglm'], Icon: ChatGLMIcon, color: '#3C5BFC' },
    { keywords: ['glm', 'zhipu', 'z-ai'], Icon: ZhipuIcon, color: '#3C5BFC' },
    { keywords: ['cogvideo', 'cogview'], Icon: CogVideoIcon, color: '#3C5BFC' },
    { keywords: ['minimax', 'abab'], Icon: MinimaxIcon, color: '#1A1A2E' },
    { keywords: ['hailuo'], Icon: HailuoIcon, color: '#FF4D4F' },
    { keywords: ['moonshot', 'kimi'], Icon: KimiIcon, color: '#000000' },
    { keywords: ['mistral', 'mixtral', 'codestral', 'pixtral', 'magistral', 'devstral', 'voxtral'], Icon: MistralIcon, color: '#F7D046' },
    { keywords: ['llama', 'meta-llama', 'meta'], Icon: MetaIcon, color: '#0668E1' },
    { keywords: ['doubao', 'skylark', 'bytedance', 'seed-', 'seedream', 'seedance'], Icon: DoubaoIcon, color: '#00D6C2' },
    { keywords: ['yi-', '01-ai', '01ai'], Icon: YiIcon, color: '#1B1464' },
    { keywords: ['hunyuan', 'hy4', 'tencent'], Icon: HunyuanIcon, color: '#0052D9' },
    { keywords: ['spark', 'xunfei', 'iflytek'], Icon: SparkIcon, color: '#0078FF' },
    { keywords: ['ernie', 'wenxin', 'baidu'], Icon: WenxinIcon, color: '#2932E1' },
    { keywords: ['internlm'], Icon: InternLMIcon, color: '#2F54EB' },
    { keywords: ['stepfun', 'step-', 'stepaudio'], Icon: StepfunIcon, color: '#5B5CFF' },
    { keywords: ['nvidia', 'nemotron'], Icon: NvidiaIcon, color: '#76B900' },
    { keywords: ['cohere', 'command', 'aya-'], Icon: CohereIcon, color: '#39594D' },
    { keywords: ['perplexity', 'pplx', 'sonar'], Icon: PerplexityIcon, color: '#20B8CD' },
    { keywords: ['phi-', 'phi4'], Icon: MicrosoftIcon, color: '#00BCF2' },
    { keywords: ['kat'], Icon: KwaiKATIcon, color: '#1969FC' },
    { keywords: ['longcat'], Icon: LongCatIcon, color: '#FFB300' },
    { keywords: ['skywork'], Icon: SkyworkIcon, color: '#5B5BFF' },
    { keywords: ['sensenova', 'sensechat', 'sensevideo', 'sensetime'], Icon: SenseNovaIcon, color: '#0070FF' },
    { keywords: ['kling'], Icon: KlingIcon, color: '#00A3FF' },
    { keywords: ['vidu'], Icon: ViduIcon, color: '#6C5CE7' },
    { keywords: ['luma', 'dream-machine'], Icon: LumaIcon, color: '#8B5CF6' },
    { keywords: ['runway', 'gen-3', 'gen-4'], Icon: RunwayIcon, color: '#00C2A8' },
    { keywords: ['suno'], Icon: SunoIcon, color: '#F97316' },
    { keywords: ['midjourney', 'mj-'], Icon: MidjourneyIcon, color: '#1A1A1A' },
    { keywords: ['flux'], Icon: FluxIcon, color: '#0EA5E9' },
    { keywords: ['ideogram'], Icon: IdeogramIcon, color: '#E11D48' },
    { keywords: ['stable-diffusion', 'stability', 'sdxl', 'sd3'], Icon: StabilityIcon, color: '#7C3AED' },
    { keywords: ['openrouter'], Icon: OpenRouterIcon, color: '#6366F1' },
    { keywords: ['ollama'], Icon: OllamaIcon, color: '#000000' },
    { keywords: ['groq'], Icon: GroqIcon, color: '#F55036' },
    { keywords: ['fireworks'], Icon: FireworksIcon, color: '#FF5A1F' },
    { keywords: ['together'], Icon: TogetherIcon, color: '#6C5CE7' },
];

const DEFAULT_CONFIG = { Icon: OpenAIIcon, className: 'brightness-0 dark:invert', color: '#10A37F' };

function findModelIcon(normalizedName: string): { Icon: ComponentType<SvgIconProps>; className?: string; color: string } | null {
    for (const { keywords, Icon, className, color } of MODEL_ICON_PATTERNS) {
        if (keywords.some(keyword => normalizedName.includes(keyword))) {
            return { Icon, className, color };
        }
    }
    return null;
}

export function getModelIcon(modelName: string): { Icon: ComponentType<SvgIconProps>; className?: string; color: string } {
    const lowerName = modelName.trim().toLowerCase();
    const segments = lowerName.split('/');
    const leafName = segments[segments.length - 1] ?? lowerName;
    const normalize = (value: string) => value.replace(/[\s_/:]+/g, '-');
    return findModelIcon(normalize(leafName)) ?? findModelIcon(normalize(lowerName)) ?? DEFAULT_CONFIG;
}
