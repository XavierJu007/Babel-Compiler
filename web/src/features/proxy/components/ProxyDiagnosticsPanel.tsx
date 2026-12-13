import { useState } from 'react';
import {
  CheckCircle2,
  Cpu,
  Eye,
  EyeOff,
  Globe,
  Play,
  XCircle,
} from 'lucide-react';
import { apiClient } from '../../../api/client';
import type {
  ProbeResult,
  ProxyProtocolId,
  TestProxyResponse,
  TestUpstreamResponse,
} from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import { useToast } from '../../../components/ui/ToastProvider';
import { useRuntime } from '../../../runtime/RuntimeContext';
import { formatExactTokens } from '../../../shared/formatting/tokens';

export interface ProxyDiagnosticsPanelProps {
  defaultProtocol?: ProxyProtocolId;
  onCompleted?: () => void;
}

type DiagnosticOutcome =
  | { kind: 'upstream'; ok: boolean; data?: TestUpstreamResponse; error?: string }
  | { kind: 'compiler'; ok: boolean; data?: ProbeResult; error?: string }
  | { kind: 'proxy'; ok: boolean; data?: TestProxyResponse; error?: string };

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
      setResult({ kind: 'upstream', ok: res.ok, data: res });
      pushToast({
        title: res.ok ? `上游连接正常 (${protocol})` : `上游连接异常 (${protocol})`,
        description: res.detail,
        tone: res.ok ? 'ok' : 'error',
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '测试上游连接失败';
      setResult({ kind: 'upstream', ok: false, error: msg });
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
      setResult({ kind: 'compiler', ok: res.ok, data: res });
      pushToast({
        title: res.ok ? '编译器连接正常' : '编译器连接失败',
        description: `${res.detail} · ${res.latency_ms} ms`,
        tone: res.ok ? 'ok' : 'error',
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '测试编译器失败';
      setResult({ kind: 'compiler', ok: false, error: msg });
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
      setResult({ kind: 'proxy', ok: res.ok, data: res });
      pushToast({
        title: res.ok ? '完整代理链路验证通过' : '代理链路测试未通过',
        description: res.detail,
        tone: res.ok ? 'ok' : 'warn',
      });
      void refreshHealth();
      onCompleted?.();
    } catch (err) {
      const msg = err instanceof Error ? err.message : '测试完整代理链路失败';
      setResult({ kind: 'proxy', ok: false, error: msg });
      pushToast({ title: '测试完整代理链路失败', description: msg, tone: 'error' });
    } finally {
      setBusy(null);
    }
  };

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
            上游模型与编译模型彻底分离：可按协议分别验证，一次性上游 Key 仅保留在当前页面内存。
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

      {/* Structured Test Result */}
      {result && (
        <div
          role="status"
          aria-live="polite"
          data-testid="decoupled-test-result"
          className={[
            'space-y-1.5 rounded-[4px] border px-3 py-2 text-xs',
            result.ok
              ? 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
              : 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]',
          ].join(' ')}
        >
          <div className="flex flex-wrap items-center justify-between gap-2 font-medium">
            <span className="inline-flex items-center gap-1.5">
              {result.ok ? (
                <CheckCircle2 className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              ) : (
                <XCircle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              )}
              <span>
                {result.kind === 'upstream'
                  ? '上游连接测试'
                  : result.kind === 'compiler'
                    ? '编译器测试'
                    : '完整代理链路测试'}
                ：{result.error || result.data?.detail || (result.ok ? '正常' : '失败')}
              </span>
            </span>
            {result.data && 'latency_ms' in result.data && (
              <span className="font-mono tabular-nums">{result.data.latency_ms} ms</span>
            )}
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
            <div className="space-y-1 font-mono text-xs opacity-95 tabular-nums">
              <div className="flex flex-wrap items-center gap-2">
                <StatusTag tone={result.ok ? 'ok' : 'warn'} label={result.data.reason_label || result.data.decision} />
                <span>
                  {formatExactTokens(result.data.original_tokens)} → {formatExactTokens(result.data.compiled_tokens)} tok
                  （省 {formatExactTokens(result.data.saved_tokens)} · {result.data.savings_pct.toFixed(1)}%）
                </span>
                {result.data.upstream_forwarded && result.data.upstream_status && (
                  <span>上游 HTTP {result.data.upstream_status}</span>
                )}
              </div>
              {result.data.hint && <div className="text-[var(--text-primary)]">建议：{result.data.hint}</div>}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
