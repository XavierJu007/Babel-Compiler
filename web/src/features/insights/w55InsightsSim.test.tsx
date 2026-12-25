import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, BabelApiError } from '../../api/client';
import type {
  AuditHistoryResponse,
  CompileResp,
  DomainsResponse,
  HealthResponse,
  PromptAnalysis,
  SavingsSeries,
} from '../../api/types';
import { ToastProvider } from '../../components/ui/ToastProvider';
import { buildAuditCSV, neutralizeCSVFormula } from '../../components/history/exportUtils';
import { DraftsProvider, useDrafts } from '../../runtime/DraftsContext';
import CompilerPage, { COMPILER_OPEN_COMPARE_STORAGE_KEY } from '../compiler/CompilerPage';
import HistoryPage from '../history/HistoryPage';
import InsightsPage, {
  buildInsightsLedgerCSV,
  buildInsightsLedgerJSON,
  type InsightsLedgerExportInput,
} from './InsightsPage';
import SavingsBreakdownPanel, {
  buildHistoryDrilldownPayload,
  HISTORY_DRILLDOWN_STORAGE_KEY,
} from './components/SavingsBreakdownPanel';

function makeHealth(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.4.0',
    circuit: { state: 'CLOSED' },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: {},
    proxy_speed: {
      dry_run: false,
      validation_cache_ttl: '10m',
      negative_cache_ttl: '2m',
      compile_budget: '1500ms',
      async_warmup: true,
      skip_cache_control: true,
      validation_cache_persist: false,
      compress_developer: true,
      compress_tool_results: true,
      auto_repair_literals: true,
      compress_tool_descriptions: true,
      tool_result_distill: 'epoch',
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 2,
      default_domains: [],
      tool_result_keep_recent: 2,
    },
    metrics: {} as HealthResponse['metrics'],
    roi: {} as HealthResponse['roi'],
    breakdown: {
      by_protocol: {
        anthropic: { requests: 12, saved_tokens: 4500 },
        'openai/system': { requests: 4, saved_tokens: 1200 },
      },
      by_role: {
        system: { orig_tokens: 9000, saved_tokens: 4500, adopted_count: 12 },
      },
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
    cache: { entries: 0, bytes: 0 },
    ...overrides,
  };
}

function makeRichSeries(): SavingsSeries {
  return {
    range: '24h',
    step_seconds: 3600,
    start: 1700000000,
    end: 1700086400,
    points: [
      {
        t: 1700000000,
        proxy_orig: 50000,
        proxy_total_orig: 50000,
        proxy_saved: 15000,
        compile_orig: 4000,
        compile_saved: 1600,
        dry_run_orig: 8000,
        dry_run_saved: 2000,
        events: 10,
        net_saved_usd: 0.04,
      },
    ],
    totals: {
      orig_tokens: 50000,
      saved_tokens: 15000,
      ratio_pct: 30,
      proxy_orig: 50000,
      proxy_adopted_orig: 30000,
      proxy_saved: 15000,
      hit_only_ratio_pct: 50,
      compile_orig: 4000,
      compile_saved: 1600,
      dry_run_orig: 8000,
      dry_run_saved: 2000,
      events: 10,
    },
    note: '',
    proxy_actual: {
      requests: 10,
      adopted_requests: 7,
      passthrough_requests: 3,
      total_orig_tokens: 50000,
      total_sent_tokens: 35000,
      adopted_orig_tokens: 30000,
      saved_tokens: 15000,
      full_traffic_savings_rate_pct: 30,
      hit_only_compression_rate_pct: 50,
      passthrough_ratio_pct: 30,
    },
    compiler_workbench: {
      events: 2,
      orig_tokens: 4000,
      compiled_tokens: 2400,
      reduced_tokens: 1600,
      avg_reduction_pct: 40,
    },
    dry_run_potential: {
      requests: 4,
      would_adopt_requests: 2,
      orig_tokens: 8000,
      potential_saved_tokens: 2000,
      potential_savings_rate_pct: 25,
      estimated_compiler_cost_usd: 0.002,
    },
    net_savings: {
      original_estimated_cost_usd: 0.15,
      proxy_gross_saved_usd: 0.045,
      compiler_cost_usd: 0.003,
      validator_cost_usd: 0.002,
      total_operating_cost_usd: 0.005,
      net_saved_usd: 0.04,
      net_cost_reduction_pct: 26.7,
      compiler_cost_ratio_pct: 11.1,
      upstream_cache_saved_usd: 0.01,
      metering_precision: 'exact',
      pricing_snapshot_applied: true,
      pricing_configured: true,
      currency: 'USD',
    },
    coverage: {
      requested_start: 1700000000,
      effective_start: 1700000000,
      effective_end: 1700086400,
      complete: true,
      aggregate_complete: true,
      dropped_entries: 0,
      total_proxy_requests: 10,
      metered_requests: 10,
      unmetered_requests: 0,
      metering_coverage_pct: 100,
      contains_legacy_v1_data: false,
    },
    why_not_compressed: [
      { code: 'too_short', label: '短文本', count: 3, share_pct: 100, orig_tokens: 900 },
    ],
    breakdowns: {
      by_client: [
        {
          key: 'Claude Code',
          requests: 10,
          adopted_requests: 7,
          orig_tokens: 50000,
          saved_tokens: 15000,
          savings_rate_pct: 30,
          net_saved_usd: 0.04,
        },
        {
          key: 'unknown',
          requests: 1,
          adopted_requests: 0,
          orig_tokens: 200,
          saved_tokens: 0,
          savings_rate_pct: 0,
          net_saved_usd: 0,
        },
      ],
      by_upstream_model: [
        {
          key: 'claude-sonnet-4',
          requests: 10,
          adopted_requests: 7,
          orig_tokens: 50000,
          saved_tokens: 15000,
          savings_rate_pct: 30,
          gross_saved_usd: 0.045,
          compiler_cost_usd: 0.003,
          validator_cost_usd: 0.002,
          net_saved_usd: 0.04,
        },
      ],
      by_strategy: [
        { key: 'balanced', requests: 10, orig_tokens: 50000, saved_tokens: 15000, savings_rate_pct: 30 },
      ],
    },
  };
}

