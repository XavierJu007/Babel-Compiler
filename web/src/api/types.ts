export type ThemePreference = 'night' | 'dark' | 'light' | 'system';
export type ResolvedTheme = 'night' | 'dark' | 'light';

export type ValidationMode = 'compare' | 'blind';
export type CompileStrategy = 'auto' | 'local' | 'deep';
export type ToolResultDistillMode = 'off' | 'epoch' | 'aggressive';
export type SavingsRange = '1h' | '24h' | '7d';

export interface SafeProfile {
  name: string;
  api_key_masked: string;
  has_api_key: boolean;
  base_url: string;
  model: string;
  upstream_url: string;
  upstream_openai: string;
  upstream_anthropic: string;
  upstream_gemini: string;
  token_encoding: string;
  validation_mode: ValidationMode | string;
  reader_profile: string;
  audit_profile: string;
  fallback_profile: string;
  disable_thinking: boolean;
  reasoning_effort: string;
  compiler_input_usd_per_1m: number;
  compiler_output_usd_per_1m: number;
  consumer_input_usd_per_1m: number;
  cache_read_discount: number;
}

export interface ConfigResponse {
  active_profile: string;
  config_path: string;
  cache_path: string;
  cache_count: number;
  cache_bytes: number;
  profiles: Record<string, SafeProfile>;
  token_encodings: string[];
  validation_modes: string[];
}

export interface ConfigSaveRequest {
  action?: 'save' | 'delete' | 'switch' | 'clear_cache';
  profile_name?: string;
  api_key?: string;
  base_url?: string;
  model?: string;
  upstream_url?: string;
  upstream_openai?: string;
  upstream_anthropic?: string;
  upstream_gemini?: string;
  token_encoding?: string;
  validation_mode?: string;
  reader_profile?: string;
  audit_profile?: string;
  fallback_profile?: string;
  disable_thinking?: boolean;
  reasoning_effort?: string;
  compiler_input_usd_per_1m?: number;
  compiler_output_usd_per_1m?: number;
  consumer_input_usd_per_1m?: number;
  cache_read_discount?: number;
  proxy_history_distill?: boolean | string;
}

export interface ConfigMutationResponse {
  status: string;
  config_path?: string;
  cleared_entries?: number;
  cache_count?: number;
  cache_bytes?: number;
  cache_path?: string;
}

export interface ConfigTestRequest {
  profile_name?: string;
  api_key?: string;
  base_url?: string;
  model?: string;
  disable_thinking?: boolean;
  reasoning_effort?: string;
}

export interface ProbeResult {
  ok: boolean;
  detail: string;
  hint?: string;
  latency_ms: number;
  status_code?: number;
  target_url: string;
  model: string;
  provider_model?: string;
}

export interface DomainSuggestion {
  name: string;
  label?: string;
  score?: number;
}

export interface PromptAnalysis {
  original_tokens: number;
  original_chars: number;
  lines: number;
  measurement_kind: string;
  measurement_encoding: string;
  language: 'en' | 'zh' | 'mixed' | string;
  protected_tokens: number;
  json_tokens: number;
  code_tokens: number;
  technical_tokens: number;
  prose_tokens: number;
  protected_ratio: number;
  json_ratio: number;
  local_fast_tokens: number;
  local_fast_saved_tokens: number;
  local_fast_saved_pct: number;
  local_fast_changed: boolean;
  recommended_strategy: 'passthrough' | 'local_fast' | 'llm_compile' | 'llm_parallel' | string;
  reasons: string[];
  suggested_domains?: DomainSuggestion[];
  estimated_break_even_turns: number;
  break_even_basis?: string;
}

export interface AnalyzeRequest {
  text: string;
  token_encoding?: string;
  profile?: string;
}

export interface BlindQuantity {
  value: string;
  unit?: string;
  context?: string;
}

export interface BlindRelation {
  subject: string;
  relation: string;
  object: string;
  conditions: string[];
  scope: string;
  modality: string;
  negated: boolean;
  quantities: BlindQuantity[];
  evidence: string;
}

export interface BlindReading {
  schema_version: number;
  entities: string[];
  relations: BlindRelation[];
  ambiguities: string[];
}

export interface ValidationStage {
  name: 'local_checks' | 'reader' | 'comparator' | string;
  status: 'not_run' | 'completed' | 'passed' | 'failed' | 'error' | string;
  model?: string;
  policy_version: string;
  issues: string[];
  duration_ms?: number;
  reading?: BlindReading;
}

export interface ValidationResult {
  status: 'not_run' | 'passed' | 'failed' | 'error' | string;
  method: 'none' | 'local_checks' | 'local_fast' | 'llm_compare' | 'blind_read' | string;
  policy_version: string;
  issues: string[];
  stages?: ValidationStage[];
}

