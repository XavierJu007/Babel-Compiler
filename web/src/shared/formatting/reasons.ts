import type { StatusTone } from '../../components/ui/StatusTag';

export interface ReasonCatalogEntry {
  code: string;
  label: string;
  shortLabel: string;
  explanation: string;
  tone: StatusTone;
  adopted: boolean;
}

export const REASON_CATALOG: Record<string, ReasonCatalogEntry> = {
  adopted_llm: {
    code: 'adopted_llm',
    label: '语义编译已采用',
    shortLabel: '已采用',
    explanation: 'LLM 语义编译结果通过全部结构与数值约束校验，且显著减少 Token 数量。',
    tone: 'ok',
    adopted: true,
  },
  adopted_cache: {
    code: 'adopted_cache',
    label: '命中编译缓存',
    shortLabel: '缓存命中',
    explanation: '直接复用已校验通过的语义编译缓存，几乎零额外延迟。',
    tone: 'cache',
    adopted: true,
  },
  adopted_local: {
    code: 'adopted_local',
    label: '本地无损压缩',
    shortLabel: '本地压缩',
    explanation: '通过 <1ms 本地确定性规则压实重复空白、JSON 结构或工具输出，无需调用编译模型。',
    tone: 'local',
    adopted: true,
  },
  adopted_distill: {
    code: 'adopted_distill',
    label: '历史工具蒸馏',
    shortLabel: '历史蒸馏',
    explanation: '自动蒸馏多轮对话中陈旧的大体积工具输出，保留关键结果与最近轮次。',
    tone: 'local',
    adopted: true,
  },
  dry_run: {
    code: 'dry_run',
    label: 'Dry-Run 观察模式',
    shortLabel: 'Dry-Run',
    explanation: '当前处于 Dry-Run 实验模式：已测算潜在压缩收益，但按原样转发给上游。',
    tone: 'warn',
    adopted: false,
  },
  too_short: {
    code: 'too_short',
    label: '文本太短',
    shortLabel: '短文本',
    explanation: '内容未达到 150 字最小压缩阈值，跳过编译以避免不必要开销。',
    tone: 'neutral',
    adopted: false,
  },
  first_seen_warmup: {
    code: 'first_seen_warmup',
    label: '首次出现（后台预热）',
    shortLabel: '首次出现',
    explanation: '该段内容首次出现，本次原样放行并在后台异步预热，后续重复请求将直接命中缓存。',
    tone: 'neutral',
    adopted: false,
  },
  upstream_cache_prefix_guard: {
    code: 'upstream_cache_prefix_guard',
    label: '上游缓存前缀保护',
    shortLabel: '缓存保护',
    explanation: '检测到上游 Prompt Cache 标记，为保持上游缓存前缀命中，本次主动保留原文。',
    tone: 'cache',
    adopted: false,
  },
  candidate_longer_or_low_gain: {
    code: 'candidate_longer_or_low_gain',
    label: '收益不足 / 编译后更长',
    shortLabel: '收益不足',
    explanation: '候选压缩结果未带来足够 Token 净减少，已自动放弃并保留原文。',
    tone: 'neutral',
    adopted: false,
  },
  validation_failed_fallback: {
    code: 'validation_failed_fallback',
    label: '校验未通过已回退',
    shortLabel: '校验失败',
    explanation: '部分字面量、数值或语义约束未通过门禁验证，已安全回退为原文发送。',
    tone: 'degraded',
    adopted: false,
  },
  budget_timeout: {
    code: 'budget_timeout',
    label: '超过编译预算超时',
    shortLabel: '预算超时',
    explanation: '编译耗时超过当前时间预算上限，为避免拖慢客户端响应已自动回退原文。',
    tone: 'degraded',
    adopted: false,
  },
  compiler_unconfigured: {
    code: 'compiler_unconfigured',
    label: '编译模型未配置',
    shortLabel: '未配编译器',
    explanation: '尚未配置 LLM 编译模型，当前仅运行本地确定性无损压缩。',
    tone: 'neutral',
    adopted: false,
  },
  circuit_open: {
    code: 'circuit_open',
    label: '熔断保护直通',
    shortLabel: '熔断直通',
    explanation: '编译模型连续失败触发熔断器 OPEN，当前自动直通原文以保障业务不受影响。',
    tone: 'degraded',
    adopted: false,
  },
  rate_limited: {
    code: 'rate_limited',
    label: '编译触发限流',
    shortLabel: '触发限流',
    explanation: '编译模型返回 429 限流，AIMD 已降并发退避并保留原文转发（未触发熔断）。',
    tone: 'warn',
    adopted: false,
  },
  compiler_error: {
    code: 'compiler_error',
    label: '编译请求失败',
    shortLabel: '编译失败',
    explanation: '编译模型调用出现网络或服务端异常，已安全回退原文转发（未触发熔断）。',
    tone: 'error',
    adopted: false,
  },
  warmup_cooldown: {
    code: 'warmup_cooldown',
    label: '预热冷却中',
    shortLabel: '预热冷却',
    explanation: '相同文本处于后台预热冷却期，本次保留原文并跳过重复预热。',
    tone: 'neutral',
    adopted: false,
  },
  warmup_queue_full: {
    code: 'warmup_queue_full',
    label: '预热队列已满',
    shortLabel: '队列已满',
    explanation: '后台异步预热队列已满，已跳过本次预热入队并直接透传原文。',
    tone: 'warn',
    adopted: false,
  },
  audit_format_error: {
    code: 'audit_format_error',
    label: '审计格式异常',
    shortLabel: '审计异常',
    explanation: '语义审计模型返回了无法解析的响应格式，按保守原则安全回退原文。',
    tone: 'degraded',
    adopted: false,
  },
  non_prose_skipped: {
    code: 'non_prose_skipped',
    label: '代码/结构化内容跳过',
    shortLabel: '非自然语言',
    explanation: '高密度代码或受保护结构块跳过 LLM 改写，避免语义或格式偏移。',
    tone: 'neutral',
    adopted: false,
  },
  oversize: {
    code: 'oversize',
    label: '超限直通',
    shortLabel: '超限直通',
    explanation: '单次请求体积超过安全处理上限，直接透传至上游。',
    tone: 'neutral',
    adopted: false,
  },
  upstream_error: {
    code: 'upstream_error',
    label: '上游请求异常',
    shortLabel: '上游异常',
    explanation: '上游模型接口返回错误或连接失败，本次不计入已实现节省。',
    tone: 'error',
    adopted: false,
  },
  passthrough_policy: {
    code: 'passthrough_policy',
    label: '策略保留原文',
    shortLabel: '策略透传',
    explanation: '按当前代理策略配置保留原文转发。',
    tone: 'neutral',
    adopted: false,
  },
};

