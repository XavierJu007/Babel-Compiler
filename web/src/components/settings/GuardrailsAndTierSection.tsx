import { useCallback, useRef, useState } from 'react';
import { AlertTriangle, Check, RefreshCw, ShieldAlert, Trash2, Zap } from 'lucide-react';
import { apiClient } from '../../api/client';
import type {
  GuardrailAlert,
  GuardrailConfig,
  GuardrailStatusResponse,
  TierRoutingConfig,
} from '../../api/types';
import { notifyHealthRefresh } from '../../features/proxy/ProxyPage';
import { useServerQuery } from '../../runtime/useServerQuery';
import { formatDisplayUsd } from '../../shared/formatting/tokens';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';
import { useToast } from '../ui/ToastProvider';

export const LOOP_THRESHOLD_MIN = 2;
export const LOOP_THRESHOLD_MAX = 20;
export const LOOP_THRESHOLD_DEFAULT = 5;

export const LOOP_WINDOW_MIN = 30;
export const LOOP_WINDOW_MAX = 3600;
export const LOOP_WINDOW_DEFAULT = 300;

export const TIER_MAX_PROMPT_TOKENS_MIN = 100;
export const TIER_MAX_PROMPT_TOKENS_MAX = 16000;
export const TIER_MAX_PROMPT_TOKENS_DEFAULT = 1200;

export interface GuardrailsAndTierSectionProps {
  authRevision?: number;
  isOffline: boolean;
  onRefreshHealth?: () => void | Promise<void>;
}

interface GuardrailsDraft {
  loopDetectionEnabled: boolean;
  loopThresholdInput: string;
  loopWindowSecondsInput: string;
  loopHardStop: boolean;
  hourlyBudgetInput: string;
  dailyBudgetInput: string;
  budgetHardStop: boolean;
  tierEnabled: boolean;
  fastModel: string;
  fastUpstreamUrl: string;
  maxPromptTokensInput: string;
  skipIfToolsUsed: boolean;
}

interface ValidationResult {
  valid: boolean;
  firstError: string;
  fieldErrors: Partial<
    Record<
      | 'loopThreshold'
      | 'loopWindowSeconds'
      | 'hourlyBudget'
      | 'dailyBudget'
      | 'fastModel'
      | 'fastUpstreamUrl'
      | 'maxPromptTokens',
      string
    >
  >;
  guardrails?: GuardrailConfig;
  tierRouting?: TierRoutingConfig;
}

function createDefaultStatus(): GuardrailStatusResponse {
  return {
    guardrails: {
      loop_detection_enabled: true,
      loop_threshold: LOOP_THRESHOLD_DEFAULT,
      loop_window_seconds: LOOP_WINDOW_DEFAULT,
      loop_hard_stop: false,
      hourly_budget_usd: 0,
      daily_budget_usd: 0,
      budget_hard_stop: false,
    },
    tier_routing: {
      enabled: false,
      fast_model: '',
      fast_upstream_url: '',
      max_prompt_tokens: TIER_MAX_PROMPT_TOKENS_DEFAULT,
      skip_if_tools_used: true,
    },
    hourly_spend_usd: 0,
    daily_spend_usd: 0,
    alerts_total: 0,
    recent_alerts: [],
  };
}

function mergeGuardrailStatus(
  prev: GuardrailStatusResponse | null,
  next?: Partial<GuardrailStatusResponse> | null,
): GuardrailStatusResponse {
  const base = prev ?? createDefaultStatus();
  const nextG = next?.guardrails;
  const nextT = next?.tier_routing;
  return {
    guardrails: nextG
      ? {
          ...base.guardrails,
          ...nextG,
          loop_detection_enabled:
            typeof nextG.loop_detection_enabled === 'boolean'
              ? nextG.loop_detection_enabled
              : base.guardrails.loop_detection_enabled,
        }
      : base.guardrails,
    tier_routing: nextT
      ? {
          ...base.tier_routing,
          ...nextT,
          enabled: typeof nextT.enabled === 'boolean' ? nextT.enabled : base.tier_routing.enabled,
          skip_if_tools_used:
            typeof nextT.skip_if_tools_used === 'boolean'
              ? nextT.skip_if_tools_used
              : base.tier_routing.skip_if_tools_used,
        }
      : base.tier_routing,
    hourly_spend_usd:
      typeof next?.hourly_spend_usd === 'number' && Number.isFinite(next.hourly_spend_usd)
        ? Math.max(0, next.hourly_spend_usd)
        : base.hourly_spend_usd,
    daily_spend_usd:
      typeof next?.daily_spend_usd === 'number' && Number.isFinite(next.daily_spend_usd)
        ? Math.max(0, next.daily_spend_usd)
        : base.daily_spend_usd,
    alerts_total:
      typeof next?.alerts_total === 'number' && Number.isFinite(next.alerts_total)
        ? Math.max(0, Math.floor(next.alerts_total))
        : base.alerts_total,
    recent_alerts: Array.isArray(next?.recent_alerts) ? next.recent_alerts : base.recent_alerts,
  };
}

