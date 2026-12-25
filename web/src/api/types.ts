export type ThemePreference = 'night' | 'dark' | 'light' | 'system';
export type ResolvedTheme = 'night' | 'dark' | 'light';

export type ValidationMode = 'compare' | 'blind';
export type CompileStrategy = 'auto' | 'local' | 'deep';
export type ToolResultDistillMode = 'off' | 'epoch' | 'aggressive';
export type SavingsRange = '1h' | '24h' | '7d';
export type StrategyPresetId = 'local_only' | 'instant' | 'balanced' | 'custom';
export type CompilerRuntimeStatus = 'ready' | 'local_only' | 'unconfigured' | 'circuit_open';
export type ProxyMode = 'active' | 'dry_run' | 'passthrough';
export type PolicyMode = ProxyMode;
export type ExperimentState = 'idle' | 'running' | 'completed';
export type MeteringPrecision = 'exact' | 'estimated' | 'mixed';
export type ProxyProtocolId = 'openai' | 'anthropic' | 'gemini';
export type ProbeStatus = 'passed' | 'partial' | 'failed' | 'not_tested';
export type ProbeStageStatus = 'passed' | 'partial' | 'failed' | 'not_tested' | 'skipped';
export type StageStatus =
  | 'passed'
  | 'failed'
  | 'skipped'
  | 'not_applicable'
  | 'reused_validation'
  | 'reused_rejection'
  | 'unknown'
  | 'ok'
  | 'fallback';

export type MeteringTokenSource = 'provider' | 'tokenizer' | 'heuristic' | 'mixed' | 'unknown';
export type MeteringSavingsSource = 'derived' | 'estimated';
export type MeteringPricingSource = 'model_snapshot' | 'profile_estimate' | 'mixed' | 'partial_unknown' | 'unknown';

export interface MeteringQuality {
  original: MeteringTokenSource | string;
  sent: MeteringTokenSource | string;
  savings: MeteringSavingsSource | string;
  pricing: MeteringPricingSource | string;
}

export interface OperatingCostBreakdown {
  sync_compile_usd: number;
  async_warmup_usd: number;
  fallback_compile_usd: number;
  validator_usd: number;
  reader_usd: number;
  manual_workbench_usd: number;
  dry_run_usd: number;
}

export interface DataCoverage {
  requested_start: number;
  effective_start: number;
  effective_end: number;
  complete: boolean;
  aggregate_complete?: boolean;
  dropped_entries: number;
  request_detail_dropped?: number;
  model_call_detail_dropped?: number;
  workbench_detail_dropped?: number;
  total_proxy_requests: number;
  metered_requests: number;
  unmetered_requests: number;
  metering_coverage_pct: number;
  contains_legacy_v1_data: boolean;
}

export type LedgerCoverage = DataCoverage;

export interface PersistenceStoreHealth {
  status: 'ok' | 'degraded' | 'error' | string;
  load_error?: string;
  write_error?: string;
  last_load_at?: string;
  last_write_at?: string;
  failed_reads: number;
  failed_writes: number;
}

export interface PersistenceHealth {
  status: 'ok' | 'degraded' | 'error' | string;
  mode?: 'primary_owner' | 'ephemeral_readonly' | 'secondary_readonly' | string;
  writable?: boolean;
  owner_pid?: number;
  owner_addr?: string;
  lock_path?: string;
  note?: string;
  last_success_at?: string;
  last_attempt_at?: string;
  failed_reads?: number;
  failed_writes: number;
  load_error?: string;
  write_error?: string;
  last_error?: string;
  pending_events: number;
  stores?: Record<string, PersistenceStoreHealth>;
}

export interface BlockReason {
  role: string;
  strategy: string;
  reason_code: string;
  reason_label: string;
  validation_method?: string;
  orig_tokens?: number;
  saved_tokens?: number;
}

export interface UpstreamProfileSummary {
  openai_url: string;
  anthropic_url: string;
  gemini_url: string;
  fallback_url: string;
  configured_protocols: string[];
  consumer_input_usd_per_1m: number;
  cache_read_discount: number;
}

export interface CompilerProfileSummary {
  name: string;
  base_url: string;
  model: string;
  configured: boolean;
  validation_mode: ValidationMode | string;
  reader_profile: string;
  audit_profile: string;
  fallback_profile: string;
  disable_thinking: boolean;
  reasoning_effort: string;
  compiler_input_usd_per_1m: number;
  compiler_output_usd_per_1m: number;
}

