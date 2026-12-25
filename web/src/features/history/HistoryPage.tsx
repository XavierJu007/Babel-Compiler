import { type KeyboardEvent, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Download,
  Eye,
  RefreshCw,
  RotateCcw,
  Search,
  Trash2,
  X,
} from 'lucide-react';
import { apiClient, fetchPaginatedDeduplicated } from '../../api/client';
import type { AuditHistoryEntry, AuditHistoryResponse } from '../../api/types';
import { buildAuditCSV, buildAuditJSON, formatBytes } from '../../components/history/exportUtils';
import { triggerBlobDownload } from '../../components/proxy/formatters';
import SpotlightCard from '../../components/react-bits/SpotlightCard';
import Button from '../../components/ui/Button';
import ConfirmDialog from '../../components/ui/ConfirmDialog';
import EmptyState from '../../components/ui/EmptyState';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag from '../../components/ui/StatusTag';
import { useToast } from '../../components/ui/ToastProvider';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import RequestInspectorDrawer, { type InspectorRecord } from '../../shared/components/RequestInspectorDrawer';
import { decisionMeta, explainReason } from '../../shared/formatting/reasons';
import { formatStrategyLabel } from '../../shared/formatting/strategies';
import { formatExactTokens } from '../../shared/formatting/tokens';
import {
  extractCompactBlockDelta,
  groupRecordsByRequest,
  type GroupedRequest,
  type RequestViewMode,
} from '../../shared/grouping/requestGroups';
import type { ViewProps } from '../proxy/ProxyPage';

function splitCompactHistoryTimestamp(raw?: string): { datePrefix: string | null; timeText: string } {
  const value = String(raw || '').trim();
  if (!value) return { datePrefix: null, timeText: '—' };
  const match = value.match(/^\d{4}-(\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})/);
  if (match) {
    return { datePrefix: match[1], timeText: match[2] };
  }
  return { datePrefix: null, timeText: value };
}

function formatCompactHistoryTimestamp(raw?: string): string {
  const { datePrefix, timeText } = splitCompactHistoryTimestamp(raw);
  return datePrefix ? `${datePrefix} ${timeText}` : timeText;
}

function CompactHistoryTimestamp({ raw }: { raw?: string }) {
  const { datePrefix, timeText } = splitCompactHistoryTimestamp(raw);
  return (
    <>
      {datePrefix && <span className="hidden sm:inline">{datePrefix} </span>}
      {timeText}
    </>
  );
}

function formatHistoryElapsed(entry: AuditHistoryEntry): string {
  if (typeof entry.elapsed_ms === 'number' && entry.elapsed_ms > 0) {
    return `${entry.elapsed_ms} ms`;
  }
  const isSubMsCompleted =
    entry.elapsed_ms === 0 ||
    Boolean(entry.cache_hit) ||
    entry.decision === 'local_fast' ||
    entry.strategy === 'local_fast' ||
    entry.strategy === 'code_block_dedup' ||
    entry.strategy === 'tool_result_dedup' ||
    entry.strategy === 'compile_cache' ||
    entry.reason_code === 'adopted_local' ||
    entry.reason_code === 'adopted_cache';
  return isSubMsCompleted ? '<1 ms' : '—';
}

const HISTORY_DRILLDOWN_STORAGE_KEY = 'babel:history_drilldown_filter';
const VALID_HISTORY_PROTOCOLS = new Set(['anthropic', 'openai', 'responses', 'gemini', 'compiler']);

interface HistoryDrilldownContext {
  protocol: string;
  query: string;
  label: string;
}

