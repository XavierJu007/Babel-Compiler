import React, { useEffect, useRef, useState } from 'react';
import { KeyRound, X } from 'lucide-react';
import { getBabelAuthToken, setBabelAuthToken } from '../../api/client';
import Button from '../ui/Button';

export interface AuthBannerProps {
  visible: boolean;
  detail?: string;
  onUnlocked: () => void;
  onDismiss: () => void;
}

export default function AuthBanner({ visible, detail, onUnlocked, onDismiss }: AuthBannerProps) {
  const [tokenInput, setTokenInput] = useState('');
  const [localError, setLocalError] = useState('');
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (visible) {
      setLocalError('');
      inputRef.current?.focus();
    }
  }, [visible]);

  if (!visible) return null;

  const hasExisting = Boolean(getBabelAuthToken());
  const promptMessage =
    localError ||
    (hasExisting
      ? '管理接口鉴权失败（当前会话凭据无效或已过期），请更新 BABEL_AUTH_TOKEN：'
      : detail || '服务已启用 BABEL_AUTH_TOKEN 保护，请输入凭据以继续使用管理面板：');

  const handleSubmit = (event: React.FormEvent) => {
    event.preventDefault();
    const clean = tokenInput.trim();
    if (!clean) {
      setLocalError('请输入有效的 BABEL_AUTH_TOKEN。');
      inputRef.current?.focus();
      return;
    }
    setBabelAuthToken(clean);
    setTokenInput('');
    setLocalError('');
    onUnlocked();
  };

  return (
    <div
      role="region"
      aria-label="管理接口鉴权解锁"
      className="relative z-20 border-b border-[var(--status-warn)] bg-[var(--status-warn-tint)] px-4 py-2"
    >
      <form onSubmit={handleSubmit} className="mx-auto flex max-w-[1440px] flex-wrap items-center gap-2.5">
        <div className="flex items-center gap-2 text-xs font-medium text-[var(--text-primary)]">
          <KeyRound className="h-3.5 w-3.5 text-[var(--status-warn)]" aria-hidden="true" />
          <span>{promptMessage}</span>
        </div>
        <input
          ref={inputRef}
          type="password"
          value={tokenInput}
          onChange={(e) => setTokenInput(e.target.value)}
          placeholder="输入 BABEL_AUTH_TOKEN（仅当前会话）"
          aria-label="BABEL_AUTH_TOKEN"
          autoComplete="off"
          className="h-7 min-w-[240px] flex-1 max-w-sm rounded-[4px] border border-[var(--border-strong)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)] placeholder:text-[var(--text-muted)]"
        />
        <Button type="submit" variant="primary" size="sm">
          解锁会话
        </Button>
        <button
          type="button"
          onClick={onDismiss}
          aria-label="关闭鉴权提示"
          className="ml-auto inline-flex h-7 w-7 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)]"
        >
          <X className="h-3.5 w-3.5" aria-hidden="true" />
        </button>
      </form>
    </div>
  );
}