export function inferReasonCode(input: {
  reason_code?: string;
  decision?: string;
  reason?: string;
  cache_hit?: boolean;
}): string {
  if (input.reason_code && input.reason_code.trim()) {
    return input.reason_code.trim();
  }
  const decision = String(input.decision || '').toLowerCase();
  const reason = String(input.reason || '').toLowerCase();

  if (decision === 'adopted') {
    return input.cache_hit ? 'adopted_cache' : 'adopted_llm';
  }
  if (decision === 'local_fast') return 'adopted_local';
  if (decision === 'dry_run_would_adopt' || decision === 'dry_run') return 'dry_run';
  if (decision === 'budget_timeout') return 'budget_timeout';
  if (decision === 'oversize') return 'oversize';
  if (decision === 'upstream_error') return 'upstream_error';
  if (decision === 'failed') return 'validation_failed_fallback';

  if (reason.includes('429') || reason.includes('限流') || reason.includes('rate limit') || reason.includes('rate_limit')) {
    return 'rate_limited';
  }
  if (reason.includes('预热冷却') || reason.includes('warmup cooldown') || reason.includes('warmup_cooldown')) {
    return 'warmup_cooldown';
  }
  if (reason.includes('预热队列') || reason.includes('队列已满') || reason.includes('queue full') || reason.includes('warmup_queue_full')) {
    return 'warmup_queue_full';
  }
  if (reason.includes('审计格式') || reason.includes('audit format') || reason.includes('audit_format')) {
    return 'audit_format_error';
  }
  if (reason.includes('150') || reason.includes('短') || reason.includes('short')) return 'too_short';
  if (reason.includes('warmup') || reason.includes('预热') || reason.includes('首次')) return 'first_seen_warmup';
  if (reason.includes('cache_control') || reason.includes('前缀') || reason.includes('prefix')) {
    return 'upstream_cache_prefix_guard';
  }
  if (reason.includes('longer') || reason.includes('更长') || reason.includes('收益')) {
    return 'candidate_longer_or_low_gain';
  }
  if (reason.includes('校验') || reason.includes('validat') || reason.includes('guard')) {
    return 'validation_failed_fallback';
  }
  if (reason.includes('budget') || reason.includes('超时') || reason.includes('timeout')) {
    return 'budget_timeout';
  }
  if (reason.includes('circuit') || (reason.includes('熔断') && !reason.includes('未熔断'))) return 'circuit_open';
  if (reason.includes('api key') || reason.includes('未配置') || reason.includes('unconfigured')) {
    return 'compiler_unconfigured';
  }
  return 'passthrough_policy';
}

export function explainReason(input: {
  reason_code?: string;
  reason_label?: string;
  reason_detail?: string;
  reason?: string;
  decision?: string;
  cache_hit?: boolean;
}): ReasonCatalogEntry & { detail: string } {
  const code = inferReasonCode(input);
  const catalog = REASON_CATALOG[code] ?? {
    code,
    label: input.reason_label || code,
    shortLabel: input.reason_label || code,
    explanation: input.reason_detail || input.reason || '按当前代理策略处理完成。',
    tone: 'neutral' as StatusTone,
    adopted: input.decision === 'adopted' || input.decision === 'local_fast',
  };

  return {
    ...catalog,
    label: input.reason_label?.trim() || catalog.label,
    detail: input.reason_detail?.trim() || input.reason?.trim() || catalog.explanation,
  };
}

export function decisionMeta(decision?: string, cacheHit?: boolean): { label: string; tone: StatusTone } {
  switch (decision) {
    case 'adopted':
      return cacheHit ? { label: '缓存采用', tone: 'cache' } : { label: '已采用', tone: 'ok' };
    case 'local_fast':
      return { label: '本地压缩', tone: 'local' };
    case 'dry_run_would_adopt':
    case 'dry_run':
      return { label: 'Dry-Run', tone: 'warn' };
    case 'kept_original':
      return { label: '原文透传', tone: 'neutral' };
    case 'budget_timeout':
      return { label: '预算回退', tone: 'degraded' };
    case 'bypass':
      return { label: '旁路直通', tone: 'neutral' };
    case 'oversize':
      return { label: '超限直通', tone: 'neutral' };
    case 'upstream_error':
      return { label: '上游异常', tone: 'error' };
    case 'canceled':
      return { label: '请求取消', tone: 'degraded' };
    case 'failed':
      return { label: '回退原文', tone: 'degraded' };
    default:
      return { label: decision || '已记录', tone: 'neutral' };
  }
}