function formatBudgetInput(val?: number): string {
  if (typeof val !== 'number' || !Number.isFinite(val) || val <= 0) return '0';
  return String(val);
}

function statusToDraft(status: GuardrailStatusResponse): GuardrailsDraft {
  const g = status.guardrails;
  const t = status.tier_routing;
  const threshold =
    typeof g.loop_threshold === 'number' && Number.isFinite(g.loop_threshold) && g.loop_threshold > 0
      ? Math.round(g.loop_threshold)
      : LOOP_THRESHOLD_DEFAULT;
  const windowSec =
    typeof g.loop_window_seconds === 'number' &&
    Number.isFinite(g.loop_window_seconds) &&
    g.loop_window_seconds > 0
      ? Math.round(g.loop_window_seconds)
      : LOOP_WINDOW_DEFAULT;
  const maxPrompt =
    typeof t.max_prompt_tokens === 'number' &&
    Number.isFinite(t.max_prompt_tokens) &&
    t.max_prompt_tokens > 0
      ? Math.round(t.max_prompt_tokens)
      : TIER_MAX_PROMPT_TOKENS_DEFAULT;

  return {
    loopDetectionEnabled: g.loop_detection_enabled !== false,
    loopThresholdInput: String(threshold),
    loopWindowSecondsInput: String(windowSec),
    loopHardStop: Boolean(g.loop_hard_stop),
    hourlyBudgetInput: formatBudgetInput(g.hourly_budget_usd),
    dailyBudgetInput: formatBudgetInput(g.daily_budget_usd),
    budgetHardStop: Boolean(g.budget_hard_stop),
    tierEnabled: Boolean(t.enabled),
    fastModel: t.fast_model || '',
    fastUpstreamUrl: t.fast_upstream_url || '',
    maxPromptTokensInput: String(maxPrompt),
    skipIfToolsUsed: t.skip_if_tools_used !== false,
  };
}

function isValidOptionalHttpUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return true;
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

function parseIntInRange(raw: string, min: number, max: number): number | null {
  const trimmed = String(raw ?? '').trim();
  if (!trimmed || !/^\d+$/.test(trimmed)) return null;
  const num = Number(trimmed);
  if (!Number.isSafeInteger(num) || num < min || num > max) return null;
  return num;
}

function parseNonNegativeBudget(raw: string): number | null {
  const trimmed = String(raw ?? '').trim();
  if (!trimmed) return 0;
  const num = Number(trimmed);
  if (!Number.isFinite(num) || num < 0) return null;
  return num;
}

function validateGuardrailsDraft(draft: GuardrailsDraft): ValidationResult {
  const fieldErrors: ValidationResult['fieldErrors'] = {};

  const loopThreshold = parseIntInRange(draft.loopThresholdInput, LOOP_THRESHOLD_MIN, LOOP_THRESHOLD_MAX);
  if (loopThreshold === null) {
    fieldErrors.loopThreshold = `死循环触发阈值须为 ${LOOP_THRESHOLD_MIN}–${LOOP_THRESHOLD_MAX} 之间的整数。`;
  }

  const loopWindowSeconds = parseIntInRange(
    draft.loopWindowSecondsInput,
    LOOP_WINDOW_MIN,
    LOOP_WINDOW_MAX,
  );
  if (loopWindowSeconds === null) {
    fieldErrors.loopWindowSeconds = `检测时间窗口须为 ${LOOP_WINDOW_MIN}–${LOOP_WINDOW_MAX} 秒之间的整数。`;
  }

  const hourlyBudget = parseNonNegativeBudget(draft.hourlyBudgetInput);
  if (hourlyBudget === null) {
    fieldErrors.hourlyBudget = '每小时预算须为非负数字（0 表示不限）。';
  }

  const dailyBudget = parseNonNegativeBudget(draft.dailyBudgetInput);
  if (dailyBudget === null) {
    fieldErrors.dailyBudget = '每日预算须为非负数字（0 表示不限）。';
  }

  const maxPromptTokens = parseIntInRange(
    draft.maxPromptTokensInput,
    TIER_MAX_PROMPT_TOKENS_MIN,
    TIER_MAX_PROMPT_TOKENS_MAX,
  );
  if (maxPromptTokens === null) {
    fieldErrors.maxPromptTokens = `最大输入 Token 阈值须为 ${TIER_MAX_PROMPT_TOKENS_MIN}–${TIER_MAX_PROMPT_TOKENS_MAX.toLocaleString()} 之间的整数。`;
  }

  const fastModel = draft.fastModel.trim();
  if (draft.tierEnabled && !fastModel) {
    fieldErrors.fastModel = '启用复杂度自动降级时必须填写快模型名称（fast_model）。';
  }

  const fastUpstreamUrl = draft.fastUpstreamUrl.trim();
  if (!isValidOptionalHttpUrl(fastUpstreamUrl)) {
    fieldErrors.fastUpstreamUrl = '快模型上游 URL 必须为合法的 http:// 或 https:// 地址，或留空复用默认上游。';
  }

  const firstError = Object.values(fieldErrors).find(Boolean) || '';
  if (firstError) {
    return { valid: false, firstError, fieldErrors };
  }

  return {
    valid: true,
    firstError: '',
    fieldErrors,
    guardrails: {
      loop_detection_enabled: draft.loopDetectionEnabled,
      loop_threshold: loopThreshold!,
      loop_window_seconds: loopWindowSeconds!,
      loop_hard_stop: draft.loopHardStop,
      hourly_budget_usd: hourlyBudget!,
      daily_budget_usd: dailyBudget!,
      budget_hard_stop: draft.budgetHardStop,
    },
    tierRouting: {
      enabled: draft.tierEnabled,
      fast_model: fastModel,
      fast_upstream_url: fastUpstreamUrl,
      max_prompt_tokens: maxPromptTokens!,
      skip_if_tools_used: draft.skipIfToolsUsed,
    },
  };
}

