import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Download,
  Eye,
  History,
  Pause,
  Play,
  RefreshCw,
  Search,
  Trash2,
} from 'lucide-react';
import { apiClient, fetchPaginatedDeduplicated, redactDiagnosticText } from '../../../api/client';
import type { ProxyLog, ProxyLogsResponse } from '../../../api/types';
import { triggerBlobDownload } from '../../../components/proxy/formatters';
import Button from '../../../components/ui/Button';
import ConfirmDialog from '../../../components/ui/ConfirmDialog';
import EmptyState from '../../../components/ui/EmptyState';
import Skeleton from '../../../components/ui/Skeleton';
import StatusTag from '../../../components/ui/StatusTag';
import { useToast } from '../../../components/ui/ToastProvider';
import { useRuntime } from '../../../runtime/RuntimeContext';
import { useServerQuery } from '../../../runtime/useServerQuery';
import RequestInspectorDrawer, { type InspectorRecord } from '../../../shared/components/RequestInspectorDrawer';
import { decisionMeta, explainReason } from '../../../shared/formatting/reasons';
import { formatStrategyLabel } from '../../../shared/formatting/strategies';
import { formatExactTokens } from '../../../shared/formatting/tokens';
import {
  extractCompactBlockDelta,
  groupRecordsByRequest,
  type GroupedRequest,
  type RequestViewMode,
} from '../../../shared/grouping/requestGroups';

export type LogFilterKey = 'all' | 'adopted' | 'local_fast' | 'passthrough' | 'dry_run' | 'error';
export type LogProtocolKey = 'all' | 'openai' | 'anthropic' | 'gemini' | 'responses';

export interface LiveRequestListProps {
  authRevision: number;
  refreshSignal?: number;
  compactMobileLimit?: number;
  onSnapshot?: (snapshot: ProxyLogsResponse, startedAt?: number) => boolean | void;
  onOpenHistory?: () => void;
}

const FILTER_OPTIONS: Array<{ id: LogFilterKey; label: string; apiFilter: string }> = [
  { id: 'all', label: '全部', apiFilter: 'all' },
  { id: 'adopted', label: '已采用', apiFilter: 'adopted' },
  { id: 'local_fast', label: '本地压缩', apiFilter: 'local_fast' },
  { id: 'passthrough', label: '原文透传', apiFilter: 'kept_original' },
  { id: 'dry_run', label: 'Dry-Run', apiFilter: 'dry_run' },
  { id: 'error', label: '异常', apiFilter: 'upstream_error' },
];

const PAGE_SIZE = 20;
const POLL_INTERVAL_MS = 4000;
export const MAX_INSPECTOR_DETAIL_CACHE = 100;

export function getCachedLogDetail(cache: Map<string, ProxyLog>, id: string): ProxyLog | undefined {
  const hit = cache.get(id);
  if (hit === undefined) return undefined;
  cache.delete(id);
  cache.set(id, hit);
  return hit;
}

export function setCachedLogDetail(
  cache: Map<string, ProxyLog>,
  id: string,
  log: ProxyLog,
  maxEntries = MAX_INSPECTOR_DETAIL_CACHE,
): void {
  if (cache.has(id)) {
    cache.delete(id);
  }
  cache.set(id, log);
  while (cache.size > maxEntries) {
    const oldestKey = cache.keys().next().value;
    if (oldestKey === undefined) break;
    cache.delete(oldestKey);
  }
}

type LiveVisibleRow =
  | {
      kind: 'single';
      rowKey: string;
      topLevelIdx: number;
      log: ProxyLog;
    }
  | {
      kind: 'group';
      rowKey: string;
      topLevelIdx: number;
      group: GroupedRequest<ProxyLog>;
      isExpanded: boolean;
    }
  | {
      kind: 'child';
      rowKey: string;
      parentRowKey: string;
      topLevelIdx: number;
      group: GroupedRequest<ProxyLog>;
      log: ProxyLog;
      blockLabel: string;
    };

