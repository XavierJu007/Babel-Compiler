import { useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Cpu,
  Eye,
  EyeOff,
  Globe,
  MinusCircle,
  Play,
  XCircle,
} from 'lucide-react';
import { apiClient } from '../../../api/client';
import type {
  ProbeResult,
  ProbeStage,
  ProbeStatus,
  ProxyProtocolId,
  TestProxyResponse,
  TestUpstreamResponse,
} from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag, { type StatusTone } from '../../../components/ui/StatusTag';
import { useToast } from '../../../components/ui/ToastProvider';
import { useRuntime } from '../../../runtime/RuntimeContext';
import { formatExactTokens } from '../../../shared/formatting/tokens';

export interface ProxyDiagnosticsPanelProps {
  defaultProtocol?: ProxyProtocolId;
  onCompleted?: () => void;
}

type DiagnosticOutcome =
  | { kind: 'upstream'; status: ProbeStatus; data?: TestUpstreamResponse; error?: string }
  | { kind: 'compiler'; status: ProbeStatus; data?: ProbeResult; error?: string }
  | { kind: 'proxy'; status: ProbeStatus; data?: TestProxyResponse; error?: string };

function resolveProxyProbeStatus(res: TestProxyResponse): ProbeStatus {
  if (
    res.status === 'passed' ||
    res.status === 'partial' ||
    res.status === 'failed' ||
    res.status === 'not_tested'
  ) {
    return res.status;
  }
  if (!res.ok) return 'failed';
  return res.upstream_forwarded ? 'passed' : 'partial';
}

function probeStatusPresentation(status: ProbeStatus): {
  tone: StatusTone;
  badgeLabel: string;
  boxClass: string;
} {
  switch (status) {
    case 'passed':
      return {
        tone: 'ok',
        badgeLabel: '完整验证通过',
        boxClass: 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
      };
    case 'partial':
      return {
        tone: 'warn',
        badgeLabel: '部分验证通过 · 尚未完成上游端到端验证',
        boxClass: 'border-[var(--status-warn)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]',
      };
    case 'not_tested':
      return {
        tone: 'neutral',
        badgeLabel: '尚未验证',
        boxClass: 'border-[var(--border-strong)] bg-[var(--bg-surface)] text-[var(--text-secondary)]',
      };
    default:
      return {
        tone: 'error',
        badgeLabel: '验证失败',
        boxClass: 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]',
      };
  }
}

function probeStagePresentation(status: string): {
  tone: StatusTone;
  label: string;
} {
  switch (status) {
    case 'passed':
    case 'ok':
      return { tone: 'ok', label: '已通过' };
    case 'partial':
      return { tone: 'warn', label: '部分通过' };
    case 'failed':
      return { tone: 'error', label: '失败' };
    case 'not_tested':
      return { tone: 'neutral', label: '未执行' };
    case 'skipped':
      return { tone: 'neutral', label: '已跳过' };
    default:
      return { tone: 'neutral', label: status || '未知' };
  }
}

const DEFAULT_STAGE_LABELS: Record<string, string> = {
  upstream_config: '上游配置格式',
  local_compression: '本地压缩策略',
  local_validation: '本地验证',
  compiler_call: '编译模型调用',
  live_upstream_request: '实际上游请求',
};

function resolveProbeStages(res: TestProxyResponse): ProbeStage[] {
  if (Array.isArray(res.probe_stages) && res.probe_stages.length > 0) {
    return res.probe_stages;
  }
  if (Array.isArray(res.stages) && res.stages.length > 0) {
    return res.stages.map((st) => ({
      name: st.name,
      label: st.label || DEFAULT_STAGE_LABELS[st.name] || st.name,
      status: st.status === 'ok' ? 'passed' : st.status,
      duration_ms: st.duration_ms,
      detail: st.detail,
    }));
  }
  return [
    {
      name: 'upstream_config',
      label: '上游配置格式',
      status: res.upstream_configured ? 'passed' : 'failed',
      duration_ms: 0,
      detail: res.upstream_configured ? res.target_url : '未配置目标上游地址',
    },
    {
      name: 'local_compression',
      label: '本地压缩策略',
      status: res.ok || res.status === 'partial' ? 'passed' : 'failed',
      duration_ms: 0,
      detail: res.reason_label || res.decision,
    },
    {
      name: 'live_upstream_request',
      label: '实际上游请求',
      status: res.upstream_forwarded
        ? res.upstream_status && res.upstream_status >= 400
          ? 'failed'
          : 'passed'
        : 'not_tested',
      duration_ms: 0,
      detail: res.upstream_forwarded
        ? `HTTP ${res.upstream_status ?? 200}`
        : '未提供一次性上游 Key，未实际请求上游',
    },
  ];
}

