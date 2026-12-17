import { ChevronDown, ShieldAlert, ShieldCheck, ShieldQuestion } from 'lucide-react';
import type { ValidationResult, ValidationStage } from '../../api/types';
import StatusTag, { type StatusTone } from '../ui/StatusTag';

export interface ValidationBreakdownProps {
  validation: ValidationResult | null;
  detailMessage?: string;
  onOpenSettings?: () => void;
  showSettingsAction?: boolean;
}

const METHOD_LABELS: Record<string, string> = {
  none: '未执行',
  local_checks: '本地检查',
  local_fast: '本地快路径 (<1ms)',
  llm_compare: 'Compare 原文对照',
  blind_read: 'Blind 独立盲读对照',
};

const STAGE_LABELS: Record<string, string> = {
  local_checks: '本地字面量与结构检查',
  reader: '独立盲读阅读器 (Blind Reader)',
  comparator: '原文对照审计 (Comparator)',
};

const STAGE_STATUS_TONE: Record<string, { label: string; tone: StatusTone }> = {
  not_run: { label: '未执行', tone: 'neutral' },
  completed: { label: '已完成', tone: 'info' },
  passed: { label: '通过', tone: 'ok' },
  failed: { label: '未通过', tone: 'error' },
  error: { label: '异常', tone: 'error' },
};

const VERDICT_EXPLANATIONS: Record<string, (method: string) => string> = {
  not_run: () => '本次候选未执行完整模型校验，不能据此判断约束是否完整保留。',
  passed: (method) => {
    if (method === 'local_fast') {
      return '已由本地确定性策略快速放行（<1ms），零模型往返且字面约束完整保留。';
    }
    if (method === 'local_checks') {
      return '已通过本地结构与字面量不变量检查，未调用模型对照。';
    }
    if (method === 'blind_read') {
      return '独立阅读器仅基于巴别语候选重构语义，再与原文逐条对照通过（Blind Read）。';
    }
    return 'Compare 对照审计未发现缺失、冲突或歧义（不代表全量跨模型语义证明）。';
  },
  failed: () => '后端检测到关键约束缺失、语义冲突或歧义；本次候选未通过门禁。',
  error: () => '本次校验或编译请求未能正常完成，请检查模型配置或重试。',
};

function renderStageRow(stage: ValidationStage) {
  const statusMeta = STAGE_STATUS_TONE[stage.status] ?? { label: stage.status, tone: 'neutral' as StatusTone };
  const hasDetails = (stage.issues && stage.issues.length > 0) || Boolean(stage.reading);

  return (
    <div key={stage.name} className="px-2.5 py-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <StatusTag tone={statusMeta.tone} label={statusMeta.label} />
          <span className="truncate text-xs font-medium text-[var(--text-primary)]">
            {STAGE_LABELS[stage.name] || stage.name}
          </span>
        </div>
        <div className="flex items-center gap-3 font-mono text-xs text-[var(--text-muted)] tabular-nums">
          {stage.model && <span>{stage.model}</span>}
          {typeof stage.duration_ms === 'number' && Number.isFinite(stage.duration_ms) && (
            <span className="text-[var(--text-secondary)]">{stage.duration_ms} ms</span>
          )}
          <span>{stage.policy_version}</span>
        </div>
      </div>

      {hasDetails && (
        <details className="mt-1.5">
          <summary className="inline-flex items-center gap-1 text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)]">
            <ChevronDown className="h-3 w-3" aria-hidden="true" />
            <span>查看阶段明细</span>
          </summary>
          <div className="mt-1.5 space-y-1.5">
            {stage.issues?.length > 0 && (
              <ul className="m-0 list-disc space-y-0.5 pl-4 font-mono text-xs text-[var(--status-warn)]">
                {stage.issues.map((issue, idx) => (
                  <li key={idx}>{issue}</li>
                ))}
              </ul>
            )}
            {stage.reading && (
              <pre className="m-0 max-h-48 overflow-auto rounded-[4px] bg-[var(--bg-surface)] p-2 font-mono text-xs text-[var(--text-secondary)] whitespace-pre-wrap break-words">
                {JSON.stringify(stage.reading, null, 2)}
              </pre>
            )}
          </div>
        </details>
      )}
    </div>
  );
}

