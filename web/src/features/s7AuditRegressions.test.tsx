import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, BabelApiError } from '../api/client';
import type {
  AuditHistoryEntry,
  AuditHistoryResponse,
  ConfigResponse,
  DomainsResponse,
  HealthResponse,
  ProxyLogsResponse,
  SavingsBreakdowns,
} from '../api/types';
import App from '../app/App';
import DomainPackSelector from '../components/compiler/DomainPackSelector';
import ValidationBreakdown from '../components/compiler/ValidationBreakdown';
import BreakdownTables from '../components/insights/BreakdownTables';
import DiffViewer from '../components/ui/DiffViewer';
import { ToastProvider } from '../components/ui/ToastProvider';
import RequestInspectorDrawer, { type InspectorRecord } from '../shared/components/RequestInspectorDrawer';
import { formatStrategyLabel } from '../shared/formatting/strategies';
import CompilerPage from './compiler/CompilerPage';
import DomainsPage from './domains/DomainsPage';
import HistoryPage from './history/HistoryPage';
import HonestMetricsGrid from './insights/components/HonestMetricsGrid';
import SavingsBreakdownPanel from './insights/components/SavingsBreakdownPanel';
import CompactTopologyBar from './proxy/components/CompactTopologyBar';
import ProxyPage from './proxy/ProxyPage';
import SettingsPage from './settings/SettingsPage';

function makeBaseHealth(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.3.0',
    instance_id: 'babel-s7-test',
    snapshot_seq: 1,
    server_time_unix: 1700000100,
    compiler_status: 'ready',
    proxy_mode: 'active',
    policy_mode: 'active',
    experiment_state: 'idle',
    strategy_preset: 'balanced',
    configured_preset: 'balanced',
    policy_revision: 1,
    circuit: { state: 'CLOSED', failures: 0, threshold: 3 },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: {},
    proxy_speed: {
      dry_run: false,
      proxy_mode: 'active',
      experiment_state: 'idle',
      validation_cache_ttl: '10m',
      negative_cache_ttl: '2m',
      compile_budget: '5s',
      async_warmup: true,
      skip_cache_control: true,
      validation_cache_persist: false,
      compress_developer: true,
      compress_tool_results: true,
      auto_repair_literals: true,
      compress_tool_descriptions: false,
      tool_result_distill: 'off',
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 2,
      default_domains: ['auto'],
      tool_result_keep_recent: 2,
    },
    metrics: {
      requests_total: 32,
      adopted_total: 12,
      adopted_orig_tokens_total: 12000,
      adopted_saved_tokens_total: 4200,
      fast_path_hit_total: 4,
      passthrough_total: 20,
      bypass_total: 0,
      dry_run_total: 0,
      dry_run_would_adopt_total: 0,
      dry_run_orig_tokens_total: 0,
      dry_run_potential_saved_tokens_total: 0,
      validation_rejected_total: 1,
      oversize_total: 0,
      budget_timeout_total: 0,
      upstream_error_total: 0,
      redact_async_total: 0,
      redact_sync_fallback_total: 0,
      redact_matched_total: 0,
      compile_samples_total: 8,
      compile_under_2s_total: 8,
      compile_over_2s_total: 0,
      compile_ms_window_count: 8,
      compile_ms_p50: 110,
      compile_ms_p95: 190,
      compile_ms_max: 240,
      local_fast_total: 4,
      cache_hit_total: 8,
      cache_miss_total: 4,
      cache_prefix_protected_total: 0,
      chunk_cache_hit_total: 0,
      upstream_prompt_tokens_total: 7800,
      upstream_cached_tokens_total: 0,
      upstream_cache_creation_tokens_total: 0,
      compiler_calls_total: 4,
      compiler_prompt_tokens_total: 1200,
      compiler_completion_tokens_total: 400,
      tool_result_compacted_total: 0,
      compiler_failover_total: 0,
      compiler_rate_limit_total: 0,
      warmup_shed_total: 0,
      chunk_singleflight_saved_total: 0,
      literal_repair_attempt_total: 0,
      literal_repair_success_total: 0,
      tool_result_distilled_total: 0,
    },
    roi: {
      scope: 'session',
      requests: 32,
      received_requests: 32,
      completed_requests: 32,
      successful_requests: 32,
      metered_requests: 32,
      adopted_requests: 12,
      passthrough_requests: 20,
      dry_run_requests: 0,
      failed_requests: 0,
      adopted_saved_tokens: 4200,
      compiler_calls: 4,
      compiler_input_tokens: 1200,
      compiler_output_tokens: 400,
      compiler_total_tokens: 1600,
      net_saved_tokens: 2600,
      upstream_prompt_tokens: 7800,
      upstream_cached_tokens: 0,
      upstream_cache_creation_tokens: 0,
      break_even_reached: true,
      pricing_configured: true,
      consumer_pricing_configured: true,
      compiler_pricing_configured: true,
      operating_cost_complete: true,
      unknown_operating_cost_calls: 0,
      compiler_cost_usd: 0.0003,
      compiler_cost_usd_exact: 0.0003,
      consumer_gross_saved_usd: 0.0126,
      upstream_cache_saved_usd: 0,
      net_saved_usd: 0.0123,
      net_saved_usd_exact: 0.0123,
      combined_saved_usd: 0.0123,
      roi_multiple: 42,
      cost_break_even_reached: true,
      token_encoding: 'o200k_base',
      measurement_kind: 'exact',
      pricing_disclaimer: '',
      proxy_full_orig_tokens: 12000,
      proxy_full_sent_tokens: 7800,
      full_traffic_savings_rate_pct: 35,
      hit_only_compression_rate_pct: 52,
    },
    ledger_roi: {
      scope: 'ledger',
      requests: 64,
      received_requests: 64,
      completed_requests: 64,
      successful_requests: 64,
      metered_requests: 64,
      adopted_requests: 24,
      passthrough_requests: 40,
      dry_run_requests: 0,
      failed_requests: 0,
      adopted_saved_tokens: 8400,
      compiler_calls: 8,
      compiler_input_tokens: 2400,
      compiler_output_tokens: 800,
      compiler_total_tokens: 3200,
      net_saved_tokens: 5200,
      upstream_prompt_tokens: 15600,
      upstream_cached_tokens: 0,
      upstream_cache_creation_tokens: 0,
      break_even_reached: true,
      pricing_configured: true,
      consumer_pricing_configured: true,
      compiler_pricing_configured: true,
      operating_cost_complete: true,
      unknown_operating_cost_calls: 0,
      compiler_cost_usd: 0.0006,
      compiler_cost_usd_exact: 0.0006,
      consumer_gross_saved_usd: 0.0252,
      upstream_cache_saved_usd: 0,
      net_saved_usd: 0.0246,
      net_saved_usd_exact: 0.0246,
      combined_saved_usd: 0.0246,
      roi_multiple: 42,
      cost_break_even_reached: true,
      token_encoding: 'o200k_base',
      measurement_kind: 'exact',
      pricing_disclaimer: '',
      proxy_full_orig_tokens: 24000,
      proxy_full_sent_tokens: 15600,
      full_traffic_savings_rate_pct: 35,
      hit_only_compression_rate_pct: 52,
    },
    breakdown: {
      by_protocol: { openai: { requests: 12, saved_tokens: 475 } },
      by_role: { system: { orig_tokens: 1000, saved_tokens: 475, adopted_count: 12 } },
    },
    profile: {
      name: 'main',
      model: 'deepseek-chat',
      fallback_profile: '',
      disable_thinking: true,
      reasoning_effort: '',
      token_encoding: 'o200k_base',
      upstream_url: '',
      upstream_openai: 'https://api.openai.com/v1',
      upstream_anthropic: 'https://api.anthropic.com',
      upstream_gemini: 'https://generativelanguage.googleapis.com',
      compiler_input_usd_per_1m: 0.14,
      compiler_output_usd_per_1m: 0.28,
      consumer_input_usd_per_1m: 3.0,
      cache_read_discount: 0.9,
    },
    cache: { entries: 4, bytes: 2048 },
    ...overrides,
  };
}

