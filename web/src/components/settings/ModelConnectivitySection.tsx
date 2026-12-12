import { CheckCircle2, Loader2, PlugZap, XCircle } from 'lucide-react';
import type { ProbeResult } from '../../api/types';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export interface ModelConnectivitySectionProps {
  baseUrl: string;
  model: string;
  apiKey: string;
  hasSavedKey: boolean;
  apiKeyMasked: string;
  disableThinking: boolean;
  reasoningEffort: string;
  tokenEncoding: string;
  validationMode: string;
  supportedEncodings: string[];
  supportedValidationModes: string[];
  testing: boolean;
  busy: boolean;
  probeResult: ProbeResult | null;
  probeError: string;
  onFieldChange: (patch: {
    baseUrl?: string;
    model?: string;
    apiKey?: string;
    disableThinking?: boolean;
    reasoningEffort?: string;
    tokenEncoding?: string;
    validationMode?: string;
  }) => void;
  onTestConnection: () => void;
}

export default function ModelConnectivitySection({
  baseUrl,
  model,
  apiKey,
  hasSavedKey,
  apiKeyMasked,
  disableThinking,
  reasoningEffort,
  tokenEncoding,
  validationMode,
  supportedEncodings,
  supportedValidationModes,
  testing,
  busy,
  probeResult,
  probeError,
  onFieldChange,
  onTestConnection,
}: ModelConnectivitySectionProps) {
  const keyPlaceholder = hasSavedKey
    ? `已保存 (${apiKeyMasked || '***'})，留空保持不变`
    : '请输入 API Key（sk-... 或 env:VAR_NAME）';

  const encodingOptions = supportedEncodings.length > 0 ? supportedEncodings : ['estimate', 'cl100k_base', 'o200k_base'];
  const validationOptions = supportedValidationModes.length > 0 ? supportedValidationModes : ['compare', 'blind'];

  const hasCompilerCreds = Boolean(baseUrl.trim() && model.trim() && (apiKey.trim() || hasSavedKey));
  const compilerStatus = !hasCompilerCreds
    ? { label: 'Missing', tone: 'warn' as const }
    : probeResult?.ok
      ? { label: 'Configured', tone: 'ok' as const }
      : { label: 'Untested', tone: 'info' as const };

  return (
    <section
      className="babel-hairline-panel border-l-2 border-l-[var(--accent-primary)] space-y-4 p-4"
      aria-label="编译模型与连通性配置"
    >
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-medium text-[var(--accent-primary)]">
              ROLE 2 · COMPILER / AUDIT MODEL
            </span>
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">编译模型与连通性</h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            可选廉价 OpenAI Chat Completions 助手，需单独配置 API Key，仅用于语义压缩与校验；留空仍支持 &lt;1ms 本地无损压实。
          </p>
        </div>
        <StatusTag tone={compilerStatus.tone} label={compilerStatus.label} />
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <label className="block space-y-1 sm:col-span-2">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译接口 URL (base_url)</span>
          <input
            type="text"
            aria-label="编译接口 URL"
            disabled={busy}
            value={baseUrl}
            onChange={(e) => onFieldChange({ baseUrl: e.target.value })}
            placeholder="https://api.deepseek.com/chat/completions"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译模型名称 (model)</span>
          <input
            type="text"
            aria-label="编译模型名称"
            disabled={busy}
            value={model}
            onChange={(e) => onFieldChange({ model: e.target.value })}
            placeholder="deepseek-chat / gpt-4o-mini"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">API Key（仅写入，不回显明文）</span>
          <input
            type="password"
            aria-label="API Key"
            autoComplete="off"
            disabled={busy}
            value={apiKey}
            onChange={(e) => onFieldChange({ apiKey: e.target.value })}
            placeholder={keyPlaceholder}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">推理深度上限 (reasoning_effort)</span>
          <select
            aria-label="推理深度上限"
            disabled={busy}
            value={reasoningEffort}
            onChange={(e) => onFieldChange({ reasoningEffort: e.target.value })}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
          >
            <option value="">默认不注入（保持上游默认）</option>
            <option value="none">none · 关闭推理</option>
            <option value="minimal">minimal · 极低</option>
            <option value="low">low · 低耗时</option>
          </select>
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">目标 Token 编码 (token_encoding)</span>
          <select
            aria-label="目标 Token 编码"
            disabled={busy}
            value={tokenEncoding}
            onChange={(e) => onFieldChange({ tokenEncoding: e.target.value })}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
          >
            {encodingOptions.map((enc) => (
              <option key={enc} value={enc}>
                {enc}
              </option>
            ))}
          </select>
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">严格校验模式 (validation_mode)</span>
          <select
            aria-label="严格校验模式"
            disabled={busy}
            value={validationMode}
            onChange={(e) => onFieldChange({ validationMode: e.target.value })}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
          >
            {validationOptions.map((mode) => (
              <option key={mode} value={mode}>
                {mode === 'blind' ? 'blind · 独立盲读后对照' : mode === 'compare' ? 'compare · 原文对照' : mode}
              </option>
            ))}
          </select>
        </label>

        <div className="flex items-end pb-1">
          <label className="inline-flex items-center gap-2 text-xs text-[var(--text-secondary)]">
            <input
              type="checkbox"
              disabled={busy}
              checked={disableThinking}
              onChange={(e) => onFieldChange({ disableThinking: e.target.checked })}
              className="h-3.5 w-3.5 accent-[var(--accent-primary)]"
            />
            <span>关闭思考模式 (disable_thinking)</span>
          </label>
        </div>
      </div>

      <div className="space-y-2 border-t border-[var(--border-subtle)] pt-3">
        <div className="flex flex-wrap items-center gap-3">
          <Button size="sm" variant="secondary" disabled={busy || testing} onClick={onTestConnection}>
            {testing ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
            ) : (
              <PlugZap className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            <span>{testing ? '测试中…' : '测试连通性'}</span>
          </Button>
          <span className="text-xs text-[var(--text-muted)]">
            按当前表单配置发送真实探测请求（无需先保存）。
          </span>
        </div>

        {(probeResult || probeError || testing) && (
          <div
            role="status"
            aria-live="polite"
            className={[
              'rounded-[4px] border-l-2 px-3 py-2 text-xs',
              probeError || (probeResult && !probeResult.ok)
                ? 'border-l-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
                : probeResult?.ok
                  ? 'border-l-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                  : 'border-l-[var(--border-strong)] bg-[var(--bg-inset)] text-[var(--text-secondary)]',
            ].join(' ')}
          >
            {testing ? (
              <span>正在探测编译模型连通性…</span>
            ) : probeError ? (
              <div className="flex items-start gap-2">
                <XCircle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                <span>连接失败：{probeError}</span>
              </div>
            ) : probeResult ? (
              <div className="space-y-1">
                <div className="flex flex-wrap items-center gap-2 font-medium">
                  {probeResult.ok ? (
                    <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
                  ) : (
                    <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
                  )}
                  <span>
                    {probeResult.ok ? '连接正常' : '连接失败'}：{probeResult.detail}
                  </span>
                </div>
                <div className="flex flex-wrap gap-3 font-mono text-xs opacity-90 tabular-nums">
                  {probeResult.status_code !== undefined && <span>HTTP {probeResult.status_code}</span>}
                  <span>{probeResult.latency_ms} ms</span>
                  {probeResult.model && <span>model={probeResult.model}</span>}
                  {probeResult.provider_model && <span>provider={probeResult.provider_model}</span>}
                  {probeResult.target_url && <span>{probeResult.target_url}</span>}
                </div>
                {probeResult.hint && <div className="text-xs opacity-95">建议：{probeResult.hint}</div>}
              </div>
            ) : null}
          </div>
        )}
      </div>
    </section>
  );
}