export interface StrategyPresetOption {
  id: StrategyPresetId;
  label: string;
  description: string;
  recommended?: boolean;
  policy?: Partial<ProxySpeedSummary>;
}

export type TargetProtocol = '' | 'openai' | 'anthropic' | 'gemini';

export interface SafeUpstreamRouteTarget {
  url: string;
  target_protocol?: TargetProtocol;
  model_rewrite?: string;
  api_key_configured?: boolean;
  api_key_masked?: string;
  api_key_source?: 'env' | 'inline' | 'client_passthrough' | string;
  api_key_env_ref?: string;
}

export interface SafeUpstreamRoute {
  id: string;
  name: string;
  protocol: 'openai' | 'anthropic' | 'gemini' | 'responses' | '*' | string;
  model_pattern: string;
  primary: SafeUpstreamRouteTarget;
  fallbacks?: SafeUpstreamRouteTarget[];
  enabled: boolean;
}

export interface UpstreamRouteTargetInput {
  url: string;
  target_protocol?: TargetProtocol;
  api_key?: string;
  keep_existing_api_key?: boolean;
  clear_api_key?: boolean;
  model_rewrite?: string;
}

export interface UpstreamRouteInput {
  id: string;
  name: string;
  protocol: string;
  model_pattern: string;
  primary: UpstreamRouteTargetInput;
  fallbacks?: UpstreamRouteTargetInput[];
  enabled: boolean;
}

export interface RouteTestRequest {
  protocol: string;
  model: string;
  profile?: string;
  upstream_routes?: UpstreamRouteInput[];
}

export interface RouteTestCandidate {
  url: string;
  target_protocol?: TargetProtocol;
  model_rewrite?: string;
  auth_mode: 'client_passthrough' | 'route_env' | 'route_inline' | string;
  role: 'primary' | 'fallback' | string;
}

export interface RouteTestResponse {
  matched: boolean;
  route_id?: string;
  route_name: string;
  candidates: RouteTestCandidate[];
}

export interface GuardrailConfig {
  loop_detection_enabled: boolean;
  loop_threshold?: number;
  loop_window_seconds?: number;
  loop_hard_stop?: boolean;
  hourly_budget_usd?: number;
  daily_budget_usd?: number;
  budget_hard_stop?: boolean;
}

export interface TierRoutingConfig {
  enabled: boolean;
  fast_model?: string;
  fast_upstream_url?: string;
  max_prompt_tokens?: number;
  skip_if_tools_used?: boolean;
}

export interface GuardrailAlert {
  id: string;
  timestamp: string;
  kind: 'loop_detected' | 'hourly_budget' | 'daily_budget' | string;
  severity: 'warn' | 'blocked' | string;
  protocol?: string;
  model?: string;
  detail: string;
  repeat_count?: number;
  spend_usd?: number;
  limit_usd?: number;
}

export interface GuardrailStatusResponse {
  guardrails: GuardrailConfig;
  tier_routing: TierRoutingConfig;
  hourly_spend_usd: number;
  daily_spend_usd: number;
  alerts_total: number;
  recent_alerts: GuardrailAlert[];
}

export interface GuardrailUpdateRequest {
  guardrails?: GuardrailConfig;
  tier_routing?: TierRoutingConfig;
  action?: 'reset_alerts';
}

export type MCPDynamicMode = 'off' | 'monotonic' | 'per_turn';

export interface MCPToolPolicy {
  blocked_servers?: string[];
  blocked_tools?: string[];
  allowed_servers?: string[];
  dynamic_mode?: MCPDynamicMode | string;
  max_dynamic_tools?: number;
}

export interface MCPPolicyMutationRequest {
  action: 'block_server' | 'unblock_server' | 'set_policy';
  server?: string;
  policy?: MCPToolPolicy;
  profile?: string;
}

export interface MCPPolicyMutationResponse {
  ok: boolean;
  mcp_tool_policy: MCPToolPolicy;
}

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
  upstream_routes?: SafeUpstreamRoute[];
  mcp_tool_policy?: MCPToolPolicy;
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
  strategy_preset?: StrategyPresetId | string;
  slim_tool_descriptions?: boolean;
  adaptive_budget_tokens?: number;
  bypass_prefix_cache_guard?: boolean;
  upstream_profile?: UpstreamProfileSummary;
  compiler_profile?: CompilerProfileSummary;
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
  strategy_presets?: StrategyPresetOption[];
  configured_preset?: StrategyPresetId | string;
  effective_preset?: StrategyPresetId | string;
  effective_policy?: ProxySpeedSummary;
  override_sources?: Record<string, string>;
  policy_revision?: number;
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
  upstream_routes?: UpstreamRouteInput[];
  mcp_tool_policy?: MCPToolPolicy;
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
  strategy_preset?: StrategyPresetId;
  slim_tool_descriptions?: boolean;
  adaptive_budget_tokens?: number;
  bypass_prefix_cache_guard?: boolean;
}

