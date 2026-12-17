import { BatteryCharging, HardDrive, KeyRound, Moon, ShieldCheck, Sparkles, Sun, Trash2 } from 'lucide-react';
import type { PersistenceHealth, ProxySpeedSummary, ResolvedTheme } from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import { formatBytes } from '../../../shared/formatting/tokens';

export interface StorageSettingsProps {
  cacheCount: number;
  cacheBytes: number;
  cachePath?: string;
  persistenceHealth?: PersistenceHealth | null;
  effectivePolicy?: ProxySpeedSummary | null;
  compilerConfigured?: boolean;
  validationMode?: string;
  pricingConfigured?: boolean;
  lowPower: boolean;
  theme: ResolvedTheme;
  hasAuthToken: boolean;
  tokenInput: string;
  isOffline: boolean;
  isSubmitting: boolean;
  clearingCache: boolean;
  onRequestClearCache: () => void;
  onToggleLowPower: (next: boolean) => void;
  onThemeChange: (theme: ResolvedTheme) => void;
  onTokenInputChange: (val: string) => void;
  onApplyAuthToken: (token: string) => void;
  onClearAuthToken: () => void;
}

export default function StorageSettings({
  cacheCount,
  cacheBytes,
  cachePath,
  persistenceHealth,
  effectivePolicy,
  compilerConfigured,
  validationMode,
  pricingConfigured,
  lowPower,
  theme,
  hasAuthToken,
  tokenInput,
  isOffline,
  isSubmitting,
  clearingCache,
  onRequestClearCache,
  onToggleLowPower,
  onThemeChange,
  onTokenInputChange,
  onApplyAuthToken,
  onClearAuthToken,
}: StorageSettingsProps) {
  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="数据与缓存">
      <div className="border-b border-[var(--border-hairline)] pb-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <span className="font-mono text-xs font-medium text-[var(--text-muted)]">06 · DATA & RUNTIME</span>
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">数据与缓存</h2>
          </div>
          {persistenceHealth && (
            <StatusTag
              tone={
                persistenceHealth.status === 'ok'
                  ? 'ok'
                  : persistenceHealth.status === 'error'
                    ? 'error'
                    : 'warn'
              }
              label={
                persistenceHealth.status === 'ok'
                  ? '账本持久化正常'
                  : persistenceHealth.status === 'error'
                    ? '账本持久化异常'
                    : '账本持久化降级'
              }
            />
          )}
        </div>
      </div>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {/* Disk Cache + Low-Power Mode + Theme */}
        <div className="space-y-3">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <HardDrive className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
              <span className="text-sm font-semibold text-[var(--text-primary)]">磁盘与校验缓存</span>
            </div>
            <Button
              size="sm"
              variant="danger"
              loading={clearingCache}
              disabled={isOffline || isSubmitting || clearingCache}
              onClick={onRequestClearCache}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              <span>清空缓存</span>
            </Button>
          </div>
          <div className="rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 font-mono text-xs text-[var(--text-secondary)] tabular-nums">
            <div>
              编译缓存条目：{cacheCount.toLocaleString()} 条 · 体积 {formatBytes(cacheBytes)}
            </div>
            {cachePath && <div className="mt-1 truncate text-[var(--text-muted)]">{cachePath}</div>}
            {persistenceHealth && persistenceHealth.status !== 'ok' && (
              <div className="mt-1 space-y-0.5 text-[var(--status-warn)]">
                <div>
                  {(persistenceHealth.failed_reads ?? 0) > 0 && `读取失败 ${persistenceHealth.failed_reads} 次 · `}
                  {persistenceHealth.failed_writes > 0 && `写入失败 ${persistenceHealth.failed_writes} 次 · `}
                  上次成功：{persistenceHealth.last_success_at || '尚无记录'}
                </div>
                {persistenceHealth.load_error && <div>读取错误：{persistenceHealth.load_error}</div>}
                {persistenceHealth.write_error && <div>写入错误：{persistenceHealth.write_error}</div>}
                {!persistenceHealth.load_error && !persistenceHealth.write_error && persistenceHealth.last_error && (
                  <div>原因：{persistenceHealth.last_error}</div>
                )}
              </div>
            )}
          </div>

          {/* Low-Power Mode Toggle */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
            <div>
              <div className="flex items-center gap-1.5 text-sm font-semibold text-[var(--text-primary)]">
                <BatteryCharging className="h-4 w-4 text-[var(--status-ok)]" aria-hidden="true" />
                <span>低功耗模式 (Low-Power Mode)</span>
              </div>
              <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                停用 3D WebGL 与过渡动画、降低后台轮询频率，适合全天常驻后台。
              </p>
            </div>
            <Button
              size="sm"
              variant={lowPower ? 'primary' : 'secondary'}
              aria-pressed={lowPower}
              onClick={() => onToggleLowPower(!lowPower)}
            >
              <span>{lowPower ? '已开启低功耗' : '开启低功耗'}</span>
            </Button>
          </div>

          {/* Theme Switcher */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
            <div>
              <span className="text-sm font-semibold text-[var(--text-primary)]">外观主题</span>
              <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">仅保存在当前浏览器 localStorage</p>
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

        {/* Session Auth Token */}
        <div className="space-y-3 border-t border-[var(--border-subtle)] pt-3 lg:border-t-0 lg:border-l lg:pt-0 lg:pl-4">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <KeyRound className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
              <span className="text-sm font-semibold text-[var(--text-primary)]">管理接口鉴权 (BABEL_AUTH_TOKEN)</span>
            </div>
            <StatusTag
              tone={hasAuthToken ? 'ok' : 'neutral'}
              label={hasAuthToken ? '当前会话已设置' : '当前会话未设置'}
            />
          </div>
          <p className="m-0 text-xs text-[var(--text-muted)]">
            凭据仅保存在当前标签页 sessionStorage，随 /api/* 请求自动附带 X-Babel-Auth-Token；不影响 /v1/* 代理转发流量。
          </p>
          <div className="flex flex-wrap items-center gap-2">
            <input
              type="password"
              aria-label="会话 BABEL_AUTH_TOKEN"
              autoComplete="off"
              value={tokenInput}
              onChange={(e) => onTokenInputChange(e.target.value)}
              placeholder="输入管理令牌"
              className="h-8 min-w-[180px] flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={!tokenInput.trim()}
              onClick={() => {
                onApplyAuthToken(tokenInput);
                onTokenInputChange('');
              }}
            >
              应用凭据
            </Button>
            <Button size="sm" variant="ghost" disabled={!hasAuthToken} onClick={onClearAuthToken}>
              清除凭据
            </Button>
          </div>
        </div>
      </div>

      {/* Compact Read-Only Data Handling Summary (Holistic Audit §7) */}
      <div
        data-testid="data-handling-summary"
        className="space-y-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 text-xs font-semibold text-[var(--text-primary)]">
            <ShieldCheck className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
            <span>当前配置的数据处理摘要</span>
          </div>
          <span className="text-xs text-[var(--text-muted)]">仅反映当前方案与运行时策略，便于审计数据边界</span>
        </div>
        <dl className="m-0 grid grid-cols-1 gap-x-4 gap-y-1.5 text-xs sm:grid-cols-2 lg:grid-cols-3">
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">上游请求</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {effectivePolicy?.proxy_mode === 'passthrough'
                ? '原样透传（不改写）'
                : effectivePolicy?.proxy_mode === 'dry_run'
                  ? 'Dry-Run 原样转发（仅测算）'
                  : '按当前策略改写'}
            </dd>
          </div>
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">额外编译模型调用</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {compilerConfigured ? '已开启（发送可压缩散文块）' : '已关闭（零外部编译）'}
            </dd>
          </div>
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">额外语义校验</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {compilerConfigured ? (validationMode === 'blind' ? '独立盲读 + 对照' : '对比审计已开启') : '仅本地确定性保护'}
            </dd>
          </div>
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">历史工具摘要</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {effectivePolicy?.tool_result_distill === 'epoch' || effectivePolicy?.tool_result_distill === 'aggressive'
                ? `已开启（${effectivePolicy.tool_result_distill}，可能省略细节）`
                : '已关闭（仅无损压实/去重）'}
            </dd>
          </div>
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">重复代码块去重</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {effectivePolicy?.enable_code_block_dedup === false ? '已关闭' : '已开启（无损引用折叠）'}
            </dd>
          </div>
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">持久化写入权限</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {persistenceHealth?.writable === false
                ? `${persistenceHealth.mode === 'ephemeral_readonly' ? '临时只读隔离' : '次实例只读隔离'}`
                : '主写入实例（30d 脱敏历史 · 7d 账本）'}
            </dd>
          </div>
          <div className="flex items-baseline justify-between gap-2 border-b border-[var(--border-subtle)]/60 pb-1">
            <dt className="text-[var(--text-muted)]">费用计量口径</dt>
            <dd className="m-0 font-mono text-[var(--text-primary)]">
              {pricingConfigured ? '模型/方案单价快照' : '未配单价（部分成本未知）'}
            </dd>
          </div>
        </dl>
      </div>
    </section>
  );
}
