import type { SafeProfile, StrategyPresetId } from '../../api/types';

export type DraftStrategyPreset = StrategyPresetId | 'compat_default';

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
  strategyPreset: DraftStrategyPreset;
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
    summary: '无需配置额外编译模型，关闭有损历史摘要（tool_result_distill=off），仅执行 <1ms 确定性无损压实与重复代码块去重。',
    bullets: ['零额外模型调用与费用', '开启重复代码块无损引用去重', '不启用有损历史工具摘要（保留全部字段）'],
  },
  {
    id: 'instant',
    label: '极速模式',
    summary: '前台零同步 LLM 阻塞：复用已校验缓存、无损代码去重、MCP 描述精简并后台预热；早期历史工具输出启用分代摘要与 48K 自适应预算。',
    bullets: ['前台零远程编译排队延迟', '开启 MCP 描述精简与 48K 自适应预算', '早期工具结果分代摘要（可在代理页切回关闭）'],
  },
  {
    id: 'balanced',
    label: '平衡模式',
    badge: '推荐',
    summary: '异步预热与语义校验 + 无损代码去重 + MCP 描述精简 + 48K 自适应预算与缓存前缀保护，适合 Coding Agent。',
    bullets: ['提示词编译经过严格字面量/语义校验', '默认开启 MCP 描述精简与 48K 自适应预算', '如需零省略可在「透明代理」关闭工具蒸馏'],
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

function normalizeStrategyPreset(raw?: string): DraftStrategyPreset {
  if (
    raw === 'local_only' ||
    raw === 'instant' ||
    raw === 'balanced' ||
    raw === 'custom' ||
    raw === 'compat_default'
  ) {
    return raw;
  }
  return 'compat_default';
}

export function profileToDraft(name: string, prof?: SafeProfile): { draft: ProfileDraft; hadSelfLoop: boolean } {
  const rawFallback = prof?.fallback_profile || '';
  const hadSelfLoop = Boolean(rawFallback && rawFallback.trim() === name.trim());
  const defaultPreset: DraftStrategyPreset =
    prof?.strategy_preset
      ? normalizeStrategyPreset(prof.strategy_preset)
      : prof
        ? 'compat_default'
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
