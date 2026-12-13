import type { SafeProfile } from '../../../api/types';
import LinkedProfilesSection from '../../../components/settings/LinkedProfilesSection';
import type { ProfileDraft } from '../useSettingsDraft';

export interface VerificationSettingsProps {
  draft: ProfileDraft;
  profiles: Record<string, SafeProfile>;
  validationOptions: string[];
  selfLoopWarning: boolean;
  isSubmitting: boolean;
  onUpdateDraft: (patch: Partial<ProfileDraft>) => void;
}

export default function VerificationSettings({
  draft,
  profiles,
  validationOptions,
  selfLoopWarning,
  isSubmitting,
  onUpdateDraft,
}: VerificationSettingsProps) {
  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="校验与回退">
      <div className="border-b border-[var(--border-hairline)] pb-2.5">
        <div className="flex items-center gap-2">
          <span className="font-mono text-xs font-medium text-[var(--accent-primary)]">04 · VERIFICATION</span>
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">校验与回退</h2>
        </div>
        <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
          配置语义等价门禁与溢出故障转移方案；任何校验不通过均安全回退为原文发送。
        </p>
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">严格校验模式 (validation_mode)</span>
          <select
            aria-label="严格校验模式"
            disabled={isSubmitting}
            value={draft.validationMode}
            onChange={(e) => onUpdateDraft({ validationMode: e.target.value })}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
          >
            {validationOptions.map((mode) => (
              <option key={mode} value={mode}>
                {mode === 'blind' ? 'blind · 独立盲读后对照' : mode === 'compare' ? 'compare · 原文对照' : mode}
              </option>
            ))}
          </select>
        </label>
      </div>

      <LinkedProfilesSection
        currentProfileName={draft.profileName}
        profiles={profiles}
        fallbackProfile={draft.fallbackProfile}
        auditProfile={draft.auditProfile}
        readerProfile={draft.readerProfile}
        validationMode={draft.validationMode}
        selfLoopWarning={selfLoopWarning}
        busy={isSubmitting}
        embedded
        onChange={(patch) => onUpdateDraft(patch)}
      />
    </section>
  );
}