export default function ValidationBreakdown({
  validation,
  detailMessage,
  onOpenSettings,
  showSettingsAction,
}: ValidationBreakdownProps) {
  if (!validation && !detailMessage) {
    return null;
  }

  const status = validation?.status || 'not_run';
  const method = validation?.method || 'none';
  const tone: StatusTone =
    status === 'passed' ? 'ok' : status === 'failed' || status === 'error' ? 'error' : 'neutral';

  const methodLabel = METHOD_LABELS[method] || method;
  const statusBadgeLabel =
    status === 'passed'
      ? `${methodLabel}通过`
      : status === 'failed'
        ? '校验未通过'
        : status === 'error'
          ? '校验异常'
          : '未校验';

  const Icon =
    status === 'passed' ? ShieldCheck : status === 'failed' || status === 'error' ? ShieldAlert : ShieldQuestion;
  const explanation = (VERDICT_EXPLANATIONS[status] ?? VERDICT_EXPLANATIONS.not_run)(method);
  const issues = validation?.issues ?? [];
  const stages = validation?.stages ?? [];
  const normalizedDetail = (detailMessage || '').trim();
  const nonEmptyIssues = issues.map((item) => item.trim()).filter(Boolean);
  const displayDetail = (() => {
    if (!normalizedDetail) return '';
    if (nonEmptyIssues.length === 0) return normalizedDetail;
    if (!nonEmptyIssues.every((issue) => normalizedDetail.includes(issue))) {
      return normalizedDetail;
    }
    const firstIdx = Math.min(...nonEmptyIssues.map((issue) => normalizedDetail.indexOf(issue)));
    return normalizedDetail
      .slice(0, firstIdx)
      .replace(/[:：;；\-—\s]+$/, '')
      .trim();
  })();

  return (
    <div
      role="status"
      aria-live="polite"
      data-validation-status={status}
      className="space-y-2.5 border-t border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Icon
            className={[
              'h-4 w-4 shrink-0',
              status === 'passed'
                ? 'text-[var(--status-ok)]'
                : status === 'failed' || status === 'error'
                  ? 'text-[var(--status-error)]'
                  : 'text-[var(--text-muted)]',
            ].join(' ')}
            aria-hidden="true"
          />
          <span className="text-xs font-semibold text-[var(--text-primary)]">语义门禁校验</span>
          <StatusTag tone={tone} label={statusBadgeLabel} />
        </div>
        <div className="flex items-center gap-2">
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            {validation?.policy_version || 'semantic-gate-v2'}
          </span>
          {showSettingsAction && onOpenSettings && (
            <button
              type="button"
              onClick={onOpenSettings}
              className="rounded-[4px] border border-[var(--accent-primary)] bg-[var(--accent-tint)] px-2 py-0.5 text-xs font-medium text-[var(--text-primary)] hover:bg-[var(--accent-primary)] hover:text-[var(--accent-ink)]"
            >
              前往设置配置 Key
            </button>
          )}
        </div>
      </div>

      <p className="m-0 text-xs leading-relaxed text-[var(--text-secondary)]">{explanation}</p>

      {displayDetail && (
        <div className="border-t border-[var(--border-subtle)] pt-2 font-mono text-xs text-[var(--text-primary)] whitespace-pre-wrap break-words">
          {displayDetail}
        </div>
      )}

      {issues.length > 0 && (
        <ul className="m-0 list-disc space-y-1 pl-4 font-mono text-xs text-[var(--status-warn)]">
          {issues.map((issue, idx) => (
            <li key={idx}>{issue}</li>
          ))}
        </ul>
      )}

      {stages.length > 0 && (
        <div className="space-y-1.5 border-t border-[var(--border-subtle)] pt-2">
          <div className="font-mono text-xs text-[var(--text-muted)]">校验阶段明细</div>
          <div className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]">
            {stages.map(renderStageRow)}
          </div>
        </div>
      )}
    </div>
  );
}
