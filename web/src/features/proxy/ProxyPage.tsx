import { useCallback, useMemo, useRef, useState } from 'react';
import {
  BookOpen,
  FlaskConical,
  RotateCcw,
  SlidersHorizontal,
  Stethoscope,
  X,
} from 'lucide-react';
import { createPortal } from 'react-dom';
import { apiClient } from '../../api/client';
import type {
  HealthResponse,
  ProxyLogsResponse,
  StrategyPresetId,
  ToolResultDistillMode,
} from '../../api/types';
import ClientOnboardingPanel from '../../components/proxy/ClientOnboardingPanel';
import ProxyLatticeShowcase from '../../components/proxy/ProxyLatticeShowcase';
import SpotlightCard from '../../components/react-bits/SpotlightCard';
import Button from '../../components/ui/Button';
import StatusTag, { type StatusTone } from '../../components/ui/StatusTag';
import { useToast } from '../../components/ui/ToastProvider';
import { useDialogA11y } from '../../components/ui/useDialogA11y';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import { resolveInstanceContext } from '../../shared/formatting/instance';
import {
  formatCompactTokens,
  formatDisplayUsd,
  formatExactTokens,
} from '../../shared/formatting/tokens';
import CompactTopologyBar from './components/CompactTopologyBar';
import DryRunLabPanel from './components/DryRunLabPanel';
import FirstRunOnboarding from './components/FirstRunOnboarding';
import LiveRequestList from './components/LiveRequestList';
import ProxyDiagnosticsPanel from './components/ProxyDiagnosticsPanel';

export interface ViewProps {
  health: HealthResponse | null;
  authRevision: number;
  onNavigate?: (tab: string) => void;
  onRefreshHealth?: () => void | Promise<void>;
}

export function notifyHealthRefresh(onRefreshHealth?: () => void | Promise<void>): void {
  if (onRefreshHealth) {
    void onRefreshHealth();
    return;
  }
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent('babel:health-refresh'));
  }
}

const DISTILL_MODES: Array<{ id: ToolResultDistillMode; label: string }> = [
  { id: 'off', label: '关闭' },
  { id: 'epoch', label: 'Epoch 蒸馏' },
  { id: 'aggressive', label: '激进蒸馏' },
];

const STRATEGY_LABELS: Record<string, string> = {
  local_only: '仅本地压缩',
  balanced: '平衡模式',
  custom: '自定义模式',
};

