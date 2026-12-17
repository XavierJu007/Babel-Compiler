import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  Copy,
  Download,
  Pause,
  Play,
  RefreshCw,
  Search,
  Trash2,
} from 'lucide-react';
import { apiClient, BabelApiError, fetchPaginatedDeduplicated, redactDiagnosticText } from '../../api/client';
import type { PaginationMeta, ProxyLog, ProxyLogsResponse } from '../../api/types';
import Button from '../ui/Button';
import ConfirmDialog from '../ui/ConfirmDialog';
import DiffViewer from '../ui/DiffViewer';
import EmptyState from '../ui/EmptyState';
import Skeleton from '../ui/Skeleton';
import StatusTag from '../ui/StatusTag';
import { useToast } from '../ui/ToastProvider';
import { buildRedactedDiagnosticJSON, copyToClipboard, decisionMeta, triggerBlobDownload } from './formatters';

export type LogFilterKey = 'all' | 'adopted' | 'local_fast' | 'passthrough' | 'dry_run' | 'error';
export type LogProtocolKey = 'all' | 'openai' | 'anthropic' | 'gemini';

export interface ProxyLogStreamProps {
  authRevision: number;
  refreshSignal?: number;
  onSnapshot?: (snapshot: ProxyLogsResponse) => void;
}

const FILTER_OPTIONS: Array<{ id: LogFilterKey; label: string; apiFilter: string }> = [
  { id: 'all', label: '全部', apiFilter: 'all' },
  { id: 'adopted', label: '已采用', apiFilter: 'adopted' },
  { id: 'local_fast', label: '本地极速', apiFilter: 'local_fast' },
  { id: 'passthrough', label: '原文透传', apiFilter: 'kept_original' },
  { id: 'dry_run', label: 'Dry-Run', apiFilter: 'dry_run' },
  { id: 'error', label: '异常', apiFilter: 'upstream_error' },
];

const PAGE_SIZE = 20;
const POLL_INTERVAL_MS = 4000;

