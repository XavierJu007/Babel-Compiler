import { useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  AlertCircle,
  Ban,
  Check,
  CheckCircle2,
  Copy,
  HelpCircle,
  MinusCircle,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  X,
} from 'lucide-react';
import { redactDiagnosticText } from '../../api/client';
import type {
  AuditHistoryEntry,
  BlockReason,
  ProxyLog,
  RequestMetering,
  StageTiming,
  ValidationAttempt,
} from '../../api/types';
import { copyToClipboard } from '../../components/proxy/formatters';
import Button from '../../components/ui/Button';
import DiffViewer from '../../components/ui/DiffViewer';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag, { type StatusTone } from '../../components/ui/StatusTag';
import Tabs, { type TabItem } from '../../components/ui/Tabs';
import { useToast } from '../../components/ui/ToastProvider';
import { useDialogA11y } from '../../components/ui/useDialogA11y';
import { useOptionalDrafts } from '../../runtime/DraftsContext';
import { decisionMeta, explainReason } from '../formatting/reasons';
import { formatStrategyLabel } from '../formatting/strategies';
import {
  formatExactTokens,
  formatMeteringPricingSource,
  formatMeteringSavingsSource,
  formatMeteringTokenSource,
  formatPrecisionLabel,
  formatSignedUsd,
} from '../formatting/tokens';

export type InspectorRecord = (ProxyLog | AuditHistoryEntry) & {
  source?: string;
  created_at?: string;
  original_tokens?: number;
  compiled_tokens?: number;
  saved_tokens?: number;
};

export interface RequestInspectorDrawerProps {
  open: boolean;
  loading: boolean;
  error: string | null;
  record: InspectorRecord | null;
  title?: string;
  ariaLabel?: string;
  onClose: () => void;
  onRetry?: () => void;
}

type InspectorTabId = 'diff' | 'pipeline' | 'metering';

const INSPECTOR_TABS: TabItem<InspectorTabId>[] = [
  { id: 'diff', label: '原文对比' },
  { id: 'pipeline', label: '处理过程' },
  { id: 'metering', label: '计量详情' },
];

function isDryRunRecord(record: InspectorRecord): boolean {
  return (
    record.mode === 'dry_run' ||
    record.decision === 'dry_run' ||
    record.decision === 'dry_run_would_adopt' ||
    record.reason_code === 'dry_run'
  );
}

function isRejectedRecord(record: InspectorRecord): boolean {
  const decision = String(record.decision || '').trim().toLowerCase();
  return decision === 'failed' || decision === 'error';
}

interface StageVisualMeta {
  normalizedStatus: string;
  label: string;
  tone: StatusTone;
  executed: boolean;
}

function resolveStageMeta(st: StageTiming): StageVisualMeta {
  const raw = String(st.status || 'unknown').toLowerCase();
  const explicitExecuted = st.executed;

  if (raw === 'reused_validation') {
    return {
      normalizedStatus: 'reused_validation',
      label: '复用缓存校验',
      tone: 'cache',
      executed: explicitExecuted ?? false,
    };
  }
  if (raw === 'reused_rejection') {
    return {
      normalizedStatus: 'reused_rejection',
      label: '复用缓存拒绝',
      tone: 'warn',
      executed: explicitExecuted ?? false,
    };
  }
  if (raw === 'not_applicable') {
    return {
      normalizedStatus: 'not_applicable',
      label: '不适用',
      tone: 'neutral',
      executed: false,
    };
  }
  if (raw === 'skipped') {
    return {
      normalizedStatus: 'skipped',
      label: '已跳过',
      tone: 'neutral',
      executed: false,
    };
  }
  if (raw === 'failed') {
    return {
      normalizedStatus: 'failed',
      label: '失败',
      tone: 'error',
      executed: explicitExecuted ?? true,
    };
  }
  if (raw === 'fallback') {
    return {
      normalizedStatus: 'fallback',
      label: '已回退',
      tone: 'degraded',
      executed: explicitExecuted ?? true,
    };
  }
  if (raw === 'unknown') {
    return {
      normalizedStatus: 'unknown',
      label: '未知',
      tone: 'neutral',
      executed: false,
    };
  }
  if (raw === 'passed' || raw === 'ok') {
    // R2-P1-05: Never render a green checkmark for an unexecuted stage!
    if (explicitExecuted === false) {
      return {
        normalizedStatus: 'not_applicable',
        label: '未执行',
        tone: 'neutral',
        executed: false,
      };
    }
    return {
      normalizedStatus: 'passed',
      label: '已通过',
      tone: 'ok',
      executed: true,
    };
  }
  return {
    normalizedStatus: 'unknown',
    label: st.status || '未知',
    tone: 'neutral',
    executed: explicitExecuted ?? false,
  };
}

function formatStageMethodLabel(method?: string): string {
  return formatStrategyLabel(method);
}

function formatFinalDisposition(disposition?: string): { label: string; tone: StatusTone } | null {
  switch (String(disposition || '').toLowerCase()) {
    case 'adopted_after_repair':
      return { label: '修复后采用', tone: 'ok' };
    case 'adopted':
      return { label: '已采用', tone: 'ok' };
    case 'fallback_original':
      return { label: '回退原文', tone: 'degraded' };
    case 'dry_run_would_adopt':
      return { label: 'Dry-Run 预计采用', tone: 'warn' };
    case 'reused_validation':
      return { label: '复用缓存校验', tone: 'cache' };
    case 'reused_rejection':
      return { label: '复用缓存拒绝', tone: 'warn' };
    case 'not_applicable':
      return { label: '不适用', tone: 'neutral' };
    default:
      return disposition ? { label: disposition, tone: 'neutral' } : null;
  }
}

function formatAttemptStep(att: ValidationAttempt): { label: string; tone: StatusTone } {
  const status = String(att.status || '').toLowerCase();
  const method = String(att.method || '').toLowerCase();
  if (status === 'repaired' || method === 'literal_repair') {
    return {
      label: method === 'literal_repair' ? '自动字面量修复' : formatStageMethodLabel(att.method),
      tone: 'info',
    };
  }
  if (status === 'reused_validation') {
    return {
      label: att.attempt > 0 ? `尝试 #${att.attempt} 复用缓存校验` : '复用缓存校验',
      tone: 'cache',
    };
  }
  if (status === 'reused_rejection') {
    return {
      label: att.attempt > 0 ? `尝试 #${att.attempt} 复用缓存拒绝` : '复用缓存拒绝',
      tone: 'warn',
    };
  }
  if (status === 'failed') {
    return { label: `尝试 #${att.attempt} 未通过`, tone: 'error' };
  }
  if (status === 'passed') {
    return { label: `尝试 #${att.attempt} 通过`, tone: 'ok' };
  }
  return { label: `尝试 #${att.attempt} (${att.status})`, tone: 'neutral' };
}

function formatAttemptTrail(attempts?: ValidationAttempt[]): string | null {
  if (!Array.isArray(attempts) || attempts.length === 0) return null;
  const allPlainPassed =
    attempts.length > 6 &&
    attempts.every(
      (att) =>
        String(att.status || '').toLowerCase() === 'passed' &&
        String(att.method || '').toLowerCase() !== 'literal_repair',
    );
  if (allPlainPassed) {
    const firstAttempt = attempts[0]?.attempt;
    const lastAttempt = attempts[attempts.length - 1]?.attempt;
    const rangeText =
      typeof firstAttempt === 'number' &&
      typeof lastAttempt === 'number' &&
      firstAttempt > 0 &&
      lastAttempt >= firstAttempt
        ? `（#${firstAttempt}–#${lastAttempt}）`
        : '';
    return `共 ${attempts.length} 次校验全部通过${rangeText}`;
  }
  return attempts.map((att) => formatAttemptStep(att).label).join(' → ');
}

