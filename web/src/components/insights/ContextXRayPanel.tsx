import { useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, Ban, Check, Copy, FileText, Lightbulb, Loader2, RotateCcw, ScanSearch, Wrench } from 'lucide-react';
import { apiClient } from '../../api/client';
import type {
  MCPToolPolicy,
  XRayComposition,
  XRayFileHotspot,
  XRayMCPServer,
  XRayRecommendation,
  XRayReport,
} from '../../api/types';
import { copyToClipboard } from '../proxy/formatters';
import Button from '../ui/Button';
import EmptyState from '../ui/EmptyState';
import Skeleton from '../ui/Skeleton';
import Tabs, { type TabItem } from '../ui/Tabs';
import { useToast } from '../ui/ToastProvider';
import { clampNonNegative, formatCompactTokens, formatExactTokens } from '../../shared/formatting/tokens';

export interface ContextXRayPanelProps {
  report: XRayReport | null;
  rangeLabel: string;
  loading: boolean;
  refreshing?: boolean;
  error?: string | null;
  isPreviousData?: boolean;
  requestedRangeLabel?: string;
  onRetry?: () => void;
  mcpToolPolicy?: MCPToolPolicy | null;
  onMCPPolicyChange?: (policy: MCPToolPolicy) => void;
}

type XRayTabId = 'xray-mcp' | 'xray-files' | 'xray-recs';

interface CompositionSegment {
  key: keyof XRayComposition;
  label: string;
  color: string;
  tokens: number;
  pct: number;
}

const COMPOSITION_META: Array<{ key: keyof XRayComposition; label: string; color: string }> = [
  { key: 'system_prompt', label: 'System Prompt', color: 'var(--accent-primary)' },
  { key: 'tool_schemas', label: 'MCP & Tools', color: 'var(--status-cache)' },
  { key: 'file_reads', label: 'File Reads', color: 'var(--status-local)' },
  { key: 'shell_logs', label: 'Shell Logs', color: 'var(--status-warn)' },
  { key: 'conversation', label: 'Conversation', color: 'var(--status-ok)' },
];

function formatSeverityMeta(severity: string): { label: string; colorClass: string } {
  const norm = String(severity || '').toLowerCase();
  if (norm === 'high') {
    return { label: '高优先', colorClass: 'text-[var(--status-error)]' };
  }
  if (norm === 'medium') {
    return { label: '中优先', colorClass: 'text-[var(--status-warn)]' };
  }
  return { label: '低优先', colorClass: 'text-[var(--status-info)]' };
}

function formatCategoryLabel(category: string): string {
  switch (String(category || '').toLowerCase()) {
    case 'mcp_zombie':
    case 'mcp':
      return 'MCP 工具治理';
    case 'file_reread':
      return '文件重复读取';
    case 'file_read':
    case 'file_hotspot':
      return '文件读取折叠';
    case 'shell_bloat':
      return '终端日志膨胀';
    case 'shell_log':
    case 'shell':
      return '终端日志精简';
    case 'cold_passthrough':
      return '首轮预热优化';
    case 'prewarm':
      return '预热缓存';
    case 'statusline':
      return '状态栏监控';
    default:
      return category || '优化建议';
  }
}

function isBuiltinServerName(name: string): boolean {
  return String(name || '').trim().toLowerCase() === 'builtin';
}