export default function ProxyLogStream({ authRevision, refreshSignal = 0, onSnapshot }: ProxyLogStreamProps) {
  const { pushToast } = useToast();
  const [filterKey, setFilterKey] = useState<LogFilterKey>('all');
  const [protocolKey, setProtocolKey] = useState<LogProtocolKey>('all');
  const [searchInput, setSearchInput] = useState('');
  const [searchQuery, setSearchQuery] = useState('');
  const [page, setPage] = useState(1);

  const [logs, setLogs] = useState<ProxyLog[]>([]);
  const [pagination, setPagination] = useState<PaginationMeta | null>(null);
  const [loading, setLoading] = useState(true);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [isAuthError, setIsAuthError] = useState(false);

  const [pollingPaused, setPollingPaused] = useState(false);
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [detailsById, setDetailsById] = useState<Record<string, ProxyLog>>({});
  const [detailLoadingId, setDetailLoadingId] = useState<string | null>(null);
  const [detailErrorById, setDetailErrorById] = useState<Record<string, string>>({});
  const [copiedLogId, setCopiedLogId] = useState<string | null>(null);

  const [exportProgress, setExportProgress] = useState<number | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);

  const seqRef = useRef(0);
  const inFlightRef = useRef(false);
  const abortRef = useRef<AbortController | null>(null);
  const detailAbortRef = useRef<AbortController | null>(null);
  const exportAbortRef = useRef<AbortController | null>(null);
  const copyTimerRef = useRef<number | null>(null);
  const onSnapshotRef = useRef(onSnapshot);
  onSnapshotRef.current = onSnapshot;

  const activeApiFilter = useMemo(
    () => FILTER_OPTIONS.find((item) => item.id === filterKey)?.apiFilter ?? 'all',
    [filterKey],
  );

  // Combine user search query with protocol filter when no free-text search is entered so server pagination works cleanly.
  const effectiveQuery = useMemo(() => {
    const trimmed = searchQuery.trim();
    if (trimmed) return trimmed;
    return protocolKey !== 'all' ? protocolKey : '';
  }, [protocolKey, searchQuery]);

  const loadLogs = useCallback(
    async (silent = false) => {
      if (silent && inFlightRef.current) return;
      abortRef.current?.abort();
      const controller = new AbortController();
      abortRef.current = controller;
      const seq = ++seqRef.current;
      inFlightRef.current = true;
      if (!silent) setLoading(true);

      try {
        const res = await apiClient.getLogs(
          {
            page,
            page_size: PAGE_SIZE,
            filter: activeApiFilter,
            q: effectiveQuery || undefined,
            view: 'summary',
          },
          controller.signal,
        );
        if (seq !== seqRef.current || controller.signal.aborted) return;
        setLogs(Array.isArray(res.logs) ? res.logs : []);
        setPagination(res.pagination ?? null);
        setErrorMsg(null);
        setIsAuthError(false);
        onSnapshotRef.current?.(res);
      } catch (err) {
        if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
          return;
        }
        if (seq !== seqRef.current) return;
        const apiErr = err instanceof BabelApiError ? err : null;
        setIsAuthError(Boolean(apiErr?.authRequired));
        setErrorMsg(err instanceof Error ? err.message : '加载代理日志失败');
      } finally {
        inFlightRef.current = false;
        if (seq === seqRef.current && !controller.signal.aborted) {
          setLoading(false);
        }
      }
    },
    [activeApiFilter, effectiveQuery, page],
  );

  useEffect(() => {
    void loadLogs(false);
    return () => {
      abortRef.current?.abort();
    };
  }, [loadLogs, authRevision, refreshSignal]);

  // Auto-poll that pauses when tab is hidden or paused by the user.
  useEffect(() => {
    if (pollingPaused) return undefined;

    const tick = () => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void loadLogs(true);
    };

    const timer = window.setInterval(tick, POLL_INTERVAL_MS);
    const onVisibilityChange = () => {
      if (typeof document !== 'undefined' && !document.hidden) {
        void loadLogs(true);
      }
    };
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', onVisibilityChange);
    }

    return () => {
      window.clearInterval(timer);
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', onVisibilityChange);
      }
    };
  }, [loadLogs, pollingPaused]);

  useEffect(() => {
    return () => {
      detailAbortRef.current?.abort();
      exportAbortRef.current?.abort();
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  const visibleLogs = useMemo(() => {
    if (protocolKey === 'all') return logs;
    return logs.filter((item) => item.protocol?.toLowerCase() === protocolKey);
  }, [logs, protocolKey]);

  const handleToggleExpand = async (log: ProxyLog) => {
    if (expandedId === log.id) {
      setExpandedId(null);
      return;
    }
    setExpandedId(log.id);
    if (detailsById[log.id]) return;

    const needsDetail = Boolean(log.text_omitted) || (!log.original && !log.compiled && !log.body_evicted);
    if (!needsDetail) {
      setDetailsById((prev) => ({ ...prev, [log.id]: log }));
      return;
    }

    detailAbortRef.current?.abort();
    const controller = new AbortController();
    detailAbortRef.current = controller;
    setDetailLoadingId(log.id);
    setDetailErrorById((prev) => {
      const next = { ...prev };
      delete next[log.id];
      return next;
    });

    try {
      const detail = await apiClient.getLogDetail(log.id, controller.signal);
      if (controller.signal.aborted) return;
      setDetailsById((prev) => ({ ...prev, [log.id]: detail.log }));
    } catch (err) {
      if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
        return;
      }
      setDetailErrorById((prev) => ({
        ...prev,
        [log.id]: err instanceof Error ? err.message : '加载请求详情失败',
      }));
    } finally {
      if (!controller.signal.aborted) {
        setDetailLoadingId((prev) => (prev === log.id ? null : prev));
      }
    }
  };

  const handleCopyDiagnostic = async (log: ProxyLog) => {
    const ok = await copyToClipboard(buildRedactedDiagnosticJSON(log));
    if (!ok) {
      pushToast({ title: '复制诊断信息失败', tone: 'error' });
      return;
    }
    setCopiedLogId(log.id);
    pushToast({ title: `已复制 ${log.id} 脱敏诊断 JSON`, tone: 'ok' });
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
    }
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = null;
      setCopiedLogId((prev) => (prev === log.id ? null : prev));
    }, 1800);
  };

  const handleExportJSON = async () => {
    if (exportProgress !== null) return;
    exportAbortRef.current?.abort();
    const controller = new AbortController();
    exportAbortRef.current = controller;
    setExportProgress(0);
    try {
      const records = await fetchPaginatedDeduplicated<ProxyLogsResponse, ProxyLog>({
        pageSize: 100,
        maxRecords: 2000,
        signal: controller.signal,
        fetchPage: (p, size, sig) =>
          apiClient.getLogs(
            {
              page: p,
              page_size: size,
              filter: activeApiFilter,
              q: effectiveQuery || undefined,
            },
            sig,
          ),
        extractItems: (res) => {
          const items = Array.isArray(res.logs) ? res.logs : [];
          return protocolKey === 'all'
            ? items
            : items.filter((item) => item.protocol?.toLowerCase() === protocolKey);
        },
        extractTotalPages: (res) => res.pagination?.total_pages ?? 1,
        getId: (item) => item.id,
        onProgress: (count) => setExportProgress(count),
      });

      if (controller.signal.aborted) return;

      const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
      const redactedRecords = records.map((item) => ({
        ...item,
        reason: redactDiagnosticText(item.reason || ''),
        original: redactDiagnosticText(item.original || ''),
        compiled: redactDiagnosticText(item.compiled || ''),
      }));
      triggerBlobDownload(
        `babel-proxy-logs-${stamp}.json`,
        JSON.stringify(
          {
            exported_at: new Date().toISOString(),
            filter: filterKey,
            protocol: protocolKey,
            q: searchQuery,
            count: redactedRecords.length,
            logs: redactedRecords,
          },
          (_key, value) => (typeof value === 'string' ? redactDiagnosticText(value) : value),
          2,
        ),
        'application/json;charset=utf-8',
      );
      pushToast({
        title: `已导出 ${redactedRecords.length} 条脱敏代理日志`,
        tone: 'ok',
      });
    } catch (err) {
      if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
        return;
      }
      const msg = err instanceof Error ? err.message : '导出代理日志失败';
      setErrorMsg(msg);
      pushToast({ title: '导出代理日志失败', description: msg, tone: 'error' });
    } finally {
      if (exportAbortRef.current === controller) {
        exportAbortRef.current = null;
        if (!controller.signal.aborted) {
          setExportProgress(null);
        }
      }
    }
  };

  const handleClearLogs = async () => {
    setClearing(true);
    try {
      await apiClient.clearLogs();
      setExpandedId(null);
      setDetailsById({});
      setPage(1);
      await loadLogs(false);
      pushToast({ title: '已清空实时代理日志', tone: 'ok' });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '清空日志失败';
      setErrorMsg(msg);
      pushToast({ title: '清空日志失败', description: msg, tone: 'error' });
    } finally {
      setClearing(false);
      setConfirmClear(false);
    }
  };

  const totalPages = Math.max(1, pagination?.total_pages ?? 1);
  const filteredTotal = pagination?.filtered_total ?? visibleLogs.length;

  return (
    <section aria-label="实时代理日志流" className="babel-hairline-panel overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex items-center gap-2.5">
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">实时代理日志流</h2>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            共 {filteredTotal.toLocaleString()} 条
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="secondary"
            onClick={() => setPollingPaused((p) => !p)}
            aria-pressed={pollingPaused}
          >
            {pollingPaused ? (
              <>
                <Play className="h-3 w-3" aria-hidden="true" />
                <span>恢复轮询</span>
              </>
            ) : (
              <>
                <Pause className="h-3 w-3" aria-hidden="true" />
                <span>暂停轮询</span>
              </>
            )}
          </Button>
          <Button size="sm" variant="secondary" onClick={() => void loadLogs(false)} aria-label="刷新日志">
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            <span>刷新</span>
          </Button>
          <Button
            size="sm"
            variant="secondary"
            loading={exportProgress !== null}
            onClick={() => void handleExportJSON()}
          >
            <Download className="h-3 w-3" aria-hidden="true" />
            <span>{exportProgress !== null ? `导出中 (${exportProgress})` : '导出 JSON'}</span>
          </Button>
          <Button size="sm" variant="ghost" onClick={() => setConfirmClear(true)}>
            <Trash2 className="h-3 w-3" aria-hidden="true" />
            <span>清空</span>
          </Button>
        </div>
      </div>

      {/* Filter + Search Bar */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-1" role="group" aria-label="决策筛选">
          {FILTER_OPTIONS.map((opt) => {
            const active = filterKey === opt.id;
            return (
              <button
                key={opt.id}
                type="button"
                aria-pressed={active}
                onClick={() => {
                  setFilterKey(opt.id);
                  setPage(1);
                }}
                className={[
                  'rounded-[4px] border px-2.5 py-1 text-xs font-medium transition-colors',
                  active
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                ].join(' ')}
              >
                {opt.label}
              </button>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="协议筛选"
            value={protocolKey}
            onChange={(e) => {
              setProtocolKey(e.target.value as LogProtocolKey);
              setPage(1);
            }}
            className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
          >
            <option value="all">全部协议</option>
            <option value="openai">openai</option>
            <option value="anthropic">anthropic</option>
            <option value="gemini">gemini</option>
          </select>

          <form
            onSubmit={(e) => {
              e.preventDefault();
              setSearchQuery(searchInput);
              setPage(1);
            }}
            className="flex items-center gap-1.5"
          >
            <div className="relative">
              <Search
                className="pointer-events-none absolute left-2 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-[var(--text-muted)]"
                aria-hidden="true"
              />
              <input
                type="search"
                value={searchInput}
                onChange={(e) => {
                  const val = e.target.value;
                  setSearchInput(val);
                  if (val === '') {
                    setSearchQuery('');
                    setPage(1);
                  }
                }}
                placeholder="搜索内容 / role / 原因…"
                aria-label="搜索代理日志"
                className="h-7 w-48 sm:w-56 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] pl-7 pr-2 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
              />
            </div>
            <Button size="sm" variant="secondary" type="submit">
              搜索
            </Button>
          </form>
        </div>
      </div>

      {/* Error / 401 notice */}
      {errorMsg && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--status-error-tint)] px-4 py-2 text-xs text-[var(--status-error)]"
        >
          <span>{isAuthError ? `管理接口需要鉴权：${errorMsg}` : errorMsg}</span>
          <Button size="sm" variant="secondary" onClick={() => void loadLogs(false)}>
            重试
          </Button>
        </div>
      )}

      {/* List */}
      {loading && visibleLogs.length === 0 ? (
        <div className="p-4">
          <Skeleton lines={4} />
        </div>
      ) : visibleLogs.length === 0 ? (
        <div className="p-4">
          <EmptyState
            headingAs="h3"
            title="暂无符合条件的代理日志"
            description="发送一条客户端请求或点击上方「发送实测请求」，实时请求流与压缩对照将立即显示在这里。"
          />
        </div>
      ) : (
        <div className="divide-y divide-[var(--border-hairline)]">
          {visibleLogs.map((log) => {
            const expanded = expandedId === log.id;
            const detail = detailsById[log.id] ?? log;
            const meta = decisionMeta(log.decision);
            const detailErr = detailErrorById[log.id];
            const isDetailLoading = detailLoadingId === log.id;

            return (
              <div key={log.id} className="bg-[var(--bg-surface)]">
                <button
                  type="button"
                  onClick={() => void handleToggleExpand(log)}
                  aria-expanded={expanded}
                  className="flex w-full flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-left transition-colors hover:bg-[var(--bg-surface-2)]"
                >
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    {expanded ? (
                      <ChevronUp className="h-3.5 w-3.5 shrink-0 text-[var(--text-muted)]" aria-hidden="true" />
                    ) : (
                      <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[var(--text-muted)]" aria-hidden="true" />
                    )}
                    <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                      {log.timestamp || '—'}
                    </span>
                    <StatusTag tone={meta.tone} label={meta.label} />
                    <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]">
                      {log.protocol || 'unknown'}
                    </span>
                    <span className="rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-surface-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-muted)]">
                      {log.role || 'prompt'}
                    </span>
                    {log.cache_hit && (
                      <StatusTag tone="info" label="缓存命中" />
                    )}
                    {log.reason && (
                      <span className="max-w-md truncate text-xs text-[var(--text-muted)]">
                        {log.reason}
                      </span>
                    )}
                  </div>

                  <div className="flex items-center gap-3 font-mono text-xs tabular-nums">
                    {log.ratio && (
                      <span className="text-[var(--status-ok)] font-medium">{log.ratio}</span>
                    )}
                    {typeof log.elapsed_ms === 'number' && (
                      <span className="text-[var(--text-muted)]">{log.elapsed_ms} ms</span>
                    )}
                    {typeof log.upstream_status === 'number' && log.upstream_status > 0 && (
                      <span
                        className={
                          log.upstream_status >= 400
                            ? 'text-[var(--status-error)]'
                            : 'text-[var(--text-muted)]'
                        }
                      >
                        HTTP {log.upstream_status}
                      </span>
                    )}
                  </div>
                </button>

                {expanded && (
                  <div className="space-y-3 border-t border-[var(--border-subtle)] bg-[var(--bg-inset)] px-4 py-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-2 font-mono text-xs text-[var(--text-muted)] tabular-nums">
                        <span>ID: {detail.id}</span>
                        {detail.strategy && <span>策略: {detail.strategy}</span>}
                        {detail.validation_method && <span>校验: {detail.validation_method}</span>}
                        {detail.real_billing_ratio && <span>实计压缩: {detail.real_billing_ratio}</span>}
                        {detail.domains && detail.domains.length > 0 && (
                          <span>领域: {detail.domains.join(', ')}</span>
                        )}
                      </div>
                      <Button
                        size="sm"
                        variant="secondary"
                        onClick={() => void handleCopyDiagnostic(detail)}
                      >
                        {copiedLogId === log.id ? (
                          <>
                            <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                            <span className="text-[var(--status-ok)]">已复制脱敏诊断</span>
                          </>
                        ) : (
                          <>
                            <Copy className="h-3 w-3" aria-hidden="true" />
                            <span>复制脱敏诊断</span>
                          </>
                        )}
                      </Button>
                    </div>

                    {isDetailLoading ? (
                      <Skeleton lines={4} />
                    ) : detailErr ? (
                      <div className="rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2 text-xs text-[var(--status-error)]">
                        {detailErr}
                      </div>
                    ) : detail.body_evicted && !detail.original && !detail.compiled ? (
                      <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-2 text-xs text-[var(--text-muted)]">
                        该条记录正文已因内存上限淘汰（原文 {detail.original_chars ?? 0} 字符 / 编译{' '}
                        {detail.compiled_chars ?? 0} 字符）。
                      </div>
                    ) : (
                      <DiffViewer
                        original={detail.original || ''}
                        compiled={detail.compiled || ''}
                        originalLabel={`原文 (${detail.original_chars ?? (detail.original || '').length} 字符)`}
                        compiledLabel={`编译 DSL (${detail.compiled_chars ?? (detail.compiled || '').length} 字符)`}
                        className="!border-0 !rounded-none !bg-transparent"
                      />
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}

      {/* Pagination */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4 py-2 text-xs text-[var(--text-muted)] tabular-nums">
        <span className="font-mono">
          第 {page} / {totalPages} 页 · 共 {filteredTotal.toLocaleString()} 条
        </span>
        <div className="flex items-center gap-1.5">
          <Button
            size="sm"
            variant="secondary"
            disabled={page <= 1}
            onClick={() => setPage((p) => Math.max(1, p - 1))}
          >
            <ChevronLeft className="h-3.5 w-3.5" aria-hidden="true" />
            <span>上一页</span>
          </Button>
          <Button
            size="sm"
            variant="secondary"
            disabled={page >= totalPages}
            onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
          >
            <span>下一页</span>
            <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
          </Button>
        </div>
      </div>

      <ConfirmDialog
        open={confirmClear}
        title="清空实时代理日志"
        description="将清空当前内存中的实时请求流与日志明细（不影响已落盘的 30 天历史审计记录）。是否确认？"
        confirmLabel="确认清空"
        cancelLabel="取消"
        variant="danger"
        loading={clearing}
        onConfirm={handleClearLogs}
        onCancel={() => setConfirmClear(false)}
      />
    </section>
  );
}
