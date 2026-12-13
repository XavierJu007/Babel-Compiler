import { AlertTriangle } from 'lucide-react';
import type { SafeProfile } from '../../api/types';

export interface LinkedProfilesSectionProps {
  currentProfileName: string;
  profiles: Record<string, SafeProfile>;
  fallbackProfile: string;
  auditProfile: string;
  readerProfile: string;
  validationMode: string;
  selfLoopWarning: boolean;
  busy: boolean;
  embedded?: boolean;
  onChange: (patch: { fallbackProfile?: string; auditProfile?: string; readerProfile?: string }) => void;
}

interface LinkedFieldDiagnostic {
  missing: boolean;
  noKey: boolean;
  message: string | null;
}

function diagnoseLinkedProfile(
  roleLabel: string,
  targetName: string,
  profiles: Record<string, SafeProfile>,
): LinkedFieldDiagnostic {
  const clean = targetName.trim();
  if (!clean) return { missing: false, noKey: false, message: null };
  const target = profiles[clean];
  if (!target) {
    return {
      missing: true,
      noKey: false,
      message: `${roleLabel} [${clean}] 当前不可用（方案不存在或已被删除）。`,
    };
  }
  if (!target.has_api_key) {
    return {
      missing: false,
      noKey: true,
      message: `${roleLabel} [${clean}] 尚未配置 API Key，运行时将无法调用。`,
    };
  }
  return { missing: false, noKey: false, message: null };
}

export default function LinkedProfilesSection({
  currentProfileName,
  profiles,
  fallbackProfile,
  auditProfile,
  readerProfile,
  validationMode,
  selfLoopWarning,
  busy,
  embedded = false,
  onChange,
}: LinkedProfilesSectionProps) {
  const allNames = Object.keys(profiles);
  const fallbackCandidates = allNames.filter((name) => name !== currentProfileName.trim());

  const fallbackDiag = diagnoseLinkedProfile('备用分流方案', fallbackProfile, profiles);
  const auditDiag = diagnoseLinkedProfile('独立审计方案', auditProfile, profiles);
  const readerDiag = diagnoseLinkedProfile('盲读阅读器方案', readerProfile, profiles);

  return (
    <section
      className={
        embedded
          ? 'space-y-4 border-t border-[var(--border-subtle)] pt-4'
          : 'babel-hairline-panel space-y-4 p-4'
      }
      aria-label="关联方案设置"
    >
      <div className="border-b border-[var(--border-hairline)] pb-2.5">
        <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">
          关联方案（备用分流 / 独立审计 / 盲读阅读器）
        </h2>
        <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
          备用方案禁止指向当前方案自身；所选关联方案需保持有效且已配置 API Key。
        </p>
      </div>

      {selfLoopWarning && (
        <div
          role="alert"
          className="flex items-start gap-2 border-t border-b border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-3 py-2 text-xs text-[var(--status-warn)]"
        >
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>检测到已保存配置存在自循环 fallback_profile，已自动清除以防止死循环故障转移。</span>
        </div>
      )}

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        {/* Fallback profile (self excluded) */}
        <div className="space-y-1.5">
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--text-muted)]">
              备用溢出方案 (fallback_profile)
            </span>
            <select
              aria-label="备用溢出方案"
              disabled={busy}
              value={fallbackProfile}
              onChange={(e) => onChange({ fallbackProfile: e.target.value })}
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
            >
              <option value="">不启用备用分流</option>
              {fallbackDiag.missing && (
                <option value={fallbackProfile}>{fallbackProfile}（当前不可用）</option>
              )}
              {fallbackCandidates.map((name) => {
                const prof = profiles[name];
                return (
                  <option key={name} value={name}>
                    {name} · {prof.model || '未设模型'}
                    {prof.has_api_key ? '' : '（缺 Key）'}
                  </option>
                );
              })}
            </select>
          </label>
          {fallbackDiag.message && (
            <p role="alert" className="m-0 flex items-start gap-1 text-xs text-[var(--status-warn)]">
              <AlertTriangle className="mt-0.5 h-3 w-3 shrink-0" aria-hidden="true" />
              <span>{fallbackDiag.message}</span>
            </p>
          )}
        </div>

        {/* Audit profile */}
        <div className="space-y-1.5">
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--text-muted)]">
              独立审计方案 (audit_profile)
            </span>
            <select
              aria-label="独立审计方案"
              disabled={busy}
              value={auditProfile}
              onChange={(e) => onChange({ auditProfile: e.target.value })}
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
            >
              <option value="">与编译方案相同</option>
              {auditDiag.missing && <option value={auditProfile}>{auditProfile}（当前不可用）</option>}
              {allNames.map((name) => {
                const prof = profiles[name];
                return (
                  <option key={name} value={name}>
                    {name} · {prof.model || '未设模型'}
                    {prof.has_api_key ? '' : '（缺 Key）'}
                  </option>
                );
              })}
            </select>
          </label>
          {auditDiag.message && (
            <p role="alert" className="m-0 flex items-start gap-1 text-xs text-[var(--status-warn)]">
              <AlertTriangle className="mt-0.5 h-3 w-3 shrink-0" aria-hidden="true" />
              <span>{auditDiag.message}</span>
            </p>
          )}
        </div>

        {/* Reader profile */}
        <div className="space-y-1.5">
          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--text-muted)]">
              盲读阅读器 (reader_profile)
            </span>
            <select
              aria-label="盲读阅读器方案"
              disabled={busy}
              value={readerProfile}
              onChange={(e) => onChange({ readerProfile: e.target.value })}
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
            >
              <option value="">与编译方案相同</option>
              {readerDiag.missing && <option value={readerProfile}>{readerProfile}（当前不可用）</option>}
              {allNames.map((name) => {
                const prof = profiles[name];
                return (
                  <option key={name} value={name}>
                    {name} · {prof.model || '未设模型'}
                    {prof.has_api_key ? '' : '（缺 Key）'}
                  </option>
                );
              })}
            </select>
          </label>
          {readerDiag.message ? (
            <p role="alert" className="m-0 flex items-start gap-1 text-xs text-[var(--status-warn)]">
              <AlertTriangle className="mt-0.5 h-3 w-3 shrink-0" aria-hidden="true" />
              <span>{readerDiag.message}</span>
            </p>
          ) : (
            validationMode !== 'blind' && (
              <p className="m-0 text-xs text-[var(--text-faint)]">仅在 blind 校验模式下启用。</p>
            )
          )}
        </div>
      </div>
    </section>
  );
}