export interface ClearHistoryResponse {
  status: 'cleared' | 'partial' | string;
  memory_cleared?: boolean;
  persistence_committed?: boolean;
  retry_pending?: boolean;
  persistence_mode?: string;
  error?: string;
}

export interface ConfigMutationResponse {
  status: string;
  config_path?: string;
  cleared_entries?: number;
  cache_count?: number;
  cache_bytes?: number;
  cache_path?: string;
  memory_cleared?: boolean;
  persistence_committed?: boolean;
  retry_pending?: boolean;
  persistence_mode?: string;
  error?: string;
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
  test_kind?: 'compiler' | string;
  detail: string;
  hint?: string;
  latency_ms: number;
  status_code?: number;
  target_url: string;
  model: string;
  provider_model?: string;
}

export interface TestUpstreamRequest {
  protocol: ProxyProtocolId;
  upstream_url?: string;
  api_key?: string;
  model?: string;
  profile_name?: string;
}

export interface TestUpstreamResponse {
  ok: boolean;
  test_kind: 'upstream' | string;
  protocol: ProxyProtocolId | string;
  configured: boolean;
  reachable: boolean;
  auth_checked: boolean;
  status_code?: number;
  latency_ms: number;
  target_url: string;
  model?: string;
  detail: string;
  hint?: string;
}

export interface TestProxyRequest {
  protocol: ProxyProtocolId;
  upstream_url?: string;
  upstream_api_key?: string;
  model?: string;
  profile_name?: string;
  sample_text?: string;
  dry_run?: boolean;
}

export interface ValidationAttempt {
  attempt: number;
  method: string;
  status: 'passed' | 'failed' | 'repaired' | 'reused_validation' | 'reused_rejection' | string;
  duration_ms?: number;
  detail?: string;
  issues?: string[];
}

export interface StageTiming {
  name: string;
  label: string;
  executed?: boolean;
  status: StageStatus | string;
  start_offset_ms?: number;
  duration_ms: number;
  method?: string;
  detail?: string;
  evidence?: string[];
  attempts?: ValidationAttempt[];
  final_disposition?:
    | 'adopted'
    | 'adopted_after_repair'
    | 'fallback_original'
    | 'dry_run_would_adopt'
    | 'reused_validation'
    | 'reused_rejection'
    | 'not_applicable'
    | string;
}

export interface ProbeStage {
  name:
    | 'upstream_config'
    | 'local_compression'
    | 'local_validation'
    | 'compiler_call'
    | 'live_upstream_request'
    | string;
  label: string;
  status: ProbeStageStatus | string;
  duration_ms: number;
  detail?: string;
}

export interface TestProxyResponse {
  ok: boolean;
  status?: ProbeStatus | string;
  test_kind: 'proxy' | string;
  protocol: ProxyProtocolId | string;
  upstream_configured: boolean;
  upstream_forwarded: boolean;
  upstream_status?: number;
  target_url: string;
  model?: string;
  decision: string;
  reason_code?: string;
  reason_label?: string;
  original_tokens: number;
  compiled_tokens: number;
  saved_tokens: number;
  savings_pct: number;
  latency_ms: number;
  stages?: StageTiming[];
  probe_stages?: ProbeStage[];
  detail: string;
  hint?: string;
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
  adopted_chunks?: number;
  fallback_chunks?: number;
  total_chunks?: number;
  validation: ValidationResult;
  stats: CompileStats;
}

export type CompileResponse = CompileResp;

export interface ABEvalRequest {
  text: string;
  domain?: string;
  profile?: string;
  question?: string;
  upstream_protocol?: ProxyProtocolId;
  upstream_url?: string;
  upstream_model?: string;
  upstream_api_key?: string;
  run_upstream?: boolean;
}

export interface ABEvalValidationSummary {
  status: string;
  method?: string;
  summary?: string;
  issues?: string[];
}

