const SINGLE_STRATEGY_LABELS: Record<string, string> = {
  schema_structural_guards: '工具 Schema 结构保护',
  duplicate_backref: '重复引用去重',
  tool_result_distill: '历史工具摘要蒸馏',
  tool_result_dedup: '工具结果无损去重',
  code_block_dedup: '代码块无损去重',
  compile_cache: '编译缓存复用',
  cache_hit: '缓存命中复用',
  cache: '缓存命中复用',
  local_fast: '本地无损快路径',
  local_distill: '历史摘要蒸馏（可能省略细节）',
  local_guards: '本地保护器',
  local_checks: '本地字面量与结构检查',
  literal_repair: '自动字面量修复',
  llm_compile: '语义编译',
  llm_parallel: '分段并行语义编译',
  llm_compare: 'LLM 对比审计',
  blind_read: '独立盲读审计',
  blind_validation: '独立盲读审计',
  reused_validation: '复用缓存校验',
  reused_rejection: '复用缓存拒绝',
  passthrough: '原样透传',
  async_warmup: '后台异步预热',
  short_prompt: '短文本跳过',
  warmup_rejected: '预热校验未通过',
  not_applicable: '不适用',
  none: '未执行',
  dry_run: 'Dry-Run 测算',
  budget_timeout: '预算超时回退',
  circuit_open: '熔断直通',
  oversize: '超限直通',
  upstream_error: '上游异常',
  balanced: '平衡模式',
  local_only: '仅本地压缩',
  instant: '极速模式',
  custom: '自定义模式',
  compat_default: '兼容默认配置',
  deep: '深度语义编译',
  local: '本地无损压缩',
  llm: 'LLM 语义编译',
  unknown: '未知策略',
};

export function formatSingleStrategyLabel(method: string): string {
  const trimmed = method.trim();
  if (!trimmed) return '—';
  return SINGLE_STRATEGY_LABELS[trimmed.toLowerCase()] ?? trimmed;
}

export function formatStrategyLabel(method?: string): string {
  const raw = String(method || '').trim();
  if (!raw) return '—';
  if (raw.includes('+')) {
    const parts = raw
      .split('+')
      .map((part) => formatSingleStrategyLabel(part))
      .filter((part) => part && part !== '—');
    return parts.length > 0 ? parts.join(' + ') : raw;
  }
  return formatSingleStrategyLabel(raw);
}
