import { useState } from 'react';
import {
  ArrowDown,
  ArrowUp,
  CheckCircle2,
  GitBranch,
  Loader2,
  Pencil,
  Play,
  Plus,
  Trash2,
  XCircle,
} from 'lucide-react';
import { apiClient } from '../../api/client';
import type { RouteTestResponse, TargetProtocol } from '../../api/types';
import {
  createEmptyRouteTargetDraft,
  normalizeTargetProtocol,
  routeDraftToInput,
  type UpstreamRouteDraft,
  type UpstreamRouteTargetDraft,
} from '../../features/settings/useSettingsDraft';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export interface UpstreamRoutesSectionProps {
  routes: UpstreamRouteDraft[];
  profileName: string;
  isOffline: boolean;
  isSubmitting: boolean;
  onChangeRoutes: (next: UpstreamRouteDraft[]) => void;
}

const ROUTE_PROTOCOL_OPTIONS: Array<{ value: string; label: string }> = [
  { value: 'anthropic', label: 'Anthropic (/v1/messages)' },
  { value: 'openai', label: 'OpenAI (/v1/chat/completions)' },
  { value: 'responses', label: 'OpenAI Responses (/v1/responses)' },
  { value: 'gemini', label: 'Gemini (/v1beta/*)' },
  { value: '*', label: '任意协议 (*)' },
];

const TEST_PROTOCOL_OPTIONS: Array<{ value: string; label: string }> = [
  { value: 'anthropic', label: 'anthropic' },
  { value: 'openai', label: 'openai' },
  { value: 'responses', label: 'responses' },
  { value: 'gemini', label: 'gemini' },
];

const TARGET_PROTOCOL_OPTIONS: Array<{ value: TargetProtocol; label: string }> = [
  { value: '', label: '同协议直通（默认）' },
  { value: 'openai', label: 'OpenAI Chat' },
  { value: 'anthropic', label: 'Anthropic Messages' },
  { value: 'gemini', label: 'Gemini' },
];

function formatTargetProtocolName(proto?: string): string {
  switch (normalizeTargetProtocol(proto)) {
    case 'openai':
      return 'OpenAI';
    case 'anthropic':
      return 'Anthropic';
    case 'gemini':
      return 'Gemini';
    default:
      return '';
  }
}

const KEY_POLICY_NOTE =
  '留空透传客户端自带 Key；Web 仅保存脱敏明文 Key，如需新建 env:VAR 环境变量引用请使用 CLI（babel route add --api-key env:VAR），绝不借用编译模型 Key';

function generateRouteId(name: string, existingIds: Set<string>): string {
  const slug = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 24);
  const base = slug || 'route';
  if (!existingIds.has(base)) return base;
  let seq = 2;
  while (existingIds.has(`${base}-${seq}`)) {
    seq++;
  }
  return `${base}-${seq}`;
}

