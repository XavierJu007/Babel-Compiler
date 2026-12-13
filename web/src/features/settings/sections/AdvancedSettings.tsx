import { ChevronDown, ChevronUp, Copy, Plus, Power, SlidersHorizontal, Trash2 } from 'lucide-react';
import type { SafeProfile } from '../../../api/types';
import Button from '../../../components/ui/Button';
import type { ProfileDraft } from '../useSettingsDraft';

export interface AdvancedSettingsProps {
  open: boolean;
  onToggleOpen: () => void;
  draft: ProfileDraft;
  profiles: Record<string, SafeProfile>;
  selectedProfile: string;
  canDeleteProfile: boolean;
  isOffline: boolean;
  isSubmitting: boolean;
  shuttingDown: boolean;
  onUpdateDraft: (patch: Partial<ProfileDraft>) => void;
  onSelectProfile: (name: string) => void;
  onCreateProfile: () => void;
  onDuplicateProfile: () => void;
  onDeleteProfile: () => void;
  onRequestShutdown: () => void;
}

export default function AdvancedSettings({
  open,
  onToggleOpen,
  draft,
  profiles,
  selectedProfile,
  canDeleteProfile,
  isOffline,
  isSubmitting,
  shuttingDown,
  onUpdateDraft,
  onSelectProfile,
  onCreateProfile,
  onDuplicateProfile,
  onDeleteProfile,
  onRequestShutdown,
}: AdvancedSettingsProps) {
  const profileNames = Object.keys(profiles);

  return (
    <section className="babel-hairline-panel overflow-hidden" aria-label="高级设置">
      <button
        type="button"
        aria-expanded={open}
        onClick={onToggleOpen}
        className="flex w-full items-center justify-between gap-2 bg-[var(--bg-surface-2)] px-4 py-3 text-left hover:bg-[var(--bg-surface-3)]"
      >
        <div className="flex items-center gap-2">
          <SlidersHorizontal className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
          <span className="font-mono text-xs font-medium text-[var(--text-muted)]">07 · ADVANCED</span>
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">高级设置</h2>
          <span className="hidden text-xs text-[var(--text-muted)] sm:inline">
            多方案管理、推理深度、通用回退基址与服务关闭
          </span>
        </div>
        {open ? (
          <ChevronUp className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
        ) : (
          <ChevronDown className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
        )}
      </button>

      {open && (
        <div className="space-y-4 border-t border-[var(--border-hairline)] p-4">
          {/* Multi-Profile Management */}
          <div className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-xs font-semibold text-[var(--text-primary)]">多配置方案管理</span>
              <div className="flex flex-wrap items-center gap-1.5">
                <Button size="sm" variant="secondary" disabled={isSubmitting} onClick={onCreateProfile}>
                  <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>新建方案</span>
                </Button>
                <Button size="sm" variant="secondary" disabled={isSubmitting} onClick={onDuplicateProfile}>
                  <Copy className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>复制方案</span>
                </Button>
                <Button
                  size="sm"
                  variant="danger"
                  disabled={isOffline || isSubmitting || !canDeleteProfile}
                  onClick={onDeleteProfile}
                >
                  <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>删除方案</span>
                </Button>
              </div>
            </div>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">选择并切换已有方案</span>
                <select
                  aria-label="选择已有方案"
                  disabled={isSubmitting}
                  value={profiles[selectedProfile] ? selectedProfile : ''}
                  onChange={(e) => onSelectProfile(e.target.value)}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                >
                  {!profiles[selectedProfile] && <option value="">（新建未保存草稿）</option>}
                  {profileNames.map((name) => {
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

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">方案名称（保存或新建）</span>
                <input
                  type="text"
                  aria-label="方案名称"
                  disabled={isSubmitting}
                  value={draft.profileName}
                  onChange={(e) => onUpdateDraft({ profileName: e.target.value })}
                  placeholder="例如 main / deepseek"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </label>
            </div>
          </div>

          {/* Advanced Compiler & Fallback Parameters */}
          <div className="grid grid-cols-1 gap-3 border-t border-[var(--border-subtle)] pt-3 sm:grid-cols-3">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">推理深度上限 (reasoning_effort)</span>
              <select
                aria-label="推理深度上限"
                disabled={isSubmitting}
                value={draft.reasoningEffort}
                onChange={(e) => onUpdateDraft({ reasoningEffort: e.target.value })}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
              >
                <option value="">默认不注入（保持上游默认）</option>
                <option value="none">none · 关闭推理</option>
                <option value="minimal">minimal · 极低</option>
                <option value="low">low · 低耗时</option>
              </select>
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">通用回退上游基址 (upstream_url)</span>
              <input
                type="text"
                aria-label="通用回退上游基址"
                disabled={isSubmitting}
                value={draft.upstreamUrl}
                onChange={(e) => onUpdateDraft({ upstreamUrl: e.target.value })}
                placeholder="可选；协议专属上游留空时回退"
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>

            <div className="flex items-end pb-1">
              <label className="inline-flex items-center gap-2 text-xs text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  disabled={isSubmitting}
                  checked={draft.disableThinking}
                  onChange={(e) => onUpdateDraft({ disableThinking: e.target.checked })}
                  className="h-3.5 w-3.5 accent-[var(--accent-primary)]"
                />
                <span>关闭思考模式 (disable_thinking)</span>
              </label>
            </div>
          </div>

          {/* Service Lifecycle Shutdown */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
            <div>
              <h3 className="m-0 text-sm font-semibold text-[var(--text-primary)]">本地服务生命周期</h3>
              <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                安全停止本机 Babel 代理与 Web 控制台进程
              </p>
            </div>
            <Button
              size="sm"
              variant="danger"
              loading={shuttingDown}
              disabled={isOffline || shuttingDown}
              onClick={onRequestShutdown}
            >
              <Power className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{shuttingDown ? '正在关闭…' : '关闭服务'}</span>
            </Button>
          </div>
        </div>
      )}
    </section>
  );
}