function formatDurationMs(durationMs?: number): string {
  if (!(typeof durationMs === 'number' && durationMs > 0)) {
    return '—';
  }
  if (durationMs < 10) {
    return `${durationMs.toFixed(2)} ms`;
  }
  if (durationMs < 100) {
    return `${durationMs.toFixed(1)} ms`;
  }
  return `${Math.round(durationMs)} ms`;
}

function formatStageDuration(st: StageTiming, meta: StageVisualMeta): string {
  if (!meta.executed) {
    return '—';
  }
  return formatDurationMs(st.duration_ms);
}

type StageCategory = 'local_fast' | 'llm_compile' | 'validate_repair' | 'upstream';

interface WaterfallRow {
  stage: StageTiming;
  meta: StageVisualMeta;
  category: StageCategory;
  barColor: string;
  hasMeasuredDuration: boolean;
  startMs: number;
  durationMs: number;
  leftPct: number;
  widthPct: number;
}

function classifyStageCategory(st: StageTiming, meta: StageVisualMeta): StageCategory {
  const name = String(st.name || '').toLowerCase();
  const method = String(st.method || '').toLowerCase();
  if (name.includes('upstream')) return 'upstream';
  if (
    name.includes('validate') ||
    name.includes('schema') ||
    name.includes('repair') ||
    name.includes('guard') ||
    method.includes('repair') ||
    method.includes('guard') ||
    method.includes('blind') ||
    method.includes('compare')
  ) {
    return 'validate_repair';
  }
  if (
    name.includes('llm') ||
    name === 'compile' ||
    method.includes('llm_compile') ||
    method.includes('llm_parallel') ||
    method === 'deep'
  ) {
    return 'llm_compile';
  }
  if (meta.executed && typeof st.duration_ms === 'number' && st.duration_ms > 0 && st.duration_ms < 1) {
    return 'local_fast';
  }
  return 'local_fast';
}

function resolveWaterfallBarColor(category: StageCategory, meta: StageVisualMeta): string {
  if (meta.normalizedStatus === 'failed') return 'var(--status-error)';
  if (meta.normalizedStatus === 'fallback') return 'var(--status-degraded)';
  if (meta.normalizedStatus === 'reused_rejection') return 'var(--status-warn)';
  if (meta.normalizedStatus === 'reused_validation') return 'var(--status-cache)';
  switch (category) {
    case 'local_fast':
      return 'var(--status-local)';
    case 'llm_compile':
      return 'var(--status-cache)';
    case 'validate_repair':
      return 'var(--status-ok)';
    case 'upstream':
      return 'var(--accent-primary)';
  }
}

function buildWaterfallRows(
  stages: StageTiming[],
  totalElapsedMs?: number,
): { rows: WaterfallRow[]; totalMs: number } {
  let cursorMs = 0;
  const prelim = stages.map((stage) => {
    const meta = resolveStageMeta(stage);
    const category = classifyStageCategory(stage, meta);
    const barColor = resolveWaterfallBarColor(category, meta);
    const hasMeasuredDuration =
      meta.executed &&
      typeof stage.duration_ms === 'number' &&
      Number.isFinite(stage.duration_ms) &&
      stage.duration_ms > 0;
    const hasExplicitOffset =
      typeof stage.start_offset_ms === 'number' &&
      Number.isFinite(stage.start_offset_ms) &&
      stage.start_offset_ms >= 0;

    let startMs = 0;
    const durationMs = hasMeasuredDuration ? stage.duration_ms : 0;
    if (meta.executed) {
      startMs = hasExplicitOffset ? stage.start_offset_ms! : cursorMs;
      cursorMs = Math.max(cursorMs, startMs + durationMs);
    }

    return {
      stage,
      meta,
      category,
      barColor,
      hasMeasuredDuration,
      startMs,
      durationMs,
    };
  });

  const maxStageEnd = prelim.reduce(
    (max, item) => (item.hasMeasuredDuration ? Math.max(max, item.startMs + item.durationMs) : max),
    0,
  );
  const elapsed =
    typeof totalElapsedMs === 'number' && Number.isFinite(totalElapsedMs) && totalElapsedMs > 0
      ? totalElapsedMs
      : 0;
  const totalMs = Math.max(elapsed, maxStageEnd);

  const rows: WaterfallRow[] = prelim.map((item) => {
    if (!item.hasMeasuredDuration || totalMs <= 0) {
      return { ...item, leftPct: 0, widthPct: 0 };
    }
    const leftPct = Math.min(98.5, Math.max(0, (item.startMs / totalMs) * 100));
    const rawWidthPct = (item.durationMs / totalMs) * 100;
    const widthPct = Math.min(100 - leftPct, Math.max(1.5, rawWidthPct));
    return { ...item, leftPct, widthPct };
  });

  return { rows, totalMs };
}

type RoleBucketKey = 'system' | 'tools' | 'tool_result' | 'history' | 'user' | 'other';

interface RoleTokenDeltaItem {
  key: RoleBucketKey;
  label: string;
  color: string;
  origTokens: number;
  savedTokens: number;
  sharePct: number;
  savedPct: number;
}

const ROLE_BUCKET_ORDER: RoleBucketKey[] = ['system', 'tools', 'tool_result', 'history', 'user', 'other'];

const ROLE_BUCKET_META: Record<RoleBucketKey, { label: string; color: string }> = {
  system: { label: 'system', color: 'var(--accent-primary)' },
  tools: { label: 'tools', color: 'var(--status-cache)' },
  tool_result: { label: 'tool_result', color: 'var(--status-local)' },
  history: { label: 'history', color: 'var(--status-warn)' },
  user: { label: 'user', color: 'var(--status-ok)' },
  other: { label: 'other', color: 'var(--text-muted)' },
};

function normalizeRoleBucket(rawRole?: string): RoleBucketKey {
  const r = String(rawRole || '').trim().toLowerCase();
  if (!r) return 'other';
  if (r === 'system' || r === 'developer' || r === 'instructions' || r.startsWith('system')) return 'system';
  if (
    r === 'tools' ||
    r.startsWith('tool:') ||
    r.startsWith('tools') ||
    r.includes('tool_schema') ||
    r.includes('tool_def')
  ) {
    return 'tools';
  }
  if (r === 'tool_result' || r === 'tool_results' || r === 'tool' || r.includes('tool_result')) {
    return 'tool_result';
  }
  if (r === 'history' || r === 'assistant' || r.includes('history')) return 'history';
  if (r === 'user' || r.startsWith('user')) return 'user';
  return 'other';
}

function aggregateRoleTokenDeltas(blockReasons?: BlockReason[]): {
  items: RoleTokenDeltaItem[];
  totalOrig: number;
  totalSaved: number;
} {
  if (!Array.isArray(blockReasons) || blockReasons.length === 0) {
    return { items: [], totalOrig: 0, totalSaved: 0 };
  }

  const totals = new Map<RoleBucketKey, { orig: number; saved: number }>();
  for (const br of blockReasons) {
    const orig = typeof br.orig_tokens === 'number' && Number.isFinite(br.orig_tokens) && br.orig_tokens > 0 ? br.orig_tokens : 0;
    const saved =
      typeof br.saved_tokens === 'number' && Number.isFinite(br.saved_tokens) && br.saved_tokens > 0 ? br.saved_tokens : 0;
    if (orig <= 0 && saved <= 0) continue;
    const key = normalizeRoleBucket(br.role);
    const prev = totals.get(key) ?? { orig: 0, saved: 0 };
    prev.orig += orig;
    prev.saved += saved;
    totals.set(key, prev);
  }

  if (totals.size === 0) {
    return { items: [], totalOrig: 0, totalSaved: 0 };
  }

  let totalOrig = 0;
  let totalSaved = 0;
  for (const val of totals.values()) {
    totalOrig += val.orig;
    totalSaved += val.saved;
  }

  const denominator = totalOrig > 0 ? totalOrig : Math.max(1, totalSaved);
  const items: RoleTokenDeltaItem[] = [];
  for (const key of ROLE_BUCKET_ORDER) {
    const val = totals.get(key);
    if (!val) continue;
    const weight = totalOrig > 0 ? val.orig : val.saved;
    const meta = ROLE_BUCKET_META[key];
    items.push({
      key,
      label: meta.label,
      color: meta.color,
      origTokens: val.orig,
      savedTokens: val.saved,
      sharePct: Math.max(2, (weight / denominator) * 100),
      savedPct: val.orig > 0 ? Math.min(100, (val.saved / val.orig) * 100) : 0,
    });
  }

  return { items, totalOrig, totalSaved };
}