function isValidHttpUrl(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return false;
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

function cloneTargetDraft(target: UpstreamRouteTargetDraft): UpstreamRouteTargetDraft {
  return { ...target };
}

function cloneRouteDraft(route: UpstreamRouteDraft): UpstreamRouteDraft {
  return {
    ...route,
    primary: cloneTargetDraft(route.primary),
    fallbacks: route.fallbacks.map(cloneTargetDraft),
  };
}

function createNewRouteDraft(): UpstreamRouteDraft {
  return {
    id: '',
    name: '',
    protocol: 'anthropic',
    modelPattern: 'claude-*',
    primary: createEmptyRouteTargetDraft(),
    fallbacks: [],
    enabled: true,
  };
}

function formatTargetAuthSummary(target: UpstreamRouteTargetDraft): string {
  const typed = target.apiKeyInput.trim();
  if (typed) {
    return typed.startsWith('env:') ? `待保存 ${typed}` : '待保存独立 Key';
  }
  if (target.clearApiKey) {
    return '透传客户端 Key（保存后清除旧密钥）';
  }
  if (target.apiKeyConfigured) {
    if (target.apiKeySource === 'env' && target.apiKeyEnvRef) {
      return `环境变量 ${target.apiKeyEnvRef}`;
    }
    return `已存 Key (${target.apiKeyMasked || '***'})`;
  }
  return '透传客户端 Key';
}

function formatTestAuthMode(mode: string): string {
  switch (String(mode || '').toLowerCase()) {
    case 'route_env':
      return '路由环境变量 Key';
    case 'route_inline':
      return '路由独立 Key';
    case 'client_passthrough':
    default:
      return '透传客户端 Key';
  }
}

function targetKeyPlaceholder(target: UpstreamRouteTargetDraft): string {
  if (target.clearApiKey) {
    return '已标记清除旧密钥，保存后改为透传客户端 Key';
  }
  if (target.apiKeyConfigured) {
    const hint = target.apiKeySource === 'env' && target.apiKeyEnvRef
      ? target.apiKeyEnvRef
      : target.apiKeyMasked || '***';
    return `已保存 (${hint})，留空保持不变`;
  }
  return '留空透传客户端 Key，或输入独立明文 Key';
}

export default function UpstreamRoutesSection({
  routes,
  profileName,
  isOffline,
  isSubmitting,
  onChangeRoutes,
}: UpstreamRoutesSectionProps) {
  const [editorOpen, setEditorOpen] = useState(false);
  const [editingIndex, setEditingIndex] = useState<number | null>(null);
  const [editorDraft, setEditorDraft] = useState<UpstreamRouteDraft>(() => createNewRouteDraft());
  const [editorError, setEditorError] = useState('');

  // Inline dry-run route match simulator state
  const [testProtocol, setTestProtocol] = useState('anthropic');
  const [testModel, setTestModel] = useState('claude-sonnet-4');
  const [testingRoute, setTestingRoute] = useState(false);
  const [testResult, setTestResult] = useState<RouteTestResponse | null>(null);
  const [testError, setTestError] = useState('');

  const enabledCount = routes.filter((r) => r.enabled).length;

  const handleStartAdd = () => {
    setEditingIndex(null);
    setEditorDraft(createNewRouteDraft());
    setEditorError('');
    setEditorOpen(true);
  };

  const handleStartEdit = (index: number) => {
    const target = routes[index];
    if (!target) return;
    setEditingIndex(index);
    setEditorDraft(cloneRouteDraft(target));
    setEditorError('');
    setEditorOpen(true);
  };

  const handleCancelEdit = () => {
    setEditorOpen(false);
    setEditingIndex(null);
    setEditorError('');
  };

  const handleToggleRouteEnabled = (index: number) => {
    const next = routes.map((route, idx) =>
      idx === index ? { ...route, enabled: !route.enabled } : route,
    );
    onChangeRoutes(next);
  };

  const handleDeleteRoute = (index: number) => {
    const next = routes.filter((_, idx) => idx !== index);
    onChangeRoutes(next);
    if (editingIndex === index) {
      handleCancelEdit();
    } else if (editingIndex !== null && editingIndex > index) {
      setEditingIndex(editingIndex - 1);
    }
  };

  const handleMoveRoute = (index: number, delta: -1 | 1) => {
    const targetIndex = index + delta;
    if (targetIndex < 0 || targetIndex >= routes.length) return;
    const next = [...routes];
    const [moved] = next.splice(index, 1);
    next.splice(targetIndex, 0, moved);
    onChangeRoutes(next);
    if (editingIndex === index) {
      setEditingIndex(targetIndex);
    } else if (editingIndex === targetIndex) {
      setEditingIndex(index);
    }
  };

  const updatePrimaryTarget = (patch: Partial<UpstreamRouteTargetDraft>) => {
    setEditorDraft((prev) => ({
      ...prev,
      primary: {
        ...prev.primary,
        ...patch,
        ...(patch.apiKeyInput !== undefined && patch.apiKeyInput.trim() ? { clearApiKey: false } : {}),
      },
    }));
  };

  const updateFallbackTarget = (idx: number, patch: Partial<UpstreamRouteTargetDraft>) => {
    setEditorDraft((prev) => ({
      ...prev,
      fallbacks: prev.fallbacks.map((fb, i) =>
        i === idx
          ? {
              ...fb,
              ...patch,
              ...(patch.apiKeyInput !== undefined && patch.apiKeyInput.trim() ? { clearApiKey: false } : {}),
            }
          : fb,
      ),
    }));
  };

  const handleAddFallback = () => {
    setEditorDraft((prev) => ({
      ...prev,
      fallbacks: [...prev.fallbacks, createEmptyRouteTargetDraft()],
    }));
  };

  const handleRemoveFallback = (idx: number) => {
    setEditorDraft((prev) => ({
      ...prev,
      fallbacks: prev.fallbacks.filter((_, i) => i !== idx),
    }));
  };

  const handleMoveFallback = (idx: number, delta: -1 | 1) => {
    setEditorDraft((prev) => {
      const targetIdx = idx + delta;
      if (targetIdx < 0 || targetIdx >= prev.fallbacks.length) return prev;
      const next = [...prev.fallbacks];
      const [moved] = next.splice(idx, 1);
      next.splice(targetIdx, 0, moved);
      return { ...prev, fallbacks: next };
    });
  };

  const handleCommitEditor = () => {
    const name = editorDraft.name.trim();
    const pattern = editorDraft.modelPattern.trim();
    const primaryUrl = editorDraft.primary.url.trim();

    if (!name) {
      setEditorError('请填写路由名称（例如「Claude 主备线」）。');
      return;
    }
    if (!pattern) {
      setEditorError('请填写模型匹配模式（支持 * 和 ? 通配符，例如 claude-* 或 *）。');
      return;
    }
    if (!isValidHttpUrl(primaryUrl)) {
      setEditorError('主上游 URL 必须为合法的 http:// 或 https:// 地址。');
      return;
    }
    for (let i = 0; i < editorDraft.fallbacks.length; i++) {
      if (!isValidHttpUrl(editorDraft.fallbacks[i].url)) {
        setEditorError(`备线 #${i + 1} URL 必须为合法的 http:// 或 https:// 地址。`);
        return;
      }
    }

    const existingIds = new Set(
      routes
        .filter((_, idx) => idx !== editingIndex)
        .map((r) => r.id.trim())
        .filter(Boolean),
    );
    const resolvedId = editorDraft.id.trim() || generateRouteId(name, existingIds);

    const committed: UpstreamRouteDraft = {
      ...editorDraft,
      id: resolvedId,
      name,
      protocol: editorDraft.protocol.trim() || '*',
      modelPattern: pattern,
      primary: {
        ...editorDraft.primary,
        url: primaryUrl,
        targetProtocol: normalizeTargetProtocol(editorDraft.primary.targetProtocol),
        modelRewrite: editorDraft.primary.modelRewrite.trim(),
      },
      fallbacks: editorDraft.fallbacks.map((fb) => ({
        ...fb,
        url: fb.url.trim(),
        targetProtocol: normalizeTargetProtocol(fb.targetProtocol),
        modelRewrite: fb.modelRewrite.trim(),
      })),
    };

    const next =
      editingIndex === null
        ? [...routes, committed]
        : routes.map((r, idx) => (idx === editingIndex ? committed : r));

    onChangeRoutes(next);
    setEditorOpen(false);
    setEditingIndex(null);
    setEditorError('');
  };

  const handleTestRoute = async () => {
    const model = testModel.trim();
    if (!model || testingRoute || isOffline) return;
    setTestingRoute(true);
    setTestResult(null);
    setTestError('');
    try {
      const res = await apiClient.testRoutes({
        protocol: testProtocol,
        model,
        profile: profileName.trim() || undefined,
        upstream_routes: routes.map(routeDraftToInput),
      });
      setTestResult(res);
    } catch (err) {
      setTestError(err instanceof Error ? err.message : '模拟路由匹配失败');
    } finally {
      setTestingRoute(false);
    }
  };

  return (
    <section
      aria-label="多上游智能路由"
      data-testid="upstream-routes-section"
      className="babel-hairline-panel space-y-4 p-4"
    >
      {/* Flat Hairline Header */}
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <GitBranch className="h-4 w-4 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
            <h2 className="m-0 text-balance text-[15px] font-semibold text-[var(--text-primary)]">
              多上游智能路由与故障切换
            </h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            按协议与模型 Glob 模式（如 claude-*、gpt-5*）优先匹配主上游与有序容灾备线；仅在首字节前触发 429/502/503/529/连接错误切换，未命中时回退至默认协议上游。
          </p>
        </div>

        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 sm:shrink-0">
          <StatusTag
            tone={enabledCount > 0 ? 'ok' : 'neutral'}
            label={routes.length > 0 ? `已启用 ${enabledCount}/${routes.length} 条` : '默认协议路由'}
          />
          <Button
            size="sm"
            variant="secondary"
            disabled={isSubmitting}
            onClick={handleStartAdd}
          >
            <Plus className="h-3.5 w-3.5" aria-hidden="true" />
            <span>添加路由</span>
          </Button>
        </div>
      </div>

      {/* Route List (flat hairline rows, zero nested cards) */}
      {routes.length === 0 && !editorOpen ? (
        <div
          data-testid="upstream-routes-empty"
          className="text-xs leading-relaxed text-[var(--text-muted)]"
        >
          暂未配置自定义路由规则。点击「添加路由」可按模型通配符分流至不同中转站/官方端点，并配置多级首字节前容灾备线；修改后需点击「保存配置」写入磁盘。
        </div>
      ) : routes.length > 0 ? (
        <div
          data-testid="upstream-routes-list"
          className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]"
        >
          {routes.map((route, idx) => {
            const primaryTargetProto = formatTargetProtocolName(route.primary.targetProtocol);
            const fallbackTargetProtos = Array.from(
              new Set(
                route.fallbacks
                  .map((fb) => formatTargetProtocolName(fb.targetProtocol))
                  .filter(Boolean),
              ),
            );
            return (
              <div
                key={route.id || `${route.name}-${idx}`}
                data-testid="upstream-route-row"
                data-route-id={route.id}
                className="flex flex-col gap-2 py-3 sm:flex-row sm:items-start sm:justify-between sm:gap-4"
              >
                <div className="min-w-0 flex-1 space-y-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <label className="inline-flex items-center gap-1.5 text-xs text-[var(--text-primary)]">
                      <input
                        type="checkbox"
                        aria-label={`启用路由 ${route.name || route.id}`}
                        disabled={isSubmitting}
                        checked={route.enabled}
                        onChange={() => handleToggleRouteEnabled(idx)}
                        className="h-4 w-4 accent-[var(--accent-primary)]"
                      />
                      <span
                        className={`font-semibold ${
                          route.enabled ? 'text-[var(--text-primary)]' : 'text-[var(--text-muted)] line-through'
                        }`}
                      >
                        {route.name || route.id}
                      </span>
                    </label>
                    <code className="font-mono text-xs text-[var(--accent-cyan)]">
                      {route.protocol} · {route.modelPattern}
                    </code>
                    {primaryTargetProto && (
                      <StatusTag
                        data-testid="route-primary-target-protocol"
                        tone="info"
                        label={`跨协议 → ${primaryTargetProto}`}
                      />
                    )}
                    {fallbackTargetProtos.length > 0 && (
                      <StatusTag
                        data-testid="route-fallback-target-protocol"
                        tone="cache"
                        label={`备线跨协议 → ${fallbackTargetProtos.join(' / ')}`}
                      />
                    )}
                    <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                      {route.fallbacks.length > 0 ? `备线 ${route.fallbacks.length} 条` : '无备线'}
                    </span>
                  </div>

                  <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 pl-5 font-mono text-xs">
                    <span className="min-w-0 break-all text-[var(--text-secondary)]">
                      {route.primary.url}
                    </span>
                    {route.primary.modelRewrite && (
                      <span className="min-w-0 break-all text-[var(--accent-fg)]">
                        → {route.primary.modelRewrite}
                      </span>
                    )}
                    <span className="text-[var(--text-muted)]">
                      · {formatTargetAuthSummary(route.primary)}
                    </span>
                  </div>
                </div>

                <div className="flex shrink-0 flex-wrap items-center gap-1 pl-5 sm:pl-0">
                  {routes.length > 1 && (
                    <>
                      <Button
                        size="sm"
                        variant="ghost"
                        disabled={isSubmitting || idx === 0}
                        onClick={() => handleMoveRoute(idx, -1)}
                        aria-label={`上移路由 ${route.name || route.id}`}
                      >
                        <ArrowUp className="h-3.5 w-3.5" aria-hidden="true" />
                      </Button>
                      <Button
                        size="sm"
                        variant="ghost"
                        disabled={isSubmitting || idx === routes.length - 1}
                        onClick={() => handleMoveRoute(idx, 1)}
                        aria-label={`下移路由 ${route.name || route.id}`}
                      >
                        <ArrowDown className="h-3.5 w-3.5" aria-hidden="true" />
                      </Button>
                    </>
                  )}
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={isSubmitting}
                    onClick={() => handleStartEdit(idx)}
                    aria-label={`编辑路由 ${route.name || route.id}`}
                  >
                    <Pencil className="h-3 w-3" aria-hidden="true" />
                    <span>编辑</span>
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    disabled={isSubmitting}
                    onClick={() => handleDeleteRoute(idx)}
                    aria-label={`删除路由 ${route.name || route.id}`}
                  >
                    <Trash2 className="h-3.5 w-3.5 text-[var(--status-error)]" aria-hidden="true" />
                    <span className="text-[var(--status-error)]">删除</span>
                  </Button>
                </div>
              </div>
            );
          })}
        </div>
      ) : null}

      {/* Inline Add/Edit Route Editor (flat hairline subsection, zero nested cards) */}
      {editorOpen && (
        <div
          data-testid="upstream-route-editor"
          className="space-y-4 border-t border-[var(--border-hairline)] bg-[var(--bg-inset)]/50 px-3 py-4"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
              {editingIndex === null ? '新建路由规则' : `编辑路由规则：${editorDraft.name || editorDraft.id}`}
            </h3>
            <label className="inline-flex items-center gap-1.5 text-xs text-[var(--text-primary)]">
              <input
                type="checkbox"
                aria-label="启用此路由"
                checked={editorDraft.enabled}
                onChange={(e) => setEditorDraft((prev) => ({ ...prev, enabled: e.target.checked }))}
                className="h-4 w-4 accent-[var(--accent-primary)]"
              />
              <span>启用此路由</span>
            </label>
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">路由名称</span>
              <input
                type="text"
                aria-label="路由名称"
                value={editorDraft.name}
                onChange={(e) => setEditorDraft((prev) => ({ ...prev, name: e.target.value }))}
                placeholder="Claude 主备线"
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 text-xs text-[var(--text-primary)]"
              />
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">匹配协议</span>
              <select
                aria-label="匹配协议"
                value={editorDraft.protocol}
                onChange={(e) => setEditorDraft((prev) => ({ ...prev, protocol: e.target.value }))}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 text-xs text-[var(--text-primary)]"
              >
                {ROUTE_PROTOCOL_OPTIONS.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">模型匹配模式 (Glob)</span>
              <input
                type="text"
                aria-label="模型匹配模式"
                value={editorDraft.modelPattern}
                onChange={(e) => setEditorDraft((prev) => ({ ...prev, modelPattern: e.target.value }))}
                placeholder="claude-* / gpt-5* / *"
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>
          </div>

          {/* Primary Target */}
          <div className="space-y-2.5 border-t border-[var(--border-subtle)] pt-3">
            <div className="text-xs font-semibold text-[var(--text-primary)]">主上游目标 (Primary)</div>
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <label className="block space-y-1 sm:col-span-3">
                <span className="text-xs font-medium text-[var(--text-muted)]">主上游 URL</span>
                <input
                  type="text"
                  aria-label="主上游 URL"
                  value={editorDraft.primary.url}
                  onChange={(e) => updatePrimaryTarget({ url: e.target.value })}
                  placeholder="https://api.anthropic.com"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">目标协议 (target_protocol)</span>
                <select
                  aria-label="主上游目标协议"
                  value={editorDraft.primary.targetProtocol}
                  onChange={(e) =>
                    updatePrimaryTarget({ targetProtocol: normalizeTargetProtocol(e.target.value) })
                  }
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 text-xs text-[var(--text-primary)]"
                >
                  {TARGET_PROTOCOL_OPTIONS.map((opt) => (
                    <option key={opt.value || 'same'} value={opt.value}>
                      {opt.label}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">目标模型改写 (model_rewrite，可选)</span>
                <input
                  type="text"
                  aria-label="主上游目标模型改写"
                  value={editorDraft.primary.modelRewrite}
                  onChange={(e) => updatePrimaryTarget({ modelRewrite: e.target.value })}
                  placeholder="例如 anthropic/claude-sonnet-4"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </label>

              <div className="space-y-1">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <label htmlFor="route-primary-api-key" className="text-xs font-medium text-[var(--text-muted)]">
                    主上游 API Key（可选）
                  </label>
                  {editorDraft.primary.apiKeyConfigured && (
                    <button
                      type="button"
                      onClick={() =>
                        updatePrimaryTarget({
                          clearApiKey: !editorDraft.primary.clearApiKey,
                          apiKeyInput: '',
                        })
                      }
                      className="text-xs text-[var(--status-warn)] underline hover:text-[var(--text-primary)]"
                    >
                      {editorDraft.primary.clearApiKey ? '撤销清除' : '清除已存 Key'}
                    </button>
                  )}
                </div>
                <input
                  id="route-primary-api-key"
                  type="password"
                  aria-label="主上游 API Key"
                  autoComplete="off"
                  value={editorDraft.primary.apiKeyInput}
                  onChange={(e) => updatePrimaryTarget({ apiKeyInput: e.target.value })}
                  placeholder={targetKeyPlaceholder(editorDraft.primary)}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </div>
            </div>
            <p className="m-0 text-xs text-[var(--text-muted)]">{KEY_POLICY_NOTE}</p>
          </div>

          {/* Ordered Fallbacks List */}
          <div className="space-y-2.5 border-t border-[var(--border-subtle)] pt-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="text-xs font-semibold text-[var(--text-primary)]">
                有序故障切换备线 ({editorDraft.fallbacks.length})
              </div>
              <Button size="sm" variant="secondary" onClick={handleAddFallback}>
                <Plus className="h-3 w-3" aria-hidden="true" />
                <span>添加备线</span>
              </Button>
            </div>

            {editorDraft.fallbacks.length === 0 ? (
              <p className="m-0 text-xs text-[var(--text-muted)]">
                尚未添加备线。如主上游遇到 429/502/503/529 或连接失败，可点击「添加备线」配置自动容灾切换。
              </p>
            ) : (
              <div className="divide-y divide-[var(--border-subtle)]">
                {editorDraft.fallbacks.map((fb, idx) => (
                  <div
                    key={idx}
                    data-testid="route-fallback-editor-row"
                    className="space-y-2 py-3 first:pt-1 last:pb-0"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono text-xs font-medium text-[var(--text-secondary)]">
                        备线 #{idx + 1}
                      </span>
                      <div className="flex items-center gap-1">
                        {editorDraft.fallbacks.length > 1 && (
                          <>
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={idx === 0}
                              onClick={() => handleMoveFallback(idx, -1)}
                              aria-label={`上移备线 #${idx + 1}`}
                            >
                              <ArrowUp className="h-3 w-3" aria-hidden="true" />
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              disabled={idx === editorDraft.fallbacks.length - 1}
                              onClick={() => handleMoveFallback(idx, 1)}
                              aria-label={`下移备线 #${idx + 1}`}
                            >
                              <ArrowDown className="h-3 w-3" aria-hidden="true" />
                            </Button>
                          </>
                        )}
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() => handleRemoveFallback(idx)}
                          aria-label={`移除备线 #${idx + 1}`}
                        >
                          <Trash2 className="h-3 w-3 text-[var(--status-error)]" aria-hidden="true" />
                          <span className="text-[var(--status-error)]">移除</span>
                        </Button>
                      </div>
                    </div>

                    <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                      <label className="block space-y-1 sm:col-span-3">
                        <span className="text-xs font-medium text-[var(--text-muted)]">
                          备线 #{idx + 1} URL
                        </span>
                        <input
                          type="text"
                          aria-label={`备线 #${idx + 1} URL`}
                          value={fb.url}
                          onChange={(e) => updateFallbackTarget(idx, { url: e.target.value })}
                          placeholder="https://backup-relay.example.com"
                          className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                        />
                      </label>

                      <label className="block space-y-1">
                        <span className="text-xs font-medium text-[var(--text-muted)]">
                          备线 #{idx + 1} 目标协议
                        </span>
                        <select
                          aria-label={`备线 #${idx + 1} 目标协议`}
                          value={fb.targetProtocol}
                          onChange={(e) =>
                            updateFallbackTarget(idx, {
                              targetProtocol: normalizeTargetProtocol(e.target.value),
                            })
                          }
                          className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 text-xs text-[var(--text-primary)]"
                        >
                          {TARGET_PROTOCOL_OPTIONS.map((opt) => (
                            <option key={opt.value || 'same'} value={opt.value}>
                              {opt.label}
                            </option>
                          ))}
                        </select>
                      </label>

                      <label className="block space-y-1">
                        <span className="text-xs font-medium text-[var(--text-muted)]">
                          备线 #{idx + 1} 模型改写（可选）
                        </span>
                        <input
                          type="text"
                          aria-label={`备线 #${idx + 1} 模型改写`}
                          value={fb.modelRewrite}
                          onChange={(e) => updateFallbackTarget(idx, { modelRewrite: e.target.value })}
                          placeholder="可选，留空沿用请求模型"
                          className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                        />
                      </label>

                      <div className="space-y-1">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <label
                            htmlFor={`route-fb-key-${idx}`}
                            className="text-xs font-medium text-[var(--text-muted)]"
                          >
                            备线 #{idx + 1} API Key（可选）
                          </label>
                          {fb.apiKeyConfigured && (
                            <button
                              type="button"
                              onClick={() =>
                                updateFallbackTarget(idx, {
                                  clearApiKey: !fb.clearApiKey,
                                  apiKeyInput: '',
                                })
                              }
                              className="text-xs text-[var(--status-warn)] underline hover:text-[var(--text-primary)]"
                            >
                              {fb.clearApiKey ? '撤销清除' : '清除已存 Key'}
                            </button>
                          )}
                        </div>
                        <input
                          id={`route-fb-key-${idx}`}
                          type="password"
                          aria-label={`备线 #${idx + 1} API Key`}
                          autoComplete="off"
                          value={fb.apiKeyInput}
                          onChange={(e) => updateFallbackTarget(idx, { apiKeyInput: e.target.value })}
                          placeholder={targetKeyPlaceholder(fb)}
                          className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                        />
                      </div>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>

          {editorError && (
            <div
              role="alert"
              data-testid="upstream-route-editor-error"
              className="text-xs font-medium text-[var(--status-error)]"
            >
              {editorError}
            </div>
          )}

          <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--border-subtle)] pt-3">
            <Button size="sm" variant="ghost" onClick={handleCancelEdit}>
              取消编辑
            </Button>
            <Button size="sm" variant="primary" onClick={handleCommitEditor}>
              确认路由草稿
            </Button>
          </div>
        </div>
      )}

      {/* Built-in Inline Route Match Tester (POST /api/routes/test) */}
      <div
        data-testid="route-match-tester"
        className="space-y-2.5 border-t border-[var(--border-hairline)] pt-3.5"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
            模拟路由匹配
          </h3>
          <span className="text-xs text-[var(--text-muted)]">
            基于当前草稿规则演练主备候选链路，不发送真实上游请求
          </span>
        </div>

        <div className="flex flex-wrap items-end gap-2">
          <label className="block space-y-1">
            <span className="block text-xs font-medium text-[var(--text-muted)]">协议</span>
            <select
              aria-label="模拟测试协议"
              disabled={testingRoute}
              value={testProtocol}
              onChange={(e) => setTestProtocol(e.target.value)}
              className="block h-8 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
            >
              {TEST_PROTOCOL_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {opt.label}
                </option>
              ))}
            </select>
          </label>

          <label className="min-w-[10rem] flex-1 space-y-1">
            <span className="block text-xs font-medium text-[var(--text-muted)]">请求模型名称</span>
            <input
              type="text"
              aria-label="模拟测试模型名"
              disabled={testingRoute}
              value={testModel}
              onChange={(e) => setTestModel(e.target.value)}
              placeholder="claude-sonnet-4 / gpt-5 / gemini-2.5-pro"
              className="block h-8 w-full min-w-0 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
            />
          </label>

          <Button
            size="sm"
            variant="secondary"
            disabled={isOffline || testingRoute || !testModel.trim()}
            onClick={() => void handleTestRoute()}
          >
            {testingRoute ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
            ) : (
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            <span>{testingRoute ? '模拟中…' : '模拟路由匹配'}</span>
          </Button>
        </div>

        {testError && (
          <div
            role="status"
            data-testid="route-test-error"
            className="flex items-start gap-2 border-t border-[var(--status-error)]/40 bg-[var(--status-error-tint)] px-3 py-2 text-xs text-[var(--status-error)]"
          >
            <XCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            <span>模拟路由失败：{testError}</span>
          </div>
        )}

        {testResult && (
          <div
            role="status"
            aria-live="polite"
            data-testid="route-test-result"
            className="space-y-2 border-t border-[var(--border-subtle)] bg-[var(--bg-inset)]/60 px-3 py-2.5 text-xs"
          >
            <div className="flex flex-wrap items-center gap-2 font-medium">
              <CheckCircle2
                className={`h-3.5 w-3.5 shrink-0 ${
                  testResult.matched ? 'text-[var(--status-ok)]' : 'text-[var(--text-muted)]'
                }`}
                aria-hidden="true"
              />
              <span className={testResult.matched ? 'text-[var(--status-ok)]' : 'text-[var(--text-secondary)]'}>
                {testResult.matched
                  ? `命中自定义路由：${testResult.route_name}`
                  : `未命中自定义路由 · 回退至 ${testResult.route_name || 'default'}`}
              </span>
              {testResult.route_id && (
                <code className="font-mono text-xs text-[var(--text-muted)]">({testResult.route_id})</code>
              )}
            </div>

            {Array.isArray(testResult.candidates) && testResult.candidates.length > 0 ? (
              <ol className="m-0 list-none divide-y divide-[var(--border-subtle)] p-0 font-mono text-xs">
                {testResult.candidates.map((cand, idx) => {
                  const candTargetProto = formatTargetProtocolName(cand.target_protocol);
                  return (
                    <li
                      key={`${cand.role}-${cand.url}-${idx}`}
                      data-testid="route-test-candidate"
                      className="flex flex-wrap items-baseline justify-between gap-2 py-1.5"
                    >
                      <div className="flex min-w-0 flex-1 flex-wrap items-baseline gap-2">
                        <span
                          className={`shrink-0 font-semibold ${
                            cand.role === 'primary' ? 'text-[var(--accent-cyan)]' : 'text-[var(--status-warn)]'
                          }`}
                        >
                          {cand.role === 'primary' ? `#${idx + 1} 主线` : `#${idx + 1} 备线`}
                        </span>
                        <code className="min-w-0 break-all text-[var(--text-primary)]">{cand.url}</code>
                        {candTargetProto && (
                          <span
                            data-testid="route-test-candidate-target-protocol"
                            className="inline-flex shrink-0 items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--status-info-tint)] px-1.5 py-0.5 font-sans text-xs font-medium text-[var(--status-info)]"
                          >
                            跨协议 → {candTargetProto}
                          </span>
                        )}
                        {cand.model_rewrite && (
                          <span className="min-w-0 break-all text-[var(--accent-fg)]">
                            → {cand.model_rewrite}
                          </span>
                        )}
                      </div>
                      <span className="shrink-0 font-sans text-xs text-[var(--text-muted)]">
                        {formatTestAuthMode(cand.auth_mode)}
                      </span>
                    </li>
                  );
                })}
              </ol>
            ) : (
              <div className="text-[var(--text-muted)]">
                当前协议未配置任何匹配路由或默认上游候选目标。
              </div>
            )}
          </div>
        )}
      </div>
    </section>
  );
}