export interface ABEvalResponse {
  original: string;
  compiled: string;
  orig_tokens: number;
  comp_tokens: number;
  saved_tokens: number;
  saved_pct: number;
  compile_ms: number;
  adopted_chunks?: number;
  fallback_chunks?: number;
  total_chunks?: number;
  validation?: ABEvalValidationSummary;
  upstream_ran: boolean;
  upstream_error?: string;
  orig_reply?: string;
  comp_reply?: string;
  orig_latency_ms?: number;
  comp_latency_ms?: number;
  orig_prompt_tokens?: number;
  comp_prompt_tokens?: number;
  overlap_score?: number;
  net_usd_delta?: number;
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
  remaining_sec?: number;
  /** @deprecated legacy alias kept for older test fixtures */
  remaining_seconds?: number;
  last_error?: string;
  target_key?: string;
  profile?: string;
}

export interface ConcurrencyStatus {
  limit: number;
  in_flight: number;
  fg_waiting?: number;
  reserved_foreground?: number;
  /** @deprecated legacy alias */
  waiting?: number;
}

export interface AdaptiveConcurrencyStatus {
  limit?: number;
  min_limit?: number;
  max_limit?: number;
  in_flight?: number;
  waiters?: number;
  baseline_ms?: number;
  backpressure_total?: number;
  rate_limit_total?: number;
  queue_inflation_total?: number;
  pacing_ms?: number;
  /** @deprecated legacy aliases */
  current_limit?: number;
  rate_limit_backoff?: boolean;
}

export interface UpdateCheckStatus {
  latest_version?: string;
  update_available?: boolean;
  checked_at?: string;
}

export interface ProxySpeedSummary {
  dry_run: boolean;
  proxy_mode?: ProxyMode | string;
  experiment_state?: ExperimentState | string;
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
  enable_code_block_dedup?: boolean;
  slim_tool_descriptions?: boolean;
  adaptive_budget_tokens?: number;
  bypass_prefix_cache_guard?: boolean;
  warmup_user_min_hits: number;
  min_runes: number;
  skip_non_prose: boolean;
  local_fast_path: boolean;
  warmup_workers: number;
  warmup_outstanding?: number;
  warmup_in_flight?: number;
  warmup_queue_depth?: number;
  default_domains: string[];
  tool_result_keep_recent: number;
}

export type ProxyPolicy = ProxySpeedSummary;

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
  consumer_pricing_configured?: boolean;
  compiler_pricing_configured?: boolean;
  operating_cost_complete?: boolean;
  unknown_operating_cost_calls?: number;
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
  // v1.8.1 / v1.9.0 honest telemetry additions
  proxy_full_orig_tokens?: number;
  proxy_full_sent_tokens?: number;
  proxy_adopted_orig_tokens?: number;
  full_traffic_savings_rate_pct?: number;
  hit_only_compression_rate_pct?: number;
  passthrough_ratio_pct?: number;
  compiler_cost_ratio_pct?: number;
  validator_input_tokens?: number;
  validator_output_tokens?: number;
  validator_cost_usd?: number;
  total_overhead_cost_usd?: number;
  metering_precision?: MeteringPrecision | string;
  pricing_snapshot_basis?: string;
  // v2.2 honest scope, breakdown & metering quality additions
  scope?: 'session' | 'ledger' | string;
  requests?: number;
  received_requests?: number;
  completed_requests?: number;
  successful_requests?: number;
  metered_requests?: number;
  adopted_requests?: number;
  passthrough_requests?: number;
  dry_run_requests?: number;
  failed_requests?: number;
  cost_breakdown?: OperatingCostBreakdown;
  metering_quality?: MeteringQuality;
}

export interface ProxyBreakdown {
  by_role: Record<string, { orig_tokens: number; saved_tokens: number; adopted_count: number }>;
  by_protocol: Record<string, { requests: number; saved_tokens: number }>;
}

export interface PricingSnapshot {
  consumer_input_usd_per_1m: number;
  compiler_input_usd_per_1m: number;
  compiler_output_usd_per_1m: number;
  cache_read_discount: number;
}

export interface RequestMetering {
  original_tokens: number;
  measured_content_tokens?: number;
  estimated_full_original_tokens?: number;
  denominator_note?: string;
  sent_tokens: number;
  saved_tokens: number;
  candidate_tokens?: number;
  upstream_prompt_tokens?: number;
  compiler_input_tokens: number;
  compiler_output_tokens: number;
  validator_input_tokens: number;
  validator_output_tokens: number;
  precision: 'exact' | 'mixed' | 'estimated' | string;
  metering_quality?: MeteringQuality;
  pricing_basis?: string;
  pricing_available?: boolean;
  pricing_snapshot?: PricingSnapshot;
  gross_saved_usd: number;
  compiler_cost_usd: number;
  validator_cost_usd: number;
  net_saved_usd: number;
  potential_gross_saved_usd?: number | null;
  potential_net_saved_usd?: number | null;
}