export default function ProxyDiagnosticsPanel({
  defaultProtocol = 'anthropic',
  onCompleted,
}: ProxyDiagnosticsPanelProps) {
  const { pushToast } = useToast();
  const { health, isOffline, policy, refreshHealth } = useRuntime();

  const [protocol, setProtocol] = useState<ProxyProtocolId>(defaultProtocol);
  const [upstreamApiKey, setUpstreamApiKey] = useState('');
  const [showKey, setShowKey] = useState(false);
  const [busy, setBusy] = useState<'upstream' | 'compiler' | 'proxy' | null>(null);
  const [result, setResult] = useState<DiagnosticOutcome | null>(null);

  const handleTestUpstream = async () => {
    setBusy('upstream');
    setResult(null);
    try {
      const res = await apiClient.testUpstream({
        protocol,
        api_key: upstreamApiKey.trim() || undefined,
        profile_name: health?.profile?.name || undefined,
      });
      const status: ProbeStatus = !res.ok ? 'failed' : res.auth_checked ? 'passed' : 'partial';
      setResult({ kind: 'upstream', status, data: res });
      pushToast({
        title:
          status === 'passed'
            ? `上游连接验证通过 (${protocol})`
            : status === 'partial'
              ? `上游连通可达，未校验认证 Key (${protocol})`
              : `上游连接异常 (${protocol})`,
        description: res.detail,
        tone: status === 'passed' ? 'ok' : status === 'partial' ? 'warn' : 'error',
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '测试上游连接失败';
      setResult({ kind: 'upstream', status: 'failed', error: msg });
      pushToast({ title: '测试上游连接失败', description: msg, tone: 'error' });
    } finally {
      setBusy(null);
    }
  };

  const handleTestCompiler = async () => {
    setBusy('compiler');
    setResult(null);
    try {
      const res = await apiClient.testCompiler({
        profile_name: health?.profile?.name || undefined,
      });
      setResult({ kind: 'compiler', status: res.ok ? 'passed' : 'failed', data: res });
      pushToast({
        title: res.ok ? '编译器连接正常' : '编译器连接失败',
        description: `${res.detail} · ${res.latency_ms} ms`,
        tone: res.ok ? 'ok' : 'error',
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '测试编译器失败';
      setResult({ kind: 'compiler', status: 'failed', error: msg });
      pushToast({ title: '测试编译器失败', description: msg, tone: 'error' });
    } finally {
      setBusy(null);
    }
  };

  const handleTestProxy = async () => {
    setBusy('proxy');
    setResult(null);
    try {
      const res = await apiClient.testProxy({
        protocol,
        upstream_api_key: upstreamApiKey.trim() || undefined,
        profile_name: health?.profile?.name || undefined,
        dry_run: policy === 'dry_run',
      });
      const status = resolveProxyProbeStatus(res);
      setResult({ kind: 'proxy', status, data: res });
      pushToast({
        title:
          status === 'passed'
            ? '完整代理链路验证通过'
            : status === 'partial'
              ? '部分验证通过 · 尚未完成上游端到端验证'
              : status === 'not_tested'
                ? '代理链路尚未验证'
                : '代理链路测试未通过',
        description: res.detail,
        tone: status === 'passed' ? 'ok' : status === 'partial' ? 'warn' : status === 'not_tested' ? 'info' : 'error',
      });
      void refreshHealth();
      onCompleted?.();
    } catch (err) {
      const msg = err instanceof Error ? err.message : '测试完整代理链路失败';
      setResult({ kind: 'proxy', status: 'failed', error: msg });
      pushToast({ title: '测试完整代理链路失败', description: msg, tone: 'error' });
    } finally {
      setBusy(null);
    }
  };

  const outcomeStyle = result ? probeStatusPresentation(result.status) : null;
  const proxyStages = result?.kind === 'proxy' && result.data ? resolveProbeStages(result.data) : [];

  return (
    <section
      aria-label="解耦三路连通性测试"
      data-testid="decoupled-test-panel"
      className="space-y-3 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-0.5">
          <div className="text-xs font-semibold text-[var(--text-primary)]">
            独立连通性验证（上游 / 编译器 / 完整代理链路）
          </div>
          <div className="text-xs text-[var(--text-muted)]">
            上游模型与编译模型彻底分离：未填写上游 Key 时仅验证本地策略与配置（返回部分通过），填写一次性 Key 方可执行端到端上游验证。
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="测试目标协议"
            value={protocol}
            disabled={busy !== null}
            onChange={(e) => setProtocol(e.target.value as ProxyProtocolId)}
            className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)]"
          >
            <option value="anthropic">Anthropic</option>
            <option value="openai">OpenAI</option>
            <option value="gemini">Gemini</option>
          </select>

          <div className="inline-flex items-center">
            <input
              type={showKey ? 'text' : 'password'}
              value={upstreamApiKey}
              onChange={(e) => setUpstreamApiKey(e.target.value)}
              placeholder="可选：一次性上游 API Key"
              aria-label="一次性上游测试 API Key（仅内存）"
              autoComplete="off"
              spellCheck={false}
              className="h-7 w-44 rounded-l-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
            />
            <button
              type="button"
              onClick={() => setShowKey((v) => !v)}
              aria-label={showKey ? '隐藏上游测试 Key' : '显示上游测试 Key'}
              className="inline-flex h-7 w-7 items-center justify-center rounded-r-[4px] border border-l-0 border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
            >
              {showKey ? <EyeOff className="h-3.5 w-3.5" aria-hidden="true" /> : <Eye className="h-3.5 w-3.5" aria-hidden="true" />}
            </button>
          </div>
        </div>
      </div>

      {/* 3 Decoupled Test Actions (P1-03) */}
      <div className="flex flex-wrap items-center gap-2">
        <Button
          size="sm"
          variant="secondary"
          disabled={isOffline || busy !== null}
          loading={busy === 'upstream'}
          onClick={() => void handleTestUpstream()}
        >
          <Globe className="h-3.5 w-3.5" aria-hidden="true" />
          <span>测试上游连接</span>
        </Button>

        <Button
          size="sm"
          variant="secondary"
          disabled={isOffline || busy !== null}
          loading={busy === 'compiler'}
          onClick={() => void handleTestCompiler()}
        >
          <Cpu className="h-3.5 w-3.5" aria-hidden="true" />
          <span>测试编译器</span>
        </Button>

        <Button
          size="sm"
          variant="primary"
          disabled={isOffline || busy !== null}
          loading={busy === 'proxy'}
          onClick={() => void handleTestProxy()}
        >
          <Play className="h-3 w-3" aria-hidden="true" />
          <span>测试完整代理链路</span>
        </Button>
      </div>

      {/* Graded Structured Test Result (R2-P1-06) */}
      {result && outcomeStyle && (
        <div
          role="status"
          aria-live="polite"
          data-testid="decoupled-test-result"
          data-probe-status={result.status}
          className={`space-y-2 rounded-[4px] border px-3 py-2.5 text-xs ${outcomeStyle.boxClass}`}
        >
          <div className="flex flex-wrap items-center justify-between gap-2 font-medium">
            <span className="inline-flex flex-wrap items-center gap-1.5">
              {result.status === 'passed' ? (
                <CheckCircle2 className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              ) : result.status === 'partial' ? (
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              ) : result.status === 'not_tested' ? (
                <MinusCircle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              ) : (
                <XCircle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              )}
              <span>
                {result.kind === 'upstream'
                  ? '上游连接测试'
                  : result.kind === 'compiler'
                    ? '编译器测试'
                    : '完整代理链路测试'}
                ：{result.error || result.data?.detail || outcomeStyle.badgeLabel}
              </span>
            </span>
            <div className="flex items-center gap-2">
              <StatusTag tone={outcomeStyle.tone} label={outcomeStyle.badgeLabel} />
              {result.data && 'latency_ms' in result.data && (
                <span className="font-mono tabular-nums">{result.data.latency_ms} ms</span>
              )}
            </div>
          </div>

          {result.kind === 'upstream' && result.data && (
            <div className="flex flex-wrap items-center gap-2 font-mono text-xs opacity-90">
              <span>协议 {result.data.protocol}</span>
              {result.data.target_url && <span>目标 {result.data.target_url}</span>}
              {result.data.status_code !== undefined && <span>HTTP {result.data.status_code}</span>}
              <span>{result.data.auth_checked ? '已校验证书/Key' : '未提供 Key（仅检连通性）'}</span>
              {result.data.hint && <span className="w-full text-[var(--text-primary)]">建议：{result.data.hint}</span>}
            </div>
          )}

          {result.kind === 'compiler' && result.data && (
            <div className="flex flex-wrap items-center gap-2 font-mono text-xs opacity-90">
              {result.data.model && <span>模型 {result.data.model}</span>}
              {result.data.target_url && <span>端点 {result.data.target_url}</span>}
              {result.data.status_code !== undefined && <span>HTTP {result.data.status_code}</span>}
              {result.data.hint && <span className="w-full text-[var(--text-primary)]">建议：{result.data.hint}</span>}
            </div>
          )}

          {result.kind === 'proxy' && result.data && (
            <div className="space-y-2 font-mono text-xs opacity-95 tabular-nums">
              <div className="flex flex-wrap items-center gap-2">
                <StatusTag tone={outcomeStyle.tone} label={result.data.reason_label || result.data.decision} />
                <span>
                  {formatExactTokens(result.data.original_tokens)} → {formatExactTokens(result.data.compiled_tokens)} tok
                  （省 {formatExactTokens(result.data.saved_tokens)} · {result.data.savings_pct.toFixed(1)}%）
                </span>
                {result.data.upstream_forwarded && result.data.upstream_status && (
                  <span>上游 HTTP {result.data.upstream_status}</span>
                )}
              </div>

              {/* Per-stage Verification Matrix (R2-P1-06) */}
              {proxyStages.length > 0 && (
                <div
                  data-testid="proxy-probe-stages"
                  className="grid grid-cols-1 gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 text-[var(--text-primary)] sm:grid-cols-2"
                >
                  {proxyStages.map((st, idx) => {
                    const meta = probeStagePresentation(st.status);
                    const durationText =
                      st.status === 'not_tested' || st.status === 'skipped' || !(st.duration_ms > 0)
                        ? '—'
                        : `${st.duration_ms < 10 ? st.duration_ms.toFixed(1) : Math.round(st.duration_ms)} ms`;
                    return (
                      <div
                        key={`${st.name}-${idx}`}
                        className="flex items-center justify-between gap-2 rounded-[3px] bg-[var(--bg-inset)] px-2 py-1"
                      >
                        <div className="min-w-0">
                          <div className="truncate font-sans font-medium text-[var(--text-primary)]">
                            {st.label || DEFAULT_STAGE_LABELS[st.name] || st.name}
                          </div>
                          {st.detail && (
                            <div className="truncate text-[11px] text-[var(--text-muted)]" title={st.detail}>
                              {st.detail}
                            </div>
                          )}
                        </div>
                        <div className="flex shrink-0 items-center gap-1.5">
                          <span className="text-[11px] text-[var(--text-muted)]">{durationText}</span>
                          <StatusTag tone={meta.tone} label={meta.label} />
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}

              {result.data.hint && <div className="font-sans text-[var(--text-primary)]">建议：{result.data.hint}</div>}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