export interface CompileStats {
  original_chars: number;
  compiled_chars: number;
  original_tokens: number;
  compiled_tokens: number;
  compression_ratio: string;
  measurement_kind: string;
  measurement_source: string;
  measurement_scope: string;
  measurement_encoding: string;
  measurement_version: string;
}

export interface CompileReq {
  text: string;
  mode?: string;
  domains?: string[];
  verify?: boolean;
  strict_gate?: boolean;
  no_cache?: boolean;
  required_keywords?: string[];
  profile?: string;
  api_key?: string;
  base_url?: string;
  model?: string;
  strategy?: string;
  parallel_chunks?: boolean;
  token_encoding?: string;
  validation_mode?: string;
  reader_profile?: string | null;
  audit_profile?: string | null;
  fallback_profile?: string | null;
  disable_thinking?: boolean | null;
  reasoning_effort?: string | null;
  auto_repair_literals?: boolean;
}

export interface CompileResp {
  compiled: string;
  dialect: string;
  audit?: string;
  cache_hit: boolean;
  strategy?: string;
  reason?: string;
  elapsed_ms: number;
  validation: ValidationResult;
  stats: CompileStats;
}

export interface ValidateRequest extends CompileReq {
  candidate: string;
}

export interface ValidateResponse {
  validation: ValidationResult;
}

export interface Dialect {
  name: string;
  label: string;
  prompt: string;
  prompt_hash: string;
  source: string;
  file_path: string;
}

export interface DialectsResponse {
  dialects: Dialect[];
}

export interface DomainSymbol {
  symbol: string;
  meaning: string;
}

export interface DomainExample {
  input: string;
  output: string;
}

export interface DomainEntry {
  id: string;
  canonical: string;
  aliases?: string[];
  triggers?: string[];
  use_when: string[];
  preserve?: string[];
  do_not_merge_with?: string[];
  symbols?: DomainSymbol[];
  examples?: DomainExample[];
}

export interface DomainPack {
  schema_version: number;
  name: string;
  label: string;
  version: number;
  entries: DomainEntry[];
  source?: 'builtin' | 'global' | 'workspace' | string;
  file_path?: string;
}

export interface DomainsResponse {
  status: string;
  count: number;
  domains: DomainPack[];
  public_symbols: DomainSymbol[];
  global_dir: string;
  workspace_dir: string;
  warning?: string;
}

export interface DomainMutationRequest {
  action: 'reload' | 'save' | 'delete';
  scope?: 'global' | 'workspace';
  name?: string;
  domain?: DomainPack;
}

export interface CircuitStatus {
  state: 'CLOSED' | 'OPEN' | 'HALF-OPEN' | string;
  failures?: number;
  threshold?: number;
  cooldown_seconds?: number;
  remaining_seconds?: number;
  last_error?: string;
  target_key?: string;
  profile?: string;
}

export interface ConcurrencyStatus {
  limit: number;
  in_flight: number;
  waiting?: number;
}

export interface AdaptiveConcurrencyStatus {
  current_limit?: number;
  min_limit?: number;
  max_limit?: number;
  in_flight?: number;
  rate_limit_backoff?: boolean;
}

export interface ProxySpeedSummary {
  dry_run: boolean;
  validation_cache_ttl: string;
  negative_cache_ttl: string;
  compile_budget: string;
  async_warmup: boolean;
  skip_cache_control: boolean;
  validation_cache_persist: boolean;
  compress_developer: boolean;
  compress_tool_results: boolean;
  auto_repair_literals: boolean;
  compress_tool_descriptions: boolean;
  tool_result_distill: ToolResultDistillMode | string;
  warmup_user_min_hits: number;
  min_runes: number;
  skip_non_prose: boolean;
  local_fast_path: boolean;
  warmup_workers: number;
  default_domains: string[];
  tool_result_keep_recent: number;
}