function peekHistoryDrilldownFilter(): HistoryDrilldownContext | null {
  try {
    if (typeof sessionStorage === 'undefined' || typeof sessionStorage.getItem !== 'function') {
      return null;
    }
    const raw = sessionStorage.getItem(HISTORY_DRILLDOWN_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Record<string, unknown> | null;
    if (!parsed || typeof parsed !== 'object') return null;
    const rawProto = typeof parsed.protocol === 'string' ? parsed.protocol.trim().toLowerCase() : '';
    const validProtocol = VALID_HISTORY_PROTOCOLS.has(rawProto) ? rawProto : '';
    const query = typeof parsed.query === 'string' ? parsed.query.trim() : '';
    const rawLabel = typeof parsed.label === 'string' ? parsed.label.trim() : '';
    const label = rawLabel || [validProtocol, query].filter(Boolean).join(' · ');
    if (!validProtocol && !query && !label) return null;
    return { protocol: validProtocol, query, label };
  } catch {
    return null;
  }
}

type HistoryVisibleRow =
  | {
      kind: 'single';
      rowKey: string;
      entry: AuditHistoryEntry;
    }
  | {
      kind: 'group';
      rowKey: string;
      group: GroupedRequest<AuditHistoryEntry>;
      isExpanded: boolean;
    }
  | {
      kind: 'child';
      rowKey: string;
      parentRowKey: string;
      group: GroupedRequest<AuditHistoryEntry>;
      entry: AuditHistoryEntry;
      blockLabel: string;
    };

export default function HistoryPage({ authRevision }: ViewProps) {
  const { pushToast } = useToast();
  const { isOffline } = useRuntime();

  const [initialDrilldown] = useState<HistoryDrilldownContext | null>(() => peekHistoryDrilldownFilter());
  const [viewMode, setViewMode] = useState<RequestViewMode>('grouped');
  const [expandedGroupKeys, setExpandedGroupKeys] = useState<Set<string>>(() => new Set());
  const [source, setSource] = useState('all');
  const [decision, setDecision] = useState('all');
  const [protocol, setProtocol] = useState(() => initialDrilldown?.protocol || 'all');
  const [range, setRange] = useState('30d');
  const [searchInput, setSearchInput] = useState(() => initialDrilldown?.query || '');
  const [searchQuery, setSearchQuery] = useState(() => initialDrilldown?.query || '');
  const [drilldownContext, setDrilldownContext] = useState<HistoryDrilldownContext | null>(initialDrilldown);
  const [pageSize, setPageSize] = useState<20 | 50 | 100>(20);
  const [page, setPage] = useState(1);

  const [drawerOpen, setDrawerOpen] = useState(false);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [activeEntry, setActiveEntry] = useState<AuditHistoryEntry | null>(null);
  const [activeSiblings, setActiveSiblings] = useState<AuditHistoryEntry[]>([]);
  const [siblingLoading, setSiblingLoading] = useState(false);
  const [siblingError, setSiblingError] = useState<string | null>(null);
  const [selectedRowKey, setSelectedRowKey] = useState<string | null>(null);

  const [exportFormat, setExportFormat] = useState<'json' | 'csv' | null>(null);
  const [exportProgress, setExportProgress] = useState<number>(0);

  const [confirmClear, setConfirmClear] = useState(false);
  const [clearing, setClearing] = useState(false);

  const detailAbortRef = useRef<AbortController | null>(null);
  const exportAbortRef = useRef<AbortController | null>(null);
  const drawerDetailCacheRef = useRef<Map<string, AuditHistoryEntry>>(new Map());
  const rowRefs = useRef<Array<HTMLTableRowElement | null>>([]);

  // P2-01: Send independent `protocol` param to server before pagination
  const historyQuery = useServerQuery<AuditHistoryResponse>({
    queryFn: (signal) =>
      apiClient.getHistory(
        {
          page,
          page_size: pageSize,
          source: source !== 'all' ? source : undefined,
          decision: decision !== 'all' ? decision : undefined,
          protocol: protocol !== 'all' ? protocol : undefined,
          range: range !== 'all' ? range : undefined,
          q: searchQuery.trim() || undefined,
          view: 'summary',
        },
        signal,
      ),
    deps: [decision, page, pageSize, protocol, range, searchQuery, source, authRevision],
  });

  useEffect(() => {
    try {
      if (typeof sessionStorage !== 'undefined' && typeof sessionStorage.removeItem === 'function') {
        sessionStorage.removeItem(HISTORY_DRILLDOWN_STORAGE_KEY);
      }
    } catch {
      // Ignore restricted sessionStorage contexts.
    }
    return () => {
      detailAbortRef.current?.abort();
      exportAbortRef.current?.abort();
    };
  }, []);

  const handleResetDrilldown = () => {
    setProtocol('all');
    setSearchInput('');
    setSearchQuery('');
    setPage(1);
    setDrilldownContext(null);
  };

  const entries = useMemo(
    () => (Array.isArray(historyQuery.data?.entries) ? historyQuery.data.entries : []),
    [historyQuery.data?.entries],
  );
  const pagination = historyQuery.data?.pagination ?? null;
  const summary = historyQuery.data?.summary ?? null;
  const storage = historyQuery.data?.storage ?? null;

  const groupedRequests = useMemo(() => groupRecordsByRequest(entries), [entries]);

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
  }, [decision, page, pageSize, protocol, range, searchQuery, source]);

  const visibleRows = useMemo<HistoryVisibleRow[]>(() => {
    if (viewMode === 'flat') {
      return entries.map((entry) => ({
        kind: 'single',
        rowKey: entry.id,
        entry,
      }));
    }
    const rows: HistoryVisibleRow[] = [];
    for (const group of groupedRequests) {
      if (!group.isGrouped) {
        const only = group.entries[0];
        rows.push({
          kind: 'single',
          rowKey: only.id,
          entry: only,
        });
        continue;
      }
      const isExpanded = expandedGroupKeys.has(group.groupKey);
      rows.push({
        kind: 'group',
        rowKey: group.groupKey,
        group,
        isExpanded,
      });
      if (isExpanded) {
        group.entries.forEach((child, cIdx) => {
          rows.push({
            kind: 'child',
            rowKey: `child:${group.groupKey}:${child.id}`,
            parentRowKey: group.groupKey,
            group,
            entry: child,
            blockLabel: group.blockLabels[cIdx] || child.role || 'block',
          });
        });
      }
    }
    return rows;
  }, [entries, expandedGroupKeys, groupedRequests, viewMode]);

  useEffect(() => {
    rowRefs.current.length = visibleRows.length;
  }, [visibleRows.length]);

  const openDetail = useCallback(
    async (
      entry: AuditHistoryEntry,
      siblings?: AuditHistoryEntry[],
      options?: { isSiblingSwitch?: boolean; rowKey?: string },
    ) => {
      const isSiblingSwitch = Boolean(options?.isSiblingSwitch);
      if (!isSiblingSwitch) {
        // S7-UI-05: Per-drawer-session cache only — clear when starting a new inspector session
        drawerDetailCacheRef.current.clear();
        setSelectedRowKey(options?.rowKey ?? entry.id);
        setDrawerOpen(true);
        setDetailError(null);
        setSiblingLoading(false);
        setSiblingError(null);
        setActiveSiblings(siblings && siblings.length > 1 ? siblings : []);
      } else {
        setSiblingError(null);
        const cached = drawerDetailCacheRef.current.get(entry.id);
        if (cached) {
          detailAbortRef.current?.abort();
          detailAbortRef.current = null;
          setActiveEntry(cached);
          setActiveSiblings((prev) => prev.map((s) => (s.id === cached.id ? cached : s)));
          setSiblingLoading(false);
          return;
        }
      }

      if (!entry.text_omitted && (entry.original || entry.compiled || entry.body_evicted)) {
        detailAbortRef.current?.abort();
        detailAbortRef.current = null;
        drawerDetailCacheRef.current.set(entry.id, entry);
        setActiveEntry(entry);
        setActiveSiblings((prev) => prev.map((s) => (s.id === entry.id ? entry : s)));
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
      setActiveEntry(entry);
      if (isSiblingSwitch) {
        setDetailLoading(false);
        setSiblingLoading(true);
      } else {
        setDetailLoading(true);
        setSiblingLoading(false);
      }

      try {
        const detail = await apiClient.getHistoryDetail(entry.id, controller.signal);
        if (controller.signal.aborted) return;
        drawerDetailCacheRef.current.set(detail.entry.id, detail.entry);
        setActiveEntry(detail.entry);
        setActiveSiblings((prev) => prev.map((s) => (s.id === detail.entry.id ? detail.entry : s)));
      } catch (err) {
        if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
          return;
        }
        const msg = err instanceof Error ? err.message : '加载详情失败';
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
      void openDetail(entry as AuditHistoryEntry, undefined, { isSiblingSwitch: true });
    },
    [openDetail],
  );

  const handleExport = async (format: 'json' | 'csv') => {
    if (exportFormat !== null) return;
    exportAbortRef.current?.abort();
    const controller = new AbortController();
    exportAbortRef.current = controller;
    setExportFormat(format);
    setExportProgress(0);

    try {
      const collected = await fetchPaginatedDeduplicated<AuditHistoryResponse, AuditHistoryEntry>({
        pageSize: 100,
        maxRecords: 2000,
        signal: controller.signal,
        fetchPage: (p, size, sig) =>
          apiClient.getHistory(
            {
              page: p,
              page_size: size,
              source: source !== 'all' ? source : undefined,
              decision: decision !== 'all' ? decision : undefined,
              protocol: protocol !== 'all' ? protocol : undefined,
              range: range !== 'all' ? range : undefined,
              q: searchQuery.trim() || undefined,
            },
            sig,
          ),
        extractItems: (res) => (Array.isArray(res.entries) ? res.entries : []),
        extractTotalPages: (res) => res.pagination?.total_pages ?? 1,
        getId: (item) => item.id,
        onProgress: (count) => setExportProgress(count),
      });

      if (controller.signal.aborted) return;

      const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
      if (format === 'csv') {
        triggerBlobDownload(
          `babel-audit-history-${stamp}.csv`,
          buildAuditCSV(collected),
          'text/csv;charset=utf-8',
        );
      } else {
        triggerBlobDownload(
          `babel-audit-history-${stamp}.json`,
          buildAuditJSON(
            collected,
            { source, decision, protocol, range, q: searchQuery },
            summary,
            storage,
          ),
          'application/json;charset=utf-8',
        );
      }
      pushToast({
        title: `已导出 ${collected.length} 条历史记录 (${format.toUpperCase()})`,
        tone: 'ok',
      });
    } catch (err) {
      if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
        return;
      }
      const msg = err instanceof Error ? err.message : '导出历史记录失败';
      pushToast({ title: '导出历史记录失败', description: msg, tone: 'error' });
    } finally {
      if (exportAbortRef.current === controller) {
        exportAbortRef.current = null;
        if (!controller.signal.aborted) {
          setExportFormat(null);
          setExportProgress(0);
        }
      }
    }
  };

  const handleClearHistory = async () => {
    setClearing(true);
    try {
      const res = await apiClient.clearHistory();
      detailAbortRef.current?.abort();
      detailAbortRef.current = null;
      drawerDetailCacheRef.current.clear();
      setDetailLoading(false);
      setSiblingLoading(false);
      setSiblingError(null);
      setDrawerOpen(false);
      setActiveEntry(null);
      setActiveSiblings([]);
      setSelectedRowKey(null);
      setExpandedGroupKeys(new Set());
      setPage(1);
      await historyQuery.refetch({ silent: false });
      if (res.retry_pending) {
        pushToast({
          title: '已清空内存历史记录，磁盘清理待重试',
          description: res.error ? `持久化暂未落盘：${res.error}` : '写入持久化文件失败，将在后续周期自动重试。',
          tone: 'warn',
        });
      } else if (res.persistence_committed === false) {
        pushToast({
          title: '已清空当前实例内存历史（只读隔离未改写磁盘）',
          tone: 'info',
        });
      } else {
        pushToast({ title: '已清空持久化历史记录', tone: 'ok' });
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : '清空历史记录失败';
      pushToast({ title: '清空历史记录失败', description: msg, tone: 'error' });
    } finally {
      setClearing(false);
      setConfirmClear(false);
    }
  };

  const totalEntries = Number(summary?.total ?? 0);
  const totalSaved = Number(summary?.saved_tokens ?? 0);
  const adoptedTotal = Number(summary?.adopted_count ?? 0) + Number(summary?.local_count ?? 0);
  const adoptedRatePct = totalEntries > 0 ? (adoptedTotal / totalEntries) * 100 : 0;
  const totalPages = Math.max(1, pagination?.total_pages ?? 1);
  const filteredTotal = pagination?.filtered_total ?? entries.length;

  return (
    <section className="space-y-4">
      {/* Header (static H1) */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">历史记录</h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            {summary?.retention_days ?? 30} 天持久化脱敏审计记录、服务端多维筛选、请求检查器与去重导出
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {historyQuery.stale && <StatusTag tone="warn" label="数据已过期" />}
          <StatusTag tone="neutral" label={`${summary?.retention_days ?? 30}d 持久化审计`} />
          {storage?.persisted !== undefined && (
            <StatusTag
              tone={storage.persisted ? 'ok' : 'warn'}
              label={storage.persisted ? '已落盘' : '仅内存'}
            />
          )}
        </div>
      </div>

      {/* Summary KPI Bar (no CountUp jitter) */}
      <div
        className={`grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4 ${
          historyQuery.stale ? 'opacity-75' : ''
        }`}
      >
        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">审计总记录</div>
          <div className="babel-kpi-secondary mt-1.5 text-[var(--text-primary)]">
            {totalEntries.toLocaleString()}
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            代理 {(summary?.proxy_count ?? 0).toLocaleString()} · 编译台 {(summary?.compile_count ?? 0).toLocaleString()}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">历史记录累计缩减 Token</div>
          <div className="babel-kpi-secondary mt-1.5 text-[var(--status-ok)]">
            {formatExactTokens(totalSaved)}
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            原始 {formatExactTokens(summary?.orig_tokens ?? 0)} tok
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">采纳与本地压缩占比</div>
          <div className="babel-kpi-secondary mt-1.5 text-[var(--accent-cyan)]">
            {adoptedRatePct.toFixed(1)}%
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            采用 {summary?.adopted_count ?? 0} · 本地 {summary?.local_count ?? 0} · 异常{' '}
            {(summary?.error_count ?? 0) + (summary?.failed_count ?? 0)}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">存储占用与去重节省</div>
          <div className="babel-kpi-secondary mt-1.5 text-[var(--text-primary)]">
            {formatBytes(storage?.unique_bytes)}
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            条目 {storage?.entries ?? 0} · 去重省 {formatBytes(storage?.dedup_saved_bytes)}
          </div>
        </SpotlightCard>
      </div>

      {/* Filters & Export Toolbar */}
      <div className="babel-hairline-panel space-y-2.5 p-3.5">
        {drilldownContext && (
          <div
            role="status"
            data-testid="history-drilldown-banner"
            className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--accent-primary)]/40 bg-[var(--accent-tint)] px-3 py-2 text-xs"
          >
            <div className="flex flex-wrap items-center gap-2 text-[var(--text-primary)]">
              <span className="font-medium">来自节省看板下钻: {drilldownContext.label}</span>
              {drilldownContext.protocol && (
                <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]">
                  协议={drilldownContext.protocol}
                </span>
              )}
              {drilldownContext.query && (
                <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]">
                  筛选={drilldownContext.query}
                </span>
              )}
            </div>
            <div className="flex items-center gap-1.5">
              <Button size="sm" variant="secondary" onClick={handleResetDrilldown}>
                <RotateCcw className="h-3 w-3" aria-hidden="true" />
                <span>重置筛选</span>
              </Button>
              <button
                type="button"
                onClick={() => setDrilldownContext(null)}
                aria-label="关闭下钻提示"
                className="inline-flex h-6 w-6 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)]"
              >
                <X className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            </div>
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label="来源筛选"
              value={source}
              onChange={(e) => {
                setSource(e.target.value);
                setPage(1);
              }}
              className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
            >
              <option value="all">全部来源</option>
              <option value="proxy">透明代理 (proxy)</option>
              <option value="compile">编译台 (compile)</option>
            </select>

            <select
              aria-label="决策状态筛选"
              value={decision}
              onChange={(e) => {
                setDecision(e.target.value);
                setPage(1);
              }}
              className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
            >
              <option value="all">全部状态</option>
              <option value="adopted">已采用 (adopted)</option>
              <option value="local_fast">本地压缩 (local_fast)</option>
              <option value="kept_original">原文透传 (kept_original)</option>
              <option value="dry_run">Dry-Run 命中</option>
              <option value="upstream_error">上游异常</option>
              <option value="failed">校验回退</option>
            </select>

            <select
              aria-label="协议筛选"
              value={protocol}
              onChange={(e) => {
                setProtocol(e.target.value);
                setPage(1);
              }}
              className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
            >
              <option value="all">全部协议</option>
              <option value="anthropic">anthropic</option>
              <option value="openai">openai</option>
              <option value="responses">responses</option>
              <option value="gemini">gemini</option>
              <option value="compiler">compiler</option>
            </select>

            <select
              aria-label="时间范围筛选"
              value={range}
              onChange={(e) => {
                setRange(e.target.value);
                setPage(1);
              }}
              className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
            >
              <option value="1h">近 1 小时</option>
              <option value="24h">近 24 小时</option>
              <option value="7d">近 7 天</option>
              <option value="30d">近 30 天</option>
              <option value="all">全部保留期</option>
            </select>

            <select
              aria-label="每页条数"
              value={String(pageSize)}
              onChange={(e) => {
                setPageSize(Number(e.target.value) as 20 | 50 | 100);
                setPage(1);
              }}
              className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
            >
              <option value="20">20 / 页</option>
              <option value="50">50 / 页</option>
              <option value="100">100 / 页</option>
            </select>
          </div>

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
                placeholder="搜索历史正文 / ID / 原因…"
                aria-label="搜索历史记录"
                className="h-7 w-48 sm:w-56 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] pl-7 pr-2 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
              />
            </div>
            <Button size="sm" variant="secondary" type="submit">
              搜索
            </Button>
          </form>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-2.5">
          <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            <span>
              {viewMode === 'grouped' && groupedRequests.length < entries.length
                ? `本页 ${groupedRequests.length} 次请求（${entries.length} 块）· 匹配 ${filteredTotal.toLocaleString()} 条`
                : `匹配 ${filteredTotal.toLocaleString()} 条`}
            </span>
            <span className="hidden text-[var(--text-faint)] sm:inline">
              ↑/↓ 切换行 · ←/→ 展开块 · Enter 打开请求检查器 · Esc 关闭
            </span>
            {exportFormat !== null && (
              <span className="text-[var(--accent-cyan)]">
                正在导出 {exportFormat.toUpperCase()} · 已收集 {exportProgress} 条…
              </span>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <div
              role="group"
              aria-label="历史记录展示模式"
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
              onClick={() => void historyQuery.refetch({ silent: false })}
              aria-label="刷新历史"
            >
              <RefreshCw className="h-3 w-3" aria-hidden="true" />
              <span>刷新</span>
            </Button>
            <Button
              size="sm"
              variant="secondary"
              disabled={isOffline || exportFormat !== null}
              loading={exportFormat === 'json'}
              onClick={() => void handleExport('json')}
            >
              <Download className="h-3 w-3" aria-hidden="true" />
              <span>{exportFormat === 'json' ? `导出中 (${exportProgress})` : '导出 JSON'}</span>
            </Button>
            <Button
              size="sm"
              variant="secondary"
              disabled={isOffline || exportFormat !== null}
              loading={exportFormat === 'csv'}
              onClick={() => void handleExport('csv')}
            >
              <Download className="h-3 w-3" aria-hidden="true" />
              <span>{exportFormat === 'csv' ? `导出中 (${exportProgress})` : '导出 CSV'}</span>
            </Button>
            <Button size="sm" variant="ghost" disabled={isOffline} onClick={() => setConfirmClear(true)}>
              <Trash2 className="h-3 w-3" aria-hidden="true" />
              <span>清空历史</span>
            </Button>
          </div>
        </div>
      </div>

      {historyQuery.error && !isOffline && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2 text-xs text-[var(--status-error)]"
        >
          <span>{historyQuery.isAuthError ? `管理接口需要鉴权：${historyQuery.error}` : historyQuery.error}</span>
          <Button size="sm" variant="secondary" onClick={() => void historyQuery.refetch({ silent: false })}>
            重试
          </Button>
        </div>
      )}

      {/* Entries Table */}
      <div className="babel-hairline-panel overflow-hidden">
        {historyQuery.loading && entries.length === 0 ? (
          <div className="p-4">
            <Skeleton lines={5} />
          </div>
        ) : entries.length === 0 ? (
          <div className="p-4">
            <EmptyState
              title="暂无历史审计记录"
              description="当前筛选条件下没有匹配记录。调整时间范围或筛选项，或先通过代理/编译台生成样本。"
            />
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table role="table" className="block w-full border-collapse text-left text-xs tabular-nums lg:table">
              <thead role="rowgroup" className="hidden lg:table-header-group">
                <tr
                  role="row"
                  className="border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-xs text-[var(--text-muted)]"
                >
                  <th scope="col" role="columnheader" className="px-4 py-2.5 font-medium">时间</th>
                  <th scope="col" role="columnheader" className="px-3 py-2.5 font-medium">来源 / 协议</th>
                  <th scope="col" role="columnheader" className="px-3 py-2.5 font-medium">决策与原因</th>
                  <th scope="col" role="columnheader" className="px-3 py-2.5 text-right font-medium">节省 / 压缩比</th>
                  <th scope="col" role="columnheader" className="px-3 py-2.5 text-right font-medium">延迟</th>
                  <th scope="col" role="columnheader" className="px-4 py-2.5 text-right font-medium">操作</th>
                </tr>
              </thead>
              <tbody role="rowgroup" className="block divide-y divide-[var(--border-subtle)] lg:table-row-group">
                {visibleRows.map((row, visIdx) => {
                  const isSelected = selectedRowKey === row.rowKey;

                  const handleRowKeyDown = (e: KeyboardEvent<HTMLTableRowElement>) => {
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
                      const target = e.target as HTMLElement | null;
                      if (target && target.closest('button')) return;
                      e.preventDefault();
                      if (row.kind === 'single') {
                        void openDetail(row.entry, undefined, { rowKey: row.rowKey });
                      } else if (row.kind === 'group') {
                        void openDetail(row.group.representative, row.group.entries, { rowKey: row.rowKey });
                      } else {
                        void openDetail(row.entry, row.group.entries, { rowKey: row.rowKey });
                      }
                    } else if (e.key === 'Escape' && !drawerOpen && !confirmClear) {
                      setSelectedRowKey(null);
                    }
                  };

                  if (row.kind === 'single') {
                    const entry = row.entry;
                    const meta = decisionMeta(entry.decision, entry.cache_hit);
                    const reasonInfo = explainReason({
                      reason_code: entry.reason_code,
                      reason_label: entry.reason_label,
                      reason_detail: entry.reason_detail,
                      reason: entry.reason,
                      decision: entry.decision,
                      cache_hit: entry.cache_hit,
                    });
                    const isRejected = entry.decision === 'failed' || entry.decision === 'error';
                    const isDryRun =
                      entry.mode === 'dry_run' ||
                      entry.decision === 'dry_run' ||
                      entry.decision === 'dry_run_would_adopt' ||
                      entry.reason_code === 'dry_run';
                    const displayedSaved =
                      !isRejected && typeof entry.saved_tokens === 'number' && entry.saved_tokens > 0
                        ? entry.saved_tokens
                        : 0;

                    return (
                      <tr
                        key={row.rowKey}
                        role="row"
                        ref={(el) => {
                          rowRefs.current[visIdx] = el;
                        }}
                        tabIndex={0}
                        data-selected={isSelected ? 'true' : 'false'}
                        onClick={(e) => {
                          const target = e.target as HTMLElement | null;
                          if (target && target.closest('button, a, input, select, textarea')) return;
                          void openDetail(entry, undefined, { rowKey: row.rowKey });
                        }}
                        onKeyDown={handleRowKeyDown}
                        className={[
                          'grid cursor-pointer grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-2 gap-y-1.5 px-3 py-2.5 transition-colors focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)] lg:table-row lg:px-0 lg:py-0',
                          isSelected ? 'bg-[var(--accent-tint)]/35' : 'hover:bg-[var(--bg-surface-2)]',
                        ].join(' ')}
                      >
                        <td
                          role="cell"
                          className="order-4 block truncate whitespace-nowrap font-mono text-xs text-[var(--text-muted)] tabular-nums lg:order-none lg:table-cell lg:px-4 lg:py-2"
                          title={entry.created_at || entry.timestamp || undefined}
                        >
                          {formatCompactHistoryTimestamp(entry.created_at || entry.timestamp)}
                        </td>
                        <td
                          role="cell"
                          className="order-1 block min-w-0 truncate whitespace-nowrap font-mono lg:order-none lg:table-cell lg:px-3 lg:py-2"
                        >
                          <span className="text-[var(--text-primary)]">{entry.client_name || entry.source}</span>
                          <span className="mx-1 text-[var(--text-faint)]">/</span>
                          <span className="text-[var(--text-secondary)]">{entry.protocol || '—'}</span>
                        </td>
                        <td
                          role="cell"
                          className="order-2 block whitespace-nowrap lg:order-none lg:table-cell lg:px-3 lg:py-2"
                        >
                          <div className="flex flex-wrap items-center gap-1.5 lg:flex-nowrap">
                            <StatusTag tone={meta.tone} label={meta.label} />
                            {!reasonInfo.adopted &&
                              reasonInfo.shortLabel !== meta.label &&
                              (reasonInfo.tone !== 'neutral' ? (
                                <span className="hidden sm:inline-flex">
                                  <StatusTag tone={reasonInfo.tone} label={reasonInfo.shortLabel} title={reasonInfo.detail} />
                                </span>
                              ) : (
                                <span className="hidden max-w-[180px] truncate text-xs text-[var(--text-muted)] sm:inline">
                                  {reasonInfo.shortLabel}
                                </span>
                              ))}
                            {entry.upstream_status && entry.upstream_status >= 400 && (
                              <span className="font-mono text-xs text-[var(--status-error)]">
                                HTTP {entry.upstream_status}
                              </span>
                            )}
                          </div>
                        </td>
                        <td
                          role="cell"
                          className="order-3 block justify-self-end whitespace-nowrap text-right font-mono tabular-nums lg:order-none lg:table-cell lg:px-3 lg:py-2"
                          title={isRejected ? '校验未通过（未采纳候选）' : entry.ratio || undefined}
                        >
                          <span
                            className={
                              displayedSaved > 0
                                ? isDryRun
                                  ? 'text-[var(--status-warn)]'
                                  : 'text-[var(--status-ok)]'
                                : 'text-[var(--text-muted)]'
                            }
                          >
                            {displayedSaved > 0 ? `-${displayedSaved}` : '0'}
                          </span>
                          {!isRejected && entry.ratio && (
                            <span className="ml-1.5 hidden text-[var(--text-muted)] xl:inline">{entry.ratio}</span>
                          )}
                        </td>
                        <td
                          role="cell"
                          className="order-5 block whitespace-nowrap text-right font-mono text-[var(--text-muted)] tabular-nums lg:order-none lg:table-cell lg:px-3 lg:py-2"
                        >
                          {formatHistoryElapsed(entry)}
                        </td>
                        <td
                          role="cell"
                          className="order-6 block justify-self-end whitespace-nowrap text-right lg:order-none lg:table-cell lg:px-4 lg:py-2"
                        >
                          <Button
                            size="sm"
                            variant="ghost"
                            onClick={(e) => {
                              e.stopPropagation();
                              void openDetail(entry, undefined, { rowKey: row.rowKey });
                            }}
                            aria-label={`查看 ${entry.id} 对比详情`}
                          >
                            <Eye className="h-3 w-3" aria-hidden="true" />
                            <span>查看对比</span>
                          </Button>
                        </td>
                      </tr>
                    );
                  }

                  if (row.kind === 'group') {
                    const { group, isExpanded } = row;
                    const { summary: grpSummary, representative, newestEntry } = group;
                    const meta = decisionMeta(grpSummary.decision, grpSummary.cacheHit);
                    const reasonInfo = explainReason({
                      reason_code: grpSummary.reasonEntry.reason_code,
                      reason_label: grpSummary.reasonEntry.reason_label,
                      reason_detail: grpSummary.reasonEntry.reason_detail,
                      reason: grpSummary.reasonEntry.reason,
                      decision: grpSummary.decision,
                      cache_hit: grpSummary.cacheHit,
                    });
                    const displayedSaved =
                      !grpSummary.isRejected && grpSummary.savedTokens > 0 ? grpSummary.savedTokens : 0;
                    const blockCountTitle =
                      grpSummary.totalBlockReasonsCount > group.entries.length
                        ? `本页可见 ${group.entries.length} 块（整次请求共 ${grpSummary.totalBlockReasonsCount} 块，部分块可能位于相邻分页或被筛选隐藏）`
                        : `同一次请求包含 ${group.entries.length} 个文本块`;

                    return (
                      <tr
                        key={row.rowKey}
                        role="row"
                        data-testid="history-request-group"
                        data-request-id={group.requestId || undefined}
                        ref={(el) => {
                          rowRefs.current[visIdx] = el;
                        }}
                        tabIndex={0}
                        data-selected={isSelected ? 'true' : 'false'}
                        onClick={(e) => {
                          const target = e.target as HTMLElement | null;
                          if (target && target.closest('button, a, input, select, textarea')) return;
                          void openDetail(representative, group.entries, { rowKey: row.rowKey });
                        }}
                        onKeyDown={handleRowKeyDown}
                        className={[
                          'grid cursor-pointer grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-2 gap-y-1.5 px-3 py-2.5 transition-colors focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)] lg:table-row lg:px-0 lg:py-0',
                          isSelected ? 'bg-[var(--accent-tint)]/35' : 'hover:bg-[var(--bg-surface-2)]',
                        ].join(' ')}
                      >
                        <td
                          role="cell"
                          className="order-4 block min-w-0 whitespace-nowrap font-mono text-xs text-[var(--text-muted)] tabular-nums lg:order-none lg:table-cell lg:px-4 lg:py-2"
                          title={newestEntry.created_at || newestEntry.timestamp || undefined}
                        >
                          <span className="flex max-w-full min-w-0 items-center gap-1.5 lg:inline-flex">
                            <button
                              type="button"
                              aria-expanded={isExpanded}
                              aria-label={
                                isExpanded
                                  ? `收起请求 ${group.requestId || representative.id} 的 ${group.entries.length} 个文本块`
                                  : `展开请求 ${group.requestId || representative.id} 的 ${group.entries.length} 个文本块`
                              }
                              onClick={(e) => {
                                e.stopPropagation();
                                toggleGroup(group.groupKey);
                              }}
                              className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                            >
                              {isExpanded ? (
                                <ChevronDown className="h-3 w-3" aria-hidden="true" />
                              ) : (
                                <ChevronRight className="h-3 w-3" aria-hidden="true" />
                              )}
                            </button>
                            <span className="min-w-0 truncate">
                              <CompactHistoryTimestamp raw={newestEntry.created_at || newestEntry.timestamp} />
                            </span>
                            <span
                              title={blockCountTitle}
                              className="shrink-0 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-1.5 py-0.5 text-xs text-[var(--text-secondary)]"
                            >
                              {group.entries.length} 块
                            </span>
                          </span>
                        </td>
                        <td
                          role="cell"
                          className="order-1 block min-w-0 truncate whitespace-nowrap font-mono lg:order-none lg:table-cell lg:px-3 lg:py-2"
                        >
                          <span className="text-[var(--text-primary)]">
                            {representative.client_name || representative.source}
                          </span>
                          <span className="mx-1 text-[var(--text-faint)]">/</span>
                          <span className="text-[var(--text-secondary)]">{representative.protocol || '—'}</span>
                          {grpSummary.rolesLabel && (
                            <span
                              title={grpSummary.rolesFullTitle}
                              className="ml-2 hidden text-[var(--text-faint)] xl:inline"
                            >
                              {grpSummary.rolesLabel}
                            </span>
                          )}
                        </td>
                        <td
                          role="cell"
                          className="order-2 block whitespace-nowrap lg:order-none lg:table-cell lg:px-3 lg:py-2"
                        >
                          <div className="flex flex-wrap items-center gap-1.5 lg:flex-nowrap">
                            <StatusTag tone={meta.tone} label={meta.label} />
                            {!reasonInfo.adopted &&
                              reasonInfo.shortLabel !== meta.label &&
                              (reasonInfo.tone !== 'neutral' ? (
                                <span className="hidden sm:inline-flex">
                                  <StatusTag tone={reasonInfo.tone} label={reasonInfo.shortLabel} title={reasonInfo.detail} />
                                </span>
                              ) : (
                                <span className="hidden max-w-[180px] truncate text-xs text-[var(--text-muted)] sm:inline">
                                  {reasonInfo.shortLabel}
                                </span>
                              ))}
                            {grpSummary.upstreamStatus && grpSummary.upstreamStatus >= 400 && (
                              <span className="font-mono text-xs text-[var(--status-error)]">
                                HTTP {grpSummary.upstreamStatus}
                              </span>
                            )}
                          </div>
                        </td>
                        <td
                          role="cell"
                          className="order-3 block justify-self-end whitespace-nowrap text-right font-mono tabular-nums lg:order-none lg:table-cell lg:px-3 lg:py-2"
                          title={
                            grpSummary.isRejected
                              ? '校验未通过（未采纳候选）'
                              : grpSummary.tokenSummaryText || undefined
                          }
                        >
                          <span
                            className={
                              displayedSaved > 0
                                ? grpSummary.isDryRun
                                  ? 'text-[var(--status-warn)]'
                                  : 'text-[var(--status-ok)]'
                                : 'text-[var(--text-muted)]'
                            }
                          >
                            {displayedSaved > 0 ? `-${displayedSaved}` : '0'}
                          </span>
                          {!grpSummary.isRejected && grpSummary.savedPctLabel && (
                            <span className="ml-1.5 hidden text-[var(--text-muted)] xl:inline">
                              {grpSummary.savedPctLabel}
                            </span>
                          )}
                        </td>
                        <td
                          role="cell"
                          className="order-5 block whitespace-nowrap text-right font-mono text-[var(--text-muted)] tabular-nums lg:order-none lg:table-cell lg:px-3 lg:py-2"
                        >
                          {formatHistoryElapsed({ ...representative, elapsed_ms: grpSummary.elapsedMs })}
                        </td>
                        <td
                          role="cell"
                          className="order-6 block justify-self-end whitespace-nowrap text-right lg:order-none lg:table-cell lg:px-4 lg:py-2"
                        >
                          <Button
                            size="sm"
                            variant="ghost"
                            onClick={(e) => {
                              e.stopPropagation();
                              void openDetail(representative, group.entries, { rowKey: row.rowKey });
                            }}
                            aria-label={`查看 ${representative.id} 对比详情`}
                          >
                            <Eye className="h-3 w-3" aria-hidden="true" />
                            <span>查看对比</span>
                          </Button>
                        </td>
                      </tr>
                    );
                  }

                  // Expanded flat child <tr> sub-row (ZERO nested tables/cards!)
                  const child = row.entry;
                  const childMeta = decisionMeta(child.decision, child.cache_hit);
                  const childDelta = extractCompactBlockDelta(child);
                  const childSaved = !childDelta.isRejected && childDelta.savedTokens > 0 ? childDelta.savedTokens : 0;

                  return (
                    <tr
                      key={row.rowKey}
                      role="row"
                      data-group-child={row.group.groupKey}
                      ref={(el) => {
                        rowRefs.current[visIdx] = el;
                      }}
                      tabIndex={0}
                      data-selected={isSelected ? 'true' : 'false'}
                      onClick={(e) => {
                        const target = e.target as HTMLElement | null;
                        if (target && target.closest('button, a, input, select, textarea')) return;
                        void openDetail(child, row.group.entries, { rowKey: row.rowKey });
                      }}
                      onKeyDown={handleRowKeyDown}
                      className={[
                        'grid cursor-pointer grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-2 gap-y-1.5 border-l-2 border-l-[var(--accent-primary)]/45 bg-[var(--bg-inset)]/55 px-3 py-2 transition-colors focus:outline-none focus-visible:shadow-[inset_0_0_0_2px_var(--accent-cyan)] lg:table-row lg:px-0 lg:py-0',
                        isSelected ? 'bg-[var(--accent-tint)]/35' : 'hover:bg-[var(--bg-surface-2)]',
                      ].join(' ')}
                    >
                      <td
                        role="cell"
                        className="order-4 block truncate whitespace-nowrap font-mono text-xs text-[var(--text-faint)] tabular-nums lg:order-none lg:table-cell lg:py-1.5 lg:pl-9 lg:pr-4"
                        title={child.created_at || child.timestamp || undefined}
                      >
                        └ <CompactHistoryTimestamp raw={child.created_at || child.timestamp} />
                      </td>
                      <td
                        role="cell"
                        className="order-1 block min-w-0 truncate whitespace-nowrap font-mono lg:order-none lg:table-cell lg:px-3 lg:py-1.5"
                      >
                        <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-1.5 py-0.5 text-[var(--text-primary)]">
                          {row.blockLabel}
                        </span>
                        {child.strategy && (
                          <span className="ml-2 hidden text-[var(--text-muted)] xl:inline">
                            {formatStrategyLabel(child.strategy)}
                          </span>
                        )}
                      </td>
                      <td
                        role="cell"
                        className="order-2 block whitespace-nowrap lg:order-none lg:table-cell lg:px-3 lg:py-1.5"
                      >
                        <StatusTag tone={childMeta.tone} label={childMeta.label} />
                      </td>
                      <td
                        role="cell"
                        className="order-3 block justify-self-end whitespace-nowrap text-right font-mono tabular-nums lg:order-none lg:table-cell lg:px-3 lg:py-1.5"
                        title={childDelta.isRejected ? '校验未通过（未采纳候选）' : childDelta.tokenPair || child.ratio || undefined}
                      >
                        <span
                          className={
                            childSaved > 0 || childDelta.pctLabel
                              ? childDelta.isDryRun
                                ? 'text-[var(--status-warn)]'
                                : 'text-[var(--status-ok)]'
                              : 'text-[var(--text-muted)]'
                          }
                        >
                          {childSaved > 0 ? `-${childSaved}` : childDelta.pctLabel ? childDelta.pctLabel : '0'}
                        </span>
                        {childSaved > 0 && childDelta.pctLabel && (
                          <span className="ml-1.5 hidden text-[var(--text-muted)] xl:inline">
                            {childDelta.pctLabel}
                          </span>
                        )}
                      </td>
                      <td
                        role="cell"
                        className="order-5 block whitespace-nowrap text-right font-mono text-[var(--text-muted)] tabular-nums lg:order-none lg:table-cell lg:px-3 lg:py-1.5"
                      >
                        {formatHistoryElapsed(child)}
                      </td>
                      <td
                        role="cell"
                        className="order-6 block justify-self-end whitespace-nowrap text-right lg:order-none lg:table-cell lg:px-4 lg:py-1.5"
                      >
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={(e) => {
                            e.stopPropagation();
                            void openDetail(child, row.group.entries, { rowKey: row.rowKey });
                          }}
                          aria-label={`查看 ${child.id} 对比详情`}
                        >
                          <Eye className="h-3 w-3" aria-hidden="true" />
                          <span>查看对比</span>
                        </Button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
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
      </div>

      {/* Unified Request Inspector Drawer */}
      <RequestInspectorDrawer
        open={drawerOpen}
        loading={detailLoading}
        error={detailError}
        record={activeEntry}
        siblingRecords={activeSiblings.length > 1 ? activeSiblings : undefined}
        activeSiblingId={activeEntry?.id}
        siblingLoading={siblingLoading}
        siblingError={siblingError}
        onSelectSibling={handleSelectSibling}
        onRetrySibling={() => {
          if (activeEntry) void openDetail(activeEntry, undefined, { isSiblingSwitch: true });
        }}
        title="审计记录详情"
        ariaLabel="历史审计详情"
        onClose={() => {
          detailAbortRef.current?.abort();
          detailAbortRef.current = null;
          drawerDetailCacheRef.current.clear();
          setDetailLoading(false);
          setSiblingLoading(false);
          setSiblingError(null);
          setDrawerOpen(false);
        }}
        onRetry={() => {
          if (activeEntry) {
            void openDetail(
              activeEntry,
              activeSiblings.length > 1 ? activeSiblings : undefined,
              { rowKey: selectedRowKey ?? activeEntry.id },
            );
          }
        }}
      />

      <ConfirmDialog
        open={confirmClear}
        title="清空持久化历史记录"
        description="此操作将永久删除磁盘与内存中的所有脱敏审计历史记录（不可恢复）。是否继续？"
        confirmLabel="确认清空"
        cancelLabel="取消"
        variant="danger"
        loading={clearing}
        onConfirm={handleClearHistory}
        onCancel={() => setConfirmClear(false)}
      />
    </section>
  );
}