export default function ContextXRayPanel({
  report,
  rangeLabel,
  loading,
  refreshing = false,
  error = null,
  isPreviousData = false,
  requestedRangeLabel,
  onRetry,
  mcpToolPolicy,
  onMCPPolicyChange,
}: ContextXRayPanelProps) {
  const { pushToast } = useToast();
  const [activeTab, setActiveTab] = useState<XRayTabId>('xray-mcp');
  const [copiedRecId, setCopiedRecId] = useState<string | null>(null);
  const [fetchedPolicy, setFetchedPolicy] = useState<MCPToolPolicy | null>(null);
  const [committedPolicy, setCommittedPolicy] = useState<MCPToolPolicy | null>(null);
  const [activeProfileName, setActiveProfileName] = useState<string | undefined>(undefined);
  const [optimisticBlocks, setOptimisticBlocks] = useState<Record<string, boolean>>({});
  const [pendingServers, setPendingServers] = useState<Record<string, boolean>>({});
  const copyTimerRef = useRef<number | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  useEffect(() => {
    setCommittedPolicy(null);
  }, [mcpToolPolicy]);

  const requestsAnalyzed = clampNonNegative(report?.requests_analyzed);
  const totalTokens = clampNonNegative(report?.total_tokens);
  const savedTokens = clampNonNegative(report?.saved_tokens);
  const hasData = Boolean(report && requestsAnalyzed > 0);

  const mcpServers: XRayMCPServer[] = useMemo(
    () => (Array.isArray(report?.mcp_servers) ? report.mcp_servers : []),
    [report?.mcp_servers],
  );
  const hasMCPServers = mcpServers.length > 0;
  const hasPolicyProp = mcpToolPolicy !== undefined;

  useEffect(() => {
    if (hasPolicyProp || !hasData || !hasMCPServers) return;
    let cancelled = false;
    const controller = new AbortController();
    apiClient
      .getConfig(controller.signal)
      .then((cfg) => {
        if (cancelled || !cfg || typeof cfg !== 'object') return;
        const profiles = cfg.profiles ?? {};
        const activeKey = cfg.active_profile || '';
        const activeProf = (activeKey && profiles[activeKey]) || Object.values(profiles)[0];
        if (activeKey || activeProf?.name) {
          setActiveProfileName(activeKey || activeProf?.name);
        }
        if (activeProf?.mcp_tool_policy) {
          setFetchedPolicy(activeProf.mcp_tool_policy);
        }
      })
      .catch(() => {
        // Graceful fallback when /api/config is unavailable or restricted.
      });
    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [hasPolicyProp, hasData, hasMCPServers]);

  const effectivePolicy: MCPToolPolicy = committedPolicy ?? mcpToolPolicy ?? fetchedPolicy ?? {};

  const baseBlockedSet = useMemo(() => {
    const set = new Set<string>();
    for (const raw of effectivePolicy.blocked_servers ?? []) {
      const key = String(raw || '').trim().toLowerCase();
      if (key) set.add(key);
    }
    return set;
  }, [effectivePolicy.blocked_servers]);

  const isServerBlocked = (server: string): boolean => {
    if (isBuiltinServerName(server)) return false;
    const key = server.trim().toLowerCase();
    if (!key) return false;
    if (Object.prototype.hasOwnProperty.call(optimisticBlocks, key)) {
      return optimisticBlocks[key];
    }
    return baseBlockedSet.has(key);
  };

  const handleToggleServerBlock = async (server: string) => {
    const trimmed = server.trim();
    if (!trimmed || isBuiltinServerName(trimmed)) return;
    const key = trimmed.toLowerCase();
    if (pendingServers[key]) return;

    const currentlyBlocked = isServerBlocked(trimmed);
    const nextBlocked = !currentlyBlocked;
    const action = currentlyBlocked ? 'unblock_server' : 'block_server';

    setPendingServers((prev) => ({ ...prev, [key]: true }));
    setOptimisticBlocks((prev) => ({ ...prev, [key]: nextBlocked }));

    try {
      const res = await apiClient.updateMCPPolicy({
        action,
        server: trimmed,
        ...(activeProfileName ? { profile: activeProfileName } : {}),
      });
      if (!mountedRef.current) return;

      const currentBlockedList = Array.isArray(effectivePolicy.blocked_servers)
        ? effectivePolicy.blocked_servers
        : [];
      const fallbackBlocked = nextBlocked
        ? currentBlockedList.some((s) => s.trim().toLowerCase() === key)
          ? currentBlockedList
          : [...currentBlockedList, trimmed]
        : currentBlockedList.filter((s) => s.trim().toLowerCase() !== key);

      const nextPolicy: MCPToolPolicy = res?.mcp_tool_policy ?? {
        ...effectivePolicy,
        blocked_servers: fallbackBlocked,
      };

      setCommittedPolicy(nextPolicy);
      setOptimisticBlocks((prev) => {
        const next = { ...prev };
        delete next[key];
        return next;
      });
      onMCPPolicyChange?.(nextPolicy);
      pushToast({
        tone: 'ok',
        title: currentlyBlocked ? `已恢复 MCP 服务 ${trimmed}` : `已屏蔽 MCP 服务 ${trimmed}`,
        description: currentlyBlocked
          ? '后续代理请求将恢复透传该 MCP 服务的工具定义。'
          : '后续代理请求将自动过滤该 MCP 服务未调用的工具定义（已调用工具仍受保护）。',
      });
    } catch (err) {
      if (!mountedRef.current) return;
      setOptimisticBlocks((prev) => {
        const next = { ...prev };
        delete next[key];
        return next;
      });
      const detail = err instanceof Error ? err.message : '更新 MCP 过滤策略失败';
      pushToast({
        tone: 'error',
        title: currentlyBlocked ? `恢复 MCP 服务 ${trimmed} 失败` : `屏蔽 MCP 服务 ${trimmed} 失败`,
        description: detail,
      });
    } finally {
      if (mountedRef.current) {
        setPendingServers((prev) => {
          const next = { ...prev };
          delete next[key];
          return next;
        });
      }
    }
  };
  const fileHotspots: XRayFileHotspot[] = useMemo(
    () => (Array.isArray(report?.file_hotspots) ? report.file_hotspots : []),
    [report?.file_hotspots],
  );
  const recommendations: XRayRecommendation[] = useMemo(
    () => (Array.isArray(report?.recommendations) ? report.recommendations : []),
    [report?.recommendations],
  );

  const compositionSegments: CompositionSegment[] = useMemo(() => {
    const comp = report?.composition;
    const rawValues = COMPOSITION_META.map((meta) => ({
      ...meta,
      tokens: clampNonNegative(comp?.[meta.key]),
    }));
    const sum = rawValues.reduce((acc, item) => acc + item.tokens, 0);
    const denom = sum > 0 ? sum : totalTokens;
    return rawValues.map((item) => ({
      ...item,
      pct: denom > 0 ? (item.tokens / denom) * 100 : 0,
    }));
  }, [report?.composition, totalTokens]);

  const zombieStats = useMemo(() => {
    let count = 0;
    let wasted = 0;
    for (const srv of mcpServers) {
      if (srv.is_zombie) {
        count++;
        wasted += clampNonNegative(srv.wasted_tokens);
      }
    }
    return { count, wasted };
  }, [mcpServers]);

  const tabItems: TabItem<XRayTabId>[] = useMemo(
    () => [
      {
        id: 'xray-mcp',
        label: 'MCP 僵尸工具榜',
        badge: mcpServers.length,
        icon: <Wrench className="h-3.5 w-3.5" aria-hidden="true" />,
      },
      {
        id: 'xray-files',
        label: '重复读文件热点',
        badge: fileHotspots.length,
        icon: <FileText className="h-3.5 w-3.5" aria-hidden="true" />,
      },
      {
        id: 'xray-recs',
        label: '减脂建议',
        badge: recommendations.length,
        icon: <Lightbulb className="h-3.5 w-3.5" aria-hidden="true" />,
      },
    ],
    [fileHotspots.length, mcpServers.length, recommendations.length],
  );

  const handleCopyCommand = async (recId: string, command: string) => {
    const ok = await copyToClipboard(command);
    if (ok) {
      setCopiedRecId(recId);
      pushToast({ title: '已复制减脂命令', description: command, tone: 'ok' });
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopiedRecId((prev) => (prev === recId ? null : prev));
      }, 1800);
    } else {
      pushToast({ title: '复制命令失败', tone: 'error' });
    }
  };

  return (
    <section
      aria-label="上下文 X-Ray 透视"
      data-testid="context-xray-panel"
      className="babel-hairline-panel overflow-hidden"
    >
      {/* Flat Hairline Header */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <ScanSearch className="h-4 w-4 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
          <h2 className="m-0 text-balance text-[15px] font-semibold text-[var(--text-primary)]">
            上下文 X-Ray 透视
          </h2>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">({rangeLabel})</span>
        </div>

        <div className="flex flex-wrap items-center gap-3 font-mono text-xs tabular-nums">
          {hasData ? (
            <>
              <span className="text-[var(--text-secondary)]">
                已分析 {requestsAnalyzed.toLocaleString()} 次请求
              </span>
              <span className="text-[var(--text-muted)]">·</span>
              <span className="text-[var(--text-secondary)]">
                累计 {formatCompactTokens(totalTokens)} tok
              </span>
              <span className="text-[var(--text-muted)]">·</span>
              <span className="text-[var(--status-ok)]">
                已省 {formatCompactTokens(savedTokens)} tok
              </span>
            </>
          ) : (
            <span className="text-[var(--text-muted)]">
              拆解上下文构成、僵尸 MCP 工具与重复读盘热点
            </span>
          )}
          {isPreviousData && refreshing && requestedRangeLabel && (
            <span className="text-[var(--accent-cyan)]">切换至 {requestedRangeLabel}…</span>
          )}
          {isPreviousData && !refreshing && error && (
            <span className="inline-flex items-center gap-1.5 text-[var(--status-warn)]">
              <span>切换失败，仍显示 {rangeLabel}</span>
              {onRetry && (
                <button
                  type="button"
                  onClick={onRetry}
                  className="underline hover:text-[var(--text-primary)]"
                >
                  重试
                </button>
              )}
            </span>
          )}
        </div>
      </div>

      {/* Body */}
      {loading && !report ? (
        <div className="p-4">
          <Skeleton lines={4} />
        </div>
      ) : !hasData ? (
        <div className="p-4" data-testid="xray-empty-state">
          <EmptyState
            headingAs="h3"
            title={error ? '上下文 X-Ray 暂不可用' : '该时间窗口暂无上下文 X-Ray 样本'}
            description={
              error
                ? '当前服务暂未返回 X-Ray 遥测数据，可能正在初始化或端点不可达，可稍后重试。'
                : '当 Coding Agent 流量经过代理后，将在此自动拆解 System Prompt、MCP 工具定义、文件读取与终端日志占比，并定位僵尸工具与重复读文件热点。'
            }
            action={
              error && onRetry ? (
                <Button size="sm" variant="secondary" onClick={onRetry}>
                  重试加载 X-Ray
                </Button>
              ) : undefined
            }
          />
        </div>
      ) : (
        <div>
          {/* Stacked Token Composition Bar */}
          <div className="space-y-2.5 border-b border-[var(--border-hairline)] px-4 py-3.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
                上下文 Token 构成拆解
              </h3>
              <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                总计 {formatExactTokens(totalTokens)} tok
                {totalTokens > 0 && savedTokens > 0
                  ? ` · 压缩率 ${((savedTokens / totalTokens) * 100).toFixed(1)}%`
                  : ''}
              </span>
            </div>

            <div
              data-testid="xray-composition-bar"
              role="img"
              aria-label="上下文 Token 构成堆叠条"
              className="flex h-3 w-full overflow-hidden rounded-[2px] bg-[var(--bg-inset)]"
            >
              {compositionSegments
                .filter((seg) => seg.tokens > 0)
                .map((seg) => (
                  <div
                    key={seg.key}
                    data-testid={`xray-comp-segment-${seg.key}`}
                    title={`${seg.label}: ${formatExactTokens(seg.tokens)} tok (${seg.pct.toFixed(1)}%)`}
                    className="h-full border-r border-[var(--bg-surface)] last:border-r-0 transition-[width] duration-200"
                    style={{
                      width: `${Math.max(1.2, seg.pct).toFixed(2)}%`,
                      backgroundColor: seg.color,
                    }}
                  />
                ))}
            </div>

            <div className="grid grid-cols-2 gap-x-4 gap-y-2 pt-0.5 sm:grid-cols-3 lg:grid-cols-5">
              {compositionSegments.map((seg) => (
                <div key={seg.key} data-testid={`xray-comp-legend-${seg.key}`} className="min-w-0 space-y-0.5">
                  <div className="flex items-center gap-1.5 text-xs text-[var(--text-muted)]">
                    <span
                      className="h-2.5 w-2.5 shrink-0 rounded-[2px]"
                      style={{ backgroundColor: seg.color }}
                      aria-hidden="true"
                    />
                    <span className="truncate">{seg.label}</span>
                  </div>
                  <div className="flex items-baseline gap-1.5 pl-4 font-mono text-xs tabular-nums">
                    <span className="font-semibold text-[var(--text-primary)]">
                      {formatCompactTokens(seg.tokens)}
                    </span>
                    <span className="text-[var(--text-muted)]">{seg.pct.toFixed(1)}%</span>
                  </div>
                </div>
              ))}
            </div>
          </div>

          {/* Hairline Sub-view Tabs */}
          <div className="overflow-x-auto border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)]/40 px-4">
            <Tabs
              items={tabItems}
              activeId={activeTab}
              onChange={setActiveTab}
              ariaLabel="上下文 X-Ray 分析视角"
              className="border-b-0"
            />
          </div>

          {/* Sub-view 1: MCP Zombie Tool Ranking */}
          {activeTab === 'xray-mcp' && (
            <div id="panel-xray-mcp" role="tabpanel" aria-labelledby="tab-xray-mcp">
              {mcpServers.length === 0 ? (
                <div className="p-4">
                  <EmptyState
                    headingAs="h3"
                    title="当前窗口未检测到 MCP 工具开销"
                    description="当请求包含 MCP Server 工具 Schema 定义时，将在此统计调用率与闲置 Token 浪费。"
                  />
                </div>
              ) : (
                <>
                  {zombieStats.count > 0 && (
                    <div
                      data-testid="xray-zombie-summary"
                      className="flex flex-wrap items-center gap-2 border-b border-[var(--border-subtle)] bg-[var(--status-warn-tint)] px-4 py-2 text-xs text-[var(--status-warn)]"
                    >
                      <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                      <span>
                        检测到 {zombieStats.count} 个零调用僵尸 MCP 服务（已声明工具但从未触发），累计浪费{' '}
                        <strong className="font-mono tabular-nums">
                          {formatExactTokens(zombieStats.wasted)}
                        </strong>{' '}
                        tokens。
                      </span>
                    </div>
                  )}
                  <div className="overflow-x-auto">
                    <table className="w-full min-w-[600px] border-collapse text-left text-xs tabular-nums">
                      <thead>
                        <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                          <th scope="col" className="whitespace-nowrap px-4 py-2 font-medium">
                            MCP Server
                          </th>
                          <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                            已调用 / 定义工具
                          </th>
                          <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                            调用次数
                          </th>
                          <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                            每轮均耗
                          </th>
                          <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                            累计浪费 Token
                          </th>
                          <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                            操作
                          </th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-[var(--border-subtle)]">
                        {mcpServers.map((srv) => {
                          const wasted = clampNonNegative(srv.wasted_tokens);
                          const avgPerTurn = clampNonNegative(srv.avg_tokens_per_turn);
                          const defined = clampNonNegative(srv.defined_tools);
                          const called = clampNonNegative(srv.called_tools);
                          const unused = clampNonNegative(srv.unused_tools);
                          const calls = clampNonNegative(srv.call_count);
                          const builtin = isBuiltinServerName(srv.server);
                          const blocked = !builtin && isServerBlocked(srv.server);
                          const pending = Boolean(pendingServers[srv.server.trim().toLowerCase()]);
                          return (
                            <tr
                              key={srv.server}
                              data-testid="xray-mcp-row"
                              data-zombie={srv.is_zombie ? 'true' : 'false'}
                              data-blocked={blocked ? 'true' : 'false'}
                              className={
                                blocked
                                  ? 'bg-[var(--bg-inset)]/60 hover:bg-[var(--bg-surface-2)]'
                                  : srv.is_zombie
                                    ? 'bg-[var(--status-warn-tint)]/35 hover:bg-[var(--status-warn-tint)]/55'
                                    : 'hover:bg-[var(--bg-surface-2)]'
                              }
                            >
                              <td className="whitespace-nowrap px-4 py-2.5 font-mono">
                                <div className="flex items-center gap-2">
                                  <span
                                    className={`h-2 w-2 shrink-0 rounded-[2px] ${
                                      blocked
                                        ? 'bg-[var(--text-muted)]'
                                        : srv.is_zombie
                                          ? 'bg-[var(--status-warn)]'
                                          : 'bg-[var(--status-ok)]'
                                    }`}
                                    aria-hidden="true"
                                  />
                                  <span
                                    title={blocked ? `${srv.server}（已屏蔽）` : srv.server}
                                    className={
                                      blocked
                                        ? 'font-medium text-[var(--text-muted)] line-through'
                                        : 'font-medium text-[var(--text-primary)]'
                                    }
                                  >
                                    {srv.server}
                                  </span>
                                </div>
                              </td>
                              <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono">
                                <span
                                  className={
                                    blocked
                                      ? 'text-[var(--text-muted)]'
                                      : srv.is_zombie
                                        ? 'font-medium text-[var(--status-warn)]'
                                        : 'text-[var(--text-secondary)]'
                                  }
                                >
                                  {called} / {defined}
                                  {srv.is_zombie
                                    ? `（全部 ${unused || defined} 项闲置）`
                                    : unused > 0
                                      ? `（${unused} 项未用）`
                                      : ''}
                                </span>
                              </td>
                              <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[var(--text-secondary)]">
                                {calls.toLocaleString()}
                              </td>
                              <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[var(--text-secondary)]">
                                {formatCompactTokens(avgPerTurn)} tok
                              </td>
                              <td
                                className={`whitespace-nowrap px-4 py-2.5 text-right font-mono font-medium ${
                                  blocked
                                    ? 'text-[var(--text-muted)]'
                                    : wasted > 0 && srv.is_zombie
                                      ? 'text-[var(--status-warn)]'
                                      : wasted > 0
                                        ? 'text-[var(--text-primary)]'
                                        : 'text-[var(--text-muted)]'
                                }`}
                              >
                                {formatExactTokens(wasted)}
                              </td>
                              <td className="whitespace-nowrap px-4 py-2 text-right">
                                {builtin ? (
                                  <span
                                    data-testid="xray-mcp-builtin-dash"
                                    className="font-mono text-xs text-[var(--text-muted)]"
                                    aria-label="内置工具不可屏蔽"
                                  >
                                    —
                                  </span>
                                ) : (
                                  <button
                                    type="button"
                                    disabled={pending}
                                    data-testid={`xray-mcp-action-${srv.server}`}
                                    aria-label={blocked ? `恢复 MCP 服务 ${srv.server}` : `屏蔽 MCP 服务 ${srv.server}`}
                                    onClick={() => void handleToggleServerBlock(srv.server)}
                                    className={[
                                      'inline-flex h-7 items-center gap-1 rounded-[4px] border px-2.5 text-xs font-medium transition-colors duration-150 select-none disabled:opacity-50',
                                      blocked
                                        ? 'border-[var(--accent-primary)]/60 bg-[var(--accent-tint)] text-[var(--accent-fg)] hover:border-[var(--accent-primary)]'
                                        : srv.is_zombie
                                          ? 'border-[var(--status-warn)]/50 bg-[var(--status-warn-tint)] text-[var(--status-warn)] hover:border-[var(--status-warn)]'
                                          : 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
                                    ].join(' ')}
                                  >
                                    {pending ? (
                                      <Loader2 className="h-3 w-3 animate-spin" aria-hidden="true" />
                                    ) : blocked ? (
                                      <RotateCcw className="h-3 w-3" aria-hidden="true" />
                                    ) : (
                                      <Ban className="h-3 w-3" aria-hidden="true" />
                                    )}
                                    <span>{blocked ? '恢复' : '屏蔽'}</span>
                                  </button>
                                )}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                </>
              )}
            </div>
          )}

          {/* Sub-view 2: Repeated File Read Hotspots */}
          {activeTab === 'xray-files' && (
            <div id="panel-xray-files" role="tabpanel" aria-labelledby="tab-xray-files">
              {fileHotspots.length === 0 ? (
                <div className="p-4">
                  <EmptyState
                    headingAs="h3"
                    title="当前窗口暂无重复读文件热点"
                    description="当同一源码或文档在会话中被多次读取时，读取频次与 Babel 增量折叠效果将展示于此。"
                  />
                </div>
              ) : (
                <div className="overflow-x-auto">
                  <table className="w-full min-w-[540px] border-collapse text-left text-xs tabular-nums">
                    <thead>
                      <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                        <th scope="col" className="whitespace-nowrap px-4 py-2 font-medium">
                          文件路径
                        </th>
                        <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                          读取次数
                        </th>
                        <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                          累计读取 Token
                        </th>
                        <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                          Babel 已折叠
                        </th>
                        <th scope="col" className="whitespace-nowrap px-4 py-2 text-right font-medium">
                          净保留 Token
                        </th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--border-subtle)]">
                      {fileHotspots.map((item) => {
                        const total = clampNonNegative(item.total_tokens);
                        const saved = clampNonNegative(item.saved_tokens);
                        const remaining = clampNonNegative(item.remaining_tokens);
                        const savedPct = total > 0 ? (saved / total) * 100 : 0;
                        return (
                          <tr
                            key={item.path}
                            data-testid="xray-file-row"
                            className="hover:bg-[var(--bg-surface-2)]"
                          >
                            <td className="min-w-[180px] max-w-md px-4 py-2.5 font-mono text-[var(--text-primary)]">
                              <span className="block min-w-0 break-all" title={item.path}>
                                {item.path}
                              </span>
                            </td>
                            <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[var(--text-secondary)]">
                              {clampNonNegative(item.read_count).toLocaleString()} 次
                            </td>
                            <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[var(--text-secondary)]">
                              {formatExactTokens(total)}
                            </td>
                            <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[var(--status-ok)]">
                              {formatExactTokens(saved)}
                              {saved > 0 ? ` (-${savedPct.toFixed(0)}%)` : ''}
                            </td>
                            <td className="whitespace-nowrap px-4 py-2.5 text-right font-mono text-[var(--text-primary)]">
                              {formatExactTokens(remaining)}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          )}

          {/* Sub-view 3: Actionable Recommendations */}
          {activeTab === 'xray-recs' && (
            <div id="panel-xray-recs" role="tabpanel" aria-labelledby="tab-xray-recs">
              {recommendations.length === 0 ? (
                <div className="p-4">
                  <EmptyState
                    headingAs="h3"
                    title="当前上下文结构健康"
                    description="暂未检测到可进一步减脂的显著冗余项。"
                  />
                </div>
              ) : (
                <ul className="m-0 list-none divide-y divide-[var(--border-subtle)] p-0">
                  {recommendations.map((rec) => {
                    const sev = formatSeverityMeta(rec.severity);
                    const estSaved = clampNonNegative(rec.est_saved_tokens_per_turn);
                    const isCopied = copiedRecId === rec.id;
                    return (
                      <li
                        key={rec.id}
                        data-testid="xray-rec-item"
                        data-severity={rec.severity}
                        className="space-y-2 px-4 py-3"
                      >
                        <div className="flex flex-wrap items-baseline justify-between gap-2">
                          <div className="flex min-w-0 flex-wrap items-baseline gap-2">
                            <span className={`shrink-0 font-mono text-xs font-semibold ${sev.colorClass}`}>
                              {sev.label} · {formatCategoryLabel(rec.category)}
                            </span>
                            <h4 className="m-0 min-w-0 text-balance text-[13px] font-semibold text-[var(--text-primary)]">
                              {rec.title}
                            </h4>
                          </div>
                          {estSaved > 0 && (
                            <span className="shrink-0 font-mono text-xs font-medium text-[var(--status-ok)] tabular-nums">
                              预计每轮可省 ~{formatCompactTokens(estSaved)} tok
                            </span>
                          )}
                        </div>

                        <p className="m-0 text-xs leading-relaxed text-[var(--text-secondary)]">
                          {rec.detail}
                        </p>

                        {rec.action_command && (
                          <div className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] bg-[var(--bg-inset)] px-3 py-1.5">
                            <code className="min-w-0 flex-1 break-all font-mono text-xs text-[var(--accent-cyan)]">
                              {rec.action_command}
                            </code>
                            <Button
                              size="sm"
                              variant="secondary"
                              onClick={() => void handleCopyCommand(rec.id, rec.action_command!)}
                              aria-label={`复制命令 ${rec.action_command}`}
                            >
                              {isCopied ? (
                                <>
                                  <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                                  <span className="text-[var(--status-ok)]">已复制</span>
                                </>
                              ) : (
                                <>
                                  <Copy className="h-3 w-3" aria-hidden="true" />
                                  <span>复制命令</span>
                                </>
                              )}
                            </Button>
                          </div>
                        )}
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