export interface ProxyMetrics {
  requests_total: number;
  adopted_total: number;
  adopted_orig_tokens_total: number;
  adopted_saved_tokens_total: number;
  fast_path_hit_total: number;
  passthrough_total: number;
  bypass_total: number;
  dry_run_total: number;
  dry_run_would_adopt_total: number;
  dry_run_orig_tokens_total: number;
  dry_run_potential_saved_tokens_total: number;
  validation_rejected_total: number;
  oversize_total: number;
  budget_timeout_total: number;
  upstream_error_total: number;
  redact_async_total: number;
  redact_sync_fallback_total: number;
  redact_matched_total: number;
  compile_samples_total: number;
  compile_under_2s_total: number;
  compile_over_2s_total: number;
  compile_ms_window_count: number;
  compile_ms_p50: number;
  compile_ms_p95: number;
  compile_ms_max: number;
  local_fast_total: number;
  cache_hit_total: number;
  cache_miss_total: number;
  cache_prefix_protected_total: number;
  chunk_cache_hit_total: number;
  upstream_prompt_tokens_total: number;
  upstream_cached_tokens_total: number;
  upstream_cache_creation_tokens_total: number;
  compiler_calls_total: number;
  compiler_prompt_tokens_total: number;
  compiler_completion_tokens_total: number;
  tool_result_compacted_total: number;
  compiler_failover_total: number;
  compiler_rate_limit_total: number;
  warmup_shed_total: number;
  chunk_singleflight_saved_total: number;
  literal_repair_attempt_total: number;
  literal_repair_success_total: number;
  tool_result_distilled_total: number;
}

export interface ProxyROISummary {
  adopted_saved_tokens: number;
  compiler_calls: number;
  compiler_input_tokens: number;
  compiler_output_tokens: number;
  compiler_total_tokens: number;
  net_saved_tokens: number;
  upstream_prompt_tokens: number;
  upstream_cached_tokens: number;
  upstream_cache_creation_tokens: number;
  break_even_reached: boolean;
  pricing_configured: boolean;
  compiler_cost_usd: number;
  compiler_cost_usd_exact: number;
  consumer_gross_saved_usd: number;
  upstream_cache_saved_usd: number;
  net_saved_usd: number;
  net_saved_usd_exact: number;
  combined_saved_usd: number;
  roi_multiple: number | null;
  cost_break_even_reached: boolean;
  token_encoding: string;
  measurement_kind: 'estimated' | 'exact' | string;
  pricing_disclaimer: string;
}

export interface ProxyBreakdown {
  by_role: Record<string, { orig_tokens: number; saved_tokens: number; adopted_count: number }>;
  by_protocol: Record<string, { requests: number; saved_tokens: number }>;
}

export interface ProxyLog {
  id: string;
  timestamp: string;
  protocol: string;
  dialect: string;
  domains?: string[];
  decision?: string;
  reason?: string;
  role: string;
  original: string;
  compiled: string;
  ratio: string;
  cache_hit: boolean;
  redacted: boolean;
  real_prompt_tokens?: number;
  upstream_status?: number;
  upstream_cached_tokens?: number;
  upstream_cache_creation_tokens?: number;
  est_orig_tokens?: number;
  real_billing_ratio?: string;
  measurement_kind?: string;
  measurement_encoding?: string;
  validation_method?: string;
  elapsed_ms?: number;
  strategy?: string;
  original_chars?: number;
  compiled_chars?: number;
  body_evicted?: boolean;
  text_omitted?: boolean;
}

export interface PaginationMeta {
  page: number;
  page_size: number;
  total_logs?: number;
  total_entries?: number;
  filtered_total: number;
  total_pages: number;
}

export interface ProxyLogStorage {
  entries: number;
  max_entries: number;
  unique_bytes: number;
  logical_bytes: number;
  dedup_saved_bytes: number;
  max_bytes: number;
  evicted_bodies: number;
}

export interface ProxySetupInfo {
  upstream_openai: string;
  upstream_anthropic: string;
  upstream_gemini: string;
  upstream_url: string;
  compiler_url: string;
  fallback_profile: string;
}

export interface ProxyLogsResponse {
  redact_enabled: boolean;
  circuit: CircuitStatus;
  fallback_circuit?: CircuitStatus;
  concurrency: ConcurrencyStatus;
  adaptive_concurrency: AdaptiveConcurrencyStatus;
  proxy_speed: ProxySpeedSummary;
  metrics: ProxyMetrics;
  roi: ProxyROISummary;
  breakdown: ProxyBreakdown;
  storage: ProxyLogStorage;
  setup: ProxySetupInfo;
  logs: ProxyLog[];
  pagination?: PaginationMeta;
}

export interface ProxyPolicyPatch {
  dry_run?: boolean;
  skip_cache_control?: boolean;
  compress_developer?: boolean;
  compress_tool_results?: boolean;
  auto_repair_literals?: boolean;
  compress_tool_descriptions?: boolean;
  tool_result_distill?: ToolResultDistillMode | boolean | string;
  async_warmup?: boolean;
  local_fast_path?: boolean;
  compile_budget?: string;
  warmup_user_min_hits?: number;
  default_domains?: string;
  tool_result_keep_recent?: number;
}

export interface ProxyLogActionRequest extends ProxyPolicyPatch {
  action: 'toggle_redact' | 'reset_circuit' | 'update_policy';
  enabled?: boolean;
}

