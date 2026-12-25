import { useState, type KeyboardEvent } from 'react';
import { Check, Filter, Plus, RotateCcw, ShieldCheck, X } from 'lucide-react';
import type { MCPDynamicMode } from '../../api/types';
import {
  MCP_MAX_DYNAMIC_TOOLS_DEFAULT,
  MCP_MAX_DYNAMIC_TOOLS_MAX,
  MCP_MAX_DYNAMIC_TOOLS_MIN,
  MCP_SERVER_LIST_MAX,
  validateMaxDynamicTools,
  type DraftStrategyPreset,
  type MCPToolPolicyDraft,
} from '../../features/settings/useSettingsDraft';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export interface MCPToolFilterSectionProps {
  policy: MCPToolPolicyDraft;
  policyDirty?: boolean;
  strategyPreset: DraftStrategyPreset;
  isOffline: boolean;
  isSubmitting: boolean;
  canQuickApply?: boolean;
  applyingPolicy?: boolean;
  policyStatus?: { tone: 'ok' | 'warn' | 'error'; text: string } | null;
  onChange: (next: MCPToolPolicyDraft) => void;
  onApplyPolicy?: () => void;
  onResetPolicy?: () => void;
}

const DYNAMIC_MODE_OPTIONS: Array<{
  id: MCPDynamicMode;
  label: string;
  hint: string;
}> = [
  {
    id: 'off',
    label: '关闭（默认）',
    hint: '仅执行上方静态屏蔽/白名单规则，不按对话意图动态裁剪工具。',
  },
  {
    id: 'monotonic',
    label: '会话单调只增（推荐·缓存友好）',
    hint: '按需激活相关 MCP 服务且在会话内只增不减，保护上游 Prompt Cache 前缀命中率。',
  },
  {
    id: 'per_turn',
    label: '每轮精确裁剪（无缓存中转站）',
    hint: '每轮仅注入与当前输入最相关的 MCP 工具，适合不提供提示词缓存计费的中转站。',
  },
];