const MOCK_DOMAINS: DomainsResponse = {
  status: 'ok',
  count: 1,
  domains: [{ schema_version: 1, name: 'common', label: '公共逻辑', version: 1, source: 'builtin', entries: [] }],
  public_symbols: [],
  global_dir: '/tmp/global',
  workspace_dir: '/tmp/workspace',
};

const MOCK_ANALYSIS: PromptAnalysis = {
  original_tokens: 200,
  original_chars: 500,
  lines: 8,
  measurement_kind: 'exact',
  measurement_encoding: 'o200k_base',
  language: 'zh',
  protected_tokens: 10,
  json_tokens: 0,
  code_tokens: 0,
  technical_tokens: 20,
  prose_tokens: 170,
  protected_ratio: 0.05,
  json_ratio: 0,
  local_fast_tokens: 170,
  local_fast_saved_tokens: 30,
  local_fast_saved_pct: 15,
  local_fast_changed: true,
  recommended_strategy: 'llm_compile',
  reasons: ['适合语义压缩'],
  estimated_break_even_turns: 2,
};

function makeCompileResp(overrides: Partial<CompileResp> = {}): CompileResp {
  return {
    compiled: 'compact output',
    dialect: 'babel',
    cache_hit: false,
    strategy: 'local_fast',
    elapsed_ms: 1,
    validation: {
      status: 'passed',
      method: 'local_fast',
      policy_version: 'semantic-gate-v2',
      issues: [],
    },
    stats: {
      original_chars: 500,
      compiled_chars: 320,
      original_tokens: 200,
      compiled_tokens: 160,
      compression_ratio: '20.0%',
      measurement_kind: 'exact',
      measurement_source: 'tiktoken-go',
      measurement_scope: 'text',
      measurement_encoding: 'o200k_base',
      measurement_version: '1.0',
    },
    ...overrides,
  };
}

function makeEmptyHistoryResponse(): AuditHistoryResponse {
  return {
    entries: [],
    pagination: { page: 1, page_size: 20, total_entries: 0, filtered_total: 0, total_pages: 1 },
    summary: {
      total: 0,
      proxy_count: 0,
      compile_count: 0,
      adopted_count: 0,
      local_count: 0,
      dry_run_count: 0,
      error_count: 0,
      failed_count: 0,
      saved_tokens: 0,
      orig_tokens: 0,
      retention_days: 30,
    },
    storage: { entries: 0, persisted: true },
  };
}