export interface ProxyLogActionResponse {
  status: string;
  redact_enabled: boolean;
  circuit: CircuitStatus;
  proxy_speed: ProxySpeedSummary;
}

export interface AuditHistoryEntry {
  id: string;
  created_at: string;
  unix_ts: number;
  timestamp: string;
  source: 'proxy' | 'compile' | string;
  protocol: string;
  role: string;
  decision: string;
  strategy?: string;
  validation_method?: string;
  upstream_status?: number;
  elapsed_ms?: number;
  cache_hit?: boolean;
  redacted?: boolean;
  dialect?: string;
  domains?: string[];
  ratio?: string;
  reason?: string;
  original_tokens?: number;
  compiled_tokens?: number;
  saved_tokens?: number;
  real_prompt_tokens?: number;
  upstream_cached_tokens?: number;
  upstream_cache_creation_tokens?: number;
  est_orig_tokens?: number;
  real_billing_ratio?: string;
  measurement_kind?: string;
  measurement_encoding?: string;
  original_chars?: number;
  compiled_chars?: number;
  body_evicted?: boolean;
  text_omitted?: boolean;
  original: string;
  compiled: string;
}

export interface AuditHistorySummary {
  total: number;
  proxy_count: number;
  compile_count: number;
  adopted_count: number;
  local_count: number;
  dry_run_count: number;
  error_count: number;
  failed_count: number;
  saved_tokens: number;
  orig_tokens: number;
  retention_days: number;
}

export interface AuditHistoryStorage {
  entries: number;
  max_entries?: number;
  unique_bytes?: number;
  logical_bytes?: number;
  dedup_saved_bytes?: number;
  max_bytes?: number;
  evicted_bodies?: number;
  file_path?: string;
  persisted?: boolean;
}

export interface AuditHistoryResponse {
  entries: AuditHistoryEntry[];
  pagination: PaginationMeta;
  summary: AuditHistorySummary;
  storage: AuditHistoryStorage;
}

export interface SavingsPoint {
  t: number;
  proxy_orig: number;
  proxy_saved: number;
  compile_orig: number;
  compile_saved: number;
  dry_run_orig: number;
  dry_run_saved: number;
  events: number;
}

export interface SavingsTotals {
  orig_tokens: number;
  saved_tokens: number;
  ratio_pct: number;
  proxy_saved: number;
  compile_saved: number;
  dry_run_orig: number;
  dry_run_saved: number;
  events: number;
}

export interface SavingsSeries {
  range: SavingsRange | string;
  step_seconds: number;
  start: number;
  end: number;
  points: SavingsPoint[];
  totals: SavingsTotals;
  note: string;
}

export interface HealthResponse {
  status: string;
  version: string;
  circuit: CircuitStatus;
  concurrency: ConcurrencyStatus;
  adaptive_concurrency: AdaptiveConcurrencyStatus;
  proxy_speed: ProxySpeedSummary;
  metrics: ProxyMetrics;
  roi: ProxyROISummary;
  breakdown: ProxyBreakdown;
  profile: {
    name: string;
    model: string;
    fallback_profile: string;
    disable_thinking: boolean;
    reasoning_effort: string;
    token_encoding: string;
    upstream_url: string;
    upstream_openai: string;
    upstream_anthropic: string;
    upstream_gemini: string;
    compiler_input_usd_per_1m: number;
    compiler_output_usd_per_1m: number;
    consumer_input_usd_per_1m: number;
    cache_read_discount: number;
  };
  cache: {
    entries: number;
    bytes: number;
  };
  listen?: {
    addr: string;
    mode: 'loopback' | 'lan' | string;
    lan_urls?: string[];
  };
}

export interface ShutdownResponse {
  status: 'shutting_down' | 'no_active_server' | string;
}

export interface OpenAIChatMessage {
  role: 'system' | 'developer' | 'user' | 'assistant' | 'tool';
  content: string;
}

export interface OpenAIChatCompletionRequest {
  model: string;
  messages: OpenAIChatMessage[];
  temperature?: number;
  max_tokens?: number;
  stream?: boolean;
}

export interface OpenAIChatCompletionResponse {
  id: string;
  object: string;
  created: number;
  model: string;
  choices: Array<{
    index: number;
    message: OpenAIChatMessage;
    finish_reason: string;
  }>;
  usage?: {
    prompt_tokens: number;
    completion_tokens: number;
    total_tokens: number;
  };
}

export interface CompileStreamStageMeta {
  stage: string;
  chunk_done?: number;
  chunk_total?: number;
}

export interface CompileStreamCallbacks {
  onStage?: (stage: string, meta: CompileStreamStageMeta) => void;
  onDelta?: (chunk: string, reset: boolean) => void;
}
