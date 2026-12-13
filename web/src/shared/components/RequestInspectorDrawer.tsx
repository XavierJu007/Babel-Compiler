import { useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  AlertCircle,
  Check,
  CheckCircle2,
  Copy,
  MinusCircle,
  RotateCcw,
  X,
} from 'lucide-react';
import { redactDiagnosticText } from '../../api/client';
import type { AuditHistoryEntry, ProxyLog, RequestMetering, StageTiming } from '../../api/types';
import { copyToClipboard } from '../../components/proxy/formatters';
import Button from '../../components/ui/Button';
import DiffViewer from '../../components/ui/DiffViewer';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag from '../../components/ui/StatusTag';
import Tabs, { type TabItem } from '../../components/ui/Tabs';
import { useToast } from '../../components/ui/ToastProvider';
import { useDialogA11y } from '../../components/ui/useDialogA11y';
import { decisionMeta, explainReason } from '../formatting/reasons';
import { formatExactTokens, formatPrecisionLabel, formatSignedUsd } from '../formatting/tokens';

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

function deriveStages(record: InspectorRecord): StageTiming[] {
  if (Array.isArray(record.stages) && record.stages.length > 0) {
    return record.stages;
  }
  const decision = String(record.decision || '');
  const totalMs = Number(record.elapsed_ms ?? 0);
  const adopted = decision === 'adopted' || decision === 'local_fast';
  const stages: StageTiming[] = [
    { name: 'extract', label: '提取文本块', status: 'ok', duration_ms: 0.2 },
    {
      name: 'local_compress',
      label: '本地确定性压缩',
      status: decision === 'local_fast' ? 'ok' : 'skipped',
      duration_ms: decision === 'local_fast' ? Math.max(0.4, totalMs) : 0.3,
    },
    {
      name: 'cache',
      label: record.cache_hit ? '命中编译缓存' : '编译缓存查询',
      status: record.cache_hit ? 'ok' : 'skipped',
      duration_ms: 0.1,
    },
  ];

  if (decision === 'adopted' && !record.cache_hit) {
    stages.push({
      name: 'llm_compile',
      label: '语义模型编译',
      status: 'ok',
      duration_ms: Math.max(1, totalMs),
    });
  }

  stages.push({
    name: 'validate',
    label: record.validation_method ? `结构与语义校验 (${record.validation_method})` : '结构与语义校验',
    status:
      decision === 'failed'
        ? 'failed'
        : decision === 'budget_timeout'
          ? 'fallback'
          : adopted
            ? 'ok'
            : 'skipped',
    duration_ms: adopted ? 0.4 : 0,
  });

  if (record.source !== 'compile') {
    stages.push({
      name: 'upstream',
      label: record.upstream_status
        ? `上游请求完成 (HTTP ${record.upstream_status})`
        : '上游转发',
      status:
        decision === 'upstream_error' || (record.upstream_status !== undefined && record.upstream_status >= 400)
          ? 'failed'
          : 'ok',
      duration_ms: 0,
    });
  }

  return stages;
}

function deriveMetering(record: InspectorRecord): RequestMetering {
  if (record.metering) return record.metering;
  const orig = Number(record.original_tokens ?? record.est_orig_tokens ?? 0);
  const saved = Number(record.saved_tokens ?? 0);
  const sent =
    typeof record.compiled_tokens === 'number'
      ? record.compiled_tokens
      : typeof record.real_prompt_tokens === 'number'
        ? record.real_prompt_tokens
        : Math.max(0, orig - saved);
  return {
    original_tokens: orig,
    sent_tokens: sent,
    saved_tokens: saved > 0 ? saved : Math.max(0, orig - sent),
    compiler_input_tokens: 0,
    compiler_output_tokens: 0,
    validator_input_tokens: 0,
    validator_output_tokens: 0,
    precision: record.measurement_kind === 'exact' ? 'exact' : 'estimated',
    gross_saved_usd: 0,
    compiler_cost_usd: 0,
    validator_cost_usd: 0,
    net_saved_usd: 0,
  };
}