function formatAlertKindLabel(kind: string): string {
  switch (String(kind || '').trim().toLowerCase()) {
    case 'loop_detected':
      return '死循环检测';
    case 'hourly_budget':
      return '小时预算超限';
    case 'daily_budget':
      return '日预算超限';
    default:
      return kind || '护栏告警';
  }
}

function formatAlertMeta(alert: GuardrailAlert): string {
  const parts: string[] = [];
  if (typeof alert.repeat_count === 'number' && alert.repeat_count > 0) {
    parts.push(`重复 ${alert.repeat_count} 次`);
  }
  if (
    typeof alert.spend_usd === 'number' &&
    Number.isFinite(alert.spend_usd) &&
    typeof alert.limit_usd === 'number' &&
    Number.isFinite(alert.limit_usd) &&
    alert.limit_usd > 0
  ) {
    parts.push(`${formatDisplayUsd(alert.spend_usd)} / ${formatDisplayUsd(alert.limit_usd)}`);
  }
  return parts.join(' · ');
}

export default function GuardrailsAndTierSection({
  authRevision = 0,
  isOffline,
  onRefreshHealth,
}: GuardrailsAndTierSectionProps) {
  const { pushToast } = useToast();
  const [statusData, setStatusData] = useState<GuardrailStatusResponse>(() => createDefaultStatus());
  const [draft, setDraft] = useState<GuardrailsDraft>(() => statusToDraft(createDefaultStatus()));
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [resettingAlerts, setResettingAlerts] = useState(false);
  const [statusBanner, setStatusBanner] = useState<{
    tone: 'ok' | 'warn' | 'error';
    text: string;
  } | null>(null);

  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;

  const query = useServerQuery<GuardrailStatusResponse>({
    queryFn: (signal) => apiClient.getGuardrails(signal),
    deps: [authRevision],
    reportOfflineOnNetworkError: false,
    onSuccess: (incoming) => {
      setStatusData((prev) => {
        const merged = mergeGuardrailStatus(prev, incoming);
        if (!dirtyRef.current) {
          setDraft(statusToDraft(merged));
        }
        return merged;
      });
    },
  });

  const updateDraft = useCallback((patch: Partial<GuardrailsDraft>) => {
    setDraft((prev) => ({ ...prev, ...patch }));
    setDirty(true);
    setStatusBanner(null);
  }, []);

  const validation = validateGuardrailsDraft(draft);
  const busy = saving || resettingAlerts;

  const handleSave = async () => {
    if (busy || isOffline) return;
    if (!validation.valid || !validation.guardrails || !validation.tierRouting) {
      setStatusBanner({ tone: 'error', text: validation.firstError });
      pushToast({
        tone: 'error',
        title: '护栏与降级参数校验失败',
        description: validation.firstError,
      });
      return;
    }

    setSaving(true);
    setStatusBanner(null);
    try {
      const res = await apiClient.updateGuardrails({
        guardrails: validation.guardrails,
        tier_routing: validation.tierRouting,
      });
      const merged = mergeGuardrailStatus(statusData, {
        ...res,
        guardrails: res?.guardrails ?? validation.guardrails,
        tier_routing: res?.tier_routing ?? validation.tierRouting,
      });
      setStatusData(merged);
      query.setData(merged);
      setDraft(statusToDraft(merged));
      setDirty(false);
      const okMsg = '防失控护栏与复杂度降级策略已保存并立即生效。';
      setStatusBanner({ tone: 'ok', text: okMsg });
      pushToast({
        tone: 'ok',
        title: '护栏与降级策略已生效',
        description: okMsg,
      });
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const msg = err instanceof Error ? err.message : '保存护栏配置失败';
      setStatusBanner({ tone: 'error', text: `保存失败：${msg}` });
      pushToast({
        tone: 'error',
        title: '保存护栏与降级策略失败',
        description: msg,
      });
    } finally {
      setSaving(false);
    }
  };

  const handleResetAlerts = async () => {
    if (busy || isOffline) return;
    setResettingAlerts(true);
    setStatusBanner(null);
    try {
      const res = await apiClient.updateGuardrails({ action: 'reset_alerts' });
      const merged = mergeGuardrailStatus(statusData, {
        ...res,
        alerts_total: typeof res?.alerts_total === 'number' ? res.alerts_total : 0,
        recent_alerts: Array.isArray(res?.recent_alerts) ? res.recent_alerts : [],
      });
      setStatusData(merged);
      query.setData(merged);
      if (!dirtyRef.current) {
        setDraft(statusToDraft(merged));
      }
      const okMsg = '已清空护栏告警记录。';
      setStatusBanner({ tone: 'ok', text: okMsg });
      pushToast({ tone: 'ok', title: '已清空护栏告警', description: okMsg });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '清空告警失败';
      setStatusBanner({ tone: 'error', text: `清空告警失败：${msg}` });
      pushToast({ tone: 'error', title: '清空护栏告警失败', description: msg });
    } finally {
      setResettingAlerts(false);
    }
  };

  const hourlyLimit = statusData.guardrails.hourly_budget_usd ?? 0;
  const dailyLimit = statusData.guardrails.daily_budget_usd ?? 0;
  const hourlyOver = hourlyLimit > 0 && statusData.hourly_spend_usd >= hourlyLimit;
  const dailyOver = dailyLimit > 0 && statusData.daily_spend_usd >= dailyLimit;

  return (
    <section
      aria-label="防失控护栏与复杂度降级"
      data-testid="guardrails-and-tier-section"
      className="babel-hairline-panel space-y-4 p-4"
    >
      {/* Top Flat Hairline Header */}
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <ShieldAlert className="h-4 w-4 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
            <h2 className="m-0 text-balance text-[15px] font-semibold text-[var(--text-primary)]">
              防失控护栏与复杂度自动降级
            </h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            监控 Agent 死循环调用与美元花费上限，并支持按需显式开启低复杂度短轮次快模型分流；保存后即时生效。
          </p>
        </div>

        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 sm:shrink-0">
          {dirty && <StatusTag tone="warn" label="待保存" />}
          <StatusTag
            tone={draft.loopDetectionEnabled ? 'ok' : 'neutral'}
            label={draft.loopDetectionEnabled ? '死循环护栏开启' : '死循环护栏关闭'}
          />
          {draft.tierEnabled && <StatusTag tone="info" label="快模型分流开启" />}
          <Button
            size="sm"
            variant={dirty ? 'primary' : 'secondary'}
            loading={saving}
            disabled={isOffline || busy}
            onClick={() => void handleSave()}
          >
            <Check className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{saving ? '保存中…' : '保存并立即生效'}</span>
          </Button>
        </div>
      </div>

      {/* Inline Status Banner (top/bottom hairline only, zero nested cards) */}
      {statusBanner && (
        <div
          role={statusBanner.tone === 'error' ? 'alert' : 'status'}
          aria-live="polite"
          data-testid="guardrails-status-banner"
          className={[
            'border-t border-b px-3 py-2 text-xs',
            statusBanner.tone === 'error'
              ? 'border-[var(--status-error)]/40 bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : statusBanner.tone === 'warn'
                ? 'border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] text-[var(--status-warn)]'
                : 'border-[var(--status-ok)]/40 bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
          ].join(' ')}
        >
          {statusBanner.text}
        </div>
      )}

      {query.error && !query.data && !isOffline && (
        <div
          data-testid="guardrails-load-hint"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] pb-2.5 text-xs text-[var(--text-muted)]"
        >
          <span className="min-w-0 break-words">暂未拉取到实时护栏状态，当前展示默认参数。</span>
          <Button
            size="sm"
            variant="ghost"
            disabled={query.loading || query.refreshing}
            onClick={() => void query.refetch({ silent: false })}
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            <span>刷新护栏状态</span>
          </Button>
        </div>
      )}

      {/* Live Spend Summary Bar (flat grid without inner card wrappers) */}
      <div
        data-testid="guardrails-spend-summary"
        className="grid grid-cols-1 gap-3 border-b border-[var(--border-subtle)] pb-3.5 sm:grid-cols-3"
      >
        <div className="min-w-0 space-y-0.5">
          <div className="text-xs text-[var(--text-muted)]">近 1 小时花费</div>
          <div className="flex flex-wrap items-baseline gap-1.5 font-mono tabular-nums">
            <span
              data-testid="guardrails-hourly-spend"
              className={`text-base font-semibold ${
                hourlyOver ? 'text-[var(--status-error)]' : 'text-[var(--text-primary)]'
              }`}
            >
              {formatDisplayUsd(statusData.hourly_spend_usd)}
            </span>
            <span className="text-xs text-[var(--text-muted)]">
              {hourlyLimit > 0 ? `/ 上限 ${formatDisplayUsd(hourlyLimit)}` : '· 不限预算'}
            </span>
          </div>
        </div>

        <div className="min-w-0 space-y-0.5">
          <div className="text-xs text-[var(--text-muted)]">近 24 小时花费</div>
          <div className="flex flex-wrap items-baseline gap-1.5 font-mono tabular-nums">
            <span
              data-testid="guardrails-daily-spend"
              className={`text-base font-semibold ${
                dailyOver ? 'text-[var(--status-error)]' : 'text-[var(--text-primary)]'
              }`}
            >
              {formatDisplayUsd(statusData.daily_spend_usd)}
            </span>
            <span className="text-xs text-[var(--text-muted)]">
              {dailyLimit > 0 ? `/ 上限 ${formatDisplayUsd(dailyLimit)}` : '· 不限预算'}
            </span>
          </div>
        </div>

        <div className="min-w-0 space-y-0.5">
          <div className="text-xs text-[var(--text-muted)]">累计护栏告警</div>
          <div className="flex flex-wrap items-baseline gap-1.5 font-mono tabular-nums">
            <span
              data-testid="guardrails-alerts-total"
              className={`text-base font-semibold ${
                statusData.alerts_total > 0 ? 'text-[var(--status-warn)]' : 'text-[var(--text-primary)]'
              }`}
            >
              {statusData.alerts_total} 条
            </span>
            <span className="font-sans text-xs text-[var(--text-muted)]">
              {statusData.recent_alerts.length > 0
                ? `· 最近 ${statusData.recent_alerts.length} 条记录`
                : '· 暂无触发'}
            </span>
          </div>
        </div>
      </div>

      {/* Subsection 1: Runaway Guardrails (Loop Detection & USD Budget) */}
      <div className="space-y-3">
        <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
          防失控护栏（死循环检测 &amp; 美元预算）
        </h3>

        <div className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]">
          {/* Loop Detection Controls */}
          <div className="space-y-3 py-3">
            <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between sm:gap-4">
              <div className="min-w-0 space-y-0.5">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-xs font-semibold text-[var(--text-primary)]">Agent 死循环检测</span>
                  <code className="font-mono text-xs text-[var(--text-muted)]">loop_detection_enabled</code>
                </div>
                <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
                  在时间窗口内检测到相同失败请求或重复工具调用达到阈值时立即告警，防止编码代理失控空转烧毁额度。
                </p>
              </div>
              <label className="inline-flex shrink-0 items-center gap-2 pt-0.5 text-xs font-medium text-[var(--text-primary)]">
                <input
                  type="checkbox"
                  aria-label="启用死循环检测"
                  disabled={busy}
                  checked={draft.loopDetectionEnabled}
                  onChange={(e) => updateDraft({ loopDetectionEnabled: e.target.checked })}
                  className="h-4 w-4 accent-[var(--accent-primary)]"
                />
                <span className="min-w-[3.25rem] font-mono text-xs text-[var(--text-secondary)]">
                  {draft.loopDetectionEnabled ? '已开启' : '已关闭'}
                </span>
              </label>
            </div>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
                  <span>重复触发阈值（次）</span>
                  <code className="font-mono text-xs">loop_threshold</code>
                </span>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    type="number"
                    inputMode="numeric"
                    aria-label="死循环触发阈值"
                    aria-invalid={Boolean(validation.fieldErrors.loopThreshold)}
                    min={LOOP_THRESHOLD_MIN}
                    max={LOOP_THRESHOLD_MAX}
                    step={1}
                    disabled={busy}
                    value={draft.loopThresholdInput}
                    onChange={(e) => updateDraft({ loopThresholdInput: e.target.value })}
                    className={[
                      'h-8 w-28 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                      validation.fieldErrors.loopThreshold
                        ? 'border-[var(--status-error)]'
                        : 'border-[var(--border-hairline)]',
                    ].join(' ')}
                  />
                  <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                    范围 {LOOP_THRESHOLD_MIN}–{LOOP_THRESHOLD_MAX} 次
                  </span>
                </div>
                {validation.fieldErrors.loopThreshold && (
                  <div
                    role="alert"
                    data-testid="guardrails-loop-threshold-error"
                    className="text-xs text-[var(--status-error)]"
                  >
                    {validation.fieldErrors.loopThreshold}
                  </div>
                )}
              </label>

              <label className="block space-y-1">
                <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
                  <span>检测时间窗口（秒）</span>
                  <code className="font-mono text-xs">loop_window_seconds</code>
                </span>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    type="number"
                    inputMode="numeric"
                    aria-label="死循环检测窗口（秒）"
                    aria-invalid={Boolean(validation.fieldErrors.loopWindowSeconds)}
                    min={LOOP_WINDOW_MIN}
                    max={LOOP_WINDOW_MAX}
                    step={10}
                    disabled={busy}
                    value={draft.loopWindowSecondsInput}
                    onChange={(e) => updateDraft({ loopWindowSecondsInput: e.target.value })}
                    className={[
                      'h-8 w-28 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                      validation.fieldErrors.loopWindowSeconds
                        ? 'border-[var(--status-error)]'
                        : 'border-[var(--border-hairline)]',
                    ].join(' ')}
                  />
                  <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                    范围 {LOOP_WINDOW_MIN}–{LOOP_WINDOW_MAX} 秒
                  </span>
                </div>
                {validation.fieldErrors.loopWindowSeconds && (
                  <div
                    role="alert"
                    data-testid="guardrails-loop-window-error"
                    className="text-xs text-[var(--status-error)]"
                  >
                    {validation.fieldErrors.loopWindowSeconds}
                  </div>
                )}
              </label>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
              <label className="inline-flex min-w-0 items-center gap-2 text-xs text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  aria-label="死循环硬熔断"
                  disabled={busy}
                  checked={draft.loopHardStop}
                  onChange={(e) => updateDraft({ loopHardStop: e.target.checked })}
                  className="h-4 w-4 shrink-0 accent-[var(--status-warn)]"
                />
                <span className="min-w-0 break-words">
                  触发时返回 HTTP 429 硬熔断，默认仅告警（
                  <code className="font-mono text-xs text-[var(--text-muted)]">loop_hard_stop</code>）
                </span>
              </label>
              <StatusTag
                tone={draft.loopHardStop ? 'warn' : 'neutral'}
                label={draft.loopHardStop ? 'HTTP 429 硬熔断' : '仅记录告警'}
              />
            </div>
          </div>

          {/* USD Budget Controls */}
          <div className="space-y-3 py-3">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
                  <span>每小时美元预算上限 (USD)</span>
                  <code className="font-mono text-xs">hourly_budget_usd</code>
                </span>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    type="number"
                    inputMode="decimal"
                    aria-label="每小时美元预算上限"
                    aria-invalid={Boolean(validation.fieldErrors.hourlyBudget)}
                    min={0}
                    step="0.1"
                    disabled={busy}
                    value={draft.hourlyBudgetInput}
                    onChange={(e) => updateDraft({ hourlyBudgetInput: e.target.value })}
                    placeholder="0"
                    className={[
                      'h-8 w-32 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                      validation.fieldErrors.hourlyBudget
                        ? 'border-[var(--status-error)]'
                        : 'border-[var(--border-hairline)]',
                    ].join(' ')}
                  />
                  <span className="text-xs text-[var(--text-muted)]">0 = 不限</span>
                </div>
                {validation.fieldErrors.hourlyBudget && (
                  <div
                    role="alert"
                    data-testid="guardrails-hourly-budget-error"
                    className="text-xs text-[var(--status-error)]"
                  >
                    {validation.fieldErrors.hourlyBudget}
                  </div>
                )}
              </label>

              <label className="block space-y-1">
                <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
                  <span>每日美元预算上限 (USD)</span>
                  <code className="font-mono text-xs">daily_budget_usd</code>
                </span>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    type="number"
                    inputMode="decimal"
                    aria-label="每日美元预算上限"
                    aria-invalid={Boolean(validation.fieldErrors.dailyBudget)}
                    min={0}
                    step="0.5"
                    disabled={busy}
                    value={draft.dailyBudgetInput}
                    onChange={(e) => updateDraft({ dailyBudgetInput: e.target.value })}
                    placeholder="0"
                    className={[
                      'h-8 w-32 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                      validation.fieldErrors.dailyBudget
                        ? 'border-[var(--status-error)]'
                        : 'border-[var(--border-hairline)]',
                    ].join(' ')}
                  />
                  <span className="text-xs text-[var(--text-muted)]">0 = 不限</span>
                </div>
                {validation.fieldErrors.dailyBudget && (
                  <div
                    role="alert"
                    data-testid="guardrails-daily-budget-error"
                    className="text-xs text-[var(--status-error)]"
                  >
                    {validation.fieldErrors.dailyBudget}
                  </div>
                )}
              </label>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
              <label className="inline-flex min-w-0 items-center gap-2 text-xs text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  aria-label="超预算硬熔断"
                  disabled={busy}
                  checked={draft.budgetHardStop}
                  onChange={(e) => updateDraft({ budgetHardStop: e.target.checked })}
                  className="h-4 w-4 shrink-0 accent-[var(--status-warn)]"
                />
                <span className="min-w-0 break-words">
                  超出美元预算上限时返回 HTTP 429 硬熔断，默认仅告警（
                  <code className="font-mono text-xs text-[var(--text-muted)]">budget_hard_stop</code>）
                </span>
              </label>
              <StatusTag
                tone={draft.budgetHardStop ? 'warn' : 'neutral'}
                label={draft.budgetHardStop ? 'HTTP 429 硬熔断' : '仅记录告警'}
              />
            </div>
          </div>

          {/* Recent Alerts Flat Hairline List (shown only when recent_alerts.length > 0) */}
          {statusData.recent_alerts.length > 0 && (
            <div data-testid="guardrails-recent-alerts" className="space-y-2 py-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-xs font-semibold text-[var(--text-primary)]">
                  最近护栏告警（{statusData.recent_alerts.length}）
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  loading={resettingAlerts}
                  disabled={isOffline || busy}
                  onClick={() => void handleResetAlerts()}
                >
                  <Trash2 className="h-3.5 w-3.5 text-[var(--status-warn)]" aria-hidden="true" />
                  <span>{resettingAlerts ? '清空中…' : '清空告警'}</span>
                </Button>
              </div>

              <div className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]">
                {statusData.recent_alerts.map((alert) => {
                  const isBlocked = String(alert.severity || '').toLowerCase() === 'blocked';
                  const metaText = formatAlertMeta(alert);
                  return (
                    <div
                      key={alert.id}
                      data-testid="guardrail-alert-row"
                      className="space-y-1 py-2 text-xs"
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        <StatusTag
                          tone={isBlocked ? 'error' : 'warn'}
                          label={isBlocked ? '已硬熔断 429' : '告警'}
                        />
                        <span className="font-semibold text-[var(--text-primary)]">
                          {formatAlertKindLabel(alert.kind)}
                        </span>
                        {(alert.protocol || alert.model) && (
                          <code className="min-w-0 break-all font-mono text-xs text-[var(--text-secondary)]">
                            {[alert.protocol, alert.model].filter(Boolean).join(' · ')}
                          </code>
                        )}
                        {metaText && (
                          <span className="font-mono text-xs text-[var(--status-warn)] tabular-nums">
                            {metaText}
                          </span>
                        )}
                        <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                          {alert.timestamp}
                        </span>
                      </div>
                      <div className="min-w-0 break-words text-xs text-[var(--text-secondary)]">
                        {alert.detail}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </div>
      </div>

      {/* Subsection 2: Complexity-Aware Tier Routing (Strictly Opt-In) */}
      <div className="space-y-3 border-t border-[var(--border-hairline)] pt-3.5">
        <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between sm:gap-4">
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <Zap className="h-3.5 w-3.5 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
              <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
                复杂度自动降级小模型（严格显式开启）
              </h3>
              <StatusTag
                tone={draft.tierEnabled ? 'info' : 'neutral'}
                label={draft.tierEnabled ? '已显式开启' : '默认关闭'}
              />
            </div>
          </div>
          <label className="inline-flex shrink-0 items-center gap-2 pt-0.5 text-xs font-medium text-[var(--text-primary)]">
            <input
              type="checkbox"
              aria-label="启用复杂度自动降级小模型"
              disabled={busy}
              checked={draft.tierEnabled}
              onChange={(e) => updateDraft({ tierEnabled: e.target.checked })}
              className="h-4 w-4 accent-[var(--accent-primary)]"
            />
            <span className="min-w-[3.25rem] font-mono text-xs text-[var(--text-secondary)]">
              {draft.tierEnabled ? '已开启' : '已关闭'}
            </span>
          </label>
        </div>

        {/* Crisp Opt-In Safety Warning Note (top/bottom hairline only, zero nested cards) */}
        <div
          role="note"
          data-testid="tier-routing-warning"
          className="flex items-start gap-2 border-t border-b border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-3 py-2 text-xs leading-relaxed text-[var(--status-warn)]"
        >
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>
            默认关闭：仅当显式启用且请求为低复杂度短轮次（无工具链循环）时自动分流至快模型，绝不静默替换主力模型
          </span>
        </div>

        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <label className="block space-y-1">
            <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
              <span>快模型名称</span>
              <code className="font-mono text-xs">fast_model</code>
            </span>
            <input
              type="text"
              aria-label="快模型名称"
              aria-invalid={Boolean(validation.fieldErrors.fastModel)}
              disabled={busy}
              value={draft.fastModel}
              onChange={(e) => updateDraft({ fastModel: e.target.value })}
              placeholder="例如 gpt-4o-mini / claude-haiku-4-5"
              className={[
                'h-8 w-full min-w-0 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]',
                validation.fieldErrors.fastModel
                  ? 'border-[var(--status-error)]'
                  : 'border-[var(--border-hairline)]',
              ].join(' ')}
            />
            {validation.fieldErrors.fastModel && (
              <div
                role="alert"
                data-testid="tier-fast-model-error"
                className="text-xs text-[var(--status-error)]"
              >
                {validation.fieldErrors.fastModel}
              </div>
            )}
          </label>

          <label className="block space-y-1">
            <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
              <span>快模型上游 URL（可选）</span>
              <code className="font-mono text-xs">fast_upstream_url</code>
            </span>
            <input
              type="text"
              aria-label="快模型上游 URL"
              aria-invalid={Boolean(validation.fieldErrors.fastUpstreamUrl)}
              disabled={busy}
              value={draft.fastUpstreamUrl}
              onChange={(e) => updateDraft({ fastUpstreamUrl: e.target.value })}
              placeholder="留空复用当前协议上游"
              className={[
                'h-8 w-full min-w-0 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]',
                validation.fieldErrors.fastUpstreamUrl
                  ? 'border-[var(--status-error)]'
                  : 'border-[var(--border-hairline)]',
              ].join(' ')}
            />
            <span className="block text-xs text-[var(--text-muted)]">
              需与当前上游同源，绝不跨源转发 API Key
            </span>
            {validation.fieldErrors.fastUpstreamUrl && (
              <div
                role="alert"
                data-testid="tier-fast-url-error"
                className="text-xs text-[var(--status-error)]"
              >
                {validation.fieldErrors.fastUpstreamUrl}
              </div>
            )}
          </label>

          <label className="block space-y-1">
            <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-[var(--text-muted)]">
              <span>最大输入 Token 阈值</span>
              <code className="font-mono text-xs">max_prompt_tokens</code>
            </span>
            <div className="flex flex-wrap items-center gap-2">
              <input
                type="number"
                inputMode="numeric"
                aria-label="复杂度降级最大输入 Token"
                aria-invalid={Boolean(validation.fieldErrors.maxPromptTokens)}
                min={TIER_MAX_PROMPT_TOKENS_MIN}
                max={TIER_MAX_PROMPT_TOKENS_MAX}
                step={100}
                disabled={busy}
                value={draft.maxPromptTokensInput}
                onChange={(e) => updateDraft({ maxPromptTokensInput: e.target.value })}
                placeholder={String(TIER_MAX_PROMPT_TOKENS_DEFAULT)}
                className={[
                  'h-8 w-28 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                  validation.fieldErrors.maxPromptTokens
                    ? 'border-[var(--status-error)]'
                    : 'border-[var(--border-hairline)]',
                ].join(' ')}
              />
              <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                {TIER_MAX_PROMPT_TOKENS_MIN}–{TIER_MAX_PROMPT_TOKENS_MAX.toLocaleString()}
              </span>
            </div>
            {validation.fieldErrors.maxPromptTokens && (
              <div
                role="alert"
                data-testid="tier-max-tokens-error"
                className="text-xs text-[var(--status-error)]"
              >
                {validation.fieldErrors.maxPromptTokens}
              </div>
            )}
          </label>
        </div>

        <label className="inline-flex min-w-0 items-center gap-2 text-xs text-[var(--text-secondary)]">
          <input
            type="checkbox"
            aria-label="包含工具调用时跳过降级"
            disabled={busy}
            checked={draft.skipIfToolsUsed}
            onChange={(e) => updateDraft({ skipIfToolsUsed: e.target.checked })}
            className="h-4 w-4 shrink-0 accent-[var(--accent-primary)]"
          />
          <span className="min-w-0 break-words">
            对话包含工具调用记录或强制 tool_choice 时跳过降级，继续使用主力模型（
            <code className="font-mono text-xs text-[var(--text-muted)]">skip_if_tools_used</code>，默认开启）
          </span>
        </label>
      </div>
    </section>
  );
}
