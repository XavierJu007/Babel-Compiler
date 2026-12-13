import { useCallback, useEffect, useState } from 'react';
import { Eye, EyeOff, FlaskConical, Play, RotateCcw } from 'lucide-react';
import { BabelApiError, apiClient } from '../api/client';
import type { HealthResponse, ProxyLogsResponse, ToolResultDistillMode } from '../api/types';
import ClientOnboardingPanel from '../components/proxy/ClientOnboardingPanel';
import ProxyLatticeShowcase from '../components/proxy/ProxyLatticeShowcase';
import ProxyLogStream from '../components/proxy/ProxyLogStream';
import ProxyPipelineStrip from '../components/proxy/ProxyPipelineStrip';
import CountUp from '../components/react-bits/CountUp';
import DecryptedText from '../components/react-bits/DecryptedText';
import SpotlightCard from '../components/react-bits/SpotlightCard';
import Button from '../components/ui/Button';
import StatusTag from '../components/ui/StatusTag';
import { useToast } from '../components/ui/ToastProvider';

export interface ViewProps {
  health: HealthResponse | null;
  authRevision: number;
  onNavigate?: (tab: string) => void;
  onRefreshHealth?: () => void | Promise<void>;
}

/**
 * Triggers an immediate AppShell `/healthz` refresh via callback or `babel:health-refresh`.
 */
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

function formatSignedUsd(value: number): string {
  const num = Number.isFinite(value) ? value : 0;
  const fixed = Math.abs(num).toFixed(4);
  if (fixed === '0.0000') return '$0.0000';
  return num < 0 ? `-$${fixed}` : `$${fixed}`;
}