export interface ProxyLog {
  id: string;
  request_id?: string;
  timestamp: string;
  protocol: string;
  client_name?: string;
  upstream_model?: string;
  dialect: string;
  domains?: string[];
  mode?: 'live' | 'dry_run' | 'passthrough' | string;
  decision?: string;
  reason?: string;
  reason_code?: string;
  reason_label?: string;
  reason_detail?: string;
  why_adopted?: string[];
  block_reasons?: BlockReason[];
  stages?: StageTiming[];
  metering?: RequestMetering;
  role: string;
  original: string;
  compiled: string;
  ratio: string;
  cache_hit: boolean;
  redacted: boolean;
  real_prompt_tokens?: number;
  upstream_status?: number;
  upstream_route?: string;
  upstream_failovers?: number;
  translated_protocol?: string;
  tier_routed?: string;
  guard_alert?: string;
  mcp_filtered_tools?: number;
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
  upstream_profile?: UpstreamProfileSummary;
  compiler_profile?: CompilerProfileSummary;
}

export interface DryRunLabSummary {
  active: boolean;
  proxy_mode?: ProxyMode | string;
  experiment_state?: ExperimentState | string;
  active_preset?: StrategyPresetId | string;
  started_preset?: StrategyPresetId | string;
  current_preset?: StrategyPresetId | string;
  started_policy_revision?: number;
  effective_policy_digest?: string;
  mixed_policy?: boolean;
  session_id: string;
  started_at?: string;
  completed_at?: string;
  elapsed_sec: number;
  observed_requests: number;
  would_adopt_requests: number;
  total_orig_tokens: number;
  potential_saved_tokens: number;
  potential_savings_rate_pct: number;
  estimated_compiler_cost_usd: number;
  estimated_net_saved_usd: number;
}

export interface DryRunStrategyComparison {
  strategy: 'local_only' | 'balanced' | 'deep' | string;
  label: string;
  potential_saved_tokens: number;
  potential_savings_rate_pct: number;
  estimated_overhead: 'low' | 'medium' | 'high' | string;
  estimated_compiler_cost_usd: number;
  basis?: string;
  comparability?: 'partial_measured' | 'measured' | 'projected' | string;
  source_label?: string;
  effective_preset?: StrategyPresetId | string;
}

export interface DryRunSample {
  id: string;
  timestamp: string;
  protocol: string;
  client_name?: string;
  model?: string;
  orig_tokens: number;
  candidate_tokens: number;
  potential_saved_tokens: number;
  savings_pct: number;
  local_saved_tokens: number;
  reason_code: string;
  reason_label: string;
}

export interface DryRunLabResponse extends DryRunLabSummary {
  note?: string;
  strategy_comparison: DryRunStrategyComparison[];
  recent_samples: DryRunSample[];
}

export interface DryRunLabActionRequest {
  action: 'start' | 'reset' | 'stop' | 'enable_compression';
}

export interface DryRunLabActionResponse {
  status: string;
  lab: DryRunLabResponse;
  proxy_speed: ProxySpeedSummary;
}

export interface ProxyLogsResponse {
  instance_id?: string;
  snapshot_seq?: number;
  server_time_unix?: number;
  compiler_status?: CompilerRuntimeStatus | string;
  proxy_mode?: ProxyMode | string;
  policy_mode?: PolicyMode | string;
  experiment_state?: ExperimentState | string;
  strategy_preset?: StrategyPresetId | string;
  configured_preset?: StrategyPresetId | string;
  effective_preset?: StrategyPresetId | string;
  effective_policy?: ProxySpeedSummary;
  override_sources?: Record<string, string>;
  policy_revision?: number;
  persistence_health?: PersistenceHealth;
  dry_run_lab?: DryRunLabSummary;
  redact_enabled: boolean;
  circuit: CircuitStatus;
  fallback_circuit?: CircuitStatus;
  concurrency: ConcurrencyStatus;
  adaptive_concurrency: AdaptiveConcurrencyStatus;
  proxy_speed: ProxySpeedSummary;
  metrics: ProxyMetrics;
  roi: ProxyROISummary;
  session_roi?: ProxyROISummary;
  ledger_roi?: ProxyROISummary;
  breakdown: ProxyBreakdown;
  storage: ProxyLogStorage;
  setup: ProxySetupInfo;
  logs: ProxyLog[];
  pagination?: PaginationMeta;
}

