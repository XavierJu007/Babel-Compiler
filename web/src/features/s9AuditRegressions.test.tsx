import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { useState } from 'react';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../api/client';
import type {
  AuditHistoryEntry,
  AuditHistoryResponse,
  DomainPack,
  HealthResponse,
  ProxyLog,
  ProxyLogsResponse,
  SavingsBreakdowns,
  SavingsSeries,
} from '../api/types';
import DomainPackEditor from '../components/domains/DomainPackEditor';
import BreakdownTables from '../components/insights/BreakdownTables';
import AboutPosterModal from '../components/layout/AboutPosterModal';
import AppShell from '../components/layout/AppShell';
import CommandPalette, { type CommandItem } from '../components/layout/CommandPalette';
import ShortcutsModal from '../components/layout/ShortcutsModal';
import ConfirmDialog from '../components/ui/ConfirmDialog';
import { ToastProvider, useToast } from '../components/ui/ToastProvider';
import {
  CompileElapsedText,
  DraftsProvider,
  useDrafts,
  useNavigationDirty,
  useOptionalShellDraftStatus,
} from '../runtime/DraftsContext';
import RequestInspectorDrawer, { type InspectorRecord } from '../shared/components/RequestInspectorDrawer';
import HistoryPage from './history/HistoryPage';
import CostWaterfallLedger from './insights/components/CostWaterfallLedger';
import HonestMetricsGrid from './insights/components/HonestMetricsGrid';
import SavingsBreakdownPanel from './insights/components/SavingsBreakdownPanel';
import InsightsPage from './insights/InsightsPage';
import LiveRequestList from './proxy/components/LiveRequestList';
import ProxyPage from './proxy/ProxyPage';
import UpstreamSettings from './settings/sections/UpstreamSettings';
import { createEmptyDraft } from './settings/useSettingsDraft';

function makeBaseHealth(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.3.0',
    instance_id: 'babel-s9-test',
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
      tool_result_distill: 'epoch',
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 2,
      default_domains: ['auto'],
      tool_result_keep_recent: 2,
    },
    metrics: {
      requests_total: 10,
      adopted_total: 4,
      passthrough_total: 6,
      adopted_saved_tokens_total: 800,
      adopted_orig_tokens_total: 1600,
      upstream_prompt_tokens_total: 1200,
      fast_path_hit_total: 2,
      cache_hit_total: 2,
      compile_ms_p95: 12,
    } as HealthResponse['metrics'],
    roi: {} as HealthResponse['roi'],
    breakdown: { by_role: {}, by_protocol: {} },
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
      consumer_input_usd_per_1m: 3,
      cache_read_discount: 0.9,
    },
    cache: { entries: 0, bytes: 0 },
    ...overrides,
  };
}