const SAMPLE_DOMAINS: DomainsResponse = {
  status: 'ok',
  count: 2,
  domains: [
    {
      schema_version: 1,
      name: 'coding-agent',
      label: '编程代理规范',
      version: 1,
      source: 'builtin',
      entries: [
        {
          id: 'verify-tests',
          canonical: '验证测试不变量',
          use_when: ['代码修改后需要验证时'],
        },
      ],
    },
    {
      schema_version: 1,
      name: 's7-test-pack',
      label: 'S7 自定义词包',
      version: 1,
      source: 'global',
      entries: [
        {
          id: 'rule-1',
          canonical: '保留原始配置',
          use_when: ['配置同步时'],
        },
      ],
    },
  ],
  public_symbols: [{ symbol: '⇒', meaning: '蕴涵' }],
  global_dir: '/tmp/global',
  workspace_dir: '/tmp/workspace',
};

describe('Sprint 7 UI/UX Audit Regressions (S7-UI-01..S7-UI-12)', () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    vi.restoreAllMocks();
  });

  it('S7-UI-01: rejected compiles never show green 已收敛 / -N tok / 节省 N Token / 发送内容 across CompilerPage, HistoryPage, and Inspector', async () => {
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(SAMPLE_DOMAINS);
    vi.spyOn(apiClient, 'analyze').mockResolvedValue({
      original_tokens: 137,
      original_chars: 320,
      lines: 4,
      measurement_kind: 'exact',
      measurement_encoding: 'o200k_base',
      language: 'zh',
      protected_tokens: 20,
      json_tokens: 0,
      code_tokens: 0,
      technical_tokens: 10,
      prose_tokens: 107,
      protected_ratio: 0.15,
      json_ratio: 0,
      local_fast_tokens: 130,
      local_fast_saved_tokens: 7,
      local_fast_saved_pct: 5.1,
      local_fast_changed: true,
      recommended_strategy: 'llm_compile',
      reasons: [],
      estimated_break_even_turns: 2,
    });
    vi.spyOn(apiClient, 'compileStream').mockRejectedValueOnce(
      new BabelApiError('[语义门禁拦截] 缺失字面量: API_SECRET_TOKEN; 缺失数值: 500', {
        status: 422,
        validation: {
          status: 'failed',
          method: 'local_checks',
          policy_version: 'semantic-gate-v2',
          issues: ['缺失字面量: API_SECRET_TOKEN', '缺失数值: 500'],
        },
        data: {
          compiled: '∀short_candidate_missing_literals',
          dialect: 'babel',
          cache_hit: false,
          strategy: 'llm_compile',
          elapsed_ms: 120,
          stats: {
            original_chars: 320,
            compiled_chars: 33,
            original_tokens: 137,
            compiled_tokens: 17,
            compression_ratio: '87.6%',
            measurement_kind: 'exact',
            measurement_source: 'tokenizer',
            measurement_scope: 'text',
            measurement_encoding: 'o200k_base',
            measurement_version: '1.0',
          },
        },
      }),
    );

    const { unmount } = render(
      <ToastProvider>
        <CompilerPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );

    fireEvent.change(screen.getByLabelText('原文 Prompt'), {
      target: { value: 'Must preserve API_SECRET_TOKEN and limit 500.' },
    });
    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      expect(screen.getByText('· 校验未通过')).toBeInTheDocument();
    });
    expect(screen.queryByText('· 已收敛')).not.toBeInTheDocument();
    expect(screen.queryByText('-120 tok')).not.toBeInTheDocument();
    expect(screen.getByText('0 tok（候选少 120 tok 未采纳）')).toBeInTheDocument();
    expect(screen.getByText('0.0%（未采纳）')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Diff 对比/ }));
    expect(screen.getByText('未采纳候选')).toBeInTheDocument();
    unmount();

    // HistoryPage + RequestInspectorDrawer for a failed compile record (even with legacy positive saved_tokens)
    const failedEntry: AuditHistoryEntry = {
      id: 'aud-rejected-1',
      created_at: '2026-12-17T10:30:00Z',
      unix_ts: 1700000300,
      timestamp: '2026-12-17 10:30:00',
      source: 'compile',
      protocol: 'compiler',
      role: 'prompt',
      decision: 'failed',
      reason_code: 'validation_failed_fallback',
      original_tokens: 137,
      compiled_tokens: 17,
      saved_tokens: 120,
      ratio: '-87.6%',
      elapsed_ms: 120,
      original: 'Original prompt with API_SECRET_TOKEN',
      compiled: '∀short_candidate_missing_literals',
    };
    const historyResp: AuditHistoryResponse = {
      entries: [failedEntry],
      pagination: { page: 1, page_size: 20, total_entries: 1, filtered_total: 1, total_pages: 1 },
      summary: {
        total: 1,
        proxy_count: 0,
        compile_count: 1,
        adopted_count: 0,
        local_count: 0,
        dry_run_count: 0,
        error_count: 0,
        failed_count: 1,
        saved_tokens: 0,
        orig_tokens: 137,
        retention_days: 30,
      },
      storage: { entries: 1, unique_bytes: 512, dedup_saved_bytes: 0, persisted: true },
    };
    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(historyResp);

    render(
      <ToastProvider>
        <HistoryPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const rows = await screen.findAllByRole('row');
    const dataRow = rows[1];
    expect(within(dataRow).queryByText('-120')).not.toBeInTheDocument();
    expect(within(dataRow).getByText('0')).toBeInTheDocument();

    // Clicking the row opens Inspector directly (also exercises S7-UI-05)
    fireEvent.click(dataRow);
    const drawer = await screen.findByRole('dialog', { name: '历史审计详情' });
    expect(within(drawer).getByText(/137 → 137 Token/)).toBeInTheDocument();
    expect(within(drawer).queryByText(/节省 120 Token/)).not.toBeInTheDocument();
    expect(within(drawer).getByText(/校验未通过 · 节省 0 Token/)).toBeInTheDocument();
    expect(within(drawer).getByText(/未采纳候选 \(\d+ 字符\)/)).toBeInTheDocument();
    expect(within(drawer).queryByText(/发送内容/)).not.toBeInTheDocument();
  });

  it('S7-UI-02: preserves compat_default preset on unrelated field save and displays 兼容默认配置 cleanly', async () => {
    const cliCompatConfig: ConfigResponse = {
      active_profile: 'main',
      config_path: '/tmp/.babel_config.json',
      cache_path: '/tmp/.babel_cache.json',
      cache_count: 0,
      cache_bytes: 0,
      configured_preset: 'compat_default',
      effective_preset: 'compat_default',
      token_encodings: ['estimate', 'o200k_base'],
      validation_modes: ['compare', 'blind'],
      profiles: {
        main: {
          name: 'main',
          api_key_masked: 'sk-***1111',
          has_api_key: true,
          base_url: 'https://api.deepseek.com/chat/completions',
          model: 'deepseek-chat',
          upstream_url: '',
          upstream_openai: 'https://api.openai.com/v1',
          upstream_anthropic: 'https://api.anthropic.com',
          upstream_gemini: '',
          token_encoding: 'o200k_base',
          validation_mode: 'compare',
          reader_profile: '',
          audit_profile: '',
          fallback_profile: '',
          disable_thinking: true,
          reasoning_effort: '',
          compiler_input_usd_per_1m: 0.14,
          compiler_output_usd_per_1m: 0.28,
          consumer_input_usd_per_1m: 3.0,
          cache_read_discount: 0.9,
          strategy_preset: 'compat_default',
        },
        backup: {
          name: 'backup',
          api_key_masked: 'sk-***2222',
          has_api_key: true,
          base_url: 'https://api.openai.com/v1/chat/completions',
          model: 'gpt-4o-mini',
          upstream_url: '',
          upstream_openai: '',
          upstream_anthropic: '',
          upstream_gemini: '',
          token_encoding: 'o200k_base',
          validation_mode: 'compare',
          reader_profile: '',
          audit_profile: '',
          fallback_profile: '',
          disable_thinking: false,
          reasoning_effort: '',
          compiler_input_usd_per_1m: 0.15,
          compiler_output_usd_per_1m: 0.6,
          consumer_input_usd_per_1m: 3.0,
          cache_read_discount: 0.9,
          strategy_preset: 'balanced',
        },
      },
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(cliCompatConfig);
    const saveSpy = vi.spyOn(apiClient, 'saveConfig').mockResolvedValue({ status: 'ok' });

    render(
      <ToastProvider>
        <SettingsPage health={makeBaseHealth({ configured_preset: 'compat_default' })} authRevision={0} />
      </ToastProvider>,
    );

    const strategySection = await screen.findByRole('region', { name: '压缩策略' });
    expect(within(strategySection).getByText('兼容默认配置')).toBeInTheDocument();
    expect(within(strategySection).getByTestId('strategy-compat-default-hint')).toBeInTheDocument();
    expect(within(strategySection).getByRole('radio', { name: /平衡模式/ })).not.toBeChecked();

    // Modify unrelated field (fallback_profile) and save -> MUST NOT overwrite strategy_preset to balanced!
    fireEvent.change(screen.getByLabelText('备用溢出方案'), { target: { value: 'backup' } });
    fireEvent.click(screen.getByRole('button', { name: '保存并激活方案' }));

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1);
    });
    const firstPayload = saveSpy.mock.calls[0][0];
    expect(firstPayload.fallback_profile).toBe('backup');
    expect(firstPayload).not.toHaveProperty('strategy_preset');

    // Explicitly selecting a preset radio DOES send strategy_preset on save
    fireEvent.click(within(strategySection).getByRole('radio', { name: /极速模式/ }));
    fireEvent.click(screen.getByRole('button', { name: '保存并激活方案' }));

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(2);
    });
    expect(saveSpy.mock.calls[1][0].strategy_preset).toBe('instant');
  });

  it('S7-UI-03 & S7-UI-08: deriveStages never marks validation_method=none or warmup_rejected as passed, dedupes 不适用, pins close button, and labels fallback stages', () => {
    const warmupRejectedRecord: InspectorRecord = {
      id: 'req-warmup-rej-1',
      created_at: '2026-12-17T10:32:00Z',
      unix_ts: 1700000320,
      timestamp: '2026-12-17 10:32:00',
      source: 'proxy',
      protocol: 'openai',
      role: 'system',
      decision: 'kept_original',
      strategy: 'warmup_rejected',
      reason_code: 'warmup_cooldown',
      validation_method: 'none',
      original: 'Original text',
      compiled: 'Original text',
    };

    const { rerender } = render(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={warmupRejectedRecord}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );

    const drawer = screen.getByTestId('request-inspector-drawer');
    // S7-UI-08: fallback stages heading
    expect(within(drawer).getByText('请求处理过程（由审计字段推断）')).toBeInTheDocument();
    expect(within(drawer).queryByText('请求处理过程（真实阶段观测）')).not.toBeInTheDocument();
    // S7-UI-08: close button stays direct shrink-0 child of top-right non-wrapping header
    const closeBtn = within(drawer).getByRole('button', { name: '关闭详情抽屉' });
    expect(closeBtn.className).toContain('shrink-0');
    expect(closeBtn.parentElement?.className).toContain('items-start');
    expect(closeBtn.parentElement?.className).toContain('justify-between');
    expect(closeBtn.parentElement?.className).not.toContain('flex-wrap');
    // S7-UI-03: warmup_rejected + validation_method='none' -> validate stage status is 'failed', NOT green 'passed'
    const checklist = within(drawer).getByTestId('inspector-stage-checklist');
    const validateStage = checklist.querySelector('[data-stage-name="validate"]');
    expect(validateStage).toHaveAttribute('data-stage-status', 'failed');
    expect(validateStage?.textContent).not.toContain('已通过');
    expect(validateStage?.textContent).not.toContain('(none)');
    // S7-UI-10: strategy tag localized
    expect(within(drawer).getByText('策略 预热校验未通过')).toBeInTheDocument();

    // S7-UI-03: normal passthrough with validation_method='none' -> skipped (unexecuted), NEVER passed
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={{
            ...warmupRejectedRecord,
            id: 'req-none-2',
            strategy: 'passthrough',
            reason_code: 'too_short',
            validation_method: 'none',
          }}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    const validateSkipped = screen
      .getByTestId('inspector-stage-checklist')
      .querySelector('[data-stage-name="validate"]');
    expect(validateSkipped).toHaveAttribute('data-stage-status', 'skipped');
    expect(validateSkipped?.textContent).not.toContain('已通过');

    // S7-UI-08: real stages heading + deduped 不适用 tag (stMeta.label === disposition.label)
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={{
            ...warmupRejectedRecord,
            id: 'req-real-stages-3',
            strategy: 'short_prompt',
            stages: [
              {
                name: 'validate',
                label: '结构与语义校验',
                executed: false,
                status: 'not_applicable',
                final_disposition: 'not_applicable',
                duration_ms: 0,
              },
            ],
          }}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    expect(screen.getByText('请求处理过程（真实阶段观测）')).toBeInTheDocument();
    const realValidateStage = screen
      .getByTestId('inspector-stage-checklist')
      .querySelector('[data-stage-name="validate"]') as HTMLElement;
    expect(within(realValidateStage).getAllByText('不适用')).toHaveLength(1);
    // Also deduped in pipeline tab table
    fireEvent.click(within(screen.getByTestId('request-inspector-drawer')).getByRole('tab', { name: '处理过程' }));
    const pipelinePanel = screen.getByRole('tabpanel', { name: '处理过程' });
    expect(within(pipelinePanel).getAllByText('不适用')).toHaveLength(1);
  });

  it('S7-UI-04: DomainsPage blocks silent overwrite on new pack or rename collision with existing pack', async () => {
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(SAMPLE_DOMAINS);
    const mutateSpy = vi.spyOn(apiClient, 'mutateDomain').mockResolvedValue(SAMPLE_DOMAINS);

    render(
      <ToastProvider>
        <DomainsPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );

    await screen.findByRole('button', { name: /S7 自定义词包/ });

    // Case 1: New pack colliding with existing 's7-test-pack'
    fireEvent.click(screen.getByRole('button', { name: '新建' }));
    fireEvent.change(screen.getByLabelText('领域标识'), { target: { value: 's7-test-pack' } });
    fireEvent.change(screen.getByLabelText('显示名称'), { target: { value: '覆盖尝试' } });
    fireEvent.change(screen.getByLabelText('标准术语'), { target: { value: '某术语' } });
    fireEvent.change(screen.getByLabelText('适用条件'), { target: { value: '始终适用' } });
    fireEvent.click(screen.getByRole('button', { name: '保存并加载领域' }));

    await waitFor(() => {
      expect(screen.getAllByText(/领域标识 \[s7-test-pack\] 已存在/).length).toBeGreaterThan(0);
    });
    expect(mutateSpy).not.toHaveBeenCalled();

    // Switch back to coding-agent (discard new draft) and rename it to existing 's7-test-pack'
    fireEvent.click(screen.getByRole('button', { name: /编程代理规范/ }));
    fireEvent.click(screen.getByRole('button', { name: '放弃并继续' }));
    fireEvent.change(screen.getByLabelText('领域标识'), { target: { value: 's7-test-pack' } });
    fireEvent.click(screen.getByRole('button', { name: '保存并加载领域' }));

    await waitFor(() => {
      expect(screen.getAllByText(/领域标识 \[s7-test-pack\] 已存在/).length).toBeGreaterThan(0);
    });
    expect(mutateSpy).not.toHaveBeenCalled();
  });

  it('S7-UI-05: HistoryPage row click opens Inspector (skipping interactive children) and uses responsive grid layout', async () => {
    const entry: AuditHistoryEntry = {
      id: 'hist-click-1',
      created_at: '2026-12-17T10:35:00Z',
      unix_ts: 1700000400,
      timestamp: '2026-12-17 10:35:00',
      source: 'proxy',
      protocol: 'anthropic',
      role: 'system',
      decision: 'adopted',
      saved_tokens: 240,
      ratio: '-40.0%',
      elapsed_ms: 45,
      text_omitted: true,
      original: '',
      compiled: '',
    };
    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce({
      entries: [entry],
      pagination: { page: 1, page_size: 20, total_entries: 1, filtered_total: 1, total_pages: 1 },
      summary: {
        total: 1,
        proxy_count: 1,
        compile_count: 0,
        adopted_count: 1,
        local_count: 0,
        dry_run_count: 0,
        error_count: 0,
        failed_count: 0,
        saved_tokens: 240,
        orig_tokens: 600,
        retention_days: 30,
      },
      storage: { entries: 1, unique_bytes: 512, dedup_saved_bytes: 0, persisted: true },
    });
    const detailSpy = vi.spyOn(apiClient, 'getHistoryDetail').mockResolvedValue({
      entry: { ...entry, text_omitted: false, original: 'orig prompt', compiled: 'comp prompt' },
    });

    render(
      <ToastProvider>
        <HistoryPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const rows = await screen.findAllByRole('row');
    const row = rows[1];
    expect(row.className).toContain('grid');
    expect(row.className).toContain('lg:table-row');

    // Clicking the inspect button triggers openDetail once (no double call via row bubbling)
    fireEvent.click(within(row).getByRole('button', { name: '查看 hist-click-1 对比详情' }));
    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledTimes(1);
    });
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '历史审计详情' })).not.toBeInTheDocument();
    });

    // Clicking directly on the row cell opens Inspector
    fireEvent.click(within(row).getByText('12-17 10:35:00'));
    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledTimes(2);
    });
    expect(await screen.findByRole('dialog', { name: '历史审计详情' })).toBeInTheDocument();
  });

  it('S7-UI-06: App tab navigation guards unsaved Domains edits with ConfirmDialog', async () => {
    vi.spyOn(apiClient, 'healthz').mockResolvedValue(makeBaseHealth());
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(SAMPLE_DOMAINS);

    render(<App initialTab="domains" />);

    await screen.findByRole('heading', { name: '领域词典库' });
    fireEvent.click(screen.getByRole('button', { name: '新建' }));

    // Attempt to leave Domains tab with dirty draft -> ConfirmDialog intercepts
    fireEvent.click(screen.getByRole('tab', { name: '提示词编译' }));
    const dialog = await screen.findByRole('dialog', { name: '离开领域库？当前有未保存的词典修改' });
    fireEvent.click(within(dialog).getByRole('button', { name: '留在领域库' }));
    expect(screen.getByRole('heading', { name: '领域词典库' })).toBeInTheDocument();

    // Confirming discard navigates cleanly
    fireEvent.click(screen.getByRole('tab', { name: '提示词编译' }));
    const dialog2 = await screen.findByRole('dialog', { name: '离开领域库？当前有未保存的词典修改' });
    fireEvent.click(within(dialog2).getByRole('button', { name: '放弃修改并离开' }));
    expect(await screen.findByRole('heading', { name: '提示词编译台' })).toBeInTheDocument();
  });

  it('S7-UI-07: clears validationDetail on input edit and avoids printing duplicate validation issues', async () => {
    // 1. ValidationBreakdown deduplication
    const { rerender, unmount } = render(
      <ValidationBreakdown
        validation={{
          status: 'failed',
          method: 'local_checks',
          policy_version: 'semantic-gate-v2',
          issues: ['缺失字面量: TOKEN_A', '缺失数值: 42'],
        }}
        detailMessage="[语义门禁拦截] 缺失字面量: TOKEN_A; 缺失数值: 42"
      />,
    );
    expect(screen.getByText('[语义门禁拦截]')).toBeInTheDocument();
    expect(screen.getAllByText(/缺失字面量: TOKEN_A/)).toHaveLength(1);
    expect(screen.getAllByText(/缺失数值: 42/)).toHaveLength(1);

    // Pure concatenation without prefix omits detail block completely
    rerender(
      <ValidationBreakdown
        validation={{
          status: 'failed',
          method: 'local_checks',
          policy_version: 'semantic-gate-v2',
          issues: ['缺失字面量: TOKEN_A'],
        }}
        detailMessage="缺失字面量: TOKEN_A"
      />,
    );
    expect(screen.getAllByText('缺失字面量: TOKEN_A')).toHaveLength(1);
    unmount();

    // 2. CompilerPage clears stale validationDetail on edit
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(SAMPLE_DOMAINS);
    vi.spyOn(apiClient, 'analyze').mockResolvedValue({
      original_tokens: 50,
      original_chars: 120,
      lines: 2,
      measurement_kind: 'exact',
      measurement_encoding: 'o200k_base',
      language: 'zh',
      protected_tokens: 0,
      json_tokens: 0,
      code_tokens: 0,
      technical_tokens: 0,
      prose_tokens: 50,
      protected_ratio: 0,
      json_ratio: 0,
      local_fast_tokens: 50,
      local_fast_saved_tokens: 0,
      local_fast_saved_pct: 0,
      local_fast_changed: false,
      recommended_strategy: 'llm_compile',
      reasons: [],
      estimated_break_even_turns: 2,
    });
    vi.spyOn(apiClient, 'compileStream').mockRejectedValueOnce(
      new BabelApiError('[语义门禁拦截] 缺失字面量: SECRET_X', {
        status: 422,
        validation: {
          status: 'failed',
          method: 'local_checks',
          policy_version: 'semantic-gate-v2',
          issues: ['缺失字面量: SECRET_X'],
        },
        data: {
          compiled: 'bad candidate',
          dialect: 'babel',
          cache_hit: false,
          strategy: 'llm_compile',
          elapsed_ms: 80,
          stats: {
            original_chars: 120,
            compiled_chars: 13,
            original_tokens: 50,
            compiled_tokens: 10,
            compression_ratio: '80.0%',
            measurement_kind: 'exact',
            measurement_source: 'tokenizer',
            measurement_scope: 'text',
            measurement_encoding: 'o200k_base',
            measurement_version: '1.0',
          },
        },
      }),
    );

    render(
      <ToastProvider>
        <CompilerPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const input = screen.getByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: 'Keep SECRET_X intact' } });
    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      expect(screen.getByText('[语义门禁拦截]')).toBeInTheDocument();
    });

    // Editing input clears stale validationDetail and flips to 未校验
    fireEvent.change(input, { target: { value: 'Keep SECRET_X intact (edited)' } });
    expect(screen.getByText('未校验')).toBeInTheDocument();
    expect(screen.queryByText('[语义门禁拦截]')).not.toBeInTheDocument();
    expect(screen.queryByText(/缺失字面量: SECRET_X/)).not.toBeInTheDocument();
  });

  it('S7-UI-09: enforces >=24px hit area classes and aria-pressed on DiffViewer mode buttons', async () => {
    const { unmount: unmountPack } = render(
      <DomainPackSelector
        packs={SAMPLE_DOMAINS.domains}
        selectedDomains={[]}
        loading={false}
        onToggleDomain={vi.fn()}
        onRefresh={vi.fn()}
      />,
    );
    const refreshBtn = screen.getByRole('button', { name: '刷新词包' });
    expect(refreshBtn.className).toContain('min-h-6');
    expect(refreshBtn.className).toContain('py-1');
    unmountPack();

    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(SAMPLE_DOMAINS);
    const { unmount: unmountCompiler } = render(
      <ToastProvider>
        <CompilerPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );
    const advBtn = screen.getByRole('button', { name: /计数编码与盲读阅读器设置/ });
    expect(advBtn.className).toContain('min-h-6');
    expect(advBtn.className).toContain('py-1');
    unmountCompiler();

    const h = makeBaseHealth();
    const logsResp: ProxyLogsResponse = {
      instance_id: h.instance_id,
      snapshot_seq: h.snapshot_seq,
      server_time_unix: h.server_time_unix,
      compiler_status: h.compiler_status,
      proxy_mode: h.proxy_mode,
      policy_mode: h.policy_mode,
      experiment_state: h.experiment_state,
      strategy_preset: h.strategy_preset,
      configured_preset: h.configured_preset,
      effective_policy: h.proxy_speed,
      policy_revision: h.policy_revision,
      redact_enabled: true,
      circuit: h.circuit,
      concurrency: h.concurrency,
      adaptive_concurrency: h.adaptive_concurrency,
      proxy_speed: h.proxy_speed,
      metrics: h.metrics,
      roi: h.roi,
      session_roi: h.roi,
      ledger_roi: h.ledger_roi,
      breakdown: h.breakdown,
      storage: {
        entries: 0,
        max_entries: 500,
        unique_bytes: 0,
        logical_bytes: 0,
        dedup_saved_bytes: 0,
        max_bytes: 1024,
        evicted_bodies: 0,
      },
      setup: {
        upstream_openai: h.profile.upstream_openai,
        upstream_anthropic: h.profile.upstream_anthropic,
        upstream_gemini: h.profile.upstream_gemini,
        upstream_url: '',
        compiler_url: 'https://api.deepseek.com/chat/completions',
        fallback_profile: '',
      },
      logs: [],
      pagination: { page: 1, page_size: 20, total_logs: 0, filtered_total: 0, total_pages: 1 },
    };
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(logsResp);
    const { unmount: unmountProxy } = render(
      <ToastProvider>
        <ProxyPage health={h} authRevision={0} />
      </ToastProvider>,
    );
    const sessionToggle = await screen.findByRole('button', { name: '本次运行 Session' });
    const ledgerToggle = screen.getByRole('button', { name: '历史账本 Ledger' });
    expect(sessionToggle.className).toContain('min-h-6');
    expect(sessionToggle.className).toContain('py-1');
    expect(ledgerToggle.className).toContain('min-h-6');
    expect(ledgerToggle.className).toContain('py-1');
    unmountProxy();

    render(<DiffViewer original="line one" compiled="line two" />);
    const sideBySideBtn = screen.getByRole('button', { name: '并排' });
    const unifiedBtn = screen.getByRole('button', { name: '统一' });
    expect(sideBySideBtn).toHaveAttribute('aria-pressed', 'true');
    expect(unifiedBtn).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(unifiedBtn);
    expect(sideBySideBtn).toHaveAttribute('aria-pressed', 'false');
    expect(unifiedBtn).toHaveAttribute('aria-pressed', 'true');
  });

  it('S7-UI-10: localizes all snake_case strategy enums in shared formatter and SavingsBreakdownPanel', () => {
    const rawEnums = [
      'cache_hit',
      'passthrough',
      'async_warmup',
      'short_prompt',
      'warmup_rejected',
      'not_applicable',
      'code_block_dedup',
      'tool_result_dedup',
      'tool_result_distill',
      'local_fast',
    ];
    for (const key of rawEnums) {
      const formatted = formatStrategyLabel(key);
      expect(formatted).not.toBe(key);
      expect(formatted).not.toContain('_');
    }

    const breakdowns: SavingsBreakdowns = {
      by_strategy: rawEnums.map((key) => ({
        key,
        requests: 2,
        orig_tokens: 1000,
        saved_tokens: 250,
        savings_rate_pct: 25,
      })),
    };
    render(<SavingsBreakdownPanel breakdowns={breakdowns} />);
    fireEvent.click(screen.getByRole('button', { name: '按压缩策略' }));
    for (const key of rawEnums) {
      expect(screen.queryByText(key)).not.toBeInTheDocument();
      expect(screen.getByText(formatStrategyLabel(key))).toBeInTheDocument();
    }
  });

  it('S7-UI-11 & S7-UI-12: BreakdownTables omits redundant compact parenthetical & labels % share; HonestMetricsGrid & CompactTopologyBar prevent mid-label wrap', () => {
    render(
      <BreakdownTables
        breakdown={{
          by_protocol: {
            openai: { requests: 5, saved_tokens: 475 },
            anthropic: { requests: 4, saved_tokens: 405 },
            gemini: { requests: 3, saved_tokens: 320 },
            responses: { requests: 6, saved_tokens: 4500 },
          },
          by_role: {},
        }}
      />,
    );
    expect(screen.queryByText('475 (475)')).not.toBeInTheDocument();
    expect(screen.queryByText('405 (405)')).not.toBeInTheDocument();
    expect(screen.queryByText('320 (320)')).not.toBeInTheDocument();
    expect(screen.getByText('475')).toBeInTheDocument();
    expect(screen.getByText('4,500 (4.5K)')).toBeInTheDocument();

    const openaiBar = screen.getByRole('progressbar', { name: /openai 节省占比 8\.3%/ });
    expect(openaiBar).toBeInTheDocument();
    expect(screen.getByText('8.3%')).toBeInTheDocument();

    render(
      <HonestMetricsGrid
        range="24h"
        rangeLabel="24h"
        proxyActual={{
          requests: 10,
          adopted_requests: 5,
          passthrough_requests: 5,
          total_orig_tokens: 10000,
          total_sent_tokens: 8000,
          adopted_orig_tokens: 5000,
          saved_tokens: 2000,
          full_traffic_savings_rate_pct: 20,
          hit_only_compression_rate_pct: 40,
          passthrough_ratio_pct: 50,
        }}
        compilerWorkbench={{
          events: 0,
          orig_tokens: 0,
          compiled_tokens: 0,
          reduced_tokens: 0,
          avg_reduction_pct: 0,
        }}
        dryRunPotential={{
          requests: 0,
          would_adopt_requests: 0,
          orig_tokens: 0,
          potential_saved_tokens: 0,
          potential_savings_rate_pct: 0,
          estimated_compiler_cost_usd: 0,
        }}
        netSavings={{
          original_estimated_cost_usd: 1,
          proxy_gross_saved_usd: 0.2,
          compiler_cost_usd: 0.02,
          validator_cost_usd: 0,
          net_saved_usd: 0.18,
          net_cost_reduction_pct: 18,
          compiler_cost_ratio_pct: 10,
          upstream_cache_saved_usd: 0,
          metering_precision: 'exact',
          pricing_snapshot_applied: true,
          pricing_configured: true,
          currency: 'USD',
          metering_quality: {
            original: 'tokenizer',
            sent: 'provider',
            savings: 'derived',
            pricing: 'model_snapshot',
          },
        }}
      />,
    );
    const tokenSourceLabel = screen.getByText('Token 来源');
    expect(tokenSourceLabel.className).toContain('shrink-0');
    expect(tokenSourceLabel.className).toContain('whitespace-nowrap');

    render(
      <CompactTopologyBar
        dryRun={false}
        fullSavingsRatePct={35}
        metrics={makeBaseHealth().metrics}
      />,
    );
    const reqSpan = screen.getByText('32 req');
    expect(reqSpan.className).toContain('shrink-0');
    expect(reqSpan.className).toContain('whitespace-nowrap');
  });
});
