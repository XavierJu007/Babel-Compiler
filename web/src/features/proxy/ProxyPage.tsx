import { Fragment, useCallback, useMemo, useRef, useState } from 'react';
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
  ProxyMode,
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
import {
  advanceSnapshotCursor,
  extractSnapshotCursor,
  recordRetiredInstance,
  shouldAcceptSnapshot,
  useRuntime,
  useStaleSeconds,
  type RuntimePolicyOptimisticPatch,
  type SnapshotOrderCursor,
} from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import EffectivePolicySummary from '../../shared/components/EffectivePolicySummary';
import { resolveInstanceContext } from '../../shared/formatting/instance';
import {
  formatCompactTokens,
  formatDisplayUsd,
  formatExactTokens,
  formatIncompleteNetLabel,
  formatProxyModeMeta,
  getOperatingCostCompleteness,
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

function SyncFreshnessBadge({ lastUpdatedAt }: { lastUpdatedAt: number }) {
  const staleSeconds = useStaleSeconds(lastUpdatedAt, false);
  return (
    <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
      已同步 {staleSeconds}s 前
    </span>
  );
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
  instant: '极速模式',
  balanced: '平衡模式',
  custom: '自定义模式',
};

type KpiScope = 'session' | 'ledger';

export default function ProxyPage({ health: propHealth, authRevision, onNavigate, onRefreshHealth }: ViewProps) {
  const { pushToast } = useToast();
  const runtime = useRuntime();

  // Standalone fallback state ONLY used in isolated unit tests rendered without <RuntimeProvider>.
  // When <RuntimeProvider> is mounted (all production runs), RuntimeContext is the SINGLE
  // acceptance authority holding canonical `health` and `logsSnapshot` (A-P2-07).
  const [standaloneSnapshot, setStandaloneSnapshot] = useState<ProxyLogsResponse | null>(null);
  const standalonePropHealthRef = useRef<HealthResponse | null>(propHealth);
  const standaloneCursorRef = useRef<SnapshotOrderCursor | null>(
    propHealth ? extractSnapshotCursor(propHealth, Date.now()) : null,
  );
  const standaloneRetiredInstancesRef = useRef<Set<string>>(new Set());
  if (!runtime.isProvided && propHealth !== standalonePropHealthRef.current) {
    standalonePropHealthRef.current = propHealth;
    if (propHealth) {
      const propCursor = extractSnapshotCursor(propHealth);
      const prevCursor = standaloneCursorRef.current;
      const decision = shouldAcceptSnapshot(propCursor, prevCursor, standaloneRetiredInstancesRef.current);
      if (decision.accept) {
        if (decision.instanceChanged && prevCursor?.instanceId) {
          recordRetiredInstance(standaloneRetiredInstancesRef.current, prevCursor.instanceId);
        }
        standaloneCursorRef.current = advanceSnapshotCursor(
          prevCursor,
          propCursor,
          decision.instanceChanged,
        );
      }
    }
  }

  const [kpiScope, setKpiScope] = useState<KpiScope>('session');
  const [actionBusy, setActionBusy] = useState<string | null>(null);
  const [refreshSignal, setRefreshSignal] = useState(0);
  const [strategyDrawerOpen, setStrategyDrawerOpen] = useState(false);
  const [onboardingDrawerOpen, setOnboardingDrawerOpen] = useState(false);
  const [showDryRunLab, setShowDryRunLab] = useState(false);
  const [showDiagnostics, setShowDiagnostics] = useState(false);
  const onboardingModalRef = useRef<HTMLElement>(null);

  const closeOnboardingDrawer = useCallback(() => {
    setOnboardingDrawerOpen(false);
  }, []);

  const triggerRefresh = useCallback(() => {
    setRefreshSignal((n) => n + 1);
  }, []);

  const handleOpenHistory = useMemo(
    () => (onNavigate ? () => onNavigate('history') : undefined),
    [onNavigate],
  );

  const handleDryRunPolicyChanged = useCallback(
    (action?: 'start' | 'reset' | 'stop' | 'enable_compression') => {
      if (action === 'stop') {
        setShowDryRunLab(true);
      }
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    },
    [onRefreshHealth],
  );

  useDialogA11y({
    open: onboardingDrawerOpen,
    containerRef: onboardingModalRef,
    onClose: closeOnboardingDrawer,
  });

  // A-P2-07: Single canonical source of truth.
  // When RuntimeProvider is active, runtime.health already merges /healthz and accepted /api/logs
  // under a single freshness authority, and runtime.logsSnapshot holds the latest accepted snapshot.
  const health = runtime.isProvided ? (runtime.health ?? propHealth) : propHealth;
  const snapshot = runtime.isProvided ? runtime.logsSnapshot : standaloneSnapshot;
  const isOffline = runtime.isOffline;
  const stale = runtime.stale;

  // Only standalone mode (no RuntimeProvider) needs a direct merge from standaloneSnapshot.
  const useStandaloneSnap = !runtime.isProvided && standaloneSnapshot !== null;
  const metrics = useStandaloneSnap ? (standaloneSnapshot.metrics ?? health?.metrics) : health?.metrics;
  const rawRoi = useStandaloneSnap ? (standaloneSnapshot.roi ?? health?.roi) : health?.roi;
  const sessionRoi = useStandaloneSnap ? (standaloneSnapshot.session_roi ?? health?.session_roi) : health?.session_roi;
  const ledgerRoi = useStandaloneSnap ? (standaloneSnapshot.ledger_roi ?? health?.ledger_roi) : health?.ledger_roi;
  const circuit = useStandaloneSnap ? (standaloneSnapshot.circuit ?? health?.circuit) : health?.circuit;
  const proxySpeed = useStandaloneSnap ? (standaloneSnapshot.proxy_speed ?? health?.proxy_speed) : health?.proxy_speed;
  const breakdown = useStandaloneSnap ? (standaloneSnapshot.breakdown ?? health?.breakdown) : health?.breakdown;

  const rawProxyMode = useStandaloneSnap
    ? (standaloneSnapshot.proxy_mode ??
        standaloneSnapshot.proxy_speed?.proxy_mode ??
        standaloneSnapshot.policy_mode ??
        health?.proxy_mode ??
        health?.proxy_speed?.proxy_mode ??
        health?.policy_mode)
    : (health?.proxy_mode ?? health?.proxy_speed?.proxy_mode ?? health?.policy_mode);

  const proxyMode: ProxyMode =
    rawProxyMode === 'dry_run' || rawProxyMode === 'passthrough' || rawProxyMode === 'active'
      ? rawProxyMode
      : proxySpeed?.dry_run || runtime.policy === 'dry_run'
        ? 'dry_run'
        : runtime.policy === 'passthrough'
          ? 'passthrough'
          : 'active';

  const dryRun = proxyMode === 'dry_run';
  const passthroughOnly = proxyMode === 'passthrough';
  const distillMode = (proxySpeed?.tool_result_distill ?? 'off') as ToolResultDistillMode;
  const strategyPreset = (
    useStandaloneSnap
      ? (standaloneSnapshot.strategy_preset ?? health?.strategy_preset ?? runtime.strategyPreset)
      : (health?.strategy_preset ?? runtime.strategyPreset)
  ) as StrategyPresetId;
  const configuredPreset = useStandaloneSnap
    ? (standaloneSnapshot.configured_preset ?? health?.configured_preset ?? strategyPreset)
    : (health?.configured_preset ?? strategyPreset);
  const effectivePreset = useStandaloneSnap
    ? (standaloneSnapshot.effective_preset ?? health?.effective_preset)
    : health?.effective_preset;
  const effectivePolicy = useStandaloneSnap
    ? (standaloneSnapshot.effective_policy ?? health?.effective_policy ?? proxySpeed)
    : (health?.effective_policy ?? proxySpeed);
  const overrideSources = useStandaloneSnap
    ? (standaloneSnapshot.override_sources ?? health?.override_sources)
    : health?.override_sources;
  const policyRevision = useStandaloneSnap
    ? (standaloneSnapshot.policy_revision ?? health?.policy_revision)
    : health?.policy_revision;

  // R2-P2-04 & A-P2-12: Bind request counts, saved tokens, savings rate, and net USD strictly to
  // the SAME scope, while keeping entry received_requests distinct from completed/successful/adopted counts.
  const effectiveSessionRoi = sessionRoi ?? (rawRoi?.scope !== 'ledger' ? rawRoi : undefined);
  const effectiveLedgerRoi = ledgerRoi ?? (rawRoi?.scope === 'ledger' ? rawRoi : undefined);
  const hasLedgerScope = Boolean(effectiveLedgerRoi);
  const activeScope: KpiScope = kpiScope === 'ledger' && hasLedgerScope ? 'ledger' : 'session';
  const scopedRoi = activeScope === 'ledger' ? effectiveLedgerRoi : effectiveSessionRoi;
  const { incomplete: scopedOperatingIncomplete, unknownCalls: scopedUnknownOperatingCalls } =
    getOperatingCostCompleteness(scopedRoi);

  const processRequestsTotal = Number(metrics?.requests_total ?? 0);
  const hasLifecycleCounts =
    typeof scopedRoi?.completed_requests === 'number' ||
    typeof scopedRoi?.received_requests === 'number' ||
    typeof scopedRoi?.successful_requests === 'number';
  const requestsTotal =
    activeScope === 'ledger'
      ? Number(scopedRoi?.completed_requests ?? scopedRoi?.requests ?? 0)
      : Number(scopedRoi?.completed_requests ?? scopedRoi?.requests ?? metrics?.requests_total ?? 0);
  const receivedRequests =
    typeof scopedRoi?.received_requests === 'number'
      ? scopedRoi.received_requests
      : activeScope === 'session'
        ? processRequestsTotal
        : requestsTotal;
  const successfulRequests =
    typeof scopedRoi?.successful_requests === 'number' ? scopedRoi.successful_requests : null;
  const dryRunRequests = Number(scopedRoi?.dry_run_requests ?? 0);
  const failedRequests = Number(scopedRoi?.failed_requests ?? 0);
  const adoptedTotal =
    activeScope === 'ledger'
      ? Number(scopedRoi?.adopted_requests ?? 0)
      : Number(scopedRoi?.adopted_requests ?? metrics?.adopted_total ?? 0);
  const passthroughTotal =
    activeScope === 'ledger'
      ? Number(scopedRoi?.passthrough_requests ?? 0)
      : Number(scopedRoi?.passthrough_requests ?? metrics?.passthrough_total ?? 0);
  const savedTokensTotal =
    activeScope === 'ledger'
      ? Number(scopedRoi?.adopted_saved_tokens ?? 0)
      : Number(scopedRoi?.adopted_saved_tokens ?? metrics?.adopted_saved_tokens_total ?? 0);

  const fullOrigTokens =
    activeScope === 'ledger'
      ? Number(scopedRoi?.proxy_full_orig_tokens ?? 0)
      : Number(
          scopedRoi?.proxy_full_orig_tokens ??
            (Number(metrics?.adopted_orig_tokens_total ?? 0) + Number(metrics?.upstream_prompt_tokens_total ?? 0) > 0
              ? Math.max(
                  Number(metrics?.adopted_orig_tokens_total ?? 0),
                  savedTokensTotal + Number(metrics?.upstream_prompt_tokens_total ?? 0),
                )
              : 0),
        );
  const fullSentTokens = Number(scopedRoi?.proxy_full_sent_tokens ?? Math.max(0, fullOrigTokens - savedTokensTotal));
  const fullSavingsRatePct =
    typeof scopedRoi?.full_traffic_savings_rate_pct === 'number'
      ? scopedRoi.full_traffic_savings_rate_pct
      : fullOrigTokens > 0
        ? (savedTokensTotal / fullOrigTokens) * 100
        : 0;
  const hitOnlyRatePct =
    typeof scopedRoi?.hit_only_compression_rate_pct === 'number'
      ? scopedRoi.hit_only_compression_rate_pct
      : activeScope === 'session' && Number(metrics?.adopted_orig_tokens_total ?? 0) > 0
        ? (savedTokensTotal / Number(metrics?.adopted_orig_tokens_total ?? 1)) * 100
        : 0;

  const p95Ms = Number(metrics?.compile_ms_p95 ?? 0);
  const circuitState = circuit?.state || 'CLOSED';
  const hasTraffic =
    processRequestsTotal > 0 ||
    Number(effectiveSessionRoi?.received_requests ?? 0) > 0 ||
    Number(effectiveSessionRoi?.completed_requests ?? 0) > 0 ||
    Number(effectiveLedgerRoi?.completed_requests ?? effectiveLedgerRoi?.requests ?? 0) > 0 ||
    (snapshot?.logs?.length ?? 0) > 0;
  const instanceCtx = useMemo(() => resolveInstanceContext(health), [health]);

  const { isProvided, syncFromLogsSnapshot, patchRuntimePolicy } = runtime;
  const handleSnapshot = useCallback(
    (data: ProxyLogsResponse, startedAt?: number): boolean => {
      if (isProvided) {
        return syncFromLogsSnapshot(data, startedAt);
      }
      const candidate = extractSnapshotCursor(data, startedAt ?? Date.now());
      const prevCursor = standaloneCursorRef.current;
      const decision = shouldAcceptSnapshot(candidate, prevCursor, standaloneRetiredInstancesRef.current);
      if (!decision.accept) {
        return false;
      }
      if (decision.instanceChanged && prevCursor?.instanceId) {
        recordRetiredInstance(standaloneRetiredInstancesRef.current, prevCursor.instanceId);
      }
      standaloneCursorRef.current = advanceSnapshotCursor(
        prevCursor,
        candidate,
        decision.instanceChanged,
      );
      setStandaloneSnapshot(data);
      return true;
    },
    [isProvided, syncFromLogsSnapshot],
  );

  const upstreams = useMemo(
    () => ({
      openai: health?.profile?.upstream_openai,
      anthropic: health?.profile?.upstream_anthropic,
      gemini: health?.profile?.upstream_gemini,
      fallbackUrl: health?.profile?.upstream_url,
    }),
    [
      health?.profile?.upstream_anthropic,
      health?.profile?.upstream_gemini,
      health?.profile?.upstream_openai,
      health?.profile?.upstream_url,
    ],
  );

  const hasSnapshotRef = useRef(false);
  hasSnapshotRef.current = snapshot !== null;

  const acceptIdleLogsSnapshot = useCallback(
    (data: ProxyLogsResponse, meta: { startedAt: number }) => {
      const acceptedGlobal = handleSnapshot(data, meta.startedAt);
      if (acceptedGlobal) return true;
      if (isOffline) return false;
      const activeInstanceId = health?.instance_id?.trim() || '';
      const payloadInstanceId = data.instance_id?.trim() || '';
      if (activeInstanceId && payloadInstanceId && activeInstanceId !== payloadInstanceId) {
        return false;
      }
      return !hasSnapshotRef.current;
    },
    [handleSnapshot, health?.instance_id, isOffline],
  );

  // Silent State-A polling (no hidden DOM / aria-hidden focus trap): fetches setup metadata and
  // auto-transitions to State B as soon as the first proxied request arrives.
  const idleLogsQuery = useServerQuery<ProxyLogsResponse>({
    queryFn: (signal) => apiClient.getLogs({ page: 1, page_size: 5, view: 'summary' }, signal),
    deps: [authRevision, refreshSignal],
    enabled: !hasTraffic,
    pollIntervalMs: 5000,
    acceptResult: acceptIdleLogsSnapshot,
  });
  const effectiveSetup = snapshot?.setup ?? idleLogsQuery.data?.setup;

  // Single authoritative runtime badge (never shows "实时编译启用" when offline!)
  const runtimeStatusBadge: { tone: StatusTone; label: string } = isOffline
    ? { tone: 'error', label: '服务已断开' }
    : runtime.connection === 'connecting'
      ? { tone: 'neutral', label: '连接中…' }
      : circuitState === 'OPEN'
        ? { tone: 'degraded', label: '熔断直通 (OPEN)' }
        : circuitState === 'HALF-OPEN'
          ? { tone: 'warn', label: '熔断试探 (HALF-OPEN)' }
          : dryRun
            ? { tone: 'warn', label: 'Dry-Run 观察中' }
            : passthroughOnly
              ? { tone: 'neutral', label: '仅透传（已停用压缩）' }
              : runtime.compiler === 'local_only' || runtime.compiler === 'unconfigured'
                ? { tone: 'local', label: '本地无损压缩' }
                : { tone: 'ok', label: '编译正常' };

  const patchSnapshotOptimistic = (patch: RuntimePolicyOptimisticPatch) => {
    if (isProvided) {
      patchRuntimePolicy(patch);
      return;
    }
    setStandaloneSnapshot((prev) => (prev ? { ...prev, ...patch } : prev));
  };

  const handleToggleDryRun = async () => {
    const next = !dryRun;
    setActionBusy('dry_run');
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', dry_run: next });
      patchSnapshotOptimistic({
        proxy_speed: res.proxy_speed,
        proxy_mode: res.proxy_mode ?? res.proxy_speed.proxy_mode ?? (res.proxy_speed.dry_run ? 'dry_run' : 'active'),
        policy_mode: res.policy_mode ?? res.proxy_mode ?? (res.proxy_speed.dry_run ? 'dry_run' : 'active'),
        effective_policy: res.effective_policy ?? res.proxy_speed,
        ...(res.override_sources ? { override_sources: res.override_sources } : {}),
        ...(typeof res.policy_revision === 'number' ? { policy_revision: res.policy_revision } : {}),
      });
      const text = res.proxy_speed.dry_run
        ? '已切换至 Dry-Run 观察模式（不改写上游请求，但已启用的编译/校验模型仍会产生实际调用费用）'
        : '已启用实时压缩编译';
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

  const handleSetProxyMode = async (mode: ProxyMode) => {
    setActionBusy('proxy_mode');
    try {
      const res = await apiClient.postLogAction({
        action: 'update_policy',
        proxy_mode: mode,
        dry_run: mode === 'dry_run',
      });
      patchSnapshotOptimistic({
        proxy_speed: res.proxy_speed,
        proxy_mode: res.proxy_mode ?? mode,
        policy_mode: res.policy_mode ?? mode,
        effective_policy: res.effective_policy ?? res.proxy_speed,
        ...(res.override_sources ? { override_sources: res.override_sources } : {}),
        ...(typeof res.policy_revision === 'number' ? { policy_revision: res.policy_revision } : {}),
      });
      const meta = formatProxyModeMeta(res.proxy_mode ?? mode);
      pushToast({ title: `代理运行模式已切换为「${meta.label}」`, tone: meta.tone === 'warn' ? 'warn' : 'ok' });
      if (mode === 'dry_run') setShowDryRunLab(true);
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '切换运行模式失败';
      pushToast({ title: '切换运行模式失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleChangeDistill = async (mode: ToolResultDistillMode) => {
    if (mode === distillMode) return;
    setActionBusy('distill');
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', tool_result_distill: mode });
      patchSnapshotOptimistic({
        proxy_speed: res.proxy_speed,
        effective_policy: res.effective_policy ?? res.proxy_speed,
        ...(res.override_sources ? { override_sources: res.override_sources } : {}),
        ...(typeof res.policy_revision === 'number' ? { policy_revision: res.policy_revision } : {}),
      });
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
      patchSnapshotOptimistic({
        proxy_speed: res.proxy_speed,
        strategy_preset: preset,
        configured_preset: res.configured_preset ?? preset,
        effective_policy: res.effective_policy ?? res.proxy_speed,
        ...(res.override_sources ? { override_sources: res.override_sources } : {}),
        ...(typeof res.policy_revision === 'number' ? { policy_revision: res.policy_revision } : {}),
      });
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
      patchSnapshotOptimistic({ circuit: res.circuit });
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
            <ClientOnboardingPanel health={health} setup={effectiveSetup} />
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
            {!isOffline && runtime.lastUpdatedAt !== null && (
              <SyncFreshnessBadge lastUpdatedAt={runtime.lastUpdatedAt} />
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
          {passthroughOnly && (
            <Button
              size="sm"
              variant="primary"
              disabled={isOffline || actionBusy !== null}
              loading={actionBusy === 'proxy_mode'}
              onClick={() => void handleSetProxyMode('active')}
            >
              <span>启用实时压缩</span>
            </Button>
          )}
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
        <ProxyDiagnosticsPanel onCompleted={triggerRefresh} />
      )}

      {/* Expandable Dry-Run Lab (auto-open when Dry-Run active or toggled) */}
      {(showDryRunLab || dryRun) && (
        <DryRunLabPanel
          authRevision={authRevision}
          refreshSignal={refreshSignal}
          onPolicyChanged={handleDryRunPolicyChanged}
        />
      )}

      {/* STATE A: Zero requests -> Focused 3-Step First-Run Onboarding (visible near top on both 1440px & 390px!) */}
      {!hasTraffic ? (
        <div className="space-y-4">
          <FirstRunOnboarding
            health={health}
            setup={effectiveSetup}
            onNavigate={onNavigate}
            onTrafficProbeDone={triggerRefresh}
          />
        </div>
      ) : (
        /* STATE B: Active Traffic -> Compact Live Console (Desktop: KPI -> Topology -> Live Requests above the fold; Mobile 390px: Status -> Core Savings -> Quick Task/Onboarding -> Recent 5 Requests -> Advanced) */
        <div className="space-y-4">
          {/* R2-P2-04: Explicit Session vs Ledger Scope Header (never mix process count with cross-restart USD) */}
          <div
            data-testid="proxy-kpi-scope-bar"
            className="flex flex-wrap items-center justify-between gap-2 text-xs"
          >
            <div className="flex flex-wrap items-center gap-2 text-[var(--text-muted)]">
              <span>统计口径</span>
              <div
                role="group"
                aria-label="首页指标统计口径"
                className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
              >
                <button
                  type="button"
                  aria-pressed={activeScope === 'session'}
                  onClick={() => setKpiScope('session')}
                  className={[
                    'inline-flex min-h-6 items-center rounded-[3px] px-2 py-1 text-xs font-medium transition-colors',
                    activeScope === 'session'
                      ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                      : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                  ].join(' ')}
                >
                  本次运行 Session
                </button>
                {hasLedgerScope && (
                  <button
                    type="button"
                    aria-pressed={activeScope === 'ledger'}
                    onClick={() => setKpiScope('ledger')}
                    className={[
                      'inline-flex min-h-6 items-center rounded-[3px] px-2 py-1 text-xs font-medium transition-colors',
                      activeScope === 'ledger'
                        ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                        : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                    ].join(' ')}
                  >
                    历史账本 Ledger
                  </button>
                )}
              </div>
            </div>
            <span className="font-mono text-xs text-[var(--text-faint)]">
              {activeScope === 'ledger'
                ? '全部卡片同源：持久化历史账本累计（按已完成实流量核算）'
                : '全部卡片同源：当前进程本次运行（按已完成实流量核算，与入口接收计数独立）'}
            </span>
          </div>

          {/* Core Savings KPI Strip (Core KPI 28-36px, zero CountUp jitter) */}
          <div
            data-testid="proxy-kpi-strip"
            data-scope={activeScope}
            className={`grid grid-cols-1 gap-3 sm:grid-cols-3 ${stale ? 'opacity-75' : ''}`}
          >
            <SpotlightCard>
              <div className="flex items-center justify-between gap-2 text-xs text-[var(--text-muted)]">
                <span>{activeScope === 'ledger' ? '历史账本净节省' : '会话净节省'}</span>
                {scopedRoi?.pricing_configured ? (
                  scopedOperatingIncomplete ? (
                    <StatusTag
                      data-testid="proxy-kpi-incomplete-operating-cost-badge"
                      tone="warn"
                      label="上限估算"
                    />
                  ) : (
                    <span className="font-mono text-[var(--text-faint)]">已扣编译开销</span>
                  )
                ) : (
                  <span className="font-mono text-[var(--text-faint)]">未配置单价</span>
                )}
              </div>
              <div
                className={`babel-kpi-hero mt-1.5 ${
                  (scopedRoi?.net_saved_usd ?? 0) < 0
                    ? 'text-[var(--status-error)]'
                    : scopedRoi?.pricing_configured && scopedOperatingIncomplete
                      ? 'text-[var(--status-warn)]'
                      : 'text-[var(--status-ok)]'
                }`}
              >
                {scopedRoi?.pricing_configured
                  ? formatDisplayUsd(scopedRoi.net_saved_usd ?? 0)
                  : `${formatCompactTokens(scopedRoi?.net_saved_tokens ?? savedTokensTotal)} tok`}
              </div>
              {scopedRoi?.pricing_configured && scopedOperatingIncomplete && (
                <div
                  data-testid="proxy-kpi-incomplete-operating-cost-warning"
                  className="mt-1 text-xs font-medium text-[var(--status-warn)]"
                >
                  {formatIncompleteNetLabel(scopedUnknownOperatingCalls)}
                </div>
              )}
              <div className="mt-1.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                {hasLifecycleCounts ? `完成请求 ${requestsTotal.toLocaleString()}` : `请求 ${requestsTotal.toLocaleString()}`}{' '}
                · 透传 {passthroughTotal.toLocaleString()}
              </div>
              {hasLifecycleCounts && (() => {
                const lifecycleSegments =
                  activeScope === 'session'
                    ? [
                        `入口接收 ${receivedRequests.toLocaleString()}`,
                        `完成 ${requestsTotal.toLocaleString()}`,
                        ...(successfulRequests !== null ? [`成功 ${successfulRequests.toLocaleString()}`] : []),
                        `采用 ${adoptedTotal.toLocaleString()}`,
                        ...(dryRunRequests > 0 ? [`Dry-Run ${dryRunRequests.toLocaleString()}`] : []),
                        ...(failedRequests > 0 ? [`异常 ${failedRequests.toLocaleString()}`] : []),
                      ]
                    : [
                        `账本完成 ${requestsTotal.toLocaleString()}`,
                        ...(successfulRequests !== null ? [`成功 ${successfulRequests.toLocaleString()}`] : []),
                        `采用 ${adoptedTotal.toLocaleString()}`,
                      ];
                return (
                  <div
                    data-testid="session-lifecycle-counts"
                    className="mt-1 flex flex-wrap items-center gap-y-0.5 font-mono text-xs text-[var(--text-faint)] tabular-nums"
                  >
                    {lifecycleSegments.map((seg, idx) => (
                      <Fragment key={seg}>
                        {idx > 0 && (
                          <span aria-hidden="true" className="px-1">
                            {' · '}
                          </span>
                        )}
                        <span className="whitespace-nowrap">{seg}</span>
                      </Fragment>
                    ))}
                  </div>
                );
              })()}
            </SpotlightCard>

            <SpotlightCard>
              <div className="text-xs text-[var(--text-muted)]">
                {activeScope === 'ledger' ? '历史账本节省 Token' : '实际代理节省 Token'}
              </div>
              <div className="babel-kpi-hero mt-1.5 text-[var(--text-primary)]">
                {formatExactTokens(savedTokensTotal)}
              </div>
              <div className="mt-1.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                {activeScope === 'ledger' ? (
                  <>
                    采用 {adoptedTotal.toLocaleString()} 次 · 完成请求 {requestsTotal.toLocaleString()}
                  </>
                ) : (
                  <>
                    采用 {adoptedTotal.toLocaleString()} 次 · 极速 {(metrics?.fast_path_hit_total ?? 0).toLocaleString()} · 缓存{' '}
                    {(metrics?.cache_hit_total ?? 0).toLocaleString()}
                  </>
                )}
              </div>
            </SpotlightCard>

            <SpotlightCard>
              <div className="text-xs text-[var(--text-muted)]">
                {activeScope === 'ledger' ? '历史账本全量节省率' : '全量流量节省率'}
              </div>
              <div className="babel-kpi-hero mt-1.5 text-[var(--accent-cyan)]">
                {fullSavingsRatePct.toFixed(1)}%
              </div>
              <div className="mt-1.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                命中均压 {hitOnlyRatePct.toFixed(1)}%
                {activeScope === 'session' ? ` · 编译 P95 ${p95Ms > 0 ? `${p95Ms}ms` : '—'}` : ''}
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
              proxyMode={proxyMode}
              fullSavingsRatePct={fullSavingsRatePct}
              circuit={circuit}
              metrics={metrics}
              proxySpeed={proxySpeed}
              breakdown={breakdown}
              setup={effectiveSetup}
              upstreams={upstreams}
            />
          </div>

          {/* Live Requests ABOVE THE FOLD on 1440x900 (and Recent 5 on 390px mobile) */}
          <LiveRequestList
            authRevision={authRevision}
            refreshSignal={refreshSignal}
            compactMobileLimit={5}
            onSnapshot={handleSnapshot}
            onOpenHistory={handleOpenHistory}
          />

          {/* Compact Strategy Footer Bar + Expandable Strategy Drawer */}
          <div className="babel-hairline-panel overflow-hidden">
            <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-2 text-[var(--text-secondary)]">
                <span>
                  当前策略：<strong className="text-[var(--text-primary)]">{STRATEGY_LABELS[strategyPreset] || strategyPreset}</strong>
                </span>
                <span className="text-[var(--text-faint)]">·</span>
                <span>模式：{formatProxyModeMeta(proxyMode).label}</span>
                <span className="text-[var(--text-faint)]">·</span>
                <span>历史蒸馏：{DISTILL_MODES.find((m) => m.id === distillMode)?.label || distillMode}</span>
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
                    {(['local_only', 'instant', 'balanced', 'custom'] as const).map((preset) => (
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
                    {passthroughOnly && (
                      <Button
                        size="sm"
                        variant="primary"
                        disabled={isOffline || actionBusy !== null}
                        loading={actionBusy === 'proxy_mode'}
                        onClick={() => void handleSetProxyMode('active')}
                      >
                        <span>启用实时压缩</span>
                      </Button>
                    )}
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

                {/* R2-P2-08 Effective Policy Transparency */}
                <EffectivePolicySummary
                  configuredPreset={configuredPreset}
                  effectivePreset={effectivePreset}
                  effectivePolicy={effectivePolicy}
                  overrideSources={overrideSources}
                  policyRevision={policyRevision}
                />
              </div>
            )}
          </div>

          {/* Mobile Advanced Topology (below requests on 390px) */}
          <div className="md:hidden">
            <CompactTopologyBar
              listenAddr={instanceCtx.listenAddr}
              profileModel={health?.profile?.model}
              dryRun={dryRun}
              proxyMode={proxyMode}
              fullSavingsRatePct={fullSavingsRatePct}
              circuit={circuit}
              metrics={metrics}
              proxySpeed={proxySpeed}
              breakdown={breakdown}
              setup={effectiveSetup}
              upstreams={upstreams}
            />
          </div>

          {/* On-Demand Data-Driven 3D / Static Compression Topology (collapsed by default so above-the-fold stays crisp) */}
          <ProxyLatticeShowcase
            requestsTotal={requestsTotal}
            adoptedTotal={adoptedTotal}
            fastPathTotal={Number(metrics?.fast_path_hit_total ?? 0)}
            circuitState={circuitState}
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