export default function ProxyPage({ health: propHealth, authRevision, onNavigate, onRefreshHealth }: ViewProps) {
  const { pushToast } = useToast();
  const runtime = useRuntime();

  const [snapshot, setSnapshot] = useState<ProxyLogsResponse | null>(null);
  const [actionBusy, setActionBusy] = useState<string | null>(null);
  const [refreshSignal, setRefreshSignal] = useState(0);
  const [strategyDrawerOpen, setStrategyDrawerOpen] = useState(false);
  const [onboardingDrawerOpen, setOnboardingDrawerOpen] = useState(false);
  const [showDryRunLab, setShowDryRunLab] = useState(false);
  const [showDiagnostics, setShowDiagnostics] = useState(false);
  const onboardingModalRef = useRef<HTMLElement>(null);

  useDialogA11y({
    open: onboardingDrawerOpen,
    containerRef: onboardingModalRef,
    onClose: () => setOnboardingDrawerOpen(false),
  });

  // Use RuntimeContext health when available, fallback to propHealth for isolated unit tests
  const health = runtime.health ?? propHealth;
  const isOffline = runtime.isOffline;
  const stale = runtime.stale;

  const metrics = snapshot?.metrics ?? health?.metrics;
  const roi = snapshot?.roi ?? health?.roi;
  const circuit = snapshot?.circuit ?? health?.circuit;
  const proxySpeed = snapshot?.proxy_speed ?? health?.proxy_speed;

  const dryRun = Boolean(proxySpeed?.dry_run || runtime.policy === 'dry_run');
  const distillMode = (proxySpeed?.tool_result_distill ?? 'off') as ToolResultDistillMode;
  const strategyPreset = (snapshot?.strategy_preset ?? health?.strategy_preset ?? runtime.strategyPreset) as StrategyPresetId;

  const requestsTotal = Number(metrics?.requests_total ?? 0);
  const adoptedTotal = Number(metrics?.adopted_total ?? 0);
  const passthroughTotal = Number(metrics?.passthrough_total ?? 0);
  const savedTokensTotal = Number(metrics?.adopted_saved_tokens_total ?? 0);
  const fullOrigTokens = Number(
    roi?.proxy_full_orig_tokens ??
      (Number(metrics?.adopted_orig_tokens_total ?? 0) + Number(metrics?.upstream_prompt_tokens_total ?? 0) > 0
        ? Math.max(Number(metrics?.adopted_orig_tokens_total ?? 0), savedTokensTotal + Number(metrics?.upstream_prompt_tokens_total ?? 0))
        : 0),
  );
  const fullSentTokens = Number(roi?.proxy_full_sent_tokens ?? Math.max(0, fullOrigTokens - savedTokensTotal));
  const fullSavingsRatePct =
    typeof roi?.full_traffic_savings_rate_pct === 'number'
      ? roi.full_traffic_savings_rate_pct
      : fullOrigTokens > 0
        ? (savedTokensTotal / fullOrigTokens) * 100
        : 0;
  const hitOnlyRatePct =
    typeof roi?.hit_only_compression_rate_pct === 'number'
      ? roi.hit_only_compression_rate_pct
      : Number(metrics?.adopted_orig_tokens_total ?? 0) > 0
        ? (savedTokensTotal / Number(metrics?.adopted_orig_tokens_total ?? 1)) * 100
        : 0;

  const p95Ms = Number(metrics?.compile_ms_p95 ?? 0);
  const circuitState = circuit?.state || 'CLOSED';
  const hasTraffic = requestsTotal > 0 || (snapshot?.logs?.length ?? 0) > 0;
  const instanceCtx = useMemo(() => resolveInstanceContext(health), [health]);

  const { syncFromLogsSnapshot } = runtime;
  const handleSnapshot = useCallback(
    (data: ProxyLogsResponse) => {
      setSnapshot(data);
      syncFromLogsSnapshot(data);
    },
    [syncFromLogsSnapshot],
  );

  // Silent State-A polling (no hidden DOM / aria-hidden focus trap): fetches setup metadata and
  // auto-transitions to State B as soon as the first proxied request arrives.
  useServerQuery<ProxyLogsResponse>({
    queryFn: (signal) => apiClient.getLogs({ page: 1, page_size: 5, view: 'summary' }, signal),
    deps: [authRevision, refreshSignal],
    enabled: !hasTraffic,
    pollIntervalMs: 5000,
    onSuccess: handleSnapshot,
  });

  // Single authoritative runtime badge (never shows "实时编译启用" when offline!)
  const runtimeStatusBadge: { tone: StatusTone; label: string } = isOffline
    ? { tone: 'error', label: '服务已断开' }
    : runtime.connection === 'connecting'
      ? { tone: 'neutral', label: '连接中…' }
      : circuitState === 'OPEN'
        ? { tone: 'degraded', label: '熔断直通 (OPEN)' }
        : dryRun
          ? { tone: 'warn', label: 'Dry-Run 观察中' }
          : runtime.compiler === 'local_only' || runtime.compiler === 'unconfigured'
            ? { tone: 'local', label: '本地无损压缩' }
            : { tone: 'ok', label: '编译正常' };

  const handleToggleDryRun = async () => {
    const next = !dryRun;
    setActionBusy('dry_run');
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', dry_run: next });
      setSnapshot((prev) => (prev ? { ...prev, proxy_speed: res.proxy_speed } : prev));
      const text = res.proxy_speed.dry_run ? '已切换至 Dry-Run 仅测算模式' : '已启用实时压缩编译';
      pushToast({ title: text, tone: res.proxy_speed.dry_run ? 'warn' : 'ok' });
      if (res.proxy_speed.dry_run) setShowDryRunLab(true);
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '切换 Dry-Run 模式失败';
      pushToast({ title: '切换 Dry-Run 模式失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleChangeDistill = async (mode: ToolResultDistillMode) => {
    if (mode === distillMode) return;
    setActionBusy('distill');
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', tool_result_distill: mode });
      setSnapshot((prev) => (prev ? { ...prev, proxy_speed: res.proxy_speed } : prev));
      pushToast({ title: `历史蒸馏模式已更新为 ${mode}`, tone: 'ok' });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '更新历史蒸馏模式失败';
      pushToast({ title: '更新历史蒸馏模式失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleChangeStrategyPreset = async (preset: StrategyPresetId) => {
    setActionBusy('preset');
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', strategy_preset: preset });
      setSnapshot((prev) => (prev ? { ...prev, proxy_speed: res.proxy_speed, strategy_preset: preset } : prev));
      pushToast({ title: `压缩策略已切换为「${STRATEGY_LABELS[preset] || preset}」`, tone: 'ok' });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '切换压缩策略失败';
      pushToast({ title: '切换压缩策略失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleResetCircuit = async () => {
    setActionBusy('reset_circuit');
    try {
      const res = await apiClient.postLogAction({ action: 'reset_circuit' });
      setSnapshot((prev) => (prev ? { ...prev, circuit: res.circuit } : prev));
      pushToast({ title: `熔断器已恢复（当前 ${res.circuit.state}）`, tone: 'ok' });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '重置熔断器失败';
      pushToast({ title: '重置熔断器失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const onboardingModal =
    onboardingDrawerOpen &&
    typeof document !== 'undefined' &&
    createPortal(
      <div
        className="fixed inset-0 z-50 flex justify-end bg-black/55 backdrop-blur-[1px]"
        onClick={() => setOnboardingDrawerOpen(false)}
      >
        <aside
          ref={onboardingModalRef}
          role="dialog"
          aria-modal="true"
          aria-label="客户端接入指南抽屉"
          tabIndex={-1}
          onClick={(e) => e.stopPropagation()}
          className="flex h-full w-full max-w-3xl flex-col border-l border-[var(--border-hairline)] bg-[var(--bg-surface)]"
          style={{ boxShadow: 'var(--shadow-popover)' }}
        >
          <div className="flex items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-3">
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">客户端接入指南</h2>
            <Button size="sm" variant="ghost" onClick={() => setOnboardingDrawerOpen(false)} aria-label="关闭接入指南">
              <X className="h-4 w-4" aria-hidden="true" />
            </Button>
          </div>
          <div className="flex-1 overflow-y-auto p-4">
            <ClientOnboardingPanel health={health} setup={snapshot?.setup} />
          </div>
        </aside>
      </div>,
      document.body,
    );

  return (
    <section className="space-y-4">
      {/* Compact Header — single authoritative status, zero duplicate badges, zero DecryptedText spam */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">透明代理</h1>
            <StatusTag tone={runtimeStatusBadge.tone} label={runtimeStatusBadge.label} />
            {!isOffline && runtime.lastUpdatedAt && (
              <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                已同步 {runtime.staleSeconds}s 前
              </span>
            )}
            {stale && <StatusTag tone="warn" label="显示过期缓存" />}
          </div>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            {hasTraffic
              ? `入口 ${instanceCtx.origin} · 方案 ${health?.profile?.name || 'default'}`
              : '无需修改模型或密钥，接入客户端即可透明压实重复上下文'}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {hasTraffic && (
            <Button size="sm" variant="secondary" onClick={() => setOnboardingDrawerOpen(true)}>
              <BookOpen className="h-3.5 w-3.5" aria-hidden="true" />
              <span>接入指南</span>
            </Button>
          )}
          <Button
            size="sm"
            variant={showDryRunLab || dryRun ? 'primary' : 'secondary'}
            aria-pressed={showDryRunLab || dryRun}
            onClick={() => setShowDryRunLab((v) => !v)}
          >
            <FlaskConical className="h-3.5 w-3.5" aria-hidden="true" />
            <span>Dry-Run 实验室</span>
          </Button>
          <Button
            size="sm"
            variant={showDiagnostics ? 'primary' : 'secondary'}
            disabled={isOffline}
            aria-pressed={showDiagnostics}
            onClick={() => setShowDiagnostics((v) => !v)}
          >
            <Stethoscope className="h-3.5 w-3.5" aria-hidden="true" />
            <span>链路测试</span>
          </Button>
          {circuitState !== 'CLOSED' && (
            <Button
              size="sm"
              variant="danger"
              disabled={isOffline || actionBusy === 'reset_circuit'}
              loading={actionBusy === 'reset_circuit'}
              onClick={() => void handleResetCircuit()}
            >
              <RotateCcw className="h-3 w-3" aria-hidden="true" />
              <span>立即恢复编译</span>
            </Button>
          )}
        </div>
      </div>

      {/* Expandable 3-Way Decoupled Diagnostics Panel (P1-03) */}
      {showDiagnostics && (
        <ProxyDiagnosticsPanel onCompleted={() => setRefreshSignal((n) => n + 1)} />
      )}

      {/* Expandable Dry-Run Lab (auto-open when Dry-Run active or toggled) */}
      {(showDryRunLab || dryRun) && (
        <DryRunLabPanel
          authRevision={authRevision}
          refreshSignal={refreshSignal}
          onPolicyChanged={() => {
            setRefreshSignal((n) => n + 1);
            notifyHealthRefresh(onRefreshHealth);
          }}
        />
      )}

      {/* STATE A: Zero requests -> Focused 3-Step First-Run Onboarding (visible near top on both 1440px & 390px!) */}
      {!hasTraffic ? (
        <div className="space-y-4">
          <FirstRunOnboarding
            health={health}
            setup={snapshot?.setup}
            onNavigate={onNavigate}
            onTrafficProbeDone={() => setRefreshSignal((n) => n + 1)}
          />
        </div>
      ) : (
        /* STATE B: Active Traffic -> Compact Live Console (Desktop: KPI -> Topology -> Live Requests above the fold; Mobile 390px: Status -> Core Savings -> Quick Task/Onboarding -> Recent 5 Requests -> Advanced) */
        <div className="space-y-4">
          {/* Core Savings KPI Strip (Core KPI 28-36px, zero CountUp jitter) */}
          <div
            data-testid="proxy-kpi-strip"
            className={`grid grid-cols-1 gap-3 sm:grid-cols-3 ${stale ? 'opacity-75' : ''}`}
          >
            <SpotlightCard>
              <div className="flex items-center justify-between gap-2 text-xs text-[var(--text-muted)]">
                <span>会话净节省</span>
                {roi?.pricing_configured ? (
                  <span className="font-mono text-[var(--text-faint)]">已扣编译开销</span>
                ) : (
                  <span className="font-mono text-[var(--text-faint)]">未配置单价</span>
                )}
              </div>
              <div
                className={`babel-kpi-hero mt-1.5 ${
                  (roi?.net_saved_usd ?? 0) < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
                }`}
              >
                {roi?.pricing_configured
                  ? formatDisplayUsd(roi.net_saved_usd ?? 0)
                  : `${formatCompactTokens(roi?.net_saved_tokens ?? savedTokensTotal)} tok`}
              </div>
              <div className="mt-1.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                请求 {requestsTotal.toLocaleString()} · 透传 {passthroughTotal.toLocaleString()}
              </div>
            </SpotlightCard>

            <SpotlightCard>
              <div className="text-xs text-[var(--text-muted)]">实际代理节省 Token</div>
              <div className="babel-kpi-hero mt-1.5 text-[var(--text-primary)]">
                {formatExactTokens(savedTokensTotal)}
              </div>
              <div className="mt-1.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                采用 {adoptedTotal.toLocaleString()} 次 · 极速 {(metrics?.fast_path_hit_total ?? 0).toLocaleString()} · 缓存{' '}
                {(metrics?.cache_hit_total ?? 0).toLocaleString()}
              </div>
            </SpotlightCard>

            <SpotlightCard>
              <div className="text-xs text-[var(--text-muted)]">全量流量节省率</div>
              <div className="babel-kpi-hero mt-1.5 text-[var(--accent-cyan)]">
                {fullSavingsRatePct.toFixed(1)}%
              </div>
              <div className="mt-1.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                命中均压 {hitOnlyRatePct.toFixed(1)}% · 编译 P95 {p95Ms > 0 ? `${p95Ms}ms` : '—'}
              </div>
            </SpotlightCard>
          </div>

          {/* Mobile 390px Quick Onboarding / Action Prompt (kept near top above requests on narrow screens) */}
          <div className="flex items-center justify-between gap-2 rounded-[6px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2 text-xs md:hidden">
            <div className="min-w-0">
              <div className="font-medium text-[var(--text-primary)]">接入更多客户端 / 排查连接</div>
              <div className="truncate font-mono text-[var(--text-muted)]">{instanceCtx.origin}</div>
            </div>
            <Button size="sm" variant="secondary" onClick={() => setOnboardingDrawerOpen(true)}>
              接入命令
            </Button>
          </div>

          {/* Compact Client — Babel — Upstream Topology (Desktop prominent, Mobile tucked nicely) */}
          <div className="hidden md:block">
            <CompactTopologyBar
              listenAddr={instanceCtx.listenAddr}
              profileModel={health?.profile?.model}
              dryRun={dryRun}
              fullSavingsRatePct={fullSavingsRatePct}
              circuit={circuit}
              metrics={metrics}
              proxySpeed={proxySpeed}
              breakdown={snapshot?.breakdown ?? health?.breakdown}
              setup={snapshot?.setup}
              upstreams={{
                openai: health?.profile?.upstream_openai,
                anthropic: health?.profile?.upstream_anthropic,
                gemini: health?.profile?.upstream_gemini,
                fallbackUrl: health?.profile?.upstream_url,
              }}
            />
          </div>

          {/* Live Requests ABOVE THE FOLD on 1440x900 (and Recent 5 on 390px mobile) */}
          <LiveRequestList
            authRevision={authRevision}
            refreshSignal={refreshSignal}
            compactMobileLimit={5}
            onSnapshot={handleSnapshot}
            onOpenHistory={onNavigate ? () => onNavigate('history') : undefined}
          />

          {/* Compact Strategy Footer Bar + Expandable Strategy Drawer */}
          <div className="babel-hairline-panel overflow-hidden">
            <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-2 text-[var(--text-secondary)]">
                <span>
                  当前策略：<strong className="text-[var(--text-primary)]">{STRATEGY_LABELS[strategyPreset] || strategyPreset}</strong>
                </span>
                <span className="text-[var(--text-faint)]">·</span>
                <span>历史蒸馏：{DISTILL_MODES.find((m) => m.id === distillMode)?.label || distillMode}</span>
                <span className="text-[var(--text-faint)]">·</span>
                <span>Dry-Run：{dryRun ? '开启' : '关闭'}</span>
              </div>
              <Button
                size="sm"
                variant="secondary"
                aria-expanded={strategyDrawerOpen}
                onClick={() => setStrategyDrawerOpen((v) => !v)}
              >
                <SlidersHorizontal className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{strategyDrawerOpen ? '收起策略面板' : '调整策略'}</span>
              </Button>
            </div>

            {strategyDrawerOpen && (
              <div className="space-y-3 border-t border-[var(--border-hairline)] bg-[var(--bg-inset)] p-4">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-xs text-[var(--text-muted)]">策略预设</span>
                    {(['local_only', 'balanced', 'custom'] as const).map((preset) => (
                      <button
                        key={preset}
                        type="button"
                        disabled={isOffline || actionBusy !== null}
                        aria-pressed={strategyPreset === preset}
                        onClick={() => void handleChangeStrategyPreset(preset)}
                        className={[
                          'rounded-[4px] border px-2.5 py-1 text-xs font-medium transition-colors',
                          strategyPreset === preset
                            ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                            : 'border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                        ].join(' ')}
                      >
                        {STRATEGY_LABELS[preset]}
                      </button>
                    ))}
                  </div>

                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      size="sm"
                      variant={dryRun ? 'primary' : 'secondary'}
                      disabled={isOffline || actionBusy === 'dry_run'}
                      loading={actionBusy === 'dry_run'}
                      aria-pressed={dryRun}
                      onClick={() => void handleToggleDryRun()}
                    >
                      <FlaskConical className="h-3.5 w-3.5" aria-hidden="true" />
                      <span>Dry-Run {dryRun ? '已开启' : '已关闭'}</span>
                    </Button>
                    <Button
                      size="sm"
                      variant={circuitState === 'OPEN' ? 'danger' : 'secondary'}
                      disabled={isOffline || actionBusy === 'reset_circuit'}
                      loading={actionBusy === 'reset_circuit'}
                      onClick={() => void handleResetCircuit()}
                    >
                      <RotateCcw className="h-3 w-3" aria-hidden="true" />
                      <span>立即恢复编译</span>
                    </Button>
                  </div>
                </div>

                <div className="flex flex-wrap items-center gap-2 border-t border-[var(--border-subtle)] pt-3">
                  <span className="text-xs text-[var(--text-muted)]">历史工具输出蒸馏</span>
                  <div role="group" aria-label="历史蒸馏模式" className="inline-flex items-center gap-1">
                    {DISTILL_MODES.map((opt) => {
                      const active = distillMode === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          aria-pressed={active}
                          disabled={isOffline || actionBusy === 'distill'}
                          onClick={() => void handleChangeDistill(opt.id)}
                          className={[
                            'rounded-[4px] border px-2 py-1 text-xs font-medium transition-colors',
                            active
                              ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                              : 'border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                          ].join(' ')}
                        >
                          {opt.label}
                        </button>
                      );
                    })}
                  </div>
                </div>
              </div>
            )}
          </div>

          {/* Mobile Advanced Topology (below requests on 390px) */}
          <div className="md:hidden">
            <CompactTopologyBar
              listenAddr={instanceCtx.listenAddr}
              profileModel={health?.profile?.model}
              dryRun={dryRun}
              fullSavingsRatePct={fullSavingsRatePct}
              circuit={circuit}
              metrics={metrics}
              proxySpeed={proxySpeed}
              breakdown={snapshot?.breakdown ?? health?.breakdown}
              setup={snapshot?.setup}
              upstreams={{
                openai: health?.profile?.upstream_openai,
                anthropic: health?.profile?.upstream_anthropic,
                gemini: health?.profile?.upstream_gemini,
                fallbackUrl: health?.profile?.upstream_url,
              }}
            />
          </div>

          {/* On-Demand Data-Driven 3D / Static Compression Topology (collapsed by default so above-the-fold stays crisp) */}
          <ProxyLatticeShowcase
            requestsTotal={requestsTotal}
            adoptedTotal={adoptedTotal}
            fastPathTotal={Number(metrics?.fast_path_hit_total ?? 0)}
            origTokens={fullOrigTokens}
            sentTokens={fullSentTokens}
            savingsRatePct={fullSavingsRatePct}
            defaultOpen={false}
          />
        </div>
      )}

      {onboardingModal}
    </section>
  );
}