function LiveRequestListInner({
  authRevision,
  refreshSignal = 0,
  compactMobileLimit = 5,
  onSnapshot,
  onOpenHistory,
}: LiveRequestListProps) {
  const { pushToast } = useToast();
  const { health, isOffline, stale, isProvided, syncFromLogsSnapshot } = useRuntime();

  const [viewMode, setViewMode] = useState<RequestViewMode>('grouped');
  const [expandedGroupKeys, setExpandedGroupKeys] = useState<Set<string>>(() => new Set());
  const [filterKey, setFilterKey] = useState<LogFilterKey>('all');
  const [protocolKey, setProtocolKey] = useState<LogProtocolKey>('all');
  const [searchInput, setSearchInput] = useState('');
  const [searchQuery, setSearchQuery] = useState('');
  const [page, setPage] = useState(1);
  const [pollingPaused, setPollingPaused] = useState(false);
  const [showFilters, setShowFilters] = useState(false);
  const [mobileShowAll, setMobileShowAll] = useState(false);

  // Request Inspector drawer state
  const [inspectorOpen, setInspectorOpen] = useState(false);
  const [activeLog, setActiveLog] = useState<ProxyLog | null>(null);
  const [activeSiblings, setActiveSiblings] = useState<ProxyLog[]>([]);
  const [selectedRowKey, setSelectedRowKey] = useState<string | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [siblingLoading, setSiblingLoading] = useState(false);
  const [siblingError, setSiblingError] = useState<string | null>(null);

  const [exportProgress, setExportProgress] = useState<number | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);

  const detailsByIdRef = useRef<Map<string, ProxyLog>>(new Map());
  const detailAbortRef = useRef<AbortController | null>(null);
  const exportAbortRef = useRef<AbortController | null>(null);
  const rowRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const activeApiFilter = useMemo(
    () => FILTER_OPTIONS.find((item) => item.id === filterKey)?.apiFilter ?? 'all',
    [filterKey],
  );

  const logsQueryKey = useMemo(
    () => [activeApiFilter, protocolKey, searchQuery.trim(), page] as const,
    [activeApiFilter, protocolKey, searchQuery, page],
  );
  const serializedLogsQueryKey = useMemo(() => JSON.stringify(logsQueryKey), [logsQueryKey]);
  const inFlightQueryKeyRef = useRef<string>(serializedLogsQueryKey);
  const committedQueryKeyRef = useRef<string | null>(null);
  const hasQueryErrorRef = useRef(false);

  // A-P2-07 / R4-P2-06 / R5-P2-05 + HTTP 304 pagination/tab-return handling:
  // Always pass responses through RuntimeContext/onSnapshot with request-start startedAt so global
  // telemetry stays monotonically ordered and rejects retired instances. When HTTP 304 serves a
  // cached page slice whose snapshot_seq is older than a newer /healthz or another page, still
  // render the requested slice on fresh mount, page/filter switch, or error retry (same active
  // instance, online), while rejecting stale out-of-order refreshes on the already-displayed slice.
  const acceptLogsSnapshot = useCallback(
    (data: ProxyLogsResponse, meta?: { startedAt: number }): boolean => {
      const startedAt = meta?.startedAt;
      const targetQueryKey = inFlightQueryKeyRef.current;
      const acceptedGlobal = onSnapshot
        ? onSnapshot(data, startedAt) !== false
        : isProvided
          ? syncFromLogsSnapshot(data, startedAt)
          : true;
      if (acceptedGlobal) {
        committedQueryKeyRef.current = targetQueryKey;
        return true;
      }
      if (isOffline) {
        return false;
      }
      const activeInstanceId = health?.instance_id?.trim() || '';
      const payloadInstanceId = data.instance_id?.trim() || '';
      if (activeInstanceId && payloadInstanceId && activeInstanceId !== payloadInstanceId) {
        return false;
      }
      if (committedQueryKeyRef.current !== targetQueryKey || hasQueryErrorRef.current) {
        committedQueryKeyRef.current = targetQueryKey;
        return true;
      }
      return false;
    },
    [health?.instance_id, isOffline, isProvided, onSnapshot, syncFromLogsSnapshot],
  );

  // P2-01: Pass `protocol` as an independent server-side query param!
  // Never post-filter paginated slices on the client.
  const logsQuery = useServerQuery<ProxyLogsResponse>({
    queryFn: (signal) => {
      inFlightQueryKeyRef.current = serializedLogsQueryKey;
      return apiClient.getLogs(
        {
          page,
          page_size: PAGE_SIZE,
          filter: activeApiFilter,
          protocol: protocolKey !== 'all' ? protocolKey : undefined,
          q: searchQuery.trim() || undefined,
          view: 'summary',
        },
        signal,
      );
    },
    queryKey: logsQueryKey,
    deps: [authRevision, refreshSignal],
    pollIntervalMs: POLL_INTERVAL_MS,
    paused: pollingPaused || isOffline,
    acceptResult: acceptLogsSnapshot,
  });
  hasQueryErrorRef.current = Boolean(logsQuery.error);

  useEffect(() => {
    return () => {
      detailAbortRef.current?.abort();
      exportAbortRef.current?.abort();
    };
  }, []);

  const logs = useMemo(() => (Array.isArray(logsQuery.data?.logs) ? logsQuery.data.logs : []), [logsQuery.data?.logs]);
  const pagination = logsQuery.data?.pagination ?? null;
  const totalPages = Math.max(1, pagination?.total_pages ?? 1);
  const filteredTotal = pagination?.filtered_total ?? logs.length;

  const groupedRequests = useMemo(() => groupRecordsByRequest(logs), [logs]);

  const toggleGroup = useCallback((groupKey: string) => {
    setExpandedGroupKeys((prev) => {
      const next = new Set(prev);
      if (next.has(groupKey)) {
        next.delete(groupKey);
      } else {
        next.add(groupKey);
      }
      return next;
    });
  }, []);

  useEffect(() => {
    setExpandedGroupKeys(new Set());
  }, [activeApiFilter, protocolKey, searchQuery, page]);

  const visibleRows = useMemo<LiveVisibleRow[]>(() => {
    if (viewMode === 'flat') {
      return logs.map((log, idx) => ({
        kind: 'single',
        rowKey: log.id,
        topLevelIdx: idx,
        log,
      }));
    }
    const rows: LiveVisibleRow[] = [];
    groupedRequests.forEach((group, topLevelIdx) => {
      if (!group.isGrouped) {
        const only = group.entries[0];
        rows.push({
          kind: 'single',
          rowKey: only.id,
          topLevelIdx,
          log: only,
        });
        return;
      }
      const isExpanded = expandedGroupKeys.has(group.groupKey);
      rows.push({
        kind: 'group',
        rowKey: group.groupKey,
        topLevelIdx,
        group,
        isExpanded,
      });
      if (isExpanded) {
        group.entries.forEach((child, cIdx) => {
          rows.push({
            kind: 'child',
            rowKey: `child:${group.groupKey}:${child.id}`,
            parentRowKey: group.groupKey,
            topLevelIdx,
            group,
            log: child,
            blockLabel: group.blockLabels[cIdx] || child.role || 'block',
          });
        });
      }
    });
    return rows;
  }, [expandedGroupKeys, groupedRequests, logs, viewMode]);

  const topLevelCount = viewMode === 'grouped' ? groupedRequests.length : logs.length;

  useEffect(() => {
    rowRefs.current.length = visibleRows.length;
  }, [visibleRows.length]);

  const openInspector = useCallback(
    async (
      log: ProxyLog,
      siblings?: ProxyLog[],
      options?: { isSiblingSwitch?: boolean; rowKey?: string },
    ) => {
      const isSiblingSwitch = Boolean(options?.isSiblingSwitch);
      if (!isSiblingSwitch) {
        setSelectedRowKey(options?.rowKey ?? log.id);
        setInspectorOpen(true);
        setDetailError(null);
        setSiblingLoading(false);
        setSiblingError(null);
        if (siblings && siblings.length > 1) {
          const hydrated = siblings.map((s) => getCachedLogDetail(detailsByIdRef.current, s.id) ?? s);
          setActiveSiblings(hydrated);
        } else {
          setActiveSiblings([]);
        }
      } else {
        setSiblingError(null);
      }

      const cached = getCachedLogDetail(detailsByIdRef.current, log.id);
      if (cached) {
        detailAbortRef.current?.abort();
        detailAbortRef.current = null;
        setActiveLog(cached);
        setActiveSiblings((prev) => prev.map((s) => (s.id === cached.id ? cached : s)));
        if (isSiblingSwitch) {
          setSiblingLoading(false);
        } else {
          setDetailLoading(false);
        }
        return;
      }

      const needsDetail = Boolean(log.text_omitted) || (!log.original && !log.compiled && !log.body_evicted);
      if (!needsDetail) {
        detailAbortRef.current?.abort();
        detailAbortRef.current = null;
        setCachedLogDetail(detailsByIdRef.current, log.id, log);
        setActiveLog(log);
        setActiveSiblings((prev) => prev.map((s) => (s.id === log.id ? log : s)));
        if (isSiblingSwitch) {
          setSiblingLoading(false);
        } else {
          setDetailLoading(false);
        }
        return;
      }

      detailAbortRef.current?.abort();
      const controller = new AbortController();
      detailAbortRef.current = controller;
      setActiveLog(log);
      if (isSiblingSwitch) {
        setDetailLoading(false);
        setSiblingLoading(true);
      } else {
        setDetailLoading(true);
        setSiblingLoading(false);
      }

      try {
        const detail = await apiClient.getLogDetail(log.id, controller.signal);
        if (controller.signal.aborted) return;
        setCachedLogDetail(detailsByIdRef.current, log.id, detail.log);
        setActiveLog(detail.log);
        setActiveSiblings((prev) => prev.map((s) => (s.id === detail.log.id ? detail.log : s)));
      } catch (err) {
        if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
          return;
        }
        const msg = err instanceof Error ? err.message : '加载请求详情失败';
        if (isSiblingSwitch) {
          setSiblingError(msg);
        } else {
          setDetailError(msg);
        }
      } finally {
        if (detailAbortRef.current === controller) {
          detailAbortRef.current = null;
        }
        if (!controller.signal.aborted) {
          if (isSiblingSwitch) {
            setSiblingLoading(false);
          } else {
            setDetailLoading(false);
          }
        }
      }
    },
    [],
  );

  const handleSelectSibling = useCallback(
    (entry: InspectorRecord) => {
      void openInspector(entry as ProxyLog, undefined, { isSiblingSwitch: true });
    },
    [openInspector],
  );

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
              protocol: protocolKey !== 'all' ? protocolKey : undefined,
              q: searchQuery.trim() || undefined,
            },
            sig,
          ),
        extractItems: (res) => (Array.isArray(res.logs) ? res.logs : []),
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
      pushToast({ title: `已导出 ${redactedRecords.length} 条脱敏代理日志`, tone: 'ok' });
    } catch (err) {
      if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
        return;
      }
      const msg = err instanceof Error ? err.message : '导出代理日志失败';
      pushToast({ title: '导出代理日志失败', description: msg, tone: 'error' });
    } finally {
      if (exportAbortRef.current === controller) {
        exportAbortRef.current = null;
        if (!controller.signal.aborted) setExportProgress(null);
      }
    }
  };

  const handleClearLogs = async () => {
    setClearing(true);
    try {
      await apiClient.clearLogs();
      detailAbortRef.current?.abort();
      detailAbortRef.current = null;
      setDetailLoading(false);
      setSiblingLoading(false);
      setSiblingError(null);
      setInspectorOpen(false);
      setActiveLog(null);
      setActiveSiblings([]);
      setSelectedRowKey(null);
      setExpandedGroupKeys(new Set());
      detailsByIdRef.current.clear();
      setPage(1);
      await logsQuery.refetch({ silent: false });
      pushToast({ title: '已清空实时代理日志', tone: 'ok' });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '清空日志失败';
      pushToast({ title: '清空日志失败', description: msg, tone: 'error' });
    } finally {
      setClearing(false);
      setConfirmClear(false);
    }
  };

  const hasActiveFilter = filterKey !== 'all' || protocolKey !== 'all' || Boolean(searchQuery.trim());

  const isDryRunLog = (log: ProxyLog) =>
    log.mode === 'dry_run' ||
    log.decision === 'dry_run' ||
    log.decision === 'dry_run_would_adopt' ||
    log.reason_code === 'dry_run';

  const formatTokenSummary = (log: ProxyLog) => {
    const orig = log.metering?.original_tokens ?? log.est_orig_tokens ?? 0;
    if (isDryRunLog(log)) {
      if (orig <= 0) return null;
      const cand =
        log.metering?.candidate_tokens ??
        (log.metering?.saved_tokens ? Math.max(0, orig - log.metering.saved_tokens) : orig);
      return cand < orig
        ? `透传 ${formatExactTokens(orig)} (候选 ${formatExactTokens(cand)})`
        : `透传 ${formatExactTokens(orig)}`;
    }
    const sent =
      log.metering?.sent_tokens ??
      log.real_prompt_tokens ??
      (orig > 0 && log.metering?.saved_tokens ? Math.max(0, orig - log.metering.saved_tokens) : 0);
    if (orig > 0 && sent > 0) {
      return `${formatExactTokens(orig)} → ${formatExactTokens(sent)}`;
    }
    return null;
  };

  return (
    <section
      aria-label="实时代理日志流"
      data-testid="live-request-stream"
      className="babel-hairline-panel overflow-hidden"
    >
      {/* Header Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">实时请求</h2>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            {viewMode === 'grouped' && groupedRequests.length < logs.length
              ? `本页 ${groupedRequests.length} 次请求（${logs.length} 块）· 共 ${filteredTotal.toLocaleString()} 条`
              : `共 ${filteredTotal.toLocaleString()} 条`}
          </span>
          <span className="hidden font-mono text-xs text-[var(--text-faint)] lg:inline">
            ↑/↓ 切换行 · ←/→ 展开块 · Enter 打开详情
          </span>
          {stale && <StatusTag tone="warn" label="数据已过期" />}
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <div
            role="group"
            aria-label="实时请求展示模式"
            className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
          >
            <button
              type="button"
              aria-pressed={viewMode === 'grouped'}
              onClick={() => setViewMode('grouped')}
              className={[
                'inline-flex min-h-6 items-center rounded-[3px] px-2 py-0.5 text-xs font-medium transition-colors',
                viewMode === 'grouped'
                  ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                  : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
              ].join(' ')}
            >
              按请求聚合
            </button>
            <button
              type="button"
              aria-pressed={viewMode === 'flat'}
              onClick={() => setViewMode('flat')}
              className={[
                'inline-flex min-h-6 items-center rounded-[3px] px-2 py-0.5 text-xs font-medium transition-colors',
                viewMode === 'flat'
                  ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                  : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
              ].join(' ')}
            >
              按块展开
            </button>
          </div>
          <Button
            size="sm"
            variant="secondary"
            disabled={isOffline}
            onClick={() => setPollingPaused((p) => !p)}
            aria-pressed={pollingPaused}
          >
            {pollingPaused ? (
              <>
                <Play className="h-3 w-3" aria-hidden="true" />
                <span>恢复</span>
              </>
            ) : (
              <>
                <Pause className="h-3 w-3" aria-hidden="true" />
                <span>暂停</span>
              </>
            )}
          </Button>
          <Button
            size="sm"
            variant={showFilters || hasActiveFilter ? 'primary' : 'secondary'}
            aria-expanded={showFilters}
            onClick={() => setShowFilters((v) => !v)}
          >
            <Search className="h-3 w-3" aria-hidden="true" />
            <span>筛选</span>
          </Button>
          {onOpenHistory && (
            <Button size="sm" variant="ghost" onClick={onOpenHistory}>
              <History className="h-3 w-3" aria-hidden="true" />
              <span>历史</span>
            </Button>
          )}
          <Button
            size="sm"
            variant="ghost"
            disabled={isOffline}
            onClick={() => void logsQuery.refetch({ silent: false })}
            aria-label="刷新日志"
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
          </Button>
        </div>
      </div>

      {/* Filter + Search + Secondary Actions Bar (always accessible; collapsible on mobile) */}
      <div
        className={`${
          showFilters || hasActiveFilter ? 'flex' : 'hidden md:flex'
        } flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4 py-2`}
      >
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
                  'rounded-[4px] border px-2 py-1 text-xs font-medium transition-colors',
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
            <option value="anthropic">anthropic</option>
            <option value="openai">openai</option>
            <option value="responses">responses</option>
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
                placeholder="搜索内容 / 模型 / 原因…"
                aria-label="搜索代理日志"
                className="h-7 w-40 sm:w-52 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] pl-7 pr-2 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
              />
            </div>
            <Button size="sm" variant="secondary" type="submit">
              搜索
            </Button>
          </form>

          <Button
            size="sm"
            variant="ghost"
            disabled={isOffline || exportProgress !== null}
            loading={exportProgress !== null}
            onClick={() => void handleExportJSON()}
          >
            <Download className="h-3 w-3" aria-hidden="true" />
            <span>{exportProgress !== null ? `导出中 (${exportProgress})` : '导出 JSON'}</span>
          </Button>

          <Button size="sm" variant="ghost" disabled={isOffline} onClick={() => setConfirmClear(true)}>
            <Trash2 className="h-3 w-3" aria-hidden="true" />
            <span>清空</span>
          </Button>
        </div>
      </div>

      {/* Error / 401 notice */}
      {logsQuery.error && !isOffline && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--status-error-tint)] px-4 py-2 text-xs text-[var(--status-error)]"
        >
          <span>{logsQuery.isAuthError ? `管理接口需要鉴权：${logsQuery.error}` : logsQuery.error}</span>
          <Button size="sm" variant="secondary" onClick={() => void logsQuery.refetch({ silent: false })}>
            重试
          </Button>
        </div>
      )}

      {/* Request rows */}
      {logsQuery.loading && logs.length === 0 ? (
        <div className="p-4">
          <Skeleton lines={4} />
        </div>
      ) : logs.length === 0 ? (
        <div className="p-4">
          <EmptyState
            headingAs="h3"
            title="暂无符合条件的代理请求"
            description="调整筛选条件，或使用客户端发送请求 / 点击「链路测试」验证代理通路。"
          />
        </div>
      ) : (
        <div className="divide-y divide-[var(--border-subtle)]">
          {visibleRows.map((row, visIdx) => {
            const hideOnCompactMobile = !mobileShowAll && row.topLevelIdx >= compactMobileLimit;
            const isSelected = selectedRowKey === row.rowKey;

            const handleRowKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>) => {
              if (e.key === 'ArrowDown') {
                e.preventDefault();
                const nextIdx = Math.min(visibleRows.length - 1, visIdx + 1);
                const nextRow = visibleRows[nextIdx];
                if (nextRow) {
                  setSelectedRowKey(nextRow.rowKey);
                  rowRefs.current[nextIdx]?.focus();
                }
              } else if (e.key === 'ArrowUp') {
                e.preventDefault();
                const prevIdx = Math.max(0, visIdx - 1);
                const prevRow = visibleRows[prevIdx];
                if (prevRow) {
                  setSelectedRowKey(prevRow.rowKey);
                  rowRefs.current[prevIdx]?.focus();
                }
              } else if (e.key === 'ArrowRight' && row.kind === 'group') {
                e.preventDefault();
                if (!row.isExpanded) {
                  toggleGroup(row.group.groupKey);
                } else {
                  const firstChild = visibleRows[visIdx + 1];
                  if (firstChild && firstChild.kind === 'child' && firstChild.parentRowKey === row.rowKey) {
                    setSelectedRowKey(firstChild.rowKey);
                    rowRefs.current[visIdx + 1]?.focus();
                  }
                }
              } else if (e.key === 'ArrowLeft') {
                if (row.kind === 'group' && row.isExpanded) {
                  e.preventDefault();
                  toggleGroup(row.group.groupKey);
                } else if (row.kind === 'child') {
                  e.preventDefault();
                  const parentIdx = visibleRows.findIndex((r) => r.rowKey === row.parentRowKey);
                  if (parentIdx >= 0) {
                    setSelectedRowKey(visibleRows[parentIdx].rowKey);
                    rowRefs.current[parentIdx]?.focus();
                  }
                }
              } else if (e.key === 'Enter') {
                e.preventDefault();
                setSelectedRowKey(row.rowKey);
                if (row.kind === 'single') {
                  void openInspector(row.log, undefined, { rowKey: row.rowKey });
                } else if (row.kind === 'group') {
                  void openInspector(row.group.representative, row.group.entries, { rowKey: row.rowKey });
                } else {
                  void openInspector(row.log, row.group.entries, { rowKey: row.rowKey });
                }
              } else if (e.key === 'Escape' && !inspectorOpen && !confirmClear) {
                setSelectedRowKey(null);
              }
            };

            if (row.kind === 'single') {
              const log = row.log;
              const meta = decisionMeta(log.decision, log.cache_hit);
              const reasonInfo = explainReason({
                reason_code: log.reason_code,
                reason_label: log.reason_label,
                reason_detail: log.reason_detail,
                reason: log.reason,
                decision: log.decision,
                cache_hit: log.cache_hit,
              });
              const tokenPair = formatTokenSummary(log);

              return (
                <button
                  key={row.rowKey}
                  ref={(el) => {
                    rowRefs.current[visIdx] = el;
                  }}
                  type="button"
                  data-selected={isSelected ? 'true' : 'false'}
                  onClick={() => void openInspector(log, undefined, { rowKey: row.rowKey })}
                  onKeyDown={handleRowKeyDown}
                  className={[
                    hideOnCompactMobile ? 'hidden md:flex' : 'flex',
                    'w-full flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-left transition-colors focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)]',
                    isSelected ? 'bg-[var(--accent-tint)]/35' : 'hover:bg-[var(--bg-surface-2)]',
                  ].join(' ')}
                >
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                      {log.timestamp || '—'}
                    </span>
                    <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-primary)]">
                      {log.client_name || log.protocol || 'unknown'}
                    </span>
                    <StatusTag tone={meta.tone} label={meta.label} />
                    {!reasonInfo.adopted &&
                      reasonInfo.shortLabel !== meta.label &&
                      (reasonInfo.tone !== 'neutral' ? (
                        <StatusTag tone={reasonInfo.tone} label={reasonInfo.shortLabel} title={reasonInfo.detail} />
                      ) : (
                        <span className="truncate text-xs text-[var(--text-muted)]" title={reasonInfo.detail}>
                          {reasonInfo.shortLabel}
                        </span>
                      ))}
                    {log.upstream_model && (
                      <span className="hidden font-mono text-xs text-[var(--text-faint)] lg:inline">
                        {log.upstream_model}
                      </span>
                    )}
                  </div>

                  <div className="flex shrink-0 items-center gap-3 font-mono text-xs tabular-nums">
                    {tokenPair && <span className="text-[var(--text-secondary)]">{tokenPair}</span>}
                    {log.ratio ? (
                      <span
                        className={
                          reasonInfo.adopted
                            ? 'font-medium text-[var(--status-ok)]'
                            : 'text-[var(--text-muted)]'
                        }
                      >
                        {log.ratio}
                      </span>
                    ) : (
                      <span className="text-[var(--text-muted)]">{reasonInfo.shortLabel}</span>
                    )}
                    {typeof log.elapsed_ms === 'number' && (
                      <span className="hidden text-[var(--text-muted)] sm:inline">{log.elapsed_ms} ms</span>
                    )}
                    <Eye className="h-3.5 w-3.5 text-[var(--text-faint)]" aria-hidden="true" />
                  </div>
                </button>
              );
            }

            if (row.kind === 'group') {
              const { group, isExpanded } = row;
              const { summary, representative, newestEntry } = group;
              const meta = decisionMeta(summary.decision, summary.cacheHit);
              const reasonInfo = explainReason({
                reason_code: summary.reasonEntry.reason_code,
                reason_label: summary.reasonEntry.reason_label,
                reason_detail: summary.reasonEntry.reason_detail,
                reason: summary.reasonEntry.reason,
                decision: summary.decision,
                cache_hit: summary.cacheHit,
              });
              const blockCountTitle =
                summary.totalBlockReasonsCount > group.entries.length
                  ? `本页可见 ${group.entries.length} 块（整次请求共 ${summary.totalBlockReasonsCount} 块，部分块可能位于相邻分页或被筛选隐藏）`
                  : `同一次请求包含 ${group.entries.length} 个文本块`;

              return (
                <div
                  key={row.rowKey}
                  data-testid="live-request-group"
                  data-request-id={group.requestId || undefined}
                  className={[
                    hideOnCompactMobile ? 'hidden md:flex' : 'flex',
                    'w-full items-stretch transition-colors',
                    isSelected ? 'bg-[var(--accent-tint)]/35' : 'hover:bg-[var(--bg-surface-2)]',
                  ].join(' ')}
                >
                  <button
                    type="button"
                    aria-expanded={isExpanded}
                    aria-label={
                      isExpanded
                        ? `收起请求 ${group.requestId || representative.id} 的 ${group.entries.length} 个文本块`
                        : `展开请求 ${group.requestId || representative.id} 的 ${group.entries.length} 个文本块`
                    }
                    onClick={() => toggleGroup(group.groupKey)}
                    className="flex w-8 shrink-0 items-center justify-center text-[var(--text-muted)] transition-colors hover:bg-[var(--bg-surface-2)] hover:text-[var(--text-primary)] focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)]"
                  >
                    {isExpanded ? (
                      <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
                    ) : (
                      <ChevronRight className="h-3.5 w-3.5" aria-hidden="true" />
                    )}
                  </button>
                  <button
                    ref={(el) => {
                      rowRefs.current[visIdx] = el;
                    }}
                    type="button"
                    data-selected={isSelected ? 'true' : 'false'}
                    onClick={() => void openInspector(representative, group.entries, { rowKey: row.rowKey })}
                    onKeyDown={handleRowKeyDown}
                    className="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-2 py-2.5 pl-1 pr-4 text-left focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)]"
                  >
                    <div className="flex min-w-0 flex-wrap items-center gap-2">
                      <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                        {newestEntry.timestamp || '—'}
                      </span>
                      <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-primary)]">
                        {representative.client_name || representative.protocol || 'unknown'}
                      </span>
                      <span
                        title={blockCountTitle}
                        className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)] tabular-nums"
                      >
                        {group.entries.length} 块
                      </span>
                      <StatusTag tone={meta.tone} label={meta.label} />
                      {summary.rolesLabel && (
                        <span
                          title={summary.rolesFullTitle}
                          className="hidden max-w-[200px] truncate font-mono text-xs text-[var(--text-muted)] sm:inline"
                        >
                          {summary.rolesLabel}
                        </span>
                      )}
                      {representative.upstream_model && (
                        <span className="hidden font-mono text-xs text-[var(--text-faint)] lg:inline">
                          {representative.upstream_model}
                        </span>
                      )}
                    </div>

                    <div className="flex shrink-0 items-center gap-3 font-mono text-xs tabular-nums">
                      {summary.tokenSummaryText && (
                        <span className="text-[var(--text-secondary)]">{summary.tokenSummaryText}</span>
                      )}
                      {summary.savedPctLabel ? (
                        <span
                          className={
                            summary.isDryRun
                              ? 'font-medium text-[var(--status-warn)]'
                              : 'font-medium text-[var(--status-ok)]'
                          }
                        >
                          {summary.savedPctLabel}
                        </span>
                      ) : summary.savedTokens > 0 ? (
                        <span
                          className={
                            summary.isDryRun
                              ? 'font-medium text-[var(--status-warn)]'
                              : 'font-medium text-[var(--status-ok)]'
                          }
                        >
                          -{formatExactTokens(summary.savedTokens)}
                        </span>
                      ) : (
                        <span className="text-[var(--text-muted)]">{reasonInfo.shortLabel}</span>
                      )}
                      {typeof summary.elapsedMs === 'number' && (
                        <span className="hidden text-[var(--text-muted)] sm:inline">{summary.elapsedMs} ms</span>
                      )}
                      <Eye className="h-3.5 w-3.5 text-[var(--text-faint)]" aria-hidden="true" />
                    </div>
                  </button>
                </div>
              );
            }

            // Expanded flat child sub-row (ZERO nested cards!)
            const child = row.log;
            const childMeta = decisionMeta(child.decision, child.cache_hit);
            const childReason = explainReason({
              reason_code: child.reason_code,
              reason_label: child.reason_label,
              reason_detail: child.reason_detail,
              reason: child.reason,
              decision: child.decision,
              cache_hit: child.cache_hit,
            });
            const childDelta = extractCompactBlockDelta(child);

            return (
              <button
                key={row.rowKey}
                ref={(el) => {
                  rowRefs.current[visIdx] = el;
                }}
                type="button"
                data-group-child={row.group.groupKey}
                data-selected={isSelected ? 'true' : 'false'}
                onClick={() => void openInspector(child, row.group.entries, { rowKey: row.rowKey })}
                onKeyDown={handleRowKeyDown}
                className={[
                  hideOnCompactMobile ? 'hidden md:flex' : 'flex',
                  'w-full flex-wrap items-center justify-between gap-2 border-l-2 border-l-[var(--accent-primary)]/45 bg-[var(--bg-inset)]/60 py-2 pl-9 pr-4 text-left transition-colors focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)]',
                  isSelected ? 'bg-[var(--accent-tint)]/35' : 'hover:bg-[var(--bg-surface-2)]',
                ].join(' ')}
              >
                <div className="flex min-w-0 flex-wrap items-center gap-2">
                  <span className="max-w-[220px] truncate rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-primary)]">
                    {row.blockLabel}
                  </span>
                  <StatusTag tone={childMeta.tone} label={childMeta.label} />
                  {child.strategy ? (
                    <span className="hidden max-w-[180px] truncate font-mono text-xs text-[var(--text-muted)] sm:inline">
                      {formatStrategyLabel(child.strategy)}
                    </span>
                  ) : (
                    !childReason.adopted &&
                    childReason.shortLabel !== childMeta.label && (
                      <span
                        title={childReason.detail}
                        className="hidden max-w-[180px] truncate text-xs text-[var(--text-muted)] sm:inline"
                      >
                        {childReason.shortLabel}
                      </span>
                    )
                  )}
                </div>

                <div className="flex shrink-0 items-center gap-3 font-mono text-xs tabular-nums">
                  {childDelta.tokenPair && (
                    <span className="text-[var(--text-secondary)]">{childDelta.tokenPair}</span>
                  )}
                  {childDelta.pctLabel ? (
                    <span
                      className={
                        childDelta.isDryRun
                          ? 'font-medium text-[var(--status-warn)]'
                          : 'font-medium text-[var(--status-ok)]'
                      }
                    >
                      {childDelta.pctLabel}
                    </span>
                  ) : (
                    <span className="text-[var(--text-muted)]">{childReason.shortLabel}</span>
                  )}
                  {typeof child.elapsed_ms === 'number' && (
                    <span className="hidden text-[var(--text-muted)] sm:inline">{child.elapsed_ms} ms</span>
                  )}
                  <Eye className="h-3.5 w-3.5 text-[var(--text-faint)]" aria-hidden="true" />
                </div>
              </button>
            );
          })}

          {topLevelCount > compactMobileLimit && (
            <div className="flex justify-center py-2 md:hidden">
              <Button
                size="sm"
                variant="ghost"
                aria-expanded={mobileShowAll}
                onClick={() => setMobileShowAll((v) => !v)}
              >
                {mobileShowAll ? `仅显示最近 ${compactMobileLimit} 条` : `展开本页全部 ${topLevelCount} 条`}
              </Button>
            </div>
          )}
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

      {/* Unified Right Slide-Over Request Inspector */}
      <RequestInspectorDrawer
        open={inspectorOpen}
        loading={detailLoading}
        error={detailError}
        record={activeLog}
        siblingRecords={activeSiblings.length > 1 ? activeSiblings : undefined}
        activeSiblingId={activeLog?.id}
        siblingLoading={siblingLoading}
        siblingError={siblingError}
        onSelectSibling={handleSelectSibling}
        onRetrySibling={() => {
          if (activeLog) void openInspector(activeLog, undefined, { isSiblingSwitch: true });
        }}
        onClose={() => {
          detailAbortRef.current?.abort();
          detailAbortRef.current = null;
          setDetailLoading(false);
          setSiblingLoading(false);
          setSiblingError(null);
          setInspectorOpen(false);
        }}
        onRetry={() => {
          if (activeLog) {
            void openInspector(
              activeLog,
              activeSiblings.length > 1 ? activeSiblings : undefined,
              { rowKey: selectedRowKey ?? activeLog.id },
            );
          }
        }}
      />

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

const LiveRequestList = memo(LiveRequestListInner);
LiveRequestList.displayName = 'LiveRequestList';

export default LiveRequestList;
