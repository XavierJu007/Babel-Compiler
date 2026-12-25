import { useEffect, useRef, useState } from 'react';
import { AlertTriangle, Check, Copy, FileCode2, RefreshCw } from 'lucide-react';
import { apiClient } from '../../api/client';
import type { ProjectRule, ProjectRulesStatus } from '../../api/types';
import { useServerQuery } from '../../runtime/useServerQuery';
import { copyToClipboard } from '../proxy/formatters';
import Button from '../ui/Button';
import Skeleton from '../ui/Skeleton';
import StatusTag, { type StatusTone } from '../ui/StatusTag';
import { useToast } from '../ui/ToastProvider';

export interface ProjectRulesSectionProps {
  authRevision?: number;
  isOffline: boolean;
}

const INIT_RULES_COMMAND = 'babel rules init';

function formatRuleActionMeta(action: string): { tone: StatusTone; label: string } {
  switch (String(action || '').trim().toLowerCase()) {
    case 'preserve':
      return { tone: 'info', label: '原文保留' };
    case 'skip_distill':
      return { tone: 'local', label: '跳过蒸馏' };
    case 'skeleton':
      return { tone: 'cache', label: '结构骨架' };
    case 'aggressive':
      return { tone: 'warn', label: '激进折叠' };
    default:
      return { tone: 'neutral', label: action || '未知动作' };
  }
}

function buildRuleScopeItems(rule: ProjectRule): Array<{ key: string; prefix: string; value: string }> {
  const items: Array<{ key: string; prefix: string; value: string }> = [];
  if (rule.match_path?.trim()) {
    items.push({ key: 'path', prefix: '路径', value: rule.match_path.trim() });
  }
  if (rule.match_tool?.trim()) {
    items.push({ key: 'tool', prefix: '工具', value: rule.match_tool.trim() });
  }
  if (rule.match_role?.trim()) {
    items.push({ key: 'role', prefix: '角色', value: rule.match_role.trim() });
  }
  return items;
}