describe('Sprint 9 Web Perf (W1/W2) & Edge/UX/A11y Regressions', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('W1: eliminates eager motion/react imports from Tabs, AppProviders, and vite manualChunks', () => {
    const tabsSrc = readFileSync(resolve(process.cwd(), 'src/components/ui/Tabs.tsx'), 'utf-8');
    const providersSrc = readFileSync(resolve(process.cwd(), 'src/app/providers.tsx'), 'utf-8');
    const viteCfg = readFileSync(resolve(process.cwd(), 'vite.config.ts'), 'utf-8');

    expect(tabsSrc).not.toMatch(/motion\/react|framer-motion/);
    expect(providersSrc).not.toMatch(/motion\/react|framer-motion|MotionConfig/);
    expect(viteCfg).not.toContain("return 'motion'");
  });

  it('W2: isolates live compile timer ticks to leaf components without re-rendering router/shell/non-compiler tabs', async () => {
    vi.useFakeTimers();
    let resolveCompile!: () => void;
    vi.spyOn(apiClient, 'compileStream').mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveCompile = () =>
            resolve({
              compiled: 'done',
              dialect: 'babel',
              cache_hit: false,
              strategy: 'llm_compile',
              elapsed_ms: 1200,
              validation: { status: 'passed', method: 'none', policy_version: 'v2', issues: [] },
              stats: {
                original_chars: 20,
                compiled_chars: 4,
                original_tokens: 10,
                compiled_tokens: 2,
                compression_ratio: '80.0%',
                measurement_kind: 'exact',
                measurement_source: 'tiktoken',
                measurement_scope: 'text',
                measurement_encoding: 'o200k_base',
                measurement_version: '1.0',
              },
            });
        }),
    );

    let routerRenders = 0;
    let shellRenders = 0;

    function RouterProbe() {
      routerRenders += 1;
      const dirty = useNavigationDirty();
      return <div data-testid="router-dirty">{String(dirty.settingsDirty)}</div>;
    }

    function ShellProbe() {
      shellRenders += 1;
      const status = useOptionalShellDraftStatus();
      return (
        <div data-testid="shell-elapsed">
          {status?.compileStartedAt != null ? (
            <CompileElapsedText startedAt={status.compileStartedAt} decimals={1} intervalMs={100} />
          ) : (
            'idle'
          )}
        </div>
      );
    }

    function Trigger() {
      const drafts = useDrafts();
      return (
        <div>
          <button
            type="button"
            onClick={() => drafts.setCompilerInput('Prompt text long enough to trigger stream')}
          >
            set-input
          </button>
          <button
            type="button"
            onClick={() => void drafts.runCompilerStream({ profileName: 'main' })}
          >
            start-compile
          </button>
        </div>
      );
    }

    render(
      <DraftsProvider>
        <RouterProbe />
        <ShellProbe />
        <Trigger />
      </DraftsProvider>,
    );

    expect(screen.getByTestId('shell-elapsed')).toHaveTextContent('idle');
    fireEvent.click(screen.getByRole('button', { name: 'set-input' }));
    const routerBefore = routerRenders;

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'start-compile' }));
      await Promise.resolve();
    });

    const routerAfterStart = routerRenders;
    const shellAfterStart = shellRenders;
    // Router only subscribes to dirty flags, so starting compilation must NOT re-render it!
    expect(routerAfterStart).toBe(routerBefore);
    expect(screen.getByTestId('shell-elapsed')).toHaveTextContent('0.0s');

    // Advance 1000ms (10 x 100ms ticks): leaf timer updates, but NEITHER router NOR shell re-renders!
    await act(async () => {
      vi.advanceTimersByTime(1000);
    });

    expect(routerRenders).toBe(routerAfterStart);
    expect(shellRenders).toBe(shellAfterStart);
    expect(screen.getByTestId('shell-elapsed')).toHaveTextContent('1.0s');

    await act(async () => {
      resolveCompile();
      await Promise.resolve();
    });
    expect(screen.getByTestId('shell-elapsed')).toHaveTextContent('idle');
  });

  it('P1 #3: ProxyPage renders warning badge 熔断试探 (HALF-OPEN) instead of green 编译正常 when circuit is HALF-OPEN', async () => {
    const logsResp: ProxyLogsResponse = {
      redact_enabled: true,
      circuit: { state: 'HALF-OPEN', failures: 3, threshold: 3 },
      concurrency: { limit: 4, in_flight: 0 },
      adaptive_concurrency: {},
      proxy_speed: makeBaseHealth().proxy_speed,
      metrics: makeBaseHealth().metrics,
      roi: {} as ProxyLogsResponse['roi'],
      breakdown: { by_role: {}, by_protocol: {} },
      storage: { entries: 0, max_entries: 500, unique_bytes: 0, logical_bytes: 0, dedup_saved_bytes: 0, max_bytes: 1024, evicted_bodies: 0 },
      setup: {} as ProxyLogsResponse['setup'],
      logs: [],
      pagination: { page: 1, page_size: 20, total_logs: 0, filtered_total: 0, total_pages: 1 },
    };
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(logsResp);

    render(
      <ToastProvider>
        <ProxyPage
          health={makeBaseHealth({ circuit: { state: 'HALF-OPEN', failures: 3, threshold: 3 } })}
          authRevision={0}
        />
      </ToastProvider>,
    );

    expect(await screen.findByText('熔断试探 (HALF-OPEN)')).toBeInTheDocument();
    expect(screen.queryByText('编译正常')).not.toBeInTheDocument();
  });

  it('P1 #4 & P2 #12: DomainPackEditor entry tabs truncate overflow, implement roving tabIndex + Arrow/Home/End nav, and enlarge JSON summary target', () => {
    const longName = 'super_long_unbreakable_domain_canonical_identifier_for_390px_mobile_stress_testing_1234567890';
    const pack: DomainPack = {
      schema_version: 1,
      name: 'custom-pack',
      label: '自定义词包',
      version: 1,
      entries: [
        { id: 'e-1', canonical: longName, use_when: ['always'] },
        { id: 'e-2', canonical: 'term-two', use_when: ['always'] },
        { id: 'e-3', canonical: 'term-three', use_when: ['always'] },
      ],
    };

    function Harness() {
      const [idx, setIdx] = useState(0);
      return (
        <DomainPackEditor
          draft={pack}
          editingOriginName="custom-pack"
          originSource="global"
          scope="global"
          entryIndex={idx}
          dirty={false}
          busy={false}
          isCopy={false}
          publicSymbols={[]}
          canDeleteOverlay
          onScopeChange={vi.fn()}
          onEntryIndexChange={setIdx}
          onUpdateDraft={vi.fn()}
          onAddEntry={vi.fn()}
          onDeleteEntry={vi.fn()}
          onCopyPack={vi.fn()}
          onSavePack={vi.fn()}
          onDeletePack={vi.fn()}
        />
      );
    }

    render(<Harness />);
    const tabs = screen.getAllByRole('tab');
    expect(tabs).toHaveLength(3);
    expect(tabs[0].className).toContain('max-w-full');
    expect(tabs[0].className).toContain('truncate');
    expect(tabs[0]).toHaveAttribute('title', longName);
    expect(tabs[0]).toHaveAttribute('tabindex', '0');
    expect(tabs[1]).toHaveAttribute('tabindex', '-1');
    expect(tabs[2]).toHaveAttribute('tabindex', '-1');

    tabs[0].focus();
    fireEvent.keyDown(tabs[0], { key: 'ArrowRight' });
    expect(tabs[1]).toHaveAttribute('aria-selected', 'true');
    expect(tabs[1]).toHaveAttribute('tabindex', '0');
    expect(tabs[0]).toHaveAttribute('tabindex', '-1');

    fireEvent.keyDown(tabs[1], { key: 'End' });
    expect(tabs[2]).toHaveAttribute('aria-selected', 'true');

    fireEvent.keyDown(tabs[2], { key: 'Home' });
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true');

    fireEvent.keyDown(tabs[0], { key: 'ArrowLeft' });
    expect(tabs[2]).toHaveAttribute('aria-selected', 'true');

    const summary = screen.getByText('高级：预览完整 JSON');
    expect(summary.className).toContain('min-h-[28px]');
    expect(summary.className).toContain('py-1.5');
  });

  it('P1 #5: defines semantic --accent-fg across all 3 themes and applies it to foreground accent icons/text', () => {
    const tokensCss = readFileSync(resolve(process.cwd(), 'src/styles/tokens.css'), 'utf-8');
    expect(tokensCss).toContain('--accent-fg: #6c8cff;');
    expect(tokensCss).toContain('--accent-fg: #8c96ff;');
    expect(tokensCss).toContain('--accent-fg: #2f45c5;');

    const { container: confirmContainer } = render(
      <ConfirmDialog open title="确认操作" variant="primary" onConfirm={vi.fn()} onCancel={vi.fn()} />,
    );
    expect(document.body.innerHTML).toContain('text-[var(--accent-fg)]');
    expect(confirmContainer).toBeTruthy();

    render(<ShortcutsModal open onClose={vi.fn()} />);
    expect(document.body.innerHTML).toContain('text-[var(--accent-fg)]');
  });

  it('P1 #6: Insights zero-data coverage avoids 100.0% and HonestMetricsGrid styles unpriced/$0.00 neutrally', async () => {
    const emptySeries: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 0,
      end: 0,
      points: [],
      totals: {
        orig_tokens: 0,
        saved_tokens: 0,
        ratio_pct: 0,
        proxy_saved: 0,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 0,
      },
      note: '',
      coverage: {
        requested_start: 0,
        effective_start: 0,
        effective_end: 0,
        dropped_entries: 0,
        metered_requests: 0,
        unmetered_requests: 0,
        total_proxy_requests: 0,
        metering_coverage_pct: 100,
        complete: true,
        contains_legacy_v1_data: false,
      },
      net_savings: {
        original_estimated_cost_usd: 0,
        proxy_gross_saved_usd: 0,
        compiler_cost_usd: 0,
        validator_cost_usd: 0,
        net_saved_usd: 0,
        net_cost_reduction_pct: 0,
        compiler_cost_ratio_pct: 0,
        upstream_cache_saved_usd: 0,
        metering_precision: 'estimated',
        pricing_snapshot_applied: false,
        pricing_configured: false,
        currency: 'USD',
      },
    };
    vi.spyOn(apiClient, 'getSavings').mockResolvedValue(emptySeries);

    render(<InsightsPage health={makeBaseHealth()} authRevision={0} />);

    const coverageBar = await screen.findByTestId('insights-coverage-bar');
    expect(coverageBar).toHaveTextContent('覆盖率 —（暂无代理流量）');
    expect(coverageBar).not.toHaveTextContent('100.0%');

    const unpricedHero = screen.getByText('未设单价');
    expect(unpricedHero.className).toContain('text-[var(--text-muted)]');
    expect(unpricedHero.className).not.toContain('text-[var(--status-ok)]');

    // Also verify $0.00 / $0.0000 when priced uses neutral muted instead of emerald green
    const { container: pricedZeroContainer } = render(
      <HonestMetricsGrid
        rangeLabel="近 24 小时"
        range="24h"
        proxyActual={{
          requests: 0,
          adopted_requests: 0,
          passthrough_requests: 0,
          total_orig_tokens: 0,
          total_sent_tokens: 0,
          adopted_orig_tokens: 0,
          saved_tokens: 0,
          full_traffic_savings_rate_pct: 0,
          hit_only_compression_rate_pct: 0,
          passthrough_ratio_pct: 0,
        }}
        compilerWorkbench={{ events: 0, orig_tokens: 0, compiled_tokens: 0, reduced_tokens: 0, avg_reduction_pct: 0 }}
        dryRunPotential={{
          requests: 0,
          would_adopt_requests: 0,
          orig_tokens: 0,
          potential_saved_tokens: 0,
          potential_savings_rate_pct: 0,
          estimated_compiler_cost_usd: 0,
        }}
        netSavings={{
          original_estimated_cost_usd: 0,
          proxy_gross_saved_usd: 0,
          compiler_cost_usd: 0,
          validator_cost_usd: 0,
          net_saved_usd: 0,
          net_cost_reduction_pct: 0,
          compiler_cost_ratio_pct: 0,
          upstream_cache_saved_usd: 0,
          metering_precision: 'estimated',
          pricing_snapshot_applied: false,
          pricing_configured: true,
          currency: 'USD',
        }}
      />,
    );
    const zeroUsd = within(pricedZeroContainer).getAllByText(/\$0\.00/)[0];
    expect(zeroUsd.className).toContain('text-[var(--text-muted)]');
    expect(zeroUsd.className).not.toContain('text-[var(--status-ok)]');
  });

  it('P1 #7: RequestInspectorDrawer reconciles mixed metering hero arithmetic and labels upstream sent tokens separately', () => {
    const record: InspectorRecord = {
      id: 'req-mixed-1',
      timestamp: '12:00:00',
      protocol: 'openai',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      strategy: 'llm_compile',
      ratio: '91.2%',
      cache_hit: false,
      redacted: false,
      upstream_status: 200,
      elapsed_ms: 42,
      metering: {
        original_tokens: 215,
        sent_tokens: 78,
        saved_tokens: 196,
        compiler_input_tokens: 0,
        compiler_output_tokens: 0,
        validator_input_tokens: 0,
        validator_output_tokens: 0,
        gross_saved_usd: 0,
        compiler_cost_usd: 0,
        validator_cost_usd: 0,
        net_saved_usd: 0,
        precision: 'mixed',
      },
      original: 'long prompt',
      compiled: 'short',
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const hero = screen.getByTestId('inspector-live-hero');
    expect(hero).toHaveTextContent('215 → 19 Token');
    expect(hero).not.toHaveTextContent('215 → 78 Token');
    expect(screen.getByTestId('inspector-mixed-upstream-sent')).toHaveTextContent('上游实报发送 78 Token');
    expect(hero).toHaveTextContent('节省 196 Token');
  });

  it('P2 #8: ToastProvider raises stack above modals with z-[60]', () => {
    function Trigger() {
      const { pushToast } = useToast();
      return (
        <button type="button" onClick={() => pushToast({ title: '已保存', tone: 'ok' })}>
          toast
        </button>
      );
    }

    render(
      <ToastProvider>
        <Trigger />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'toast' }));
    const stack = screen.getByLabelText('状态通知队列');
    expect(stack.className).toContain('z-[60]');
  });

  it('P2 #9: AppShell mobile drawer prefixes tab IDs with mobile- to eliminate duplicate #tab-* DOM IDs', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify(makeBaseHealth()), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    render(
      <DraftsProvider>
        <AppShell activeTab="proxy" onTabChange={vi.fn()}>
          {() => <div>body</div>}
        </AppShell>
      </DraftsProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: '打开导航菜单' }));
    await screen.findByRole('dialog', { name: '移动端工作区导航' });

    const desktopTabs = document.querySelectorAll('#tab-proxy');
    const mobileTabs = document.querySelectorAll('#mobile-tab-proxy');
    expect(desktopTabs).toHaveLength(1);
    expect(mobileTabs).toHaveLength(1);
  });

  it('P2 #10: CommandPalette implements ARIA combobox/listbox/option semantics with stable option IDs', () => {
    const commands: CommandItem[] = [
      { id: 'nav-proxy', group: '视图', label: '前往 透明代理', onSelect: vi.fn() },
      { id: 'nav-insights', group: '视图', label: '前往 节省看板', onSelect: vi.fn() },
    ];

    render(<CommandPalette open onClose={vi.fn()} commands={commands} />);

    const input = screen.getByRole('combobox', { name: '搜索命令' });
    const listbox = screen.getByRole('listbox', { name: '命令结果列表' });
    expect(input).toHaveAttribute('aria-expanded', 'true');
    expect(input).toHaveAttribute('aria-controls', listbox.id);
    expect(input).toHaveAttribute('aria-activedescendant', 'cmd-opt-nav-proxy');

    const options = within(listbox).getAllByRole('option');
    expect(options).toHaveLength(2);
    expect(options[0]).toHaveAttribute('id', 'cmd-opt-nav-proxy');
    expect(options[0]).toHaveAttribute('aria-selected', 'true');
    expect(options[1]).toHaveAttribute('id', 'cmd-opt-nav-insights');
    expect(options[1]).toHaveAttribute('aria-selected', 'false');

    fireEvent.keyDown(input, { key: 'ArrowDown' });
    expect(input).toHaveAttribute('aria-activedescendant', 'cmd-opt-nav-insights');
    expect(options[1]).toHaveAttribute('aria-selected', 'true');
    expect(options[0]).toHaveAttribute('aria-selected', 'false');
  });

  it('P2 #11: HistoryPage, SavingsBreakdownPanel, and BreakdownTables add scope="col" to all <th> and inset focus rings on History rows', async () => {
    const entry: AuditHistoryEntry = {
      id: 'h-s9-1',
      created_at: '2026-12-17T09:00:00Z',
      unix_ts: 1700000100,
      timestamp: '2026-12-17 09:00:00',
      source: 'proxy',
      protocol: 'openai',
      role: 'system',
      decision: 'adopted',
      original: 'orig',
      compiled: 'comp',
    };
    const histResp: AuditHistoryResponse = {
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
        saved_tokens: 100,
        orig_tokens: 200,
        retention_days: 30,
      },
      storage: { entries: 1, max_entries: 1000, persisted: true },
    };
    vi.spyOn(apiClient, 'getHistory').mockResolvedValue(histResp);

    const { container: histContainer } = render(
      <ToastProvider>
        <HistoryPage health={makeBaseHealth()} authRevision={0} />
      </ToastProvider>,
    );

    await screen.findByText('12-17 09:00:00');
    const histThs = histContainer.querySelectorAll('th');
    expect(histThs.length).toBe(6);
    histThs.forEach((th) => expect(th).toHaveAttribute('scope', 'col'));

    const bodyRow = screen.getAllByRole('row')[1];
    expect(bodyRow).not.toHaveAttribute('aria-selected');
    expect(bodyRow).toHaveAttribute('data-selected', 'false');
    expect(bodyRow.className).toContain('focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)]');

    const breakdowns: SavingsBreakdowns = {
      by_client: [
        {
          key: 'claude',
          requests: 3,
          adopted_requests: 2,
          orig_tokens: 1000,
          saved_tokens: 400,
          savings_rate_pct: 40,
          net_saved_usd: 0.009,
        },
      ],
      by_upstream_model: [
        {
          key: 'claude-sonnet',
          requests: 3,
          adopted_requests: 2,
          orig_tokens: 1000,
          saved_tokens: 400,
          savings_rate_pct: 40,
          gross_saved_usd: 0.01,
          compiler_cost_usd: 0.001,
          validator_cost_usd: 0,
          net_saved_usd: 0.009,
        },
      ],
      by_strategy: [
        {
          key: 'llm_compile',
          requests: 3,
          orig_tokens: 1000,
          saved_tokens: 400,
          savings_rate_pct: 40,
        },
      ],
    };

    const { container: bdContainer } = render(<SavingsBreakdownPanel breakdowns={breakdowns} />);
    expect(bdContainer.querySelectorAll('th').length).toBe(6);
    bdContainer.querySelectorAll('th').forEach((th) => expect(th).toHaveAttribute('scope', 'col'));

    fireEvent.click(screen.getByRole('button', { name: '按上游模型' }));
    expect(bdContainer.querySelectorAll('th').length).toBe(6);
    bdContainer.querySelectorAll('th').forEach((th) => expect(th).toHaveAttribute('scope', 'col'));

    fireEvent.click(screen.getByRole('button', { name: '按压缩策略' }));
    expect(bdContainer.querySelectorAll('th').length).toBe(5);
    bdContainer.querySelectorAll('th').forEach((th) => expect(th).toHaveAttribute('scope', 'col'));

    const { container: btContainer } = render(
      <BreakdownTables
        breakdown={{
          by_protocol: { openai: { requests: 5, saved_tokens: 200 } },
          by_role: { system: { adopted_count: 2, orig_tokens: 500, saved_tokens: 200 } },
        }}
      />,
    );
    expect(btContainer.querySelectorAll('th').length).toBe(8);
    btContainer.querySelectorAll('th').forEach((th) => expect(th).toHaveAttribute('scope', 'col'));
  });

  it('P2 #12: LiveRequestList mobile expand button exposes aria-expanded', async () => {
    const logs: ProxyLog[] = Array.from({ length: 6 }, (_, i) => ({
      id: `log-${i}`,
      timestamp: `12:00:0${i}`,
      protocol: 'openai',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '50.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 10,
      original: 'a',
      compiled: 'b',
    }));
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue({
      redact_enabled: true,
      circuit: { state: 'CLOSED' },
      concurrency: { limit: 4, in_flight: 0 },
      adaptive_concurrency: {},
      proxy_speed: makeBaseHealth().proxy_speed,
      metrics: makeBaseHealth().metrics,
      roi: {} as ProxyLogsResponse['roi'],
      breakdown: { by_role: {}, by_protocol: {} },
      storage: { entries: 6, max_entries: 500, unique_bytes: 0, logical_bytes: 0, dedup_saved_bytes: 0, max_bytes: 1024, evicted_bodies: 0 },
      setup: {} as ProxyLogsResponse['setup'],
      logs,
      pagination: { page: 1, page_size: 20, total_logs: 6, filtered_total: 6, total_pages: 1 },
    });

    render(
      <ToastProvider>
        <LiveRequestList authRevision={0} compactMobileLimit={5} />
      </ToastProvider>,
    );

    const expandBtn = await screen.findByRole('button', { name: '展开本页全部 6 条' });
    expect(expandBtn).toHaveAttribute('aria-expanded', 'false');
    fireEvent.click(expandBtn);
    expect(screen.getByRole('button', { name: '仅显示最近 5 条' })).toHaveAttribute('aria-expanded', 'true');
  });

  it('P2 #13: UpstreamSettings avoids duplicating latency ms and CostWaterfallLedger colors negative ROI in error red', () => {
    const draft = createEmptyDraft('main');
    draft.upstreamOpenAI = 'https://api.openai.com/v1';

    const { rerender } = render(
      <UpstreamSettings
        draft={draft}
        isOffline={false}
        isSubmitting={false}
        testingUpstreamProto={null}
        upstreamProbe={{
          ok: true,
          test_kind: 'upstream',
          protocol: 'openai',
          configured: true,
          reachable: true,
          auth_checked: false,
          status_code: 200,
          latency_ms: 7,
          target_url: 'https://api.openai.com/v1',
          detail: '上游可达 (HTTP 200, 7ms)',
        }}
        upstreamProbeErr=""
        proxyChainTestOpen={false}
        onToggleProxyChainTest={vi.fn()}
        onUpdateDraft={vi.fn()}
        onTestUpstream={vi.fn()}
      />,
    );

    const statusBox = screen.getByRole('status');
    expect(statusBox).toHaveTextContent('上游可达 (HTTP 200, 7ms)');
    expect(statusBox).not.toHaveTextContent('(7 ms)');

    rerender(
      <UpstreamSettings
        draft={draft}
        isOffline={false}
        isSubmitting={false}
        testingUpstreamProto={null}
        upstreamProbe={{
          ok: true,
          test_kind: 'upstream',
          protocol: 'openai',
          configured: true,
          reachable: true,
          auth_checked: false,
          status_code: 200,
          latency_ms: 19,
          target_url: 'https://api.openai.com/v1',
          detail: '上游可达',
        }}
        upstreamProbeErr=""
        proxyChainTestOpen={false}
        onToggleProxyChainTest={vi.fn()}
        onUpdateDraft={vi.fn()}
        onTestUpstream={vi.fn()}
      />,
    );
    expect(screen.getByRole('status')).toHaveTextContent('上游可达 (19 ms)');

    render(
      <CostWaterfallLedger
        rangeLabel="近 24 小时"
        ledger={{
          original_estimated_cost_usd: 1.0,
          proxy_gross_saved_usd: 0.01,
          compiler_cost_usd: 0.023,
          validator_cost_usd: 0,
          net_saved_usd: -0.013,
          net_cost_reduction_pct: -1.3,
          compiler_cost_ratio_pct: 230,
          upstream_cache_saved_usd: 0,
          metering_precision: 'exact',
          pricing_snapshot_applied: true,
          pricing_configured: true,
          currency: 'USD',
        }}
      />,
    );

    const negPct = screen.getByText('-1.3%');
    expect(negPct.className).toContain('text-[var(--status-error)]');
    expect(negPct.className).not.toContain('text-[var(--accent-cyan)]');
  });

  it('P2 #14: AboutPosterModal enables max-h-[90vh] overflow-y-auto so footer close button never clips', () => {
    render(
      <AboutPosterModal
        open
        onClose={vi.fn()}
        version="v2.3.0"
        theme="dark"
        updateCheck={{ latest_version: 'v2.4.0', update_available: true, checked_at: '2026-12-17T08:00:00Z' }}
      />,
    );

    const dialog = screen.getByRole('dialog', { name: '关于 Babel Compiler' });
    expect(dialog.className).toContain('max-h-[90vh]');
    expect(dialog.className).toContain('overflow-y-auto');
  });
});