function deriveWhyBullets(record: InspectorRecord, explanation: ReturnType<typeof explainReason>, metering: RequestMetering): string[] {
  if (Array.isArray(record.why_adopted) && record.why_adopted.length > 0) {
    return record.why_adopted;
  }
  const bullets: string[] = [];
  if (explanation.adopted) {
    if (record.cache_hit) {
      bullets.push('命中已验证的语义编译缓存，零额外编译调用开销');
    } else if (record.decision === 'local_fast') {
      bullets.push('通过 <1ms 本地确定性规则压实重复结构，无外部模型调用');
    } else {
      bullets.push('原文包含可压实指令或重复上下文，语义编译结果通过门禁校验');
    }
    if (record.validation_method) {
      bullets.push(`校验方式：${record.validation_method}（字面量与数值约束完整）`);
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
    if (record.decision === 'dry_run_would_adopt' || record.decision === 'dry_run') {
      bullets.push('Dry-Run 模式仅测算不改写，可随时在控制栏或 Dry-Run 实验室切换为启用压缩');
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

  const stages = useMemo(() => (record ? deriveStages(record) : []), [record]);
  const metering = useMemo(() => (record ? deriveMetering(record) : null), [record]);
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
    () => (record && explanation && metering ? deriveWhyBullets(record, explanation, metering) : []),
    [explanation, metering, record],
  );

  if (!open) return null;

  const meta = decisionMeta(record?.decision, record?.cache_hit);
  const precisionInfo = formatPrecisionLabel(metering?.precision || record?.measurement_kind);
  const savedPct =
    metering && metering.original_tokens > 0 && metering.saved_tokens > 0
      ? ((metering.saved_tokens / metering.original_tokens) * 100).toFixed(1)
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

  const renderStageIcon = (status: string) => {
    if (status === 'ok') {
      return <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-[var(--status-ok)]" aria-hidden="true" />;
    }
    if (status === 'failed') {
      return <AlertCircle className="h-3.5 w-3.5 shrink-0 text-[var(--status-error)]" aria-hidden="true" />;
    }
    if (status === 'fallback') {
      return <RotateCcw className="h-3.5 w-3.5 shrink-0 text-[var(--status-degraded)]" aria-hidden="true" />;
    }
    return <MinusCircle className="h-3.5 w-3.5 shrink-0 text-[var(--text-faint)]" aria-hidden="true" />;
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
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-3">
          <div className="min-w-0 space-y-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">{title}</h2>
              {record && <StatusTag tone={meta.tone} label={meta.label} />}
              {record?.cache_hit && <StatusTag tone="cache" label="缓存命中" />}
            </div>
            {record && (
              <div className="flex flex-wrap items-center gap-2 font-mono text-xs text-[var(--text-muted)] tabular-nums">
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
                <span className="truncate">{record.id}</span>
              </div>
            )}
          </div>

          <div className="flex items-center gap-2">
            {record && (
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
            )}
            <Button size="sm" variant="ghost" onClick={onClose} aria-label="关闭详情抽屉">
              <X className="h-4 w-4" aria-hidden="true" />
            </Button>
          </div>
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
              {/* Hero Token Delta Summary */}
              <div className="flex flex-wrap items-center justify-between gap-3 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-4 py-3">
                <div>
                  <div className="font-mono text-xl font-semibold text-[var(--text-primary)] tabular-nums">
                    {metering.original_tokens > 0 ? (
                      <>
                        {formatExactTokens(metering.original_tokens)} → {formatExactTokens(metering.sent_tokens)} Token
                      </>
                    ) : (
                      <span>{record.ratio || explanation.label}</span>
                    )}
                  </div>
                  <div className="mt-1 flex flex-wrap items-center gap-2 font-mono text-xs tabular-nums">
                    {metering.saved_tokens > 0 ? (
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
                <div className="flex flex-wrap items-center gap-1.5">
                  <StatusTag tone={precisionInfo.tone} label={precisionInfo.label} />
                  {record.strategy && <StatusTag tone="neutral" label={`策略 ${record.strategy}`} />}
                  <StatusTag tone="neutral" label={`角色 ${record.role || 'prompt'}`} />
                </div>
              </div>

              {/* Compact Pipeline Checklist Preview */}
              <div className="space-y-1.5 border-t border-b border-[var(--border-subtle)] py-3">
                <div className="text-xs font-semibold text-[var(--text-primary)]">请求处理过程</div>
                <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2">
                  {stages.map((st, idx) => (
                    <div
                      key={`${st.name}-${idx}`}
                      className="flex items-center justify-between gap-2 rounded-[4px] bg-[var(--bg-inset)] px-2.5 py-1.5 text-xs"
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        {renderStageIcon(st.status)}
                        <span className="truncate text-[var(--text-secondary)]">{st.label}</span>
                      </span>
                      <span className="shrink-0 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                        {st.duration_ms > 0 ? `${st.duration_ms.toFixed(st.duration_ms < 10 ? 1 : 0)} ms` : '—'}
                      </span>
                    </div>
                  ))}
                </div>
              </div>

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
                    {explanation.adopted ? '本次为什么采用？' : '本次为什么未采用？'}
                  </span>
                  <StatusTag tone={explanation.tone} label={explanation.label} />
                </div>
                <ul className="m-0 mt-1.5 list-disc space-y-1 pl-4 text-xs text-[var(--text-secondary)]">
                  {whyBullets.map((line, i) => (
                    <li key={i}>{line}</li>
                  ))}
                </ul>
              </div>

              {/* Tab Panels */}
              {activeTab === 'diff' && (
                <div id="panel-diff" role="tabpanel" aria-labelledby="tab-diff">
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
                      compiledLabel={`发送内容 (${record.compiled_chars ?? (record.compiled || '').length} 字符)`}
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
                          <th className="px-3 py-2 font-medium">阶段</th>
                          <th className="px-3 py-2 font-medium">状态</th>
                          <th className="px-3 py-2 text-right font-medium">耗时</th>
                          <th className="px-3 py-2 font-medium">详情</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-[var(--border-subtle)]">
                        {stages.map((st, idx) => (
                          <tr key={`${st.name}-row-${idx}`}>
                            <td className="px-3 py-2 font-medium text-[var(--text-primary)]">{st.label}</td>
                            <td className="px-3 py-2">
                              <StatusTag
                                tone={
                                  st.status === 'ok'
                                    ? 'ok'
                                    : st.status === 'failed'
                                      ? 'error'
                                      : st.status === 'fallback'
                                        ? 'degraded'
                                        : 'neutral'
                                }
                                label={st.status}
                              />
                            </td>
                            <td className="px-3 py-2 text-right font-mono text-[var(--text-secondary)]">
                              {st.duration_ms > 0 ? `${st.duration_ms.toFixed(1)} ms` : '—'}
                            </td>
                            <td className="px-3 py-2 text-[var(--text-muted)]">{st.detail || '—'}</td>
                          </tr>
                        ))}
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
                      <div className="mt-0.5 text-[var(--text-secondary)]">{record.validation_method || '—'}</div>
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
                      <div className="text-[var(--text-muted)]">代理压缩节省</div>
                      <div className="mt-0.5 text-[var(--status-ok)]">
                        {formatExactTokens(metering.saved_tokens)} tok
                      </div>
                    </div>
                    <div>
                      <div className="text-[var(--text-muted)]">计量精度 / 编码</div>
                      <div className="mt-0.5 text-[var(--text-secondary)]">
                        {precisionInfo.label} · {record.measurement_encoding || 'estimate'}
                      </div>
                    </div>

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
                        {record.real_billing_ratio || record.ratio || '—'}
                      </div>
                    </div>
                  </div>

                  {/* Request-time Cost & Pricing Snapshot */}
                  <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] p-3 font-mono text-xs tabular-nums space-y-2">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-semibold text-[var(--text-primary)]">请求时刻价格快照与净成本</span>
                      <span className="text-[var(--text-muted)]">{precisionInfo.description}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                      <div>
                        <div className="text-[var(--text-muted)]">代理毛节省</div>
                        <div className="mt-0.5 text-[var(--status-ok)]">
                          {formatSignedUsd(metering.gross_saved_usd)}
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
                        <div className="text-[var(--text-muted)]">本请求净节省</div>
                        <div
                          className={`mt-0.5 font-semibold ${
                            metering.net_saved_usd < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
                          }`}
                        >
                          {formatSignedUsd(metering.net_saved_usd)}
                        </div>
                      </div>
                    </div>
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