export interface ProxyPolicyPatch {
  dry_run?: boolean;
  proxy_mode?: ProxyMode;
  strategy_preset?: StrategyPresetId;
  skip_cache_control?: boolean;
  compress_developer?: boolean;
  compress_tool_results?: boolean;
  auto_repair_literals?: boolean;
  compress_tool_descriptions?: boolean;
  tool_result_distill?: ToolResultDistillMode | boolean | string;
  enable_code_block_dedup?: boolean;
  slim_tool_descriptions?: boolean;
  adaptive_budget_tokens?: number;
  bypass_prefix_cache_guard?: boolean;
  async_warmup?: boolean;
  local_fast_path?: boolean;
  compile_budget?: string;
  warmup_user_min_hits?: number;
  default_domains?: string;
  tool_result_keep_recent?: number;
}

export type UpdatePolicyRequest = ProxyPolicyPatch;

export interface ProxyLogActionRequest extends ProxyPolicyPatch {
  action: 'toggle_redact' | 'reset_circuit' | 'update_policy';
  enabled?: boolean;
  expected_policy_revision?: number;
}

export interface ProxyLogActionResponse {
  status: string;
  instance_id?: string;
  snapshot_seq?: number;
  server_time_unix?: number;
  redact_enabled: boolean;
  circuit: CircuitStatus;
  proxy_speed: ProxySpeedSummary;
  proxy_mode?: ProxyMode | string;
  policy_mode?: PolicyMode | string;
  experiment_state?: ExperimentState | string;
  configured_preset?: StrategyPresetId | string;
  effective_preset?: StrategyPresetId | string;
  effective_policy?: ProxySpeedSummary;
  override_sources?: Record<string, string>;
  policy_revision?: number;
}

export interface AuditHistoryEntry {
  id: string;
  request_id?: string;
  created_at: string;
  unix_ts: number;
  timestamp: string;
  source: 'proxy' | 'compile' | string;
  protocol: string;
  client_name?: string;
  upstream_model?: string;
  role: string;
  mode?: 'live' | 'dry_run' | 'passthrough' | string;
  decision: string;
  strategy?: string;
  validation_method?: string;
  upstream_status?: number;
  upstream_route?: string;
  upstream_failovers?: number;
  translated_protocol?: string;
  tier_routed?: string;
  guard_alert?: string;
  mcp_filtered_tools?: number;
  elapsed_ms?: number;
  cache_hit?: boolean;
  redacted?: boolean;
  dialect?: string;
  domains?: string[];
  ratio?: string;
  reason?: string;
  reason_code?: string;
  reason_label?: string;
  reason_detail?: string;
  why_adopted?: string[];
  block_reasons?: BlockReason[];
  stages?: StageTiming[];
  metering?: RequestMetering;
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
  // v1.8.1 / v1.9.0 full-traffic & ledger fields
  proxy_total_orig?: number;
  proxy_total_sent?: number;
  proxy_adopted_orig?: number;
  proxy_requests?: number;
  proxy_adopted_requests?: number;
  proxy_passthrough_requests?: number;
  gross_saved_usd?: number;
  compiler_cost_usd?: number;
  validator_cost_usd?: number;
  net_saved_usd?: number;
}

export interface SavingsTotals {
  orig_tokens: number;
  saved_tokens: number;
  ratio_pct: number;
  proxy_orig?: number;
  proxy_adopted_orig?: number;
  proxy_saved: number;
  hit_only_ratio_pct?: number;
  compile_orig?: number;
  compile_saved: number;
  dry_run_orig: number;
  dry_run_saved: number;
  events: number;
}

export interface ProxyActualMetrics {
  requests: number;
  adopted_requests: number;
  passthrough_requests: number;
  total_orig_tokens: number;
  total_sent_tokens: number;
  adopted_orig_tokens: number;
  saved_tokens: number;
  full_traffic_savings_rate_pct: number;
  hit_only_compression_rate_pct: number;
  passthrough_ratio_pct: number;
}

export interface CompilerWorkbenchMetrics {
  events: number;
  orig_tokens: number;
  compiled_tokens: number;
  reduced_tokens: number;
  avg_reduction_pct: number;
}

export interface DryRunPotentialMetrics {
  requests: number;
  would_adopt_requests: number;
  orig_tokens: number;
  potential_saved_tokens: number;
  potential_savings_rate_pct: number;
  estimated_compiler_cost_usd: number;
}