function deriveStages(record: InspectorRecord): StageTiming[] {
  if (Array.isArray(record.stages) && record.stages.length > 0) {
    return record.stages;
  }
  // R2-P1-05 & S7-UI-03: Legacy fallback without backend StageObservations — never fabricate fake ms
  // or green checkmarks for unexecuted semantic validation or warmup rejections!
  const decision = String(record.decision || '');
  const rawValidationMethod = String(record.validation_method || '').trim().toLowerCase();
  const hasValidationMethod = Boolean(rawValidationMethod && rawValidationMethod !== 'none');
  const isWarmupRejected =
    String(record.strategy || '').trim().toLowerCase() === 'warmup_rejected' ||
    String(record.reason_code || '').trim().toLowerCase() === 'warmup_cooldown';
  const isRejected = isRejectedRecord(record) || isWarmupRejected;
  const stages: StageTiming[] = [
    { name: 'extract', label: '提取文本块', executed: true, status: 'unknown', duration_ms: 0, detail: '历史记录未采集阶段耗时' },
    {
      name: 'local_compress',
      label: '本地确定性压缩',
      executed: decision === 'local_fast',
      status: decision === 'local_fast' ? 'passed' : 'unknown',
      duration_ms: 0,
    },
    {
      name: 'cache',
      label: record.cache_hit ? '命中编译缓存' : '编译缓存查询',
      executed: Boolean(record.cache_hit),
      status: record.cache_hit ? 'passed' : 'unknown',
      duration_ms: 0,
    },
    {
      name: 'validate',
      label: hasValidationMethod
        ? `结构与语义校验 (${formatStageMethodLabel(record.validation_method)})`
        : '结构与语义校验',
      executed: isRejected || hasValidationMethod,
      status: isRejected
        ? 'failed'
        : record.cache_hit
          ? 'reused_validation'
          : hasValidationMethod
            ? 'passed'
            : rawValidationMethod === 'none'
              ? 'skipped'
              : 'unknown',
      method: hasValidationMethod ? record.validation_method : undefined,
      duration_ms: 0,
    },
  ];

  if (record.source !== 'compile') {
    stages.push({
      name: 'upstream',
      label: record.upstream_status
        ? `上游请求完成 (HTTP ${record.upstream_status})`
        : '上游转发',
      executed: Boolean(record.upstream_status) || decision === 'upstream_error',
      status:
        decision === 'upstream_error' || (record.upstream_status !== undefined && record.upstream_status >= 400)
          ? 'failed'
          : record.upstream_status
            ? 'passed'
            : 'unknown',
      duration_ms: 0,
    });
  }

  return stages;
}

function deriveMetering(record: InspectorRecord): RequestMetering {
  const rejected = isRejectedRecord(record);
  if (record.metering) {
    if (!rejected) return record.metering;
    const orig = Number(record.metering.original_tokens ?? record.original_tokens ?? record.est_orig_tokens ?? 0);
    const candidate =
      typeof record.metering.candidate_tokens === 'number' && record.metering.candidate_tokens > 0
        ? record.metering.candidate_tokens
        : typeof record.compiled_tokens === 'number' && record.compiled_tokens > 0
          ? record.compiled_tokens
          : record.metering.sent_tokens;
    return {
      ...record.metering,
      sent_tokens: orig,
      saved_tokens: 0,
      candidate_tokens: candidate,
      gross_saved_usd: 0,
    };
  }
  const orig = Number(record.original_tokens ?? record.est_orig_tokens ?? 0);
  const saved = Number(record.saved_tokens ?? 0);
  const dryRun = isDryRunRecord(record);
  if (rejected) {
    const candidate =
      typeof record.compiled_tokens === 'number' && record.compiled_tokens > 0
        ? record.compiled_tokens
        : orig;
    return {
      original_tokens: orig,
      sent_tokens: orig,
      saved_tokens: 0,
      candidate_tokens: candidate,
      upstream_prompt_tokens: record.real_prompt_tokens,
      compiler_input_tokens: 0,
      compiler_output_tokens: 0,
      validator_input_tokens: 0,
      validator_output_tokens: 0,
      precision: record.measurement_kind === 'exact' ? 'exact' : 'estimated',
      pricing_available: false,
      gross_saved_usd: 0,
      compiler_cost_usd: 0,
      validator_cost_usd: 0,
      net_saved_usd: 0,
      potential_gross_saved_usd: null,
      potential_net_saved_usd: null,
    };
  }
  const sent = dryRun
    ? orig
    : typeof record.compiled_tokens === 'number'
      ? record.compiled_tokens
      : typeof record.real_prompt_tokens === 'number'
        ? record.real_prompt_tokens
        : Math.max(0, orig - saved);
  const candidate = dryRun
    ? typeof record.compiled_tokens === 'number' && record.compiled_tokens > 0
      ? record.compiled_tokens
      : Math.max(0, orig - saved)
    : sent;
  return {
    original_tokens: orig,
    sent_tokens: sent,
    saved_tokens: saved > 0 ? saved : Math.max(0, orig - candidate),
    candidate_tokens: candidate,
    upstream_prompt_tokens: record.real_prompt_tokens,
    compiler_input_tokens: 0,
    compiler_output_tokens: 0,
    validator_input_tokens: 0,
    validator_output_tokens: 0,
    precision: record.measurement_kind === 'exact' ? 'exact' : 'estimated',
    pricing_available: false,
    gross_saved_usd: 0,
    compiler_cost_usd: 0,
    validator_cost_usd: 0,
    net_saved_usd: 0,
    potential_gross_saved_usd: null,
    potential_net_saved_usd: null,
  };
}

function deriveWhyBullets(
  record: InspectorRecord,
  explanation: ReturnType<typeof explainReason>,
  metering: RequestMetering,
  dryRun: boolean,
): string[] {
  if (Array.isArray(record.why_adopted) && record.why_adopted.length > 0) {
    return record.why_adopted;
  }
  const bullets: string[] = [];
  if (explanation.adopted && !dryRun) {
    if (record.cache_hit) {
      bullets.push('命中已验证的语义编译缓存，零额外编译调用开销');
    } else if (record.decision === 'local_fast') {
      bullets.push('通过本地确定性规则压实重复结构，无外部模型调用');
    } else {
      bullets.push('原文包含可压实指令或重复上下文，语义编译结果通过门禁校验');
    }
    if (record.validation_method && record.validation_method.trim().toLowerCase() !== 'none') {
      bullets.push(
        record.validation_method === 'schema_structural_guards'
          ? '校验方式：工具 Schema 结构保护（仅验证工具 Schema 结构完整性，未运行文本字面量/语义审计）'
          : record.validation_method === 'duplicate_backref'
            ? '校验方式：重复引用去重（内容哈希一致，未运行语义审计）'
            : `校验方式：${formatStageMethodLabel(record.validation_method)}（字面量与数值约束完整）`,
      );
    }
    if (metering.original_tokens > 0 && metering.saved_tokens > 0) {
      const pct = ((metering.saved_tokens / metering.original_tokens) * 100).toFixed(1);
      bullets.push(`Token 数量减少 ${formatExactTokens(metering.saved_tokens)}（-${pct}%）`);
    } else if (record.ratio) {
      bullets.push(`压缩变化：${record.ratio}`);
    }
  } else {
    bullets.push(explanation.detail);
    if (record.reason && record.reason !== explanation.detail) {
      bullets.push(`原始记录：${record.reason}`);
    }
    if (dryRun) {
      bullets.push('Dry-Run 模式仅测算不改写，原文已完整透传给上游。可随时在 Dry-Run 实验室选择「启用实时压缩」。');
    }
  }
  return bullets;
}

