import { CheckCircle2, Loader2, PlugZap, Sparkles, XCircle } from 'lucide-react';
import type { ProbeResult } from '../../../api/types';
import { PROVIDER_PRESETS, type ProviderPreset } from '../../../components/settings/ProfilePresetsSection';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import type { ProfileDraft } from '../useSettingsDraft';

export interface CompilerSettingsProps {
  draft: ProfileDraft;
  isOffline: boolean;
  isSubmitting: boolean;
  testingCompiler: boolean;
  compilerProbe: ProbeResult | null;
  compilerProbeErr: string;
  onUpdateDraft: (patch: Partial<ProfileDraft>) => void;
  onApplyProviderPreset: (preset: ProviderPreset) => void;
  onTestCompiler: () => void;
}

export default function CompilerSettings({
  draft,
  isOffline,
  isSubmitting,
  testingCompiler,
  compilerProbe,
  compilerProbeErr,
  onUpdateDraft,
  onApplyProviderPreset,
  onTestCompiler,
}: CompilerSettingsProps) {
  const hasCompilerCreds = Boolean(
    draft.baseUrl.trim() && draft.model.trim() && (draft.apiKey.trim() || draft.hasSavedKey),
  );
  const compilerStatus = !hasCompilerCreds
    ? { label: '未配置（仅本地压缩）', tone: 'neutral' as const }
    : compilerProbe?.ok
      ? { label: '已验证可用', tone: 'ok' as const }
      : compilerProbeErr || (compilerProbe && !compilerProbe.ok)
        ? { label: '验证失败', tone: 'error' as const }
        : { label: '尚未验证', tone: 'neutral' as const };

  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="编译模型">
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-medium text-[var(--accent-primary)]">
              02 · COMPILER PROFILE
            </span>
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">编译模型</h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            可选的廉价 OpenAI 兼容模型（如 DeepSeek、gpt-4o-mini、Ollama），仅用于后台语义编译与校验；留空仍支持本地无损压缩。
          </p>
        </div>
        <StatusTag tone={compilerStatus.tone} label={compilerStatus.label} />
      </div>

      {/* Provider quick presets */}
      <div className="flex flex-wrap items-center gap-2">
        <span className="inline-flex items-center gap-1 text-xs text-[var(--text-muted)]">
          <Sparkles className="h-3 w-3 text-[var(--accent-cyan)]" aria-hidden="true" />
          <span>常用服务商快速填充：</span>
        </span>
        {PROVIDER_PRESETS.map((preset) => (
          <Button
            key={preset.id}
            size="sm"
            variant="secondary"
            disabled={isSubmitting}
            onClick={() => onApplyProviderPreset(preset)}
          >
            {preset.label}
          </Button>
        ))}
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <label className="block space-y-1 sm:col-span-3">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译接口 URL (base_url)</span>
          <input
            type="text"
            aria-label="编译接口 URL"
            disabled={isSubmitting}
            value={draft.baseUrl}
            onChange={(e) => onUpdateDraft({ baseUrl: e.target.value })}
            placeholder="https://api.deepseek.com/chat/completions"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译模型名称 (model)</span>
          <input
            type="text"
            aria-label="编译模型名称"
            disabled={isSubmitting}
            value={draft.model}
            onChange={(e) => onUpdateDraft({ model: e.target.value })}
            placeholder="deepseek-chat / gpt-4o-mini"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1 sm:col-span-2">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译器 API Key（仅写入，不回显明文）</span>
          <input
            type="password"
            aria-label="API Key"
            autoComplete="off"
            disabled={isSubmitting}
            value={draft.apiKey}
            onChange={(e) => onUpdateDraft({ apiKey: e.target.value })}
            placeholder={
              draft.hasSavedKey
                ? `已保存 (${draft.apiKeyMasked || '***'})，留空保持不变`
                : '请输入 API Key（sk-... 或 env:VAR_NAME）'
            }
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>
      </div>

      <div className="space-y-2 border-t border-[var(--border-subtle)] pt-3">
        <div className="flex flex-wrap items-center gap-3">
          <Button
            size="sm"
            variant="secondary"
            disabled={isOffline || isSubmitting || testingCompiler}
            onClick={onTestCompiler}
          >
            {testingCompiler ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
            ) : (
              <PlugZap className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            <span>{testingCompiler ? '测试中…' : '测试编译器'}</span>
          </Button>
          <span className="text-xs text-[var(--text-muted)]">
            独立探测当前编译模型接口（不涉及上游通道，无需先保存）。
          </span>
        </div>

        {(compilerProbe || compilerProbeErr || testingCompiler) && (
          <div
            role="status"
            aria-live="polite"
            className={[
              'rounded-[4px] border px-3 py-2 text-xs',
              compilerProbeErr || (compilerProbe && !compilerProbe.ok)
                ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
                : compilerProbe?.ok
                  ? 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                  : 'border-[var(--border-strong)] bg-[var(--bg-inset)] text-[var(--text-secondary)]',
            ].join(' ')}
          >
            {testingCompiler ? (
              <span>正在探测编译模型连通性…</span>
            ) : compilerProbeErr ? (
              <div className="flex items-start gap-2">
                <XCircle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                <span>连接失败：{compilerProbeErr}</span>
              </div>
            ) : compilerProbe ? (
              <div className="space-y-1">
                <div className="flex flex-wrap items-center gap-2 font-medium">
                  {compilerProbe.ok ? (
                    <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
                  ) : (
                    <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
                  )}
                  <span>
                    {compilerProbe.ok ? '连接正常' : '连接失败'}：{compilerProbe.detail}
                  </span>
                </div>
                <div className="flex flex-wrap gap-3 font-mono text-xs opacity-90 tabular-nums">
                  {compilerProbe.status_code !== undefined && <span>HTTP {compilerProbe.status_code}</span>}
                  <span>{compilerProbe.latency_ms} ms</span>
                  {compilerProbe.model && <span>model={compilerProbe.model}</span>}
                  {compilerProbe.target_url && <span>{compilerProbe.target_url}</span>}
                </div>
                {compilerProbe.hint && <div>建议：{compilerProbe.hint}</div>}
              </div>
            ) : null}
          </div>
        )}
      </div>
    </section>
  );
}
