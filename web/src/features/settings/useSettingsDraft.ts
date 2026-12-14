import type { SafeProfile, StrategyPresetId } from '../../api/types';

export interface ProfileDraft {
  profileName: string;
  baseUrl: string;
  model: string;
  apiKey: string;
  hasSavedKey: boolean;
  apiKeyMasked: string;
  upstreamAnthropic: string;
  upstreamOpenAI: string;
  upstreamGemini: string;
  upstreamUrl: string;
  tokenEncoding: string;
  validationMode: string;
  readerProfile: string;
  auditProfile: string;
  fallbackProfile: string;
  disableThinking: boolean;
  reasoningEffort: string;
  compilerInputPrice: string;
  compilerOutputPrice: string;
  consumerInputPrice: string;
  cacheReadDiscount: string;
  strategyPreset: StrategyPresetId;
}

export interface StrategyPresetCardMeta {
  id: StrategyPresetId;
  label: string;
  badge?: string;
  summary: string;
  bullets: string[];
}

export const STRATEGY_PRESET_CARDS: StrategyPresetCardMeta[] = [
  {
    id: 'local_only',
    label: '仅本地压缩',
    summary: '无需配置额外编译模型，零外部编译费用，<1ms 确定性压实 JSON、工具输出与重复空白。',
    bullets: ['零额外模型调用与费用', '适合不想配置编译模型的用户', '保留 100% 字面量结构'],
  },
  {
    id: 'instant',
    label: '极速模式',
    summary: '前台零同步 LLM 阻塞：仅使用缓存双命中或 <1ms 本地无损压缩立即放行，后台异步预热。',
    bullets: ['前台零远程编译排队延迟', '高价值系统提示词后台预热', '重复命中直接享受深度语义压缩'],
  },
  {
    id: 'balanced',
    label: '平衡模式（推荐）',
    badge: '推荐',
    summary: '本地极速压缩 + 异步预热 + 严格等价校验，适合日常 Coding Agent（Claude Code / Codex / Gemini）。',
    bullets: ['首次出现原样透传并后台预热', '重复系统指令直接命中语义缓存', '校验失败自动回退原文'],
  },
  {
    id: 'custom',
    label: '自定义模式',
    summary: '按需微调验证模式、盲读阅读器、备用分流与推理深度，满足高定制化成本与延迟约束。',
    bullets: ['自由组合对比 / 盲读校验', '支持独立审计与备用溢出方案', '完全掌控费率与高级参数'],
  },
];

function formatPriceField(val?: number): string {
  return typeof val === 'number' && Number.isFinite(val) && val > 0 ? String(val) : '';
}

function normalizeStrategyPreset(raw?: string): StrategyPresetId {
  if (raw === 'local_only' || raw === 'instant' || raw === 'balanced' || raw === 'custom') return raw;
  return 'balanced';
}

export function profileToDraft(name: string, prof?: SafeProfile): { draft: ProfileDraft; hadSelfLoop: boolean } {
  const rawFallback = prof?.fallback_profile || '';
  const hadSelfLoop = Boolean(rawFallback && rawFallback.trim() === name.trim());
  const defaultPreset: StrategyPresetId =
    prof?.strategy_preset
      ? normalizeStrategyPreset(prof.strategy_preset)
      : !prof?.model && !prof?.base_url
        ? 'local_only'
        : 'balanced';

  return {
    hadSelfLoop,
    draft: {
      profileName: prof?.name || name,
      baseUrl: prof?.base_url || '',
      model: prof?.model || '',
      apiKey: '',
      hasSavedKey: Boolean(prof?.has_api_key),
      apiKeyMasked: prof?.api_key_masked || '',
      upstreamAnthropic: prof?.upstream_anthropic || '',
      upstreamOpenAI: prof?.upstream_openai || '',
      upstreamGemini: prof?.upstream_gemini || '',
      upstreamUrl: prof?.upstream_url || '',
      tokenEncoding: prof?.token_encoding || 'estimate',
      validationMode: prof?.validation_mode || 'compare',
      readerProfile: prof?.reader_profile || '',
      auditProfile: prof?.audit_profile || '',
      fallbackProfile: hadSelfLoop ? '' : rawFallback,
      disableThinking: Boolean(prof?.disable_thinking),
      reasoningEffort: prof?.reasoning_effort || '',
      compilerInputPrice: formatPriceField(prof?.compiler_input_usd_per_1m),
      compilerOutputPrice: formatPriceField(prof?.compiler_output_usd_per_1m),
      consumerInputPrice: formatPriceField(prof?.consumer_input_usd_per_1m),
      cacheReadDiscount: formatPriceField(prof?.cache_read_discount),
      strategyPreset: defaultPreset,
    },
  };
}

export function createEmptyDraft(name: string): ProfileDraft {
  return {
    profileName: name,
    baseUrl: '',
    model: '',
    apiKey: '',
    hasSavedKey: false,
    apiKeyMasked: '',
    upstreamAnthropic: '',
    upstreamOpenAI: '',
    upstreamGemini: '',
    upstreamUrl: '',
    tokenEncoding: 'estimate',
    validationMode: 'compare',
    readerProfile: '',
    auditProfile: '',
    fallbackProfile: '',
    disableThinking: false,
    reasoningEffort: '',
    compilerInputPrice: '',
    compilerOutputPrice: '',
    consumerInputPrice: '',
    cacheReadDiscount: '',
    strategyPreset: 'balanced',
  };
}