describe('Wave 55: Insights Ledger Export, Breakdown Drill-Down & Compiler Compare Mode', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    sessionStorage.clear();
  });

  afterEach(() => {
    vi.useRealTimers();
    sessionStorage.clear();
  });

  describe('H3: Cost Ledger CSV/JSON Export', () => {
    it('neutralizes CSV formula injection (=CMD(), +1, -2, @SUM, \\t=foo) with UTF-8 BOM and exports structured JSON snapshot', () => {
      const series = makeRichSeries();
      series.why_not_compressed = [
        { code: '=CMD()', label: '+1 dangerous label', count: 2, share_pct: 50, orig_tokens: 400 },
        { code: '@SUM(A1:A2)', label: '\t=foo tab formula', count: 2, share_pct: 50, orig_tokens: 400 },
      ];
      series.breakdowns!.by_client = [
        {
          key: '=HYPERLINK("http://evil")',
          requests: 3,
          adopted_requests: 2,
          orig_tokens: 1000,
          saved_tokens: 300,
          savings_rate_pct: 30,
          net_saved_usd: -2,
        },
      ];
      series.breakdowns!.by_upstream_model = [
        {
          key: '-2*model',
          requests: 3,
          adopted_requests: 2,
          orig_tokens: 1000,
          saved_tokens: 300,
          savings_rate_pct: 30,
          gross_saved_usd: 0.01,
          compiler_cost_usd: 0.002,
          validator_cost_usd: 0.001,
          net_saved_usd: 0.007,
        },
      ];

      const input: InsightsLedgerExportInput = {
        range: '24h',
        series,
        netSavings: series.net_savings!,
        proxyActual: series.proxy_actual!,
        compilerWorkbench: series.compiler_workbench!,
        dryRunPotential: series.dry_run_potential!,
        coverage: series.coverage!,
        liveBreakdown: {
          by_protocol: { '+1proto': { requests: 2, saved_tokens: 100 } },
          by_role: { '@SUM': { orig_tokens: 500, saved_tokens: 200, adopted_count: 1 } },
        },
      };

      const csv = buildInsightsLedgerCSV(input);
      expect(csv.startsWith('\uFEFF')).toBe(true);
      expect(csv).toContain("why_not_compressed,'=CMD(),'+1 dangerous label");
      expect(csv).toContain("why_not_compressed,'@SUM(A1:A2),'\t=foo tab formula");
      expect(csv).toContain(`by_client,"'=HYPERLINK(""http://evil"")"`);
      expect(csv).toContain("'-2.000000");
      expect(csv).toContain("by_upstream_model,'-2*model");
      expect(csv).toContain("by_protocol_role,'+1proto");
      expect(csv).toContain("by_protocol_role,'@SUM");
      expect(csv).toContain('summary,net_savings,');
      expect(csv).toContain('coverage,metering_coverage,');

      const jsonText = buildInsightsLedgerJSON(input);
      const parsed = JSON.parse(jsonText) as {
        exported_at: string;
        range: string;
        ledger: {
          net_savings: Record<string, unknown>;
          coverage: Record<string, unknown>;
          why_not_compressed: unknown[];
          breakdowns: Record<string, unknown>;
        };
        savings: {
          series: { points: unknown[] };
          proxy_actual: Record<string, unknown>;
        };
      };
      expect(typeof parsed.exported_at).toBe('string');
      expect(parsed.range).toBe('24h');
      expect(parsed.ledger.net_savings.net_saved_usd).toBe(0.04);
      expect(parsed.ledger.coverage.metering_coverage_pct).toBe(100);
      expect(parsed.ledger.why_not_compressed).toHaveLength(2);
      expect(parsed.ledger.breakdowns.by_upstream_model).toHaveLength(1);
      expect(parsed.ledger.breakdowns.by_client).toHaveLength(1);
      expect(parsed.ledger.breakdowns.by_protocol_role).toHaveLength(2);
      expect(parsed.savings.series.points).toHaveLength(1);
    });

    it('neutralizes leading whitespace and newline formula triggers across History and Insights CSV exports', () => {
      expect(neutralizeCSVFormula('  =SUM(A1)')).toBe("'  =SUM(A1)");
      expect(neutralizeCSVFormula('\n=CMD()')).toBe("'\n=CMD()");
      expect(neutralizeCSVFormula('\r+1')).toBe("'\r+1");
      expect(neutralizeCSVFormula('  -2')).toBe("'  -2");
      expect(neutralizeCSVFormula(' \t@HYPERLINK("x")')).toBe('\' \t@HYPERLINK("x")');
      expect(neutralizeCSVFormula('|calc')).toBe("'|calc");
      expect(neutralizeCSVFormula('  |calc')).toBe("'  |calc");
      expect(neutralizeCSVFormula('  plain text')).toBe('  plain text');

      const series = makeRichSeries();
      series.why_not_compressed = [
        { code: '  =SUM(A1)', label: '\n=CMD()', count: 1, share_pct: 100, orig_tokens: 100 },
      ];
      const insightsCSV = buildInsightsLedgerCSV({
        range: '24h',
        series,
        netSavings: series.net_savings!,
        proxyActual: series.proxy_actual!,
        compilerWorkbench: series.compiler_workbench!,
        dryRunPotential: series.dry_run_potential!,
        coverage: series.coverage!,
      });
      expect(insightsCSV).toContain("why_not_compressed,'  =SUM(A1),\"'\n=CMD()\"");

      const historyCSV = buildAuditCSV([
        {
          id: 'aud-csv-ws-1',
          created_at: '2026-12-24T00:00:00Z',
          unix_ts: 1700000000,
          timestamp: '2026-12-24 00:00:00',
          source: 'proxy',
          protocol: 'openai',
          role: 'user',
          decision: 'adopted',
          reason: '  =SUM(A1)',
          original: '\n=CMD()',
          compiled: '|calc',
        },
      ]);
      expect(historyCSV.startsWith('\uFEFF')).toBe(true);
      expect(historyCSV).toContain(",'  =SUM(A1),\"'\n=CMD()\",'|calc");
    });

    it('guards non-finite numbers (NaN/Infinity/-Infinity) so they never leak into exported Insights CSV (P2-15)', () => {
      const series = makeRichSeries();
      series.net_savings = {
        ...series.net_savings!,
        total_operating_cost_usd: Number.NaN,
        compiler_cost_usd: Number.POSITIVE_INFINITY,
        validator_cost_usd: 0.002,
        proxy_gross_saved_usd: Number.POSITIVE_INFINITY,
        net_saved_usd: Number.NaN,
        net_cost_reduction_pct: Number.NEGATIVE_INFINITY,
        original_estimated_cost_usd: Number.NaN,
        upstream_cache_saved_usd: Number.POSITIVE_INFINITY,
      };
      series.proxy_actual = {
        ...series.proxy_actual!,
        requests: Number.NaN,
        full_traffic_savings_rate_pct: Number.POSITIVE_INFINITY,
        hit_only_compression_rate_pct: Number.NaN,
        passthrough_requests: Number.NaN,
      };
      series.breakdowns!.by_upstream_model = [
        {
          key: 'gpt-5',
          requests: Number.POSITIVE_INFINITY,
          adopted_requests: 2,
          orig_tokens: Number.NaN,
          saved_tokens: 300,
          savings_rate_pct: Number.NaN,
          gross_saved_usd: Number.POSITIVE_INFINITY,
          compiler_cost_usd: Number.NaN,
          validator_cost_usd: Number.NEGATIVE_INFINITY,
          net_saved_usd: Number.NaN,
        },
      ];
      series.breakdowns!.unattributed_operating_cost_usd = Number.POSITIVE_INFINITY;

      const csv = buildInsightsLedgerCSV({
        range: '24h',
        series,
        netSavings: series.net_savings,
        proxyActual: series.proxy_actual,
        compilerWorkbench: series.compiler_workbench!,
        dryRunPotential: series.dry_run_potential!,
        coverage: { ...series.coverage!, metering_coverage_pct: Number.NaN, dropped_entries: Number.POSITIVE_INFINITY },
        liveBreakdown: {
          by_protocol: { openai: { requests: Number.POSITIVE_INFINITY, saved_tokens: Number.NaN } },
          by_role: { system: { orig_tokens: Number.NaN, saved_tokens: Number.POSITIVE_INFINITY, adopted_count: 1 } },
        },
      });

      expect(csv).not.toContain('NaN');
      expect(csv).not.toContain('Infinity');
      // total_operating_cost_usd=NaN falls back to finiteNonNegative(Infinity)=0 + 0.002 = 0.002000
      expect(csv).toContain(',0.002000,0.000000,');
    });

    it('disables ledger export buttons while loading and triggers CSV/JSON blob downloads once loaded', async () => {
      let resolveSavings!: (v: SavingsSeries) => void;
      vi.spyOn(apiClient, 'getSavings').mockImplementation(
        () =>
          new Promise<SavingsSeries>((resolve) => {
            resolveSavings = resolve;
          }),
      );

      const capturedBlobs: Blob[] = [];
      const createObjUrl = vi.fn((blob: Blob) => {
        capturedBlobs.push(blob);
        return 'blob:mock-url';
      });
      Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjUrl });
      Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() });

      const anchorClickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});

      render(
        <ToastProvider>
          <InsightsPage health={makeHealth()} authRevision={0} />
        </ToastProvider>,
      );

      const csvBtn = screen.getByRole('button', { name: '导出账本 CSV' });
      const jsonBtn = screen.getByRole('button', { name: '导出账本 JSON' });
      expect(csvBtn).toBeDisabled();
      expect(jsonBtn).toBeDisabled();

      await act(async () => {
        resolveSavings(makeRichSeries());
        await Promise.resolve();
      });

      await waitFor(() => {
        expect(csvBtn).not.toBeDisabled();
        expect(jsonBtn).not.toBeDisabled();
      });

      fireEvent.click(csvBtn);
      fireEvent.click(jsonBtn);

      const readBlobBytes = (blob: Blob): Promise<Uint8Array> =>
        new Promise((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer));
          reader.onerror = () => reject(reader.error ?? new Error('FileReader failed'));
          reader.readAsArrayBuffer(blob);
        });

      expect(anchorClickSpy).toHaveBeenCalledTimes(2);
      expect(capturedBlobs).toHaveLength(2);
      const csvBytes = await readBlobBytes(capturedBlobs[0]);
      // UTF-8 BOM bytes: EF BB BF
      expect(Array.from(csvBytes.slice(0, 3))).toEqual([0xef, 0xbb, 0xbf]);
      const csvText = new TextDecoder('utf-8').decode(csvBytes.slice(3));
      expect(csvText).toContain('section,key,label,');
      expect(csvText).toContain('summary,net_savings,');
      expect(capturedBlobs[0].type).toContain('text/csv');

      const jsonBytes = await readBlobBytes(capturedBlobs[1]);
      const jsonText = new TextDecoder('utf-8').decode(jsonBytes);
      expect(JSON.parse(jsonText).range).toBe('24h');
      expect(capturedBlobs[1].type).toContain('application/json');
    });
  });

  describe('H3: Breakdown Drill-Down -> HistoryPage Integration', () => {
    it('writes babel:history_drilldown_filter and navigates to history for client, model, and protocol_role rows', () => {
      const onNavigate = vi.fn();
      const series = makeRichSeries();
      const health = makeHealth();

      render(
        <SavingsBreakdownPanel
          breakdowns={series.breakdowns}
          liveBreakdown={health.breakdown}
          onNavigate={onNavigate}
        />,
      );

      // 1. Client row drill-down
      fireEvent.click(screen.getByRole('button', { name: '在历史记录中查看客户端 Claude Code' }));
      expect(onNavigate).toHaveBeenCalledWith('history');
      expect(JSON.parse(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY) || '{}')).toEqual({
        protocol: '',
        query: 'Claude Code',
        label: '客户端 · Claude Code',
      });

      // Placeholder key ('unknown') leaves query empty
      fireEvent.click(screen.getByRole('button', { name: '在历史记录中查看客户端 unknown' }));
      expect(JSON.parse(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY) || '{}')).toEqual({
        protocol: '',
        query: '',
        label: '客户端 · unknown',
      });

      // 2. Upstream model row drill-down
      fireEvent.click(screen.getByRole('button', { name: '按上游模型' }));
      fireEvent.click(screen.getByRole('button', { name: '在历史记录中查看上游模型 claude-sonnet-4' }));
      expect(JSON.parse(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY) || '{}')).toEqual({
        protocol: '',
        query: 'claude-sonnet-4',
        label: '上游模型 · claude-sonnet-4',
      });

      // 3. Protocol & Role rows (including combined 'openai/system')
      fireEvent.click(screen.getByRole('button', { name: '协议与角色' }));
      fireEvent.click(screen.getByRole('button', { name: '在历史记录中查看协议 anthropic' }));
      expect(JSON.parse(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY) || '{}')).toEqual({
        protocol: 'anthropic',
        query: '',
        label: '协议 · anthropic',
      });

      fireEvent.click(screen.getByRole('button', { name: '在历史记录中查看协议 openai/system' }));
      expect(JSON.parse(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY) || '{}')).toEqual({
        protocol: 'openai',
        query: 'system',
        label: '协议与角色 · openai/system',
      });

      fireEvent.click(screen.getByRole('button', { name: '在历史记录中查看角色 system' }));
      expect(JSON.parse(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY) || '{}')).toEqual({
        protocol: '',
        query: 'system',
        label: '角色 · system',
      });

      // Pure helper check for gemini and 未标记 placeholder
      expect(buildHistoryDrilldownPayload('protocol_role', 'gemini')).toEqual({
        protocol: 'gemini',
        query: '',
        label: '协议 · gemini',
      });
      expect(buildHistoryDrilldownPayload('model', '未标记')).toEqual({
        protocol: '',
        query: '',
        label: '上游模型 · 未标记',
      });
    });

    it('HistoryPage consumes and removes babel:history_drilldown_filter on mount, queries immediately, and resets on click', async () => {
      sessionStorage.setItem(
        HISTORY_DRILLDOWN_STORAGE_KEY,
        JSON.stringify({
          protocol: 'openai',
          query: 'system',
          label: '协议与角色 · openai/system',
        }),
      );

      const getHistorySpy = vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeEmptyHistoryResponse());

      render(
        <ToastProvider>
          <HistoryPage health={makeHealth()} authRevision={0} />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect(getHistorySpy).toHaveBeenCalledWith(
          expect.objectContaining({
            protocol: 'openai',
            q: 'system',
          }),
          expect.any(AbortSignal),
        );
      });

      // Consumed & removed from sessionStorage immediately on mount
      expect(sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY)).toBeNull();

      // Subtle dismissible banner rendered with context label & applied values
      const banner = screen.getByTestId('history-drilldown-banner');
      expect(banner).toHaveTextContent('来自节省看板下钻: 协议与角色 · openai/system');
      expect((screen.getByLabelText('协议筛选') as HTMLSelectElement).value).toBe('openai');
      expect((screen.getByLabelText('搜索历史记录') as HTMLInputElement).value).toBe('system');

      // Clicking one-click reset restores unfiltered query
      fireEvent.click(within(banner).getByRole('button', { name: '重置筛选' }));

      await waitFor(() => {
        expect(screen.queryByTestId('history-drilldown-banner')).not.toBeInTheDocument();
        expect(getHistorySpy).toHaveBeenLastCalledWith(
          expect.objectContaining({
            protocol: undefined,
            q: undefined,
          }),
          expect.any(AbortSignal),
        );
      });
    });
  });

  describe('H2: Compiler Policy Compare Mode & Inspector Handoff', () => {
    it('runs parallel dual-strategy compare, computes per-1K USD delta, and toggles A/B DiffViewer', async () => {
      vi.spyOn(apiClient, 'getDomains').mockResolvedValue(MOCK_DOMAINS);
      const analyzeSpy = vi.spyOn(apiClient, 'analyze').mockResolvedValue(MOCK_ANALYSIS);
      const compileSpy = vi.spyOn(apiClient, 'compile').mockImplementation(async (req) => {
        if (req.strategy === 'local_fast') {
          return makeCompileResp({
            compiled: 'Local fast compact line\nKeep exact clause',
            strategy: 'local_fast',
            elapsed_ms: 1,
            stats: {
              ...makeCompileResp().stats,
              original_tokens: 200,
              compiled_tokens: 170,
              compression_ratio: '15.0%',
            },
          });
        }
        return makeCompileResp({
          compiled: 'Semantic graph compact line\nRule: exact',
          strategy: 'llm_compile',
          elapsed_ms: 340,
          validation: {
            status: 'passed',
            method: 'llm_compare',
            policy_version: 'semantic-gate-v2',
            issues: [],
          },
          stats: {
            ...makeCompileResp().stats,
            original_tokens: 200,
            compiled_tokens: 100,
            compression_ratio: '50.0%',
          },
        });
      });

      render(
        <ToastProvider>
          <CompilerPage health={makeHealth()} authRevision={0} />
        </ToastProvider>,
      );

      // Switch to 双策略对比 via segmented mode switch
      fireEvent.click(screen.getByRole('button', { name: '双策略对比' }));
      expect(screen.getByTestId('policy-compare-panel')).toBeInTheDocument();

      const input = screen.getByLabelText('待对比原文 Prompt');
      fireEvent.change(input, { target: { value: '请严格遵守所有安全边界与接口契约，保留全部字段名称。' } });

      fireEvent.click(screen.getByRole('button', { name: '并行模拟对比' }));

      await waitFor(() => {
        expect(compileSpy).toHaveBeenCalledTimes(2);
      });
      expect(analyzeSpy).toHaveBeenCalled();

      // Side A (local_fast): 200 -> 170 (-30 tok, 15.0%, $0.0900 / 1K @ $3/1M)
      const sideA = screen.getByTestId('compare-side-a');
      expect(sideA).toHaveTextContent('200 → 170');
      expect(sideA).toHaveTextContent('-30 tok (15.0%)');
      expect(sideA).toHaveTextContent('$0.0900');

      // Side B (auto): 200 -> 100 (-100 tok, 50.0%, $0.3000 / 1K @ $3/1M)
      const sideB = screen.getByTestId('compare-side-b');
      expect(sideB).toHaveTextContent('200 → 100');
      expect(sideB).toHaveTextContent('-100 tok (50.0%)');
      expect(sideB).toHaveTextContent('$0.3000');

      // Delta summary bar shows B vs A savings & USD delta (+$0.2100 / 1K)
      const deltaBar = screen.getByTestId('compare-delta-bar');
      expect(deltaBar).toHaveTextContent('多省 70 tok (+35.0%)');
      expect(deltaBar).toHaveTextContent('估算 / 1K 请求差额 +$0.2100');

      // Toggle to A / B DiffViewer inline highlight
      fireEvent.click(screen.getByRole('button', { name: 'A / B 差异 Diff' }));
      const diffSection = screen.getByTestId('compare-ab-diff');
      expect(diffSection).toHaveTextContent(/对比视图/);
      expect(diffSection).toHaveTextContent('Local');
      expect(diffSection).toHaveTextContent('Semantic');
    });

    it('keeps local_fast result intact while showing actionable missing-API-key prompt on LLM side', async () => {
      vi.spyOn(apiClient, 'getDomains').mockResolvedValue(MOCK_DOMAINS);
      vi.spyOn(apiClient, 'analyze').mockResolvedValue(MOCK_ANALYSIS);
      vi.spyOn(apiClient, 'compile').mockImplementation(async (req) => {
        if (req.strategy === 'local_fast') {
          return makeCompileResp({
            compiled: 'Local lossless output',
            strategy: 'local_fast',
            elapsed_ms: 0,
            stats: {
              ...makeCompileResp().stats,
              original_tokens: 200,
              compiled_tokens: 150,
            },
          });
        }
        throw new BabelApiError('当前配置方案 [main] 未设置 API Key', { status: 400 });
      });

      const onOpenSettings = vi.fn();

      render(
        <ToastProvider>
          <CompilerPage health={makeHealth()} authRevision={0} onOpenSettings={onOpenSettings} />
        </ToastProvider>,
      );

      fireEvent.click(screen.getByRole('button', { name: '双策略对比' }));
      fireEvent.change(screen.getByLabelText('待对比原文 Prompt'), {
        target: { value: 'Prompt to test partial local vs missing-key LLM compare.' },
      });
      fireEvent.click(screen.getByRole('button', { name: '并行模拟对比' }));

      // Left side (local_fast) renders honestly
      const sideA = await screen.findByTestId('compare-side-a');
      await waitFor(() => {
        expect(sideA).toHaveTextContent('200 → 150');
        expect(sideA).toHaveTextContent('-50 tok (25.0%)');
      });

      // Right side (auto / LLM) shows clear missing API key prompt with actionable Settings button
      const sideBError = await screen.findByTestId('compare-side-b-error');
      expect(sideBError).toHaveTextContent('未配置编译模型 API Key');
      fireEvent.click(within(sideBError).getByRole('button', { name: '前往配置 API Key' }));
      expect(onOpenSettings).toHaveBeenCalledTimes(1);
    });

    it('auto-switches into 双策略对比 on mount and on rawInput handoff when babel:compiler_open_compare=1', async () => {
      vi.spyOn(apiClient, 'getDomains').mockResolvedValue(MOCK_DOMAINS);
      vi.spyOn(apiClient, 'analyze').mockResolvedValue(MOCK_ANALYSIS);

      // Case 1: Set before mount
      sessionStorage.setItem(COMPILER_OPEN_COMPARE_STORAGE_KEY, '1');
      const { unmount } = render(
        <ToastProvider>
          <CompilerPage health={makeHealth()} authRevision={0} />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId('policy-compare-panel')).toBeInTheDocument();
      });
      expect(sessionStorage.getItem(COMPILER_OPEN_COMPARE_STORAGE_KEY)).toBeNull();
      unmount();

      // Case 2: Already mounted in single mode, then inspector sets flag & updates rawInput
      function Harness() {
        const drafts = useDrafts();
        return (
          <>
            <button
              type="button"
              onClick={() => {
                sessionStorage.setItem(COMPILER_OPEN_COMPARE_STORAGE_KEY, '1');
                drafts.setCompilerInput('Preloaded prompt from RequestInspectorDrawer');
              }}
            >
              模拟检查器跳转对比
            </button>
            <CompilerPage health={makeHealth()} authRevision={0} />
          </>
        );
      }

      render(
        <ToastProvider>
          <DraftsProvider>
            <Harness />
          </DraftsProvider>
        </ToastProvider>,
      );

      // Initially in single mode
      expect(screen.queryByTestId('policy-compare-panel')).not.toBeInTheDocument();

      fireEvent.click(screen.getByRole('button', { name: '模拟检查器跳转对比' }));

      await waitFor(() => {
        expect(screen.getByTestId('policy-compare-panel')).toBeInTheDocument();
      });
      expect((screen.getByLabelText('待对比原文 Prompt') as HTMLTextAreaElement).value).toBe(
        'Preloaded prompt from RequestInspectorDrawer',
      );
      expect(sessionStorage.getItem(COMPILER_OPEN_COMPARE_STORAGE_KEY)).toBeNull();
    });

    it('aborts in-flight comparison requests on unmount and maps rewrite to valid backend CompileReq', async () => {
      vi.spyOn(apiClient, 'getDomains').mockResolvedValue(MOCK_DOMAINS);
      vi.spyOn(apiClient, 'analyze').mockResolvedValue(MOCK_ANALYSIS);

      const capturedSignals: AbortSignal[] = [];
      const capturedReqs: Array<{ strategy?: string; verify?: boolean; strict_gate?: boolean }> = [];
      vi.spyOn(apiClient, 'compile').mockImplementation(
        (req, signal) =>
          new Promise((_resolve, reject) => {
            capturedReqs.push({ strategy: req.strategy, verify: req.verify, strict_gate: req.strict_gate });
            if (signal) capturedSignals.push(signal);
            signal?.addEventListener('abort', () => {
              reject(new DOMException('Aborted', 'AbortError'));
            });
          }),
      );

      const { unmount } = render(
        <ToastProvider>
          <CompilerPage health={makeHealth()} authRevision={0} />
        </ToastProvider>,
      );

      fireEvent.click(screen.getByRole('button', { name: '双策略对比' }));
      fireEvent.change(screen.getByLabelText('右侧策略 B'), { target: { value: 'rewrite' } });
      fireEvent.change(screen.getByLabelText('待对比原文 Prompt'), {
        target: { value: 'Prompt to test abort and rewrite request mapping.' },
      });

      fireEvent.click(screen.getByRole('button', { name: '并行模拟对比' }));

      await waitFor(() => {
        expect(capturedSignals).toHaveLength(2);
      });
      expect(capturedReqs[0].strategy).toBe('local_fast');
      expect(capturedReqs[1]).toEqual({ strategy: 'deep', verify: false, strict_gate: false });
      expect(capturedSignals.every((s) => !s.aborted)).toBe(true);

      unmount();
      expect(capturedSignals.every((s) => s.aborted)).toBe(true);
    });
  });
});