export interface NetSavingsLedgerSummary {
  original_estimated_cost_usd: number;
  proxy_gross_saved_usd: number;
  compiler_cost_usd: number;
  validator_cost_usd: number;
  total_operating_cost_usd?: number;
  cost_breakdown?: OperatingCostBreakdown;
  net_saved_usd: number;
  net_cost_reduction_pct: number;
  compiler_cost_ratio_pct: number;
  upstream_cache_saved_usd: number;
  metering_precision: MeteringPrecision | string;
  metering_quality?: MeteringQuality;
  pricing_basis?: string;
  pricing_snapshot_applied: boolean;
  pricing_configured: boolean;
  consumer_pricing_configured?: boolean;
  compiler_pricing_configured?: boolean;
  operating_cost_complete?: boolean;
  unknown_operating_cost_calls?: number;
  currency: string;
}

export interface SavingsClientBreakdownRow {
  key: string;
  requests: number;
  adopted_requests: number;
  orig_tokens: number;
  saved_tokens: number;
  savings_rate_pct: number;
  net_saved_usd: number;
}

export interface SavingsModelBreakdownRow {
  key: string;
  requests: number;
  adopted_requests: number;
  orig_tokens: number;
  saved_tokens: number;
  savings_rate_pct: number;
  gross_saved_usd: number;
  compiler_cost_usd: number;
  validator_cost_usd: number;
  net_saved_usd: number;
}

export interface SavingsStrategyBreakdownRow {
  key: string;
  requests: number;
  orig_tokens: number;
  saved_tokens: number;
  savings_rate_pct: number;
}

export interface SavingsBucketStat {
  requests: number;
  orig_tokens: number;
  saved_tokens: number;
}

export interface SavingsBreakdowns {
  by_client?: SavingsClientBreakdownRow[];
  by_upstream_model?: SavingsModelBreakdownRow[];
  by_strategy?: SavingsStrategyBreakdownRow[];
  by_compression_source?: {
    local: SavingsBucketStat;
    llm: SavingsBucketStat;
    passthrough: SavingsBucketStat;
  };
  by_cache_status?: {
    cache_hit: SavingsBucketStat;
    recompiled: SavingsBucketStat;
  };
  by_metering?: {
    exact_requests: number;
    estimated_requests: number;
    sent_provider_requests?: number;
    sent_estimated_requests?: number;
  };
  unattributed_operating_cost_usd?: number;
}

export interface WhyNotCompressedItem {
  code: string;
  label: string;
  count: number;
  share_pct: number;
  orig_tokens: number;
}

export interface SavingsSeries {
  range: SavingsRange | string;
  step_seconds: number;
  start: number;
  end: number;
  points: SavingsPoint[];
  totals: SavingsTotals;
  note: string;
  // v1.8.1 / v1.9.0 honest separated metrics
  proxy_actual?: ProxyActualMetrics;
  compiler_workbench?: CompilerWorkbenchMetrics;
  dry_run_potential?: DryRunPotentialMetrics;
  net_savings?: NetSavingsLedgerSummary;
  breakdowns?: SavingsBreakdowns;
  why_not_compressed?: WhyNotCompressedItem[];
  coverage?: DataCoverage;
}

export interface LedgerEntry {
  id: string;
  request_id?: string;
  unix_ts?: number;
  timestamp: string;
  protocol: string;
  client_name?: string;
  upstream_model?: string;
  strategy?: string;
  decision: string;
  outcome?: string;
  mode?: string;
  compression_source?: string;
  upstream_ok?: boolean;
  exact_metering?: boolean;
  reason_code?: string;
  original_tokens: number;
  sent_tokens: number;
  saved_tokens: number;
  original_cost_usd?: number;
  gross_saved_usd: number;
  compiler_cost_usd: number;
  validator_cost_usd: number;
  upstream_cache_saved_usd?: number;
  net_saved_usd: number;
  pricing_available?: boolean;
  potential_gross_saved_usd?: number | null;
  potential_net_saved_usd?: number | null;
  precision?: 'exact' | 'estimated' | string;
}

export interface XRayComposition {
  system_prompt: number;
  tool_schemas: number;
  file_reads: number;
  shell_logs: number;
  conversation: number;
}

export interface XRayMCPServer {
  server: string;
  defined_tools: number;
  called_tools: number;
  unused_tools: number;
  call_count: number;
  avg_tokens_per_turn: number;
  total_tokens: number;
  wasted_tokens: number;
  is_zombie: boolean;
}

export interface XRayFileHotspot {
  path: string;
  read_count: number;
  total_tokens: number;
  saved_tokens: number;
  remaining_tokens: number;
}

export interface XRayRecommendation {
  id: string;
  severity: 'high' | 'medium' | 'low' | string;
  category: string;
  title: string;
  detail: string;
  est_saved_tokens_per_turn: number;
  action_command?: string;
}

