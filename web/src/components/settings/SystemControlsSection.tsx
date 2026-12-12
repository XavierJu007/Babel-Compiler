import { useState } from 'react';
import { HardDrive, KeyRound, Moon, Power, Sparkles, Sun, Trash2 } from 'lucide-react';
import type { ResolvedTheme } from '../../api/types';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export interface SystemControlsSectionProps {
  cacheCount: number;
  cacheBytes: number;
  cachePath: string;
  clearingCache: boolean;
  hasAuthToken: boolean;
  theme: ResolvedTheme;
  shuttingDown: boolean;
  busy: boolean;
  onClearCache: () => void;
  onApplyAuthToken: (token: string) => void;
  onClearAuthToken: () => void;
  onThemeChange: (theme: ResolvedTheme) => void;
  onShutdown: () => void;
}

function formatBytes(bytes: number): string {
  const n = Number(bytes || 0);
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

export default function SystemControlsSection({
  cacheCount,
  cacheBytes,
  cachePath,
  clearingCache,
  hasAuthToken,
  theme,
  shuttingDown,
  busy,
  onClearCache,
  onApplyAuthToken,
  onClearAuthToken,
  onThemeChange,
  onShutdown,
}: SystemControlsSectionProps) {
  const [tokenInput, setTokenInput] = useState('');

  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
      {/* Cache & Shutdown */}
      <section className="babel-hairline-panel space-y-4 p-4" aria-label="缓存与服务控制">
        <div className="space-y-2">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <HardDrive className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
              <h2 className="m-0 text-sm font-semibold text-[var(--text-primary)]">磁盘与校验缓存</h2>
            </div>
            <Button
              size="sm"
              variant="danger"
              loading={clearingCache}
              disabled={busy || clearingCache}
              onClick={onClearCache}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              <span>清空缓存</span>
            </Button>
          </div>
          <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2 font-mono text-xs text-[var(--text-secondary)] tabular-nums">
            <div>
              编译缓存条目：{cacheCount.toLocaleString()} 条 · 体积 {formatBytes(cacheBytes)}
            </div>
            {cachePath && <div className="mt-1 truncate text-[11px] text-[var(--text-muted)]">{cachePath}</div>}
          </div>
        </div>

        <div className="border-t border-[var(--border-subtle)] pt-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="m-0 text-xs font-semibold text-[var(--text-primary)]">外观主题</h3>
              <p className="m-0 mt-0.5 text-[11px] text-[var(--text-muted)]">仅保存在当前浏览器 localStorage</p>
            </div>
            <div
              role="group"
              aria-label="外观主题选择"
              className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
            >
              {(
                [
                  { id: 'night', label: '星夜 night', icon: <Sparkles className="h-3 w-3" aria-hidden="true" /> },
                  { id: 'dark', label: '暗黑 dark', icon: <Moon className="h-3 w-3" aria-hidden="true" /> },
                  { id: 'light', label: '浅色 light', icon: <Sun className="h-3 w-3" aria-hidden="true" /> },
                ] as const
              ).map((opt) => {
                const active = theme === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    aria-pressed={active}
                    onClick={() => onThemeChange(opt.id)}
                    className={[
                      'inline-flex items-center gap-1 rounded-[3px] px-2.5 py-1 text-xs font-medium transition-colors',
                      active
                        ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                        : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                    ].join(' ')}
                  >
                    {opt.icon}
                    <span>{opt.label}</span>
                  </button>
                );
              })}
            </div>
          </div>
        </div>
      </section>

      {/* Auth Token & Service Shutdown */}
      <section className="babel-hairline-panel space-y-4 p-4" aria-label="会话鉴权与服务生命周期">
        <div className="space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <KeyRound className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
              <h2 className="m-0 text-sm font-semibold text-[var(--text-primary)]">管理接口鉴权 (BABEL_AUTH_TOKEN)</h2>
            </div>
            <StatusTag
              tone={hasAuthToken ? 'ok' : 'neutral'}
              label={hasAuthToken ? '当前会话已设置' : '当前会话未设置'}
            />
          </div>
          <p className="m-0 text-[11px] text-[var(--text-muted)]">
            凭据仅保存在当前标签页 sessionStorage，随 /api/* 请求自动附带 X-Babel-Auth-Token。
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <input
              type="password"
              aria-label="会话 BABEL_AUTH_TOKEN"
              autoComplete="off"
              value={tokenInput}
              onChange={(e) => setTokenInput(e.target.value)}
              placeholder="输入管理令牌"
              className="h-8 min-w-[180px] flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={!tokenInput.trim()}
              onClick={() => {
                onApplyAuthToken(tokenInput);
                setTokenInput('');
              }}
            >
              应用凭据
            </Button>
            <Button size="sm" variant="ghost" disabled={!hasAuthToken} onClick={onClearAuthToken}>
              清除凭据
            </Button>
          </div>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
          <div>
            <h3 className="m-0 text-xs font-semibold text-[var(--text-primary)]">本地服务生命周期</h3>
            <p className="m-0 mt-0.5 text-[11px] text-[var(--text-muted)]">安全停止本机 Babel 代理与 Web 控制台</p>
          </div>
          <Button
            size="sm"
            variant="danger"
            loading={shuttingDown}
            disabled={shuttingDown}
            onClick={onShutdown}
          >
            <Power className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{shuttingDown ? '正在关闭…' : '关闭服务'}</span>
          </Button>
        </div>
      </section>
    </div>
  );
}