export default function MCPToolFilterSection({
  policy,
  policyDirty = false,
  strategyPreset,
  isOffline,
  isSubmitting,
  canQuickApply = false,
  applyingPolicy = false,
  policyStatus,
  onChange,
  onApplyPolicy,
  onResetPolicy,
}: MCPToolFilterSectionProps) {
  const [blockedInput, setBlockedInput] = useState('');
  const [blockedError, setBlockedError] = useState('');
  const [allowedInput, setAllowedInput] = useState('');
  const [allowedError, setAllowedError] = useState('');

  const disabled = isSubmitting || applyingPolicy;
  const maxToolsCheck = validateMaxDynamicTools(policy.maxDynamicToolsInput, policy.dynamicMode);
  const selectedModeMeta =
    DYNAMIC_MODE_OPTIONS.find((opt) => opt.id === policy.dynamicMode) ?? DYNAMIC_MODE_OPTIONS[0];

  const handleAddBlocked = () => {
    const value = blockedInput.trim();
    if (!value) return;
    const norm = value.toLowerCase();
    if (norm === 'builtin') {
      setBlockedError('内置工具 builtin 不可屏蔽，核心编码工具始终自动保留。');
      return;
    }
    if (policy.blockedServers.some((s) => s.trim().toLowerCase() === norm)) {
      setBlockedError(`服务「${value}」已在屏蔽列表中。`);
      return;
    }
    if (policy.blockedServers.length >= MCP_SERVER_LIST_MAX) {
      setBlockedError(`屏蔽列表最多支持 ${MCP_SERVER_LIST_MAX} 项。`);
      return;
    }
    setBlockedError('');
    setBlockedInput('');
    onChange({
      ...policy,
      blockedServers: [...policy.blockedServers, value],
    });
  };

  const handleRemoveBlocked = (target: string) => {
    const norm = target.trim().toLowerCase();
    setBlockedError('');
    onChange({
      ...policy,
      blockedServers: policy.blockedServers.filter((s) => s.trim().toLowerCase() !== norm),
    });
  };

  const handleAddAllowed = () => {
    const value = allowedInput.trim();
    if (!value) return;
    const norm = value.toLowerCase();
    if (policy.allowedServers.some((s) => s.trim().toLowerCase() === norm)) {
      setAllowedError(`服务「${value}」已在白名单中。`);
      return;
    }
    if (policy.allowedServers.length >= MCP_SERVER_LIST_MAX) {
      setAllowedError(`白名单最多支持 ${MCP_SERVER_LIST_MAX} 项。`);
      return;
    }
    setAllowedError('');
    setAllowedInput('');
    onChange({
      ...policy,
      allowedServers: [...policy.allowedServers, value],
    });
  };

  const handleRemoveAllowed = (target: string) => {
    const norm = target.trim().toLowerCase();
    setAllowedError('');
    onChange({
      ...policy,
      allowedServers: policy.allowedServers.filter((s) => s.trim().toLowerCase() !== norm),
    });
  };

  const handleBlockedKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      handleAddBlocked();
    }
  };

  const handleAllowedKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      handleAddAllowed();
    }
  };

  const handleSelectDynamicMode = (mode: MCPDynamicMode) => {
    onChange({
      ...policy,
      dynamicMode: mode,
      maxDynamicToolsInput:
        mode !== 'off' && !policy.maxDynamicToolsInput.trim()
          ? String(MCP_MAX_DYNAMIC_TOOLS_DEFAULT)
          : policy.maxDynamicToolsInput,
    });
  };

  const overlapServers = policy.blockedServers.filter((b) =>
    policy.allowedServers.some((a) => a.trim().toLowerCase() === b.trim().toLowerCase()),
  );

  return (
    <div
      data-testid="mcp-tool-filter-section"
      className="space-y-3 border-t border-[var(--border-hairline)] pt-3.5"
    >
      {/* Flat Hairline Subsection Header */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <Filter className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
          <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
            MCP 工具过滤与按需动态注入
          </h3>
          {policyDirty && <StatusTag tone="warn" label="待应用" />}
        </div>

        {onApplyPolicy && (
          <div className="flex flex-wrap items-center gap-2">
            {policyDirty && onResetPolicy && (
              <Button size="sm" variant="ghost" disabled={disabled} onClick={onResetPolicy}>
                <RotateCcw className="h-3 w-3" aria-hidden="true" />
                <span>还原</span>
              </Button>
            )}
            <Button
              size="sm"
              variant={policyDirty && canQuickApply ? 'primary' : 'secondary'}
              loading={applyingPolicy}
              disabled={isOffline || disabled || !canQuickApply || !policyDirty || !maxToolsCheck.valid}
              onClick={onApplyPolicy}
            >
              <Check className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{applyingPolicy ? '应用中…' : '立即应用过滤'}</span>
            </Button>
          </div>
        )}
      </div>

      {policyStatus && (
        <div
          role={policyStatus.tone === 'error' ? 'alert' : 'status'}
          aria-live="polite"
          data-testid="mcp-policy-status"
          className={[
            'border-t border-b px-3 py-2 text-xs',
            policyStatus.tone === 'error'
              ? 'border-[var(--status-error)]/40 bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : policyStatus.tone === 'warn'
                ? 'border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] text-[var(--status-warn)]'
                : 'border-[var(--status-ok)]/40 bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
          ].join(' ')}
        >
          {policyStatus.text}
        </div>
      )}

      <div className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]">
        {/* 1. Blocked & Allowed MCP Servers */}
        <div className="grid grid-cols-1 gap-4 py-3 md:grid-cols-2">
          {/* Blocked Servers */}
          <div className="min-w-0 space-y-2" data-testid="mcp-blocked-servers-group">
            <div className="flex flex-wrap items-center gap-2">
              <label
                htmlFor="settings-mcp-blocked-input"
                className="text-xs font-semibold text-[var(--text-primary)]"
              >
                已屏蔽 MCP 服务
              </label>
              <code className="font-mono text-xs text-[var(--text-muted)]">blocked_servers</code>
            </div>
            <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
              命中以下服务前缀的未调用工具将在请求转发前被剔除（不影响 builtin 内置工具）。
            </p>

            <div className="flex flex-wrap items-center gap-1.5" data-testid="mcp-blocked-tags">
              {policy.blockedServers.length === 0 ? (
                <span className="text-xs text-[var(--text-muted)]">暂无已屏蔽服务</span>
              ) : (
                policy.blockedServers.map((srv) => (
                  <span
                    key={srv}
                    data-testid={`mcp-blocked-tag-${srv}`}
                    className="inline-flex items-center gap-1 rounded-[4px] border border-[var(--status-error)]/40 bg-[var(--status-error-tint)] px-2 py-0.5 font-mono text-xs text-[var(--status-error)]"
                  >
                    <span className="max-w-[200px] truncate" title={srv}>
                      {srv}
                    </span>
                    <button
                      type="button"
                      disabled={disabled}
                      aria-label={`移除已屏蔽服务 ${srv}`}
                      onClick={() => handleRemoveBlocked(srv)}
                      className="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[2px] text-[var(--status-error)] hover:bg-[var(--status-error)]/15 disabled:opacity-50"
                    >
                      <X className="h-3 w-3" aria-hidden="true" />
                    </button>
                  </span>
                ))
              )}
            </div>

            <div className="flex items-center gap-1.5 pt-0.5">
              <input
                id="settings-mcp-blocked-input"
                type="text"
                aria-label="添加已屏蔽 MCP 服务"
                disabled={disabled}
                value={blockedInput}
                onChange={(e) => {
                  setBlockedInput(e.target.value);
                  if (blockedError) setBlockedError('');
                }}
                onKeyDown={handleBlockedKeyDown}
                placeholder="例如 mcp__playwright"
                className="h-8 min-w-0 flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
              />
              <Button
                size="sm"
                variant="secondary"
                disabled={disabled || !blockedInput.trim()}
                aria-label="添加已屏蔽 MCP 服务按钮"
                onClick={handleAddBlocked}
              >
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                <span>添加</span>
              </Button>
            </div>

            {blockedError && (
              <div role="alert" data-testid="mcp-blocked-error" className="text-xs text-[var(--status-error)]">
                {blockedError}
              </div>
            )}
          </div>

          {/* Allowed Servers */}
          <div className="min-w-0 space-y-2" data-testid="mcp-allowed-servers-group">
            <div className="flex flex-wrap items-center gap-2">
              <label
                htmlFor="settings-mcp-allowed-input"
                className="text-xs font-semibold text-[var(--text-primary)]"
              >
                白名单常驻服务
              </label>
              <code className="font-mono text-xs text-[var(--text-muted)]">allowed_servers</code>
            </div>
            <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
              始终保留这些 MCP 服务的全部工具定义，优先级高于屏蔽列表与动态注入裁剪。
            </p>

            <div className="flex flex-wrap items-center gap-1.5" data-testid="mcp-allowed-tags">
              {policy.allowedServers.length === 0 ? (
                <span className="text-xs text-[var(--text-muted)]">暂无白名单服务</span>
              ) : (
                policy.allowedServers.map((srv) => (
                  <span
                    key={srv}
                    data-testid={`mcp-allowed-tag-${srv}`}
                    className="inline-flex items-center gap-1 rounded-[4px] border border-[var(--status-ok-border,var(--border-hairline))] bg-[var(--status-ok-tint)] px-2 py-0.5 font-mono text-xs text-[var(--status-ok)]"
                  >
                    <span className="max-w-[200px] truncate" title={srv}>
                      {srv}
                    </span>
                    <button
                      type="button"
                      disabled={disabled}
                      aria-label={`移除白名单服务 ${srv}`}
                      onClick={() => handleRemoveAllowed(srv)}
                      className="inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-[2px] text-[var(--status-ok)] hover:bg-[var(--status-ok)]/15 disabled:opacity-50"
                    >
                      <X className="h-3 w-3" aria-hidden="true" />
                    </button>
                  </span>
                ))
              )}
            </div>

            <div className="flex items-center gap-1.5 pt-0.5">
              <input
                id="settings-mcp-allowed-input"
                type="text"
                aria-label="添加白名单常驻 MCP 服务"
                disabled={disabled}
                value={allowedInput}
                onChange={(e) => {
                  setAllowedInput(e.target.value);
                  if (allowedError) setAllowedError('');
                }}
                onKeyDown={handleAllowedKeyDown}
                placeholder="例如 mcp__github"
                className="h-8 min-w-0 flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
              />
              <Button
                size="sm"
                variant="secondary"
                disabled={disabled || !allowedInput.trim()}
                aria-label="添加白名单常驻 MCP 服务按钮"
                onClick={handleAddAllowed}
              >
                <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                <span>添加</span>
              </Button>
            </div>

            {allowedError && (
              <div role="alert" data-testid="mcp-allowed-error" className="text-xs text-[var(--status-error)]">
                {allowedError}
              </div>
            )}
          </div>
        </div>

        {overlapServers.length > 0 && (
          <div className="py-2 text-xs text-[var(--status-warn)]" role="status">
            提示：{overlapServers.join('、')} 同时存在于屏蔽列表与白名单中，运行时将按白名单优先常驻保留。
          </div>
        )}

        {policy.blockedTools.length > 0 && (
          <div className="py-2 font-mono text-xs text-[var(--text-muted)]" data-testid="mcp-blocked-tools-preserved">
            已保留 {policy.blockedTools.length} 条工具级通配屏蔽规则：{policy.blockedTools.join(', ')}
          </div>
        )}

        {/* 2. Dynamic Tool Injection Mode */}
        <div className="space-y-2.5 py-3">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs font-semibold text-[var(--text-primary)]">按需动态工具注入模式</span>
            <code className="font-mono text-xs text-[var(--text-muted)]">dynamic_mode</code>
          </div>

          <div
            role="group"
            aria-label="按需动态工具注入模式"
            data-testid="mcp-dynamic-mode-group"
            className="grid grid-cols-1 gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-1 sm:grid-cols-3"
          >
            {DYNAMIC_MODE_OPTIONS.map((opt) => {
              const active = policy.dynamicMode === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  disabled={disabled}
                  aria-pressed={active}
                  data-testid={`mcp-dynamic-mode-${opt.id}`}
                  onClick={() => handleSelectDynamicMode(opt.id)}
                  className={[
                    'rounded-[4px] border px-2.5 py-1.5 text-left text-xs font-medium transition-colors duration-150 select-none disabled:opacity-50',
                    active
                      ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                      : 'border-transparent bg-transparent text-[var(--text-secondary)] hover:bg-[var(--bg-surface-2)] hover:text-[var(--text-primary)]',
                  ].join(' ')}
                >
                  {opt.label}
                </button>
              );
            })}
          </div>

          <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">{selectedModeMeta.hint}</p>

          {policy.dynamicMode !== 'off' && (
            <div className="space-y-1.5 pt-0.5" data-testid="mcp-max-dynamic-tools-row">
              <div className="flex flex-wrap items-center gap-2">
                <label
                  htmlFor="settings-mcp-max-dynamic-tools"
                  className="text-xs font-medium text-[var(--text-primary)]"
                >
                  动态注入工具上限
                </label>
                <code className="font-mono text-xs text-[var(--text-muted)]">max_dynamic_tools</code>
                <input
                  id="settings-mcp-max-dynamic-tools"
                  type="number"
                  inputMode="numeric"
                  aria-label="动态注入工具上限"
                  aria-invalid={!maxToolsCheck.valid}
                  min={MCP_MAX_DYNAMIC_TOOLS_MIN}
                  max={MCP_MAX_DYNAMIC_TOOLS_MAX}
                  step={1}
                  disabled={disabled}
                  value={policy.maxDynamicToolsInput}
                  onChange={(e) => onChange({ ...policy, maxDynamicToolsInput: e.target.value })}
                  placeholder={String(MCP_MAX_DYNAMIC_TOOLS_DEFAULT)}
                  className={[
                    'h-8 w-24 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                    maxToolsCheck.valid ? 'border-[var(--border-hairline)]' : 'border-[var(--status-error)]',
                  ].join(' ')}
                />
                <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                  个（范围 {MCP_MAX_DYNAMIC_TOOLS_MIN}–{MCP_MAX_DYNAMIC_TOOLS_MAX}，默认 {MCP_MAX_DYNAMIC_TOOLS_DEFAULT}）
                </span>
              </div>

              {!maxToolsCheck.valid && (
                <div
                  role="alert"
                  data-testid="mcp-max-dynamic-tools-error"
                  className="text-xs text-[var(--status-error)]"
                >
                  {maxToolsCheck.error}
                </div>
              )}
            </div>
          )}
        </div>

        {/* 3. Safety Boundary Hint */}
        <div
          data-testid="mcp-tool-filter-hint"
          className="flex items-start gap-2 pt-3 text-xs leading-relaxed text-[var(--text-muted)]"
        >
          <ShieldCheck className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
          <span>
            安全边界：<code className="font-mono text-[var(--text-secondary)]">local_only</code> 与{' '}
            <code className="font-mono text-[var(--text-secondary)]">passthrough</code> 模式下永不裁剪任何工具；会话中已调用过的历史工具与{' '}
            <code className="font-mono text-[var(--text-secondary)]">builtin</code> 核心编码工具始终自动保留，确保历史工具引用 100% 合法。
            {strategyPreset === 'local_only'
              ? '（当前为仅本地压缩预设，上述规则可保存但运行时不执行工具过滤。）'
              : ''}
          </span>
        </div>
      </div>
    </div>
  );
}