export interface XRayReport {
  range: string;
  requests_analyzed: number;
  total_tokens: number;
  saved_tokens: number;
  composition: XRayComposition;
  mcp_servers: XRayMCPServer[];
  file_hotspots: XRayFileHotspot[];
  recommendations: XRayRecommendation[];
  updated_at: string;
}

export type SessionWatermarkLevel = 'ok' | 'warn' | 'critical';

export interface SessionTurnPoint {
  turn: number;
  timestamp: string;
  orig_tokens: number;
  sent_tokens: number;
  saved_tokens: number;
  cached_tokens: number;
  fast_tier: boolean;
  guard_alert: boolean;
  outcome: string;
}

export interface SessionSummary {
  session_id: string;
  client_name: string;
  protocol: string;
  model: string;
  context_window_tokens: number;
  started_at: string;
  last_seen_at: string;
  turns: number;
  latest_context_tokens: number;
  peak_context_tokens: number;
  window_utilization_pct: number;
  avg_tokens_per_turn: number;
  estimated_turns_remaining: number;
  watermark_level: SessionWatermarkLevel;
  cache_hit_turns: number;
  cache_hit_rate_pct: number;
  fast_tier_turns: number;
  fast_tier_rate_pct: number;
  guard_alert_turns: number;
  total_original_tokens: number;
  total_saved_tokens: number;
  savings_rate_pct: number;
  net_saved_usd: number;
  points: SessionTurnPoint[];
}

export interface SessionReport {
  range: SavingsRange | string;
  sessions_total: number;
  active_sessions: number;
  watermark_alerts: number;
  sessions: SessionSummary[];
  updated_at: string;
}

export type ProjectRuleAction = 'preserve' | 'skip_distill' | 'skeleton' | 'aggressive';

export interface ProjectRule {
  name: string;
  match_path?: string;
  match_tool?: string;
  match_role?: string;
  action: ProjectRuleAction;
}

export interface ProjectRulesStatus {
  workspace_dir: string;
  rules_file?: string;
  rules_loaded: boolean;
  ignore_file?: string;
  ignore_loaded: boolean;
  preserve_paths: string[];
  ignore_patterns: string[];
  rules: ProjectRule[];
  error?: string;
}

export interface LedgerResponse {
  range: SavingsRange | string;
  summary: NetSavingsLedgerSummary;
  proxy_actual?: ProxyActualMetrics;
  compiler_workbench?: CompilerWorkbenchMetrics;
  dry_run_potential?: DryRunPotentialMetrics;
  breakdowns: SavingsBreakdowns;
  why_not_compressed: WhyNotCompressedItem[];
  recent_entries: LedgerEntry[];
  coverage?: DataCoverage;
}

export interface ListenContext {
  addr: string;
  mode: 'loopback' | 'lan' | string;
  port?: number | string;
  public_url?: string;
  is_custom_port?: boolean;
  lan_urls?: string[];
  recommended_wrap_prefix?: string;
  recommended_doctor_cmd?: string;
}

export interface HealthResponse {
  status: string;
  version: string;
  instance_id?: string;
  snapshot_seq?: number;
  server_time_unix?: number;
  compiler_status?: CompilerRuntimeStatus | string;
  proxy_mode?: ProxyMode | string;
  policy_mode?: PolicyMode | string;
  experiment_state?: ExperimentState | string;
  strategy_preset?: StrategyPresetId | string;
  configured_preset?: StrategyPresetId | string;
  effective_preset?: StrategyPresetId | string;
  effective_policy?: ProxySpeedSummary;
  override_sources?: Record<string, string>;
  policy_revision?: number;
  persistence_health?: PersistenceHealth;
  circuit: CircuitStatus;
  concurrency: ConcurrencyStatus;
  adaptive_concurrency: AdaptiveConcurrencyStatus;
  proxy_speed: ProxySpeedSummary;
  metrics: ProxyMetrics;
  roi: ProxyROISummary;
  session_roi?: ProxyROISummary;
  ledger_roi?: ProxyROISummary;
  breakdown: ProxyBreakdown;
  upstream_profile?: UpstreamProfileSummary;
  compiler_profile?: CompilerProfileSummary;
  dry_run_lab?: DryRunLabSummary;
  profile: {
    name: string;
    model: string;
    fallback_profile: string;
    strategy_preset?: StrategyPresetId | string;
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
  listen?: ListenContext;
  update_check?: UpdateCheckStatus;
  active_sessions?: number;
  session_watermark_alerts?: number;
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