export default function ProjectRulesSection({
  authRevision = 0,
  isOffline,
}: ProjectRulesSectionProps) {
  const { pushToast } = useToast();
  const [copiedInit, setCopiedInit] = useState(false);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const query = useServerQuery<ProjectRulesStatus>({
    queryFn: (signal) => apiClient.getRules(signal),
    deps: [authRevision],
    paused: isOffline,
    reportOfflineOnNetworkError: false,
  });

  const data = query.data;
  const preservePaths = Array.isArray(data?.preserve_paths) ? data.preserve_paths : [];
  const ignorePatterns = Array.isArray(data?.ignore_patterns) ? data.ignore_patterns : [];
  const rules = Array.isArray(data?.rules) ? data.rules : [];

  const hasAnyRules = Boolean(
    data &&
      (data.rules_loaded ||
        data.ignore_loaded ||
        preservePaths.length > 0 ||
        ignorePatterns.length > 0 ||
        rules.length > 0),
  );

  const handleCopyInit = async () => {
    const ok = await copyToClipboard(INIT_RULES_COMMAND);
    if (ok) {
      setCopiedInit(true);
      pushToast({
        tone: 'ok',
        title: '已复制初始化命令',
        description: INIT_RULES_COMMAND,
      });
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopiedInit(false);
      }, 1800);
    } else {
      pushToast({
        tone: 'error',
        title: '复制命令失败',
      });
    }
  };

  return (
    <section
      aria-label="项目级压缩规则"
      data-testid="project-rules-section"
      className="babel-hairline-panel overflow-hidden"
    >
      {/* Flat Hairline Header */}
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <FileCode2 className="h-4 w-4 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
            <span className="font-mono text-xs font-medium tracking-wider text-[var(--text-muted)]">
              PROJECT RULES
            </span>
            <span className="text-xs text-[var(--text-muted)]" aria-hidden="true">
              ·
            </span>
            <h2 className="m-0 text-balance text-[15px] font-semibold text-[var(--text-primary)]">
              项目级压缩规则
            </h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            只读预览工作区 <code className="font-mono">.babelrules.json</code> 与{' '}
            <code className="font-mono">.babelignore</code> 声明式压缩策略，修改文件后自动热重载。
          </p>
        </div>

        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 sm:shrink-0">
          {data && (
            <>
              <StatusTag
                data-testid="project-rules-file-status"
                tone={data.rules_loaded ? 'ok' : 'neutral'}
                label={data.rules_loaded ? '.babelrules.json 已加载' : '.babelrules.json 未配置'}
              />
              <StatusTag
                data-testid="project-ignore-file-status"
                tone={data.ignore_loaded ? 'ok' : 'neutral'}
                label={data.ignore_loaded ? '.babelignore 已加载' : '.babelignore 未配置'}
              />
            </>
          )}
          <Button
            size="sm"
            variant="secondary"
            disabled={isOffline || query.loading || query.refreshing}
            onClick={() => void query.refetch({ silent: false })}
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            <span>刷新规则</span>
          </Button>
        </div>
      </div>

      {/* Body */}
      {query.loading && !data ? (
        <div className="p-4">
          <Skeleton lines={3} />
        </div>
      ) : !data ? (
        <div
          data-testid="project-rules-unavailable"
          className="flex flex-wrap items-center justify-between gap-2 px-4 py-3 text-xs text-[var(--text-muted)]"
        >
          <span className="min-w-0 break-words">
            {query.error
              ? `暂未拉取到项目级规则状态（${query.error}）。`
              : '暂未获取到工作区项目级规则状态。'}
          </span>
          <Button
            size="sm"
            variant="ghost"
            disabled={isOffline || query.loading || query.refreshing}
            onClick={() => void query.refetch({ silent: false })}
          >
            重试加载
          </Button>
        </div>
      ) : (
        <div>
          {/* Redacted Parse Error Strip (flat hairline, zero nested cards) */}
          {data.error && (
            <div
              role="alert"
              data-testid="project-rules-error"
              className="flex items-start gap-2 border-b border-[var(--status-error)]/40 bg-[var(--status-error-tint)] px-4 py-2.5 text-xs text-[var(--status-error)]"
            >
              <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              <span className="min-w-0 break-words">
                规则加载异常（代理已安全回退为默认行为）：{data.error}
              </span>
            </div>
          )}

          {/* Workspace & Files Summary Strip */}
          <div
            data-testid="project-rules-workspace-strip"
            className="grid grid-cols-1 gap-3 border-b border-[var(--border-subtle)] px-4 py-3 sm:grid-cols-3"
          >
            <div className="min-w-0 space-y-0.5">
              <div className="text-xs text-[var(--text-muted)]">工作区目录</div>
              <div
                data-testid="project-rules-workspace-dir"
                className="min-w-0 break-all font-mono text-xs text-[var(--text-primary)]"
              >
                {data.workspace_dir || '—'}
              </div>
            </div>

            <div className="min-w-0 space-y-0.5">
              <div className="text-xs text-[var(--text-muted)]">规则文件</div>
              <div className="min-w-0 break-all font-mono text-xs text-[var(--text-secondary)]">
                {data.rules_loaded ? data.rules_file || '.babelrules.json' : '未检测到 .babelrules.json'}
              </div>
            </div>

            <div className="min-w-0 space-y-0.5">
              <div className="text-xs text-[var(--text-muted)]">忽略文件</div>
              <div className="min-w-0 break-all font-mono text-xs text-[var(--text-secondary)]">
                {data.ignore_loaded ? data.ignore_file || '.babelignore' : '未检测到 .babelignore'}
              </div>
            </div>
          </div>

          {/* Onboarding Hint when no project rules exist yet */}
          {!hasAnyRules ? (
            <div data-testid="project-rules-onboarding" className="space-y-3 px-4 py-4">
              <div className="space-y-1">
                <h3 className="m-0 text-[13px] font-semibold text-[var(--text-primary)]">
                  尚未配置项目级压缩规则
                </h3>
                <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
                  在项目根目录运行下方命令即可生成声明式{' '}
                  <code className="font-mono">.babelrules.json</code> 与{' '}
                  <code className="font-mono">.babelignore</code> 模板，精细控制核心规范原文保留、CI 日志激进折叠与按路径/工具的压缩策略。
                </p>
              </div>

              <div className="flex min-w-0 max-w-full flex-wrap items-center justify-between gap-2 rounded-[4px] bg-[var(--bg-inset)] px-3 py-2">
                <code
                  data-testid="project-rules-init-cmd"
                  className="min-w-0 break-all font-mono text-xs text-[var(--accent-cyan)]"
                >
                  {INIT_RULES_COMMAND}
                </code>
                <Button
                  size="sm"
                  variant="secondary"
                  aria-label={`复制初始化命令 ${INIT_RULES_COMMAND}`}
                  onClick={() => void handleCopyInit()}
                >
                  {copiedInit ? (
                    <>
                      <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" aria-hidden="true" />
                      <span>已复制</span>
                    </>
                  ) : (
                    <>
                      <Copy className="h-3.5 w-3.5" aria-hidden="true" />
                      <span>复制命令</span>
                    </>
                  )}
                </Button>
              </div>
            </div>
          ) : (
            <div>
              {/* Preserve & Ignore Pattern Tags */}
              {(preservePaths.length > 0 || ignorePatterns.length > 0) && (
                <div
                  data-testid="project-rules-patterns"
                  className="space-y-3 border-b border-[var(--border-subtle)] px-4 py-3"
                >
                  {preservePaths.length > 0 && (
                    <div className="space-y-1.5">
                      <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                        <span className="font-medium text-[var(--text-secondary)]">
                          原文保留路径 (preserve_paths)
                        </span>
                        <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                          {preservePaths.length} 项 · 最高优先级原文保留
                        </span>
                      </div>
                      <div className="flex min-w-0 flex-wrap gap-1.5">
                        {preservePaths.map((pattern, idx) => (
                          <code
                            key={`preserve-${idx}-${pattern}`}
                            data-testid="project-preserve-pattern"
                            className="max-w-full break-all rounded-[4px] bg-[var(--status-info-tint)] px-2 py-0.5 font-mono text-xs text-[var(--status-info)]"
                          >
                            {pattern}
                          </code>
                        ))}
                      </div>
                    </div>
                  )}

                  {ignorePatterns.length > 0 && (
                    <div className="space-y-1.5">
                      <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                        <span className="font-medium text-[var(--text-secondary)]">
                          .babelignore 忽略模式
                        </span>
                        <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                          {ignorePatterns.length} 项 · 匹配文件强制原文保留
                        </span>
                      </div>
                      <div className="flex min-w-0 flex-wrap gap-1.5">
                        {ignorePatterns.map((pattern, idx) => (
                          <code
                            key={`ignore-${idx}-${pattern}`}
                            data-testid="project-ignore-pattern"
                            className="max-w-full break-all rounded-[4px] bg-[var(--bg-surface-2)] px-2 py-0.5 font-mono text-xs text-[var(--text-secondary)]"
                          >
                            {pattern}
                          </code>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}

              {/* Declared Rules List */}
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface-2)]/40 px-4 py-2 text-xs">
                <span className="font-semibold text-[var(--text-primary)]">
                  声明式规则 ({rules.length})
                </span>
                <span className="text-[var(--text-muted)]">
                  按声明顺序匹配；.babelignore 与 preserve_paths 优先于自定义规则
                </span>
              </div>

              {rules.length === 0 ? (
                <div className="px-4 py-3 text-xs text-[var(--text-muted)]">
                  未声明自定义规则条目，当前仅生效上方保留路径 / 忽略模式。
                </div>
              ) : (
                <div className="divide-y divide-[var(--border-subtle)]">
                  {rules.map((rule, idx) => {
                    const actionMeta = formatRuleActionMeta(rule.action);
                    const scopes = buildRuleScopeItems(rule);
                    return (
                      <div
                        key={`${rule.name || 'rule'}-${idx}`}
                        data-testid="project-rule-row"
                        data-action={rule.action}
                        className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 transition-colors hover:bg-[var(--bg-surface-2)]/30"
                      >
                        <div className="flex min-w-0 flex-wrap items-center gap-2">
                          <span className="min-w-0 break-all font-mono text-xs font-semibold text-[var(--text-primary)]">
                            {rule.name || `rule-${idx + 1}`}
                          </span>
                          {scopes.length > 0 ? (
                            scopes.map((scope) => (
                              <code
                                key={scope.key}
                                className="max-w-full break-all rounded-[4px] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]"
                              >
                                {scope.prefix}: {scope.value}
                              </code>
                            ))
                          ) : (
                            <span className="text-xs text-[var(--text-muted)]">全局匹配</span>
                          )}
                        </div>

                        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 sm:shrink-0">
                          <StatusTag
                            data-testid="project-rule-action-badge"
                            tone={actionMeta.tone}
                            label={actionMeta.label}
                          />
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
