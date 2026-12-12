import { Copy, Plus, Sparkles, Trash2 } from 'lucide-react';
import type { SafeProfile } from '../../api/types';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export interface ProviderPreset {
  id: 'deepseek' | 'openai' | 'openrouter' | 'ollama';
  label: string;
  baseUrl: string;
  model: string;
  disableThinking: boolean;
}

export const PROVIDER_PRESETS: ProviderPreset[] = [
  {
    id: 'deepseek',
    label: 'DeepSeek',
    baseUrl: 'https://api.deepseek.com/chat/completions',
    model: 'deepseek-chat',
    disableThinking: true,
  },
  {
    id: 'openai',
    label: 'OpenAI',
    baseUrl: 'https://api.openai.com/v1/chat/completions',
    model: 'gpt-4o-mini',
    disableThinking: false,
  },
  {
    id: 'openrouter',
    label: 'OpenRouter',
    baseUrl: 'https://openrouter.ai/api/v1/chat/completions',
    model: 'google/gemini-2.5-flash',
    disableThinking: false,
  },
  {
    id: 'ollama',
    label: 'Ollama',
    baseUrl: 'http://127.0.0.1:11434/v1/chat/completions',
    model: 'qwen2.5:7b',
    disableThinking: false,
  },
];

export interface ProfilePresetsSectionProps {
  profiles: Record<string, SafeProfile>;
  activeProfile: string;
  selectedProfile: string;
  profileNameInput: string;
  dirty: boolean;
  busy: boolean;
  onSelectProfile: (name: string) => void;
  onProfileNameChange: (name: string) => void;
  onCreateProfile: () => void;
  onDuplicateProfile: () => void;
  onDeleteProfile: () => void;
  onApplyPreset: (preset: ProviderPreset) => void;
}

export default function ProfilePresetsSection({
  profiles,
  activeProfile,
  selectedProfile,
  profileNameInput,
  dirty,
  busy,
  onSelectProfile,
  onProfileNameChange,
  onCreateProfile,
  onDuplicateProfile,
  onDeleteProfile,
  onApplyPreset,
}: ProfilePresetsSectionProps) {
  const profileNames = Object.keys(profiles);
  const canDelete = profileNames.length > 1 && Boolean(profiles[selectedProfile]);

  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="方案管理与服务商预设">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div className="flex items-center gap-2">
          <h2 className="m-0 text-sm font-semibold text-[var(--text-primary)]">方案切换与服务商预设</h2>
          <StatusTag tone="info" label={`当前生效 ${activeProfile || 'default'}`} />
          {dirty && <StatusTag tone="warn" label="有未保存更改" />}
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <Button size="sm" variant="secondary" disabled={busy} onClick={onCreateProfile}>
            <Plus className="h-3.5 w-3.5" aria-hidden="true" />
            <span>新建方案</span>
          </Button>
          <Button size="sm" variant="secondary" disabled={busy} onClick={onDuplicateProfile}>
            <Copy className="h-3.5 w-3.5" aria-hidden="true" />
            <span>复制方案</span>
          </Button>
          <Button size="sm" variant="danger" disabled={busy || !canDelete} onClick={onDeleteProfile}>
            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
            <span>删除方案</span>
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--text-muted)]">选择并切换已有方案</span>
          <select
            aria-label="选择已有方案"
            disabled={busy}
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
          <span className="text-[11px] font-medium text-[var(--text-muted)]">方案名称（保存或新建）</span>
          <input
            type="text"
            aria-label="方案名称"
            disabled={busy}
            value={profileNameInput}
            onChange={(e) => onProfileNameChange(e.target.value)}
            placeholder="例如 main / deepseek"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>
      </div>

      <div className="space-y-1.5">
        <div className="flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)]">
          <Sparkles className="h-3 w-3 text-[var(--accent-cyan)]" aria-hidden="true" />
          <span>一键预设（将同步清空旧密钥占位与关联方案字段）</span>
        </div>
        <div className="flex flex-wrap gap-2" role="group" aria-label="模型服务商预设">
          {PROVIDER_PRESETS.map((preset) => (
            <Button
              key={preset.id}
              size="sm"
              variant="secondary"
              disabled={busy}
              onClick={() => onApplyPreset(preset)}
            >
              {preset.label}
            </Button>
          ))}
        </div>
      </div>
    </section>
  );
}