export default function RequestInspectorDrawer({
  open,
  loading,
  error,
  record,
  title = '请求详情',
  ariaLabel = '请求详情检查器',
  onClose,
  onRetry,
}: RequestInspectorDrawerProps) {
  const { pushToast } = useToast();
  const drafts = useOptionalDrafts();
  const [activeTab, setActiveTab] = useState<InspectorTabId>('diff');
  const [copied, setCopied] = useState(false);
  const drawerRef = useRef<HTMLElement>(null);
  const copyTimerRef = useRef<number | null>(null);

  useDialogA11y({ open, containerRef: drawerRef, onClose });

  useEffect(() => {
    setCopied(false);
    setActiveTab('diff');
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, [record?.id, open]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const hasRealStages = useMemo(
    () => Boolean(record && Array.isArray(record.stages) && record.stages.length > 0),
    [record],
  );
  const stages = useMemo(() => (record ? deriveStages(record) : []), [record]);
  const waterfall = useMemo(() => buildWaterfallRows(stages, record?.elapsed_ms), [record?.elapsed_ms, stages]);
  const roleTokenDeltas = useMemo(() => aggregateRoleTokenDeltas(record?.block_reasons), [record?.block_reasons]);
  const metering = useMemo(() => (record ? deriveMetering(record) : null), [record]);
  const dryRun = useMemo(() => (record ? isDryRunRecord(record) : false), [record]);
  const rejected = useMemo(() => (record ? isRejectedRecord(record) : false), [record]);
  const explanation = useMemo(
    () =>
      record
        ? explainReason({
            reason_code: record.reason_code,
            reason_label: record.reason_label,
            reason_detail: record.reason_detail,
            reason: record.reason,
            decision: record.decision,
            cache_hit: record.cache_hit,
          })
        : null,
    [record],
  );
  const whyBullets = useMemo(
    () => (record && explanation && metering ? deriveWhyBullets(record, explanation, metering, dryRun) : []),
    [dryRun, explanation, metering, record],
  );

  if (!open) return null;

  const meta = decisionMeta(record?.decision, record?.cache_hit);
  const precisionInfo = formatPrecisionLabel(metering?.precision || record?.measurement_kind);
  const candidateTokens =
    metering && typeof metering.candidate_tokens === 'number' && metering.candidate_tokens > 0
      ? metering.candidate_tokens
      : metering && dryRun
        ? Math.max(0, metering.original_tokens - metering.saved_tokens)
        : (metering?.sent_tokens ?? 0);

  const savedPct =
    metering && metering.original_tokens > 0 && metering.saved_tokens > 0
      ? ((metering.saved_tokens / metering.original_tokens) * 100).toFixed(1)
      : null;

  const isMixedMeteringMismatch =
    !dryRun &&
    metering !== null &&
    String(metering.precision || '').toLowerCase() === 'mixed' &&
    metering.original_tokens > 0 &&
    metering.original_tokens - metering.sent_tokens !== metering.saved_tokens;
  const heroPrimaryAfterTokens = isMixedMeteringMismatch
    ? Math.max(0, metering.original_tokens - metering.saved_tokens)
    : (metering?.sent_tokens ?? 0);

  // A-P2-05: On Dry-Run requests, read dedicated potential USD fields and show N/A when pricing is unavailable.
  const hasDryRunPotentialPricing =
    dryRun &&
    metering !== null &&
    metering.pricing_available !== false &&
    typeof metering.potential_gross_saved_usd === 'number' &&
    Number.isFinite(metering.potential_gross_saved_usd);
  const potentialGrossUsd = hasDryRunPotentialPricing ? metering!.potential_gross_saved_usd! : null;
  const potentialNetUsd =
    hasDryRunPotentialPricing &&
    typeof metering!.potential_net_saved_usd === 'number' &&
    Number.isFinite(metering!.potential_net_saved_usd)
      ? metering!.potential_net_saved_usd!
      : null;

  const handleCopyDiag = async () => {
    if (!record) return;
    const payload = redactDiagnosticText(
      JSON.stringify(
        {
          id: record.id,
          request_id: record.request_id || '',
          timestamp: record.created_at || record.timestamp,
          client_name: record.client_name || '',
          protocol: record.protocol,
          upstream_model: record.upstream_model || '',
          role: record.role,
          mode: record.mode || (dryRun ? 'dry_run' : 'live'),
          decision: record.decision || '',
          reason_code: explanation?.code || '',
          reason_label: explanation?.label || '',
          strategy: record.strategy || '',
          validation_method: record.validation_method || '',
          upstream_status: record.upstream_status ?? null,
          elapsed_ms: record.elapsed_ms ?? null,
          ratio: record.ratio || '',
          metering,
          stages,
          block_reasons: record.block_reasons || [],
          reason: redactDiagnosticText(record.reason || ''),
          original: redactDiagnosticText(record.original || ''),
          compiled: redactDiagnosticText(record.compiled || ''),
        },
        null,
        2,
      ),
    );
    const ok = await copyToClipboard(payload);
    if (ok) {
      setCopied(true);
      pushToast({ title: `已复制 ${record.id} 脱敏诊断 JSON`, tone: 'ok' });
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1800);
    } else {
      pushToast({ title: '复制脱敏诊断失败', tone: 'error' });
    }
  };

  const canSimulateInCompiler = Boolean(record && record.original && record.original.trim().length > 0);

  const handleSimulateInCompiler = () => {
    if (!record || !record.original) return;
    try {
      sessionStorage.setItem('babel:compiler_open_compare', '1');
    } catch {
      // Ignore storage access errors in restricted contexts.
    }
    drafts?.setCompilerInput(record.original);
    onClose();
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('babel:navigate-tab', { detail: 'compiler' }));
    }
  };

  const renderStageIcon = (stageMeta: StageVisualMeta) => {
    switch (stageMeta.normalizedStatus) {
      case 'passed':
        return <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-[var(--status-ok)]" aria-hidden="true" />;
      case 'failed':
        return <AlertCircle className="h-3.5 w-3.5 shrink-0 text-[var(--status-error)]" aria-hidden="true" />;
      case 'reused_validation':
        return <ShieldCheck className="h-3.5 w-3.5 shrink-0 text-[var(--status-cache)]" aria-hidden="true" />;
      case 'reused_rejection':
        return <ShieldAlert className="h-3.5 w-3.5 shrink-0 text-[var(--status-warn)]" aria-hidden="true" />;
      case 'not_applicable':
        return <Ban className="h-3.5 w-3.5 shrink-0 text-[var(--text-faint)]" aria-hidden="true" />;
      case 'fallback':
        return <RotateCcw className="h-3.5 w-3.5 shrink-0 text-[var(--status-degraded)]" aria-hidden="true" />;
      case 'unknown':
        return <HelpCircle className="h-3.5 w-3.5 shrink-0 text-[var(--text-faint)]" aria-hidden="true" />;
      default:
        return <MinusCircle className="h-3.5 w-3.5 shrink-0 text-[var(--text-faint)]" aria-hidden="true" />;
    }
  };

  const content = (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-black/55 backdrop-blur-[1px]"
      onClick={onClose}
    >
      <aside
        ref={drawerRef}
        role="dialog"
        aria-modal="true"
        aria-label={ariaLabel}
        data-testid="request-inspector-drawer"
        onClick={(e) => e.stopPropagation()}
        className="flex h-full w-full max-w-4xl flex-col border-l border-[var(--border-hairline)] bg-[var(--bg-surface)]"
        style={{ boxShadow: 'var(--shadow-popover)' }}
      >
        {/* Drawer Header */}
        <div className="flex items-start justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-3">
          <div className="flex min-w-0 flex-1 flex-wrap items-start justify-between gap-2.5">
            <div className="min-w-0 space-y-0.5">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">{title}</h2>
                {record && <StatusTag tone={meta.tone} label={meta.label} />}
                {record?.cache_hit && <StatusTag tone="cache" label="缓存命中" />}
              </div>
              {record && (
                <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                  <span>{record.client_name || record.protocol || 'proxy'}</span>
                  <span>·</span>
                  <span>{record.created_at || record.timestamp || '—'}</span>
                  {record.upstream_model && (
                    <>
                      <span>·</span>
                      <span className="text-[var(--text-secondary)]">{record.upstream_model}</span>
                    </>
                  )}
                  <span>·</span>
                  <span className="max-w-full truncate">{record.id}</span>
                </div>
              )}
            </div>

            {record && (
              <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                {canSimulateInCompiler && (
                  <Button size="sm" variant="secondary" onClick={handleSimulateInCompiler}>
                    <Sparkles className="h-3 w-3 text-[var(--accent-fg)]" aria-hidden="true" />
                    <span>在编译台模拟策略</span>
                  </Button>
                )}
                <Button size="sm" variant="secondary" onClick={() => void handleCopyDiag()}>
                  {copied ? (
                    <>
                      <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                      <span className="text-[var(--status-ok)]">已复制</span>
                    </>
                  ) : (
                    <>
                      <Copy className="h-3 w-3" aria-hidden="true" />
                      <span>复制脱敏诊断</span>
                    </>
                  )}
                </Button>
              </div>
            )}
          </div>

          <Button
            size="sm"
            variant="ghost"
            onClick={onClose}
            aria-label="关闭详情抽屉"
            className="shrink-0"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </Button>
        </div>

        {/* Drawer Body */}
        <div className="flex-1 space-y-4 overflow-y-auto p-4">
          {loading ? (
            <Skeleton lines={6} />
          ) : error ? (
            <div
              role="alert"
              className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2.5 text-xs text-[var(--status-error)]"
            >
              <span>{error}</span>
              {onRetry && (
                <Button size="sm" variant="secondary" onClick={onRetry}>
                  重试
                </Button>
              )}
            </div>
          ) : record && metering && explanation ? (
            <>
              {/* Hero Token Delta Summary — R2-P2-07 strictly distinguishes Dry-Run vs Live! */}
              <div
                data-testid={dryRun ? 'inspector-dry-run-hero' : 'inspector-live-hero'}
                className="flex flex-wrap items-center justify-between gap-3 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-4 py-3"
              >
                {dryRun ? (
                  <div className="space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-base font-semibold text-[var(--status-warn)]">
                        Dry-Run · 原文已透传
                      </span>
                      {typeof record.elapsed_ms === 'number' && (
                        <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                          · 耗时 {record.elapsed_ms} ms
                        </span>
                      )}
                      {typeof record.upstream_status === 'number' && record.upstream_status > 0 && (
                        <span
                          className={`font-mono text-xs tabular-nums ${
                            record.upstream_status >= 400
                              ? 'text-[var(--status-error)]'
                              : 'text-[var(--text-muted)]'
                          }`}
                        >
                          · HTTP {record.upstream_status}
                        </span>
                      )}
                    </div>
                    <div className="grid grid-cols-1 gap-x-6 gap-y-0.5 font-mono text-xs tabular-nums sm:grid-cols-2">
                      <div className="text-[var(--text-secondary)]">
                        实际发送：{formatExactTokens(metering.original_tokens)} →{' '}
                        {formatExactTokens(metering.sent_tokens)} Token
                      </div>
                      <div className="text-[var(--text-primary)]">
                        候选测算：{formatExactTokens(metering.original_tokens)} →{' '}
                        {formatExactTokens(candidateTokens)} Token
                      </div>
                    </div>
                    <div className="font-mono text-xs font-medium text-[var(--status-warn)] tabular-nums">
                      {metering.saved_tokens > 0
                        ? `潜在可省 ${formatExactTokens(metering.saved_tokens)} Token${savedPct ? ` · ${savedPct}%` : ''}`
                        : '潜在可省 0 Token（保持原文）'}
                    </div>
                  </div>
                ) : (
                  <div>
                    <div className="font-mono text-xl font-semibold text-[var(--text-primary)] tabular-nums">
                      {metering.original_tokens > 0 ? (
                        <>
                          {formatExactTokens(metering.original_tokens)} → {formatExactTokens(heroPrimaryAfterTokens)} Token
                        </>
                      ) : (
                        <span>{record.ratio || explanation.label}</span>
                      )}
                    </div>
                    {isMixedMeteringMismatch && (
                      <div
                        data-testid="inspector-mixed-upstream-sent"
                        className="mt-0.5 font-mono text-xs text-[var(--text-muted)] tabular-nums"
                      >
                        上游实报发送 {formatExactTokens(metering.sent_tokens)} Token
                      </div>
                    )}
                    <div className="mt-1 flex flex-wrap items-center gap-2 font-mono text-xs tabular-nums">
                      {rejected ? (
                        <span className="text-[var(--text-muted)]">
                          校验未通过 · 节省 0 Token
                          {candidateTokens > 0 && candidateTokens < metering.original_tokens
                            ? `（未采纳候选 ${formatExactTokens(candidateTokens)} Token）`
                            : ''}
                        </span>
                      ) : metering.saved_tokens > 0 ? (
                        <span className="text-[var(--status-ok)]">
                          节省 {formatExactTokens(metering.saved_tokens)} Token
                          {savedPct ? ` · ${savedPct}%` : record.ratio ? ` · ${record.ratio}` : ''}
                        </span>
                      ) : (
                        <span className="text-[var(--text-muted)]">{explanation.label}</span>
                      )}
                      {typeof record.elapsed_ms === 'number' && (
                        <span className="text-[var(--text-muted)]">· 耗时 {record.elapsed_ms} ms</span>
                      )}
                      {typeof record.upstream_status === 'number' && record.upstream_status > 0 && (
                        <span
                          className={
                            record.upstream_status >= 400
                              ? 'text-[var(--status-error)]'
                              : 'text-[var(--text-muted)]'
                          }
                        >
                          · HTTP {record.upstream_status}
                        </span>
                      )}
                    </div>
                  </div>
                )}

                <div className="flex flex-wrap items-center gap-1.5">
                  <StatusTag tone={precisionInfo.tone} label={precisionInfo.label} />
                  {record.strategy && <StatusTag tone="neutral" label={`策略 ${formatStageMethodLabel(record.strategy)}`} />}
                  <StatusTag tone="neutral" label={`角色 ${record.role || 'prompt'}`} />
                </div>
              </div>

              {/* Evidence-Driven Pipeline Waterfall Timeline (R2-P1-05 + H1 Waterfall) */}
              <div
                data-testid="inspector-stage-checklist"
                className="space-y-2 border-t border-b border-[var(--border-subtle)] py-3"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="text-xs font-semibold text-[var(--text-primary)]">
                    {hasRealStages ? '请求处理过程（真实阶段观测）' : '请求处理过程（由审计字段推断）'}
                  </div>
                  <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                    <span className="inline-flex items-center gap-1">
                      <span className="h-2 w-2 rounded-[2px] bg-[var(--status-local)]" aria-hidden="true" />
                      <span>本地快路径</span>
                    </span>
                    <span className="inline-flex items-center gap-1">
                      <span className="h-2 w-2 rounded-[2px] bg-[var(--status-cache)]" aria-hidden="true" />
                      <span>LLM 编译</span>
                    </span>
                    <span className="inline-flex items-center gap-1">
                      <span className="h-2 w-2 rounded-[2px] bg-[var(--status-ok)]" aria-hidden="true" />
                      <span>校验/修复</span>
                    </span>
                    <span className="inline-flex items-center gap-1">
                      <span className="h-2 w-2 rounded-[2px] bg-[var(--accent-primary)]" aria-hidden="true" />
                      <span>上游转发</span>
                    </span>
                    {waterfall.totalMs > 0 && (
                      <span data-testid="waterfall-axis-total" className="text-[var(--text-secondary)]">
                        0 ms — {formatDurationMs(waterfall.totalMs)}
                      </span>
                    )}
                  </div>
                </div>
                <div className="space-y-1.5">
                  {waterfall.rows.map((row, idx) => {
                    const { stage: st, meta: stMeta } = row;
                    const durationText = formatStageDuration(st, stMeta);
                    const attemptTrail = formatAttemptTrail(st.attempts);
                    const rawDisposition = formatFinalDisposition(st.final_disposition);
                    const disposition =
                      rawDisposition && rawDisposition.label !== stMeta.label ? rawDisposition : null;
                    const methodLabel = st.method ? formatStageMethodLabel(st.method) : '';
                    const isFailed = stMeta.normalizedStatus === 'failed';
                    return (
                      <div
                        key={`${st.name}-${idx}`}
                        data-stage-name={st.name}
                        data-stage-status={stMeta.normalizedStatus}
                        data-stage-method={st.method || ''}
                        className={[
                          'space-y-1.5 rounded-[4px] px-2.5 py-2 text-xs',
                          isFailed
                            ? 'border border-[var(--status-error)]/40 bg-[var(--status-error-tint)]'
                            : 'bg-[var(--bg-inset)]',
                        ].join(' ')}
                      >
                        <div className="flex items-center justify-between gap-2 overflow-hidden">
                          <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
                            {renderStageIcon(stMeta)}
                            <span
                              className={`shrink-0 whitespace-nowrap ${
                                isFailed
                                  ? 'font-medium text-[var(--status-error)]'
                                  : stMeta.executed
                                    ? 'text-[var(--text-secondary)]'
                                    : 'text-[var(--text-muted)]'
                              }`}
                            >
                              {st.label}
                            </span>
                            {st.method && (
                              <span
                                title={methodLabel}
                                className="min-w-0 truncate rounded-[3px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-1 font-mono text-xs text-[var(--text-muted)]"
                              >
                                {methodLabel}
                              </span>
                            )}
                          </span>
                          <span className="flex shrink-0 items-center gap-1.5 font-mono text-xs tabular-nums">
                            <StatusTag tone={stMeta.tone} label={stMeta.label} />
                            <span className="min-w-[4.25rem] text-right text-[var(--text-muted)]">
                              {durationText}
                            </span>
                          </span>
                        </div>

                        {/* Proportional horizontal waterfall track */}
                        <div
                          className={[
                            'relative h-2 w-full overflow-hidden rounded-[4px] border bg-[var(--bg-surface)]',
                            stMeta.executed
                              ? 'border-[var(--border-subtle)]'
                              : 'border-dashed border-[var(--border-subtle)] opacity-55',
                          ].join(' ')}
                          data-waterfall-unexecuted={stMeta.executed ? undefined : 'true'}
                        >
                          {row.hasMeasuredDuration && waterfall.totalMs > 0 && (
                            <div
                              data-testid="waterfall-bar"
                              data-stage-category={row.category}
                              data-start-ms={row.startMs.toFixed(2)}
                              data-duration-ms={row.durationMs.toFixed(2)}
                              className="absolute top-0 bottom-0 rounded-[4px]"
                              style={{
                                left: `${row.leftPct}%`,
                                width: `${row.widthPct}%`,
                                backgroundColor: row.barColor,
                              }}
                            />
                          )}
                        </div>

                        {(attemptTrail || disposition) && (
                          <div
                            data-testid="stage-attempt-trail"
                            className="flex flex-wrap items-center gap-1.5 pl-5 font-mono text-xs text-[var(--text-secondary)]"
                          >
                            {attemptTrail && <span>{attemptTrail}</span>}
                            {disposition && <StatusTag tone={disposition.tone} label={disposition.label} />}
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              </div>

              {/* Token-Role Delta Bar (rendered when block_reasons carry orig_tokens / saved_tokens > 0) */}
              {roleTokenDeltas.items.length > 0 && (
                <div
                  data-testid="inspector-role-delta-bar"
                  className="space-y-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3.5 py-2.5"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <span className="font-semibold text-[var(--text-primary)]">角色 Token 缩减分布</span>
                    <span className="font-mono text-xs text-[var(--text-secondary)] tabular-nums">
                      原 {formatExactTokens(roleTokenDeltas.totalOrig)} tok → 省{' '}
                      <strong className="text-[var(--status-ok)]">
                        {formatExactTokens(roleTokenDeltas.totalSaved)} tok
                      </strong>
                    </span>
                  </div>

                  {/* Stacked proportional bar across roles */}
                  <div
                    className="flex h-3 w-full overflow-hidden rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]"
                    role="img"
                    aria-label="按消息角色分布的 Token 占比条"
                  >
                    {roleTokenDeltas.items.map((item) => (
                      <div
                        key={item.key}
                        data-testid={`role-delta-segment-${item.key}`}
                        title={`${item.label}: ${formatExactTokens(item.origTokens)} → 省 ${formatExactTokens(item.savedTokens)} tok`}
                        className="h-full border-r border-[var(--bg-surface)] last:border-r-0"
                        style={{
                          width: `${item.sharePct}%`,
                          backgroundColor: item.color,
                        }}
                      />
                    ))}
                  </div>

                  {/* Per-role before -> saved breakdown */}
                  <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2 lg:grid-cols-3">
                    {roleTokenDeltas.items.map((item) => (
                      <div
                        key={item.key}
                        data-testid="role-delta-item"
                        data-role={item.key}
                        className="space-y-1 rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-1.5 font-mono text-xs tabular-nums"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="inline-flex items-center gap-1.5 text-[var(--text-primary)]">
                            <span
                              className="h-2 w-2 shrink-0 rounded-[2px]"
                              style={{ backgroundColor: item.color }}
                              aria-hidden="true"
                            />
                            <span className="font-medium">{item.label}</span>
                          </span>
                          <span
                            className={
                              item.savedTokens > 0 ? 'font-medium text-[var(--status-ok)]' : 'text-[var(--text-muted)]'
                            }
                          >
                            {item.savedTokens > 0 ? `-${formatExactTokens(item.savedTokens)} tok` : '0 tok'}
                          </span>
                        </div>
                        <div className="text-[var(--text-muted)]">
                          {formatExactTokens(item.origTokens)} → 省 {formatExactTokens(item.savedTokens)} tok
                          {item.savedPct > 0 ? ` (-${item.savedPct.toFixed(1)}%)` : ''}
                        </div>
                        <div className="h-1.5 w-full overflow-hidden rounded-[4px] bg-[var(--bg-surface)]">
                          <div
                            className="h-full rounded-[4px]"
                            style={{
                              width: `${item.savedPct > 0 ? Math.max(4, item.savedPct) : 0}%`,
                              backgroundColor: item.color,
                            }}
                          />
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* 3 Inspector Tabs */}
              <Tabs
                items={INSPECTOR_TABS}
                activeId={activeTab}
                onChange={setActiveTab}
                ariaLabel="请求详情分页"
                layoutId="request-inspector-tabs"
              />

              {/* Structured Why Adopted / Why Not Adopted Explanation */}
              <div
                data-testid="inspector-why-box"
                className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3.5 py-2.5"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-semibold text-[var(--text-primary)]">
                    {explanation.adopted && !dryRun ? '本次为什么采用？' : '本次为什么未采用？'}
                  </span>
                  <StatusTag tone={explanation.tone} label={explanation.label} />
                </div>
                <ul className="m-0 mt-1.5 list-disc space-y-1 pl-4 text-xs text-[var(--text-secondary)]">
                  {whyBullets.map((line, i) => (
                    <li key={i}>{line}</li>
                  ))}
                </ul>

                {/* Block-level reason summary (R2-P2-05) */}
                {Array.isArray(record.block_reasons) && record.block_reasons.length > 0 && (
                  <div
                    data-testid="inspector-block-reasons"
                    className="mt-2.5 border-t border-[var(--border-subtle)] pt-2"
                  >
                    <div className="mb-1 text-xs font-medium text-[var(--text-muted)]">块级处理摘要</div>
                    <div className="flex flex-wrap gap-1.5">
                      {record.block_reasons.map((br, idx) => (
                        <span
                          key={`${br.role}-${br.reason_code}-${idx}`}
                          className="inline-flex items-center gap-1.5 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 py-0.5 font-mono text-xs text-[var(--text-secondary)]"
                        >
                          <strong className="text-[var(--text-primary)]">{br.role || 'block'}</strong>
                          <span>{br.reason_label || br.reason_code}</span>
                          {br.validation_method && (
                            <span className="text-[var(--text-muted)]">
                              ({formatStageMethodLabel(br.validation_method)})
                            </span>
                          )}
                        </span>
                      ))}
                    </div>
                  </div>
                )}
              </div>

              {/* Tab Panels */}
              {activeTab === 'diff' && (
                <div id="panel-diff" role="tabpanel" aria-labelledby="tab-diff" className="space-y-2">
                  {Array.isArray(record.block_reasons) && record.block_reasons.length > 1 && (
                    <div className="text-xs text-[var(--text-muted)]">
                      上方为整次请求统计，下方为当前文本块对比。
                    </div>
                  )}
                  {record.body_evicted && !record.original && !record.compiled ? (
                    <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-3 text-xs text-[var(--text-muted)]">
                      该记录正文已超出存储保留体积并被淘汰（原文 {record.original_chars ?? 0} 字符 / 编译{' '}
                      {record.compiled_chars ?? 0} 字符）。
                    </div>
                  ) : (
                    <DiffViewer
                      original={record.original || ''}
                      compiled={record.compiled || ''}
                      originalLabel={`原文 (${record.original_chars ?? (record.original || '').length} 字符)`}
                      compiledLabel={
                        dryRun
                          ? `候选测算内容（实际发送原文 · ${record.compiled_chars ?? (record.compiled || '').length} 字符）`
                          : rejected
                            ? `未采纳候选 (${record.compiled_chars ?? (record.compiled || '').length} 字符)`
                            : `发送内容 (${record.compiled_chars ?? (record.compiled || '').length} 字符)`
                      }
                    />
                  )}
                </div>
              )}

              {activeTab === 'pipeline' && (
                <div id="panel-pipeline" role="tabpanel" aria-labelledby="tab-pipeline" className="space-y-3">
                  <div className="overflow-x-auto rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]">
                    <table className="w-full border-collapse text-left text-xs tabular-nums">
                      <thead>
                        <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-muted)]">
                          <th scope="col" className="px-3 py-2 font-medium">阶段</th>
                          <th scope="col" className="px-3 py-2 font-medium">状态</th>
                          <th scope="col" className="px-3 py-2 font-medium">方式</th>
                          <th scope="col" className="px-3 py-2 text-right font-medium">实测耗时</th>
                          <th scope="col" className="px-3 py-2 font-medium">证据与说明</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-[var(--border-subtle)]">
                        {stages.map((st, idx) => {
                          const stMeta = resolveStageMeta(st);
                          const durationText = formatStageDuration(st, stMeta);
                          const rawDisposition = formatFinalDisposition(st.final_disposition);
                          const disposition =
                            rawDisposition && rawDisposition.label !== stMeta.label ? rawDisposition : null;
                          const isFailed = stMeta.normalizedStatus === 'failed';
                          return (
                            <tr
                              key={`${st.name}-row-${idx}`}
                              className={isFailed ? 'bg-[var(--status-error-tint)]/60' : undefined}
                            >
                              <td
                                className={`px-3 py-2 font-medium ${
                                  isFailed ? 'text-[var(--status-error)]' : 'text-[var(--text-primary)]'
                                }`}
                              >
                                {st.label}
                              </td>
                              <td className="px-3 py-2">
                                <div className="flex flex-wrap items-center gap-1">
                                  <StatusTag tone={stMeta.tone} label={stMeta.label} />
                                  {disposition && <StatusTag tone={disposition.tone} label={disposition.label} />}
                                </div>
                              </td>
                              <td className="px-3 py-2 font-mono text-[var(--text-secondary)]">
                                {st.method ? formatStageMethodLabel(st.method) : '—'}
                              </td>
                              <td className="px-3 py-2 text-right font-mono text-[var(--text-secondary)]">
                                {durationText}
                              </td>
                              <td className="px-3 py-2 text-[var(--text-muted)]">
                                <div>{st.detail || '—'}</div>
                                {Array.isArray(st.attempts) && st.attempts.length > 0 && (
                                  <ol
                                    data-testid="stage-attempts-list"
                                    className="m-0 mt-1.5 space-y-1 pl-0 list-none"
                                  >
                                    {st.attempts.map((att, aIdx) => {
                                      const step = formatAttemptStep(att);
                                      return (
                                        <li
                                          key={`${att.attempt}-${att.method}-${aIdx}`}
                                          className="rounded-[3px] border border-[var(--border-subtle)] bg-[var(--bg-surface)] px-2 py-1 text-xs"
                                        >
                                          <div className="flex flex-wrap items-center gap-1.5 font-mono">
                                            <StatusTag tone={step.tone} label={step.label} />
                                            <span className="text-[var(--text-secondary)]">
                                              {formatStageMethodLabel(att.method)}
                                            </span>
                                            {typeof att.duration_ms === 'number' && att.duration_ms > 0 && (
                                              <span className="text-[var(--text-faint)]">
                                                {formatDurationMs(att.duration_ms)}
                                              </span>
                                            )}
                                          </div>
                                          {att.detail && (
                                            <div className="mt-0.5 text-[var(--text-secondary)]">{att.detail}</div>
                                          )}
                                          {Array.isArray(att.issues) && att.issues.length > 0 && (
                                            <ul className="m-0 mt-0.5 list-disc space-y-0.5 pl-4 text-[var(--status-error)]">
                                              {att.issues.map((issue, iIdx) => (
                                                <li key={iIdx}>{issue}</li>
                                              ))}
                                            </ul>
                                          )}
                                        </li>
                                      );
                                    })}
                                  </ol>
                                )}
                                {Array.isArray(st.evidence) && st.evidence.length > 0 && (
                                  <ul className="m-0 mt-1 list-disc space-y-0.5 pl-4 text-xs text-[var(--text-secondary)]">
                                    {st.evidence.map((ev, eIdx) => (
                                      <li key={eIdx}>{ev}</li>
                                    ))}
                                  </ul>
                                )}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>

                  <div className="grid grid-cols-2 gap-2.5 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs sm:grid-cols-4">
                    <div>
                      <div className="text-[var(--text-muted)]">原因代码</div>
                      <div className="mt-0.5 text-[var(--text-primary)]">{explanation.code}</div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">校验方法</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        {record.validation_method ? formatStageMethodLabel(record.validation_method) : '—'}
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">方言 / 领域</div>
                      <div className="mt-0.5 truncate text-[var(--text-secondary)]">
                        {record.dialect || '—'}
                        {record.domains && record.domains.length > 0 ? ` (${record.domains.join(', ')})` : ''}
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">脱敏状态</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        {record.redacted ? '已脱敏' : '原文'}
                      </div>
                    </div>
                  </div>
                </div>
              )}

              {activeTab === 'metering' && (
                <div id="panel-metering" role="tabpanel" aria-labelledby="tab-metering" className="space-y-3">
                  <div className="grid grid-cols-2 gap-3 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs tabular-nums sm:grid-cols-4">
                    <div>
                      <div className="text-[var(--text-muted)]">原始输入</div>
                      <div className="mt-0.5 text-[var(--text-primary)]">
                        {formatExactTokens(metering.original_tokens)} tok
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">实际发送</div>
                      <div className="mt-0.5 text-[var(--text-primary)]">
                        {formatExactTokens(metering.sent_tokens)} tok
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">
                        {dryRun ? '潜在可省（未压缩）' : rejected ? '代理压缩节省（未采纳）' : '代理压缩节省'}
                      </div>
                      <div
                        className={`mt-0.5 ${
                          dryRun
                            ? 'text-[var(--status-warn)]'
                            : rejected || metering.saved_tokens <= 0
                              ? 'text-[var(--text-muted)]'
                              : 'text-[var(--status-ok)]'
                        }`}
                      >
                        {formatExactTokens(metering.saved_tokens)} tok
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">计量精度 / 编码</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        {precisionInfo.label} · {record.measurement_encoding || 'estimate'}
                      </div>
                    </div>

                    {dryRun && (
                      <div>
                        <div className="text-[var(--text-muted)]">候选测算 Token</div>
                        <div className="mt-0.5 text-[var(--status-warn)]">
                          {formatExactTokens(candidateTokens)} tok
                        </div>
                      </div>
                    )}
                    {typeof metering.upstream_prompt_tokens === 'number' && metering.upstream_prompt_tokens > 0 && (
                      <div>
                        <div className="text-[var(--text-muted)]">上游实报 Prompt</div>
                        <div className="mt-0.5 text-[var(--accent-cyan)]">
                          {formatExactTokens(metering.upstream_prompt_tokens)} tok
                        </div>
                      </div>
                    )}
                    <div>
                      <div className="text-[var(--text-muted)]">编译模型消耗</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        入 {formatExactTokens(metering.compiler_input_tokens)} / 出{' '}
                        {formatExactTokens(metering.compiler_output_tokens)}
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">校验模型消耗</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        入 {formatExactTokens(metering.validator_input_tokens)} / 出{' '}
                        {formatExactTokens(metering.validator_output_tokens)}
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">上游缓存命中</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        {formatExactTokens(record.upstream_cached_tokens ?? 0)} tok
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">实计压缩比</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        {rejected ? '0.0%（未采纳）' : record.real_billing_ratio || record.ratio || '—'}
                      </div>
                    </div>
                  </div>

                  {/* R2-P2-03 Granular Metering Quality Breakdown */}
                  {metering.metering_quality && (
                    <div
                      data-testid="inspector-metering-quality"
                      className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 text-xs space-y-2"
                    >
                      <div className="font-semibold text-[var(--text-primary)]">计量来源质量 (MeteringQuality)</div>
                      <div className="grid grid-cols-2 gap-2 font-mono sm:grid-cols-4">
                        <div>
                          <div className="text-[var(--text-muted)]">原文计量</div>
                          <div className="mt-0.5 text-[var(--text-primary)]">
                            {formatMeteringTokenSource(metering.metering_quality.original)}
                          </div>
                        </div>
                        <div>
                          <div className="text-[var(--text-muted)]">发送计量</div>
                          <div className="mt-0.5 text-[var(--text-primary)]">
                            {formatMeteringTokenSource(metering.metering_quality.sent)}
                          </div>
                        </div>
                        <div>
                          <div className="text-[var(--text-muted)]">节省推算</div>
                          <div className="mt-0.5 text-[var(--text-secondary)]">
                            {formatMeteringSavingsSource(metering.metering_quality.savings)}
                          </div>
                        </div>
                        <div>
                          <div className="text-[var(--text-muted)]">费率来源</div>
                          <div className="mt-0.5 text-[var(--text-secondary)]">
                            {formatMeteringPricingSource(metering.metering_quality.pricing)}
                          </div>
                        </div>
                      </div>
                    </div>
                  )}

                  {/* Request-time Cost & Pricing Snapshot (A-P2-05 separates Dry-Run potential vs realized USD) */}
                  <div
                    data-testid="inspector-cost-snapshot"
                    className="space-y-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] p-3 font-mono text-xs tabular-nums"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-semibold text-[var(--text-primary)]">请求时刻价格快照与净成本</span>
                      <span className="text-[var(--text-muted)]">{precisionInfo.description}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                      <div>
                        <div className="text-[var(--text-muted)]">
                          {dryRun ? '潜在毛节省' : '代理毛节省'}
                        </div>
                        <div
                          data-testid="inspector-gross-saved-usd"
                          className={`mt-0.5 ${
                            dryRun
                              ? potentialGrossUsd !== null
                                ? 'text-[var(--status-warn)]'
                                : 'text-[var(--text-muted)]'
                              : rejected || metering.gross_saved_usd <= 0
                                ? 'text-[var(--text-muted)]'
                                : 'text-[var(--status-ok)]'
                          }`}
                        >
                          {dryRun
                            ? potentialGrossUsd !== null
                              ? formatSignedUsd(potentialGrossUsd)
                              : 'N/A'
                            : formatSignedUsd(metering.gross_saved_usd)}
                        </div>
                      </div>
                      <div>
                        <div className="text-[var(--text-muted)]">编译成本</div>
                        <div className="mt-0.5 text-[var(--text-secondary)]">
                          {formatSignedUsd(metering.compiler_cost_usd)}
                        </div>
                      </div>
                      <div>
                        <div className="text-[var(--text-muted)]">校验成本</div>
                        <div className="mt-0.5 text-[var(--text-secondary)]">
                          {formatSignedUsd(metering.validator_cost_usd)}
                        </div>
                      </div>
                      <div>
                        <div className="text-[var(--text-muted)]">
                          {dryRun ? '潜在净节省' : '本请求净节省'}
                        </div>
                        <div
                          data-testid="inspector-net-saved-usd"
                          className={`mt-0.5 font-semibold ${
                            dryRun
                              ? potentialNetUsd === null
                                ? 'text-[var(--text-muted)]'
                                : potentialNetUsd < 0
                                  ? 'text-[var(--status-error)]'
                                  : 'text-[var(--status-warn)]'
                              : metering.net_saved_usd < 0
                                ? 'text-[var(--status-error)]'
                                : 'text-[var(--status-ok)]'
                          }`}
                        >
                          {dryRun
                            ? potentialNetUsd !== null
                              ? formatSignedUsd(potentialNetUsd)
                              : 'N/A'
                            : formatSignedUsd(metering.net_saved_usd)}
                        </div>
                      </div>
                    </div>
                    {dryRun && (
                      <div
                        data-testid="inspector-dry-run-realized-cost"
                        className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-2 text-[var(--text-secondary)]"
                      >
                        <span>实际已实现节省：$0.00（Dry-Run 未改写）</span>
                        {!hasDryRunPotentialPricing && (
                          <span className="text-[var(--text-muted)]">未配置上游单价，潜在金额显示 N/A</span>
                        )}
                      </div>
                    )}
                    {metering.pricing_snapshot && (
                      <div className="border-t border-[var(--border-subtle)] pt-2 text-[var(--text-muted)]">
                        价格快照：消费输入 ${metering.pricing_snapshot.consumer_input_usd_per_1m}/1M · 编译入 $
                        {metering.pricing_snapshot.compiler_input_usd_per_1m}/1M · 编译出 $
                        {metering.pricing_snapshot.compiler_output_usd_per_1m}/1M · 缓存折扣{' '}
                        {metering.pricing_snapshot.cache_read_discount}
                      </div>
                    )}
                  </div>
                </div>
              )}
            </>
          ) : null}
        </div>
      </aside>
    </div>
  );

  return typeof document !== 'undefined' && document.body ? createPortal(content, document.body) : content;
}