export default function ProxyView({ health, authRevision, onRefreshHealth }: ViewProps) {
  const { pushToast } = useToast();
  const [snapshot, setSnapshot] = useState<ProxyLogsResponse | null>(null);
  const [actionBusy, setActionBusy] = useState<string | null>(null);
  const [actionNotice, setActionNotice] = useState<{ tone: 'ok' | 'warn' | 'error'; text: string } | null>(null);
  const [refreshSignal, setRefreshSignal] = useState(0);
  const [smokeApiKey, setSmokeApiKey] = useState('');
  const [showSmokeKey, setShowSmokeKey] = useState(false);

  const [dryRunOverride, setDryRunOverride] = useState<boolean | null>(null);
  const [distillOverride, setDistillOverride] = useState<ToolResultDistillMode | null>(null);

  useEffect(() => {
    setDryRunOverride(null);
    setDistillOverride(null);
  }, [snapshot?.proxy_speed?.dry_run, snapshot?.proxy_speed?.tool_result_distill]);

  const metrics = snapshot?.metrics ?? health?.metrics;
  const roi = snapshot?.roi ?? health?.roi;
  const circuit = snapshot?.circuit ?? health?.circuit;
  const proxySpeed = snapshot?.proxy_speed ?? health?.proxy_speed;

  const dryRun = dryRunOverride ?? Boolean(proxySpeed?.dry_run);
  const distillMode = (distillOverride ?? proxySpeed?.tool_result_distill ?? 'off') as ToolResultDistillMode;

  const requestsTotal = Number(metrics?.requests_total ?? 0);
  const adoptedTotal = Number(metrics?.adopted_total ?? 0);
  const passthroughTotal = Number(metrics?.passthrough_total ?? 0);
  const adoptionRatePct = requestsTotal > 0 ? (adoptedTotal / requestsTotal) * 100 : 0;
  const savedTokensTotal = Number(metrics?.adopted_saved_tokens_total ?? 0);
  const p50Ms = Number(metrics?.compile_ms_p50 ?? 0);
  const p95Ms = Number(metrics?.compile_ms_p95 ?? 0);
  const compileSamples = Number(metrics?.compile_samples_total ?? 0);
  const circuitState = circuit?.state || 'CLOSED';

  const handleToggleDryRun = async () => {
    const next = !dryRun;
    setActionBusy('dry_run');
    setActionNotice(null);
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', dry_run: next });
      setDryRunOverride(res.proxy_speed.dry_run);
      const text = res.proxy_speed.dry_run ? '已切换至 Dry-Run 仅测算模式' : '已启用实时压缩编译';
      const tone = res.proxy_speed.dry_run ? 'warn' : 'ok';
      setActionNotice({ tone, text });
      pushToast({ title: text, tone });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '切换 Dry-Run 模式失败';
      setActionNotice({ tone: 'error', text });
      pushToast({ title: '切换 Dry-Run 模式失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleChangeDistill = async (mode: ToolResultDistillMode) => {
    if (mode === distillMode) return;
    setActionBusy('distill');
    setActionNotice(null);
    try {
      const res = await apiClient.postLogAction({ action: 'update_policy', tool_result_distill: mode });
      setDistillOverride((res.proxy_speed.tool_result_distill as ToolResultDistillMode) || mode);
      const text = `历史蒸馏模式已更新为 ${mode}`;
      setActionNotice({ tone: 'ok', text });
      pushToast({ title: text, tone: 'ok' });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '更新历史蒸馏模式失败';
      setActionNotice({ tone: 'error', text });
      pushToast({ title: '更新历史蒸馏模式失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleResetCircuit = async () => {
    setActionBusy('reset_circuit');
    setActionNotice(null);
    try {
      const res = await apiClient.postLogAction({ action: 'reset_circuit' });
      setSnapshot((prev) => (prev ? { ...prev, circuit: res.circuit } : prev));
      const text = `熔断器已恢复（当前 ${res.circuit.state}）`;
      setActionNotice({ tone: 'ok', text });
      pushToast({ title: text, tone: 'ok' });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const text = err instanceof Error ? err.message : '重置熔断器失败';
      setActionNotice({ tone: 'error', text });
      pushToast({ title: '重置熔断器失败', description: text, tone: 'error' });
    } finally {
      setActionBusy(null);
    }
  };

  const handleSmokeTest = async () => {
    setActionBusy('smoke');
    setActionNotice(null);
    const model = health?.profile?.model || 'gpt-4o-mini';
    const systemPrompt =
      'You are a careful backend reliability reviewer. Always verify input validation, boundary checks, idempotency keys, timeout handling, and structured error propagation before approving any production API change.';
    const trimmedKey = smokeApiKey.trim();
    const extraHeaders = trimmedKey ? { Authorization: `Bearer ${trimmedKey}` } : undefined;
    try {
      const res = await apiClient.chatCompletions(
        {
          model,
          messages: [
            { role: 'system', content: systemPrompt },
            { role: 'user', content: 'Please reply with OK to confirm proxy smoke test connectivity.' },
          ],
          max_tokens: 32,
        },
        extraHeaders,
      );
      const used = res.usage?.prompt_tokens ?? 0;
      const text = `实测请求完成（模型 ${res.model || model}${used > 0 ? ` · prompt_tokens ${used}` : ''}）`;
      setActionNotice({ tone: 'ok', text });
      pushToast({ title: '代理实测探针成功', description: text, tone: 'ok' });
      setRefreshSignal((n) => n + 1);
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      if (err instanceof BabelApiError && err.status === 401) {
        const text =
          '上游需要 API Key：可在右侧填入一次性测试 Key，或在客户端用真实 Key 请求；Dry-Run 模式下可先开启「局部直通诊断」';
        setActionNotice({ tone: 'warn', text });
        pushToast({ title: '实测请求需要上游 API Key', description: text, tone: 'warn' });
      } else {
        const text = err instanceof Error ? err.message : '实测请求失败，请检查上游配置与凭证';
        setActionNotice({ tone: 'error', text });
        pushToast({ title: '实测请求失败', description: text, tone: 'error' });
      }
      setRefreshSignal((n) => n + 1);
    } finally {
      setActionBusy(null);
    }
  };

  const handleSnapshot = useCallback((data: ProxyLogsResponse) => {
    setSnapshot(data);
  }, []);

  return (
    <section className="space-y-4">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">
            <DecryptedText text="透明代理" animateOn="view" />
          </h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            多协议代理请求流监控、在线策略控制、熔断恢复与客户端 60 秒接入指南
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <StatusTag tone={dryRun ? 'warn' : 'ok'} label={dryRun ? 'Dry-Run 观察模式' : '实时编译启用'} />
          <StatusTag tone="info" label={`方案 ${health?.profile?.name || 'default'}`} />
          {health?.listen?.addr && (
            <StatusTag tone="neutral" label={`监听 ${health.listen.addr}`} />
          )}
        </div>
      </div>

      {/* Live KPI Telemetry Strip */}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-5">
        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">累计请求</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--text-primary)] tabular-nums">
            <CountUp to={requestsTotal} separator="," />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            采纳 {adoptedTotal.toLocaleString()} · 透传 {passthroughTotal.toLocaleString()}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">采纳率</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--accent-cyan)] tabular-nums">
            <CountUp to={Number(adoptionRatePct.toFixed(1))} decimals={1} suffix="%" />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            极速命中 {(metrics?.fast_path_hit_total ?? 0).toLocaleString()} · 缓存 {(metrics?.cache_hit_total ?? 0).toLocaleString()}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">已采用节省 Token</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--status-ok)] tabular-nums">
            <CountUp to={savedTokensTotal} separator="," />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            净省 {(roi?.net_saved_tokens ?? 0).toLocaleString()} tok
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">预估节流 / 编译延迟</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--text-primary)] tabular-nums">
            {compileSamples > 0 ? (
              <CountUp to={p50Ms} suffix=" ms" />
            ) : (
              <span>待机</span>
            )}
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            {roi?.pricing_configured
              ? `净省 ${formatSignedUsd(roi.net_saved_usd ?? 0)} · P95 ${p95Ms}ms`
              : `P95 ${p95Ms} ms · 样本 ${compileSamples}`}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">熔断器状态</div>
          <div className="mt-1.5 flex items-center gap-2">
            <StatusTag
              tone={circuitState === 'OPEN' ? 'error' : circuitState === 'HALF-OPEN' ? 'warn' : 'ok'}
              label={circuitState}
            />
          </div>
          <div className="mt-2 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            失败 {circuit?.failures ?? 0}/{circuit?.threshold ?? 3}
            {typeof circuit?.remaining_seconds === 'number' && circuit.remaining_seconds > 0
              ? ` · 冷却 ${circuit.remaining_seconds}s`
              : ''}
          </div>
        </SpotlightCard>
      </div>

      {/* Live 3-Step Proxy Pipeline */}
      <ProxyPipelineStrip
        listenAddr={health?.listen?.addr}
        profileModel={health?.profile?.model}
        dryRun={dryRun}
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

      {/* Live Control Bar */}
      <div className="babel-hairline-panel flex flex-wrap items-center justify-between gap-3 px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-3">
          <Button
            size="sm"
            variant={dryRun ? 'primary' : 'secondary'}
            loading={actionBusy === 'dry_run'}
            aria-pressed={dryRun}
            onClick={() => void handleToggleDryRun()}
          >
            <FlaskConical className="h-3.5 w-3.5" aria-hidden="true" />
            <span>Dry-Run {dryRun ? '已开启' : '已关闭'}</span>
          </Button>

          <div className="flex items-center gap-2">
            <span className="text-xs text-[var(--text-muted)]">历史蒸馏模式</span>
            <div
              role="group"
              aria-label="历史蒸馏模式"
              className="inline-flex items-center gap-1"
            >
              {DISTILL_MODES.map((opt) => {
                const active = distillMode === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    aria-pressed={active}
                    disabled={actionBusy === 'distill'}
                    onClick={() => void handleChangeDistill(opt.id)}
                    className={[
                      'rounded-[4px] border px-2 py-1 text-xs font-medium transition-colors',
                      active
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                        : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                    ].join(' ')}
                  >
                    {opt.label}
                  </button>
                );
              })}
            </div>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="secondary"
            loading={actionBusy === 'smoke'}
            onClick={() => void handleSmokeTest()}
          >
            <Play className="h-3 w-3" aria-hidden="true" />
            <span>发送实测请求</span>
          </Button>
          <div className="inline-flex items-center">
            <input
              type={showSmokeKey ? 'text' : 'password'}
              value={smokeApiKey}
              onChange={(e) => setSmokeApiKey(e.target.value)}
              placeholder="可选：一次性测试 Key"
              aria-label="实测请求一次性 API Key（仅内存）"
              autoComplete="off"
              spellCheck={false}
              className="h-7 w-40 sm:w-44 rounded-l-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)] focus:outline-none"
            />
            <button
              type="button"
              onClick={() => setShowSmokeKey((v) => !v)}
              aria-label={showSmokeKey ? '隐藏测试 Key' : '显示测试 Key'}
              className="inline-flex h-7 w-7 items-center justify-center rounded-r-[4px] border border-l-0 border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
            >
              {showSmokeKey ? <EyeOff className="h-3.5 w-3.5" aria-hidden="true" /> : <Eye className="h-3.5 w-3.5" aria-hidden="true" />}
            </button>
          </div>
          <Button
            size="sm"
            variant={circuitState === 'OPEN' ? 'danger' : 'secondary'}
            loading={actionBusy === 'reset_circuit'}
            onClick={() => void handleResetCircuit()}
          >
            <RotateCcw className="h-3 w-3" aria-hidden="true" />
            <span>立即恢复编译</span>
          </Button>
        </div>
      </div>

      {actionNotice && (
        <div
          role="status"
          className={[
            'rounded-[4px] border px-3 py-2 text-xs',
            actionNotice.tone === 'error'
              ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : actionNotice.tone === 'warn'
                ? 'border-[var(--status-warn)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]'
                : 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
          ].join(' ')}
        >
          {actionNotice.text}
        </div>
      )}

      {/* 60s Client Onboarding Guide */}
      <ClientOnboardingPanel health={health} setup={snapshot?.setup} />

      {/* Interactive 3D Semantic Lattice Showcase */}
      <ProxyLatticeShowcase
        requestsTotal={requestsTotal}
        adoptedTotal={adoptedTotal}
        fastPathTotal={Number(metrics?.fast_path_hit_total ?? 0)}
      />

      {/* Live Request Log Stream */}
      <ProxyLogStream
        authRevision={authRevision}
        refreshSignal={refreshSignal}
        onSnapshot={handleSnapshot}
      />
    </section>
  );
}
