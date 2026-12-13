import { useCallback, useEffect, useRef, useState } from 'react';
import {
  AlertTriangle,
  BatteryCharging,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Copy,
  Globe,
  HardDrive,
  KeyRound,
  Loader2,
  Moon,
  PlugZap,
  Plus,
  Power,
  Save,
  SlidersHorizontal,
  Sparkles,
  Stethoscope,
  Sun,
  Trash2,
  XCircle,
} from 'lucide-react';
import {
  apiClient,
  clearBabelAuthToken,
  getBabelAuthToken,
  setBabelAuthToken,
} from '../../api/client';
import type {
  ConfigResponse,
  ProbeResult,
  ProxyProtocolId,
  ResolvedTheme,
  StrategyPresetId,
  TestUpstreamResponse,
} from '../../api/types';
import LinkedProfilesSection from '../../components/settings/LinkedProfilesSection';
import { PROVIDER_PRESETS, type ProviderPreset } from '../../components/settings/ProfilePresetsSection';
import ProxyDiagnosticsPanel from '../proxy/components/ProxyDiagnosticsPanel';
import Button from '../../components/ui/Button';
import ConfirmDialog from '../../components/ui/ConfirmDialog';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag from '../../components/ui/StatusTag';
import { useToast } from '../../components/ui/ToastProvider';
import { useOptionalDrafts } from '../../runtime/DraftsContext';
import { useLowPower } from '../../runtime/LowPowerContext';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import { formatBytes } from '../../shared/formatting/tokens';
import { notifyHealthRefresh, type ViewProps } from '../proxy/ProxyPage';
import {
  createEmptyDraft,
  profileToDraft,
  STRATEGY_PRESET_CARDS,
  type ProfileDraft,
} from './useSettingsDraft';

type PendingSettingsConfirm =
  | { kind: 'switch_profile'; targetName: string }
  | { kind: 'create_profile' }
  | { kind: 'delete_profile'; targetName: string }
  | { kind: 'clear_cache'; cacheCount: number }
  | { kind: 'shutdown' };

const THEME_STORAGE_KEY = 'babel_theme';

function readThemeFromDocumentOrStorage(): ResolvedTheme {
  if (typeof document !== 'undefined') {
    const attr = document.documentElement.getAttribute('data-theme');
    if (attr === 'night' || attr === 'dark' || attr === 'light') return attr;
  }
  try {
    const stored = localStorage.getItem(THEME_STORAGE_KEY);
    if (stored === 'night' || stored === 'dark' || stored === 'light') return stored;
  } catch {
    // Ignore storage read errors.
  }
  return 'night';
}

export default function SettingsPage({ health: propHealth, authRevision, onRefreshHealth }: ViewProps) {
  const { pushToast } = useToast();
  const runtime = useRuntime();
  const drafts = useOptionalDrafts();
  const { lowPower, setLowPower } = useLowPower();

  const health = runtime.health ?? propHealth;
  const isOffline = runtime.isOffline;

  const restoredDraft = drafts?.settingsDraft?.draft as ProfileDraft | null | undefined;
  const [selectedProfile, setSelectedProfile] = useState(drafts?.settingsDraft?.selectedProfile || '');
  const [draft, setDraft] = useState<ProfileDraft>(() => restoredDraft ?? createEmptyDraft('default'));
  const [dirty, setDirty] = useState<boolean>(Boolean(drafts?.settingsDraft?.dirty));
  const [selfLoopWarning, setSelfLoopWarning] = useState(false);

  const [isSubmitting, setIsSubmitting] = useState(false);
  const [testingCompiler, setTestingCompiler] = useState(false);
  const [testingUpstreamProto, setTestingUpstreamProto] = useState<ProxyProtocolId | null>(null);
  const [clearingCache, setClearingCache] = useState(false);
  const [shuttingDown, setShuttingDown] = useState(false);

  const [compilerProbe, setCompilerProbe] = useState<ProbeResult | null>(null);
  const [compilerProbeErr, setCompilerProbeErr] = useState('');
  const [upstreamProbe, setUpstreamProbe] = useState<TestUpstreamResponse | null>(null);
  const [upstreamProbeErr, setUpstreamProbeErr] = useState('');
  const [proxyChainTestOpen, setProxyChainTestOpen] = useState(false);

  const [statusBanner, setStatusBanner] = useState<{ tone: 'ok' | 'warn' | 'error'; text: string } | null>(null);
  const [hasAuthToken, setHasAuthToken] = useState(() => Boolean(getBabelAuthToken()));
  const [tokenInput, setTokenInput] = useState('');
  const [theme, setTheme] = useState<ResolvedTheme>(readThemeFromDocumentOrStorage);
  const [pendingConfirm, setPendingConfirm] = useState<PendingSettingsConfirm | null>(null);
  const [advancedOpen, setAdvancedOpen] = useState(false);

  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;
  const selectedProfileRef = useRef(selectedProfile);
  selectedProfileRef.current = selectedProfile;

  const setSettingsDirty = drafts?.setSettingsDirty;
  const setSettingsDraft = drafts?.setSettingsDraft;

  // Sync dirty + in-memory draft to DraftsContext so leaving Settings prompts confirmation
  // and returning preserves unsaved edits!
  useEffect(() => {
    setSettingsDirty?.(dirty);
    setSettingsDraft?.({
      selectedProfile,
      dirty,
      draft: draft as unknown as Record<string, unknown>,
    });
  }, [dirty, draft, selectedProfile, setSettingsDirty, setSettingsDraft]);

  const hydrateFromConfig = useCallback((data: ConfigResponse, preferredProfile?: string, forceHydrate = false) => {
    const profiles = data.profiles || {};
    const names = Object.keys(profiles);
    const targetName =
      (preferredProfile && profiles[preferredProfile] ? preferredProfile : '') ||
      (data.active_profile && profiles[data.active_profile] ? data.active_profile : '') ||
      names[0] ||
      'default';

    if (!dirtyRef.current || forceHydrate) {
      const { draft: hydrated, hadSelfLoop } = profileToDraft(targetName, profiles[targetName]);
      setSelectedProfile(profiles[targetName] ? targetName : '');
      setDraft(hydrated);
      setSelfLoopWarning(hadSelfLoop);
      setDirty(false);
      setCompilerProbe(null);
      setCompilerProbeErr('');
    }
  }, []);

  const configQuery = useServerQuery<ConfigResponse>({
    queryFn: (signal) => apiClient.getConfig(signal),
    deps: [authRevision],
    onSuccess: (data) => {
      hydrateFromConfig(data, selectedProfileRef.current || undefined, false);
    },
  });

  const config = configQuery.data;

  useEffect(() => {
    setHasAuthToken(Boolean(getBabelAuthToken()));
  }, [authRevision]);

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onThemeChange = (event: Event) => {
      const detail = (event as CustomEvent<{ preference?: unknown; resolved?: unknown }>).detail;
      const candidate = detail?.resolved ?? detail?.preference;
      if (candidate === 'night' || candidate === 'dark' || candidate === 'light') {
        setTheme((prev) => (prev === candidate ? prev : candidate));
      }
    };
    const onAuthChange = () => {
      setHasAuthToken(Boolean(getBabelAuthToken()));
    };
    window.addEventListener('babel:theme-change', onThemeChange);
    window.addEventListener('babel:auth-change', onAuthChange);
    return () => {
      window.removeEventListener('babel:theme-change', onThemeChange);
      window.removeEventListener('babel:auth-change', onAuthChange);
    };
  }, []);

  const updateDraft = (patch: Partial<ProfileDraft>) => {
    setDraft((prev) => {
      const next = { ...prev, ...patch };
      if (next.fallbackProfile && next.fallbackProfile.trim() === next.profileName.trim()) {
        next.fallbackProfile = '';
        setSelfLoopWarning(true);
      }
      return next;
    });
    if (
      patch.baseUrl !== undefined ||
      patch.model !== undefined ||
      patch.apiKey !== undefined ||
      patch.disableThinking !== undefined ||
      patch.reasoningEffort !== undefined
    ) {
      setCompilerProbe(null);
      setCompilerProbeErr('');
    }
    setDirty(true);
  };

  const executeSelectProfile = useCallback(
    (name: string) => {
      if (!config) return;
      const prof = config.profiles[name];
      if (!prof) return;
      const { draft: hydrated, hadSelfLoop } = profileToDraft(name, prof);
      setSelectedProfile(name);
      setDraft(hydrated);
      setSelfLoopWarning(hadSelfLoop);
      setDirty(false);
      setCompilerProbe(null);
      setCompilerProbeErr('');
      setStatusBanner(null);
      pushToast({ tone: 'info', title: `已切换到方案 [${name}]` });
    },
    [config, pushToast],
  );

  const handleSelectProfile = (name: string) => {
    if (!config || isSubmitting) return;
    if (dirtyRef.current) {
      setPendingConfirm({ kind: 'switch_profile', targetName: name });
      return;
    }
    executeSelectProfile(name);
  };

  const executeCreateProfile = useCallback(() => {
    const profiles = config?.profiles || {};
    let idx = 1;
    let candidate = 'custom';
    while (profiles[candidate]) {
      candidate = `custom-${idx++}`;
    }
    setSelectedProfile('');
    setDraft(createEmptyDraft(candidate));
    setSelfLoopWarning(false);
    setDirty(true);
    setCompilerProbe(null);
    setCompilerProbeErr('');
    setStatusBanner(null);
    pushToast({ tone: 'info', title: `已创建新方案草稿 [${candidate}]` });
  }, [config, pushToast]);

  const handleCreateProfile = () => {
    if (isSubmitting) return;
    if (dirtyRef.current) {
      setPendingConfirm({ kind: 'create_profile' });
      return;
    }
    executeCreateProfile();
  };

  const handleDuplicateProfile = () => {
    if (isSubmitting) return;
    const profiles = config?.profiles || {};
    const base = draft.profileName.trim() || 'profile';
    let candidate = `${base}-copy`;
    let idx = 2;
    while (profiles[candidate]) {
      candidate = `${base}-copy-${idx++}`;
    }
    setSelectedProfile('');
    setDraft((prev) => ({
      ...prev,
      profileName: candidate,
      apiKey: '',
      hasSavedKey: false,
      apiKeyMasked: '',
      fallbackProfile: prev.fallbackProfile === candidate ? '' : prev.fallbackProfile,
    }));
    setDirty(true);
    setCompilerProbe(null);
    setCompilerProbeErr('');
    const msg = `已复制为新草稿 [${candidate}]，请填好凭据后保存。`;
    setStatusBanner({ tone: 'warn', text: msg });
    pushToast({ tone: 'info', title: `已复制方案 [${candidate}]`, description: '请填写 API Key 后保存。' });
  };

  const executeDeleteProfile = useCallback(
    async (target: string) => {
      setIsSubmitting(true);
      setStatusBanner(null);
      try {
        await apiClient.saveConfig({ action: 'delete', profile_name: target });
        notifyHealthRefresh(onRefreshHealth);
        const refreshed = await apiClient.getConfig();
        configQuery.setData(refreshed);
        hydrateFromConfig(refreshed, refreshed.active_profile, true);
        const msg = `已删除配置方案 [${target}]。`;
        setStatusBanner({ tone: 'ok', text: msg });
        pushToast({ tone: 'ok', title: `已删除方案 [${target}]` });
      } catch (err) {
        const msg = err instanceof Error ? `删除失败：${err.message}` : '删除失败';
        setStatusBanner({ tone: 'error', text: msg });
        pushToast({ tone: 'error', title: '删除方案失败', description: msg });
      } finally {
        setIsSubmitting(false);
      }
    },
    [configQuery, hydrateFromConfig, onRefreshHealth, pushToast],
  );

  const handleDeleteProfile = () => {
    if (!config || isSubmitting || isOffline) return;
    const target = selectedProfile;
    if (!target || !config.profiles[target]) return;
    if (Object.keys(config.profiles).length <= 1) {
      const msg = '至少需要保留一个配置方案。';
      setStatusBanner({ tone: 'error', text: msg });
      pushToast({ tone: 'error', title: '无法删除方案', description: msg });
      return;
    }
    setPendingConfirm({ kind: 'delete_profile', targetName: target });
  };

  const handleApplyProviderPreset = (preset: ProviderPreset) => {
    if (isSubmitting) return;
    setDraft((prev) => ({
      ...prev,
      baseUrl: preset.baseUrl,
      model: preset.model,
      disableThinking: preset.disableThinking,
      apiKey: '',
      hasSavedKey: false,
      apiKeyMasked: '',
      reasoningEffort: '',
      fallbackProfile: '',
      auditProfile: '',
      readerProfile: '',
    }));
    setSelfLoopWarning(false);
    setCompilerProbe(null);
    setCompilerProbeErr('');
    setDirty(true);
    setStatusBanner({
      tone: 'warn',
      text: `已填充 ${preset.label} 编译模型预设，并清空旧密钥占位与关联方案字段。请填写 API Key 后保存。`,
    });
  };

  const handleSelectStrategyPreset = (presetId: StrategyPresetId) => {
    updateDraft({ strategyPreset: presetId });
    if (presetId === 'custom') {
      setAdvancedOpen(true);
    }
  };

  const handleTestCompiler = async () => {
    if (testingCompiler || isSubmitting || isOffline) return;
    setTestingCompiler(true);
    setCompilerProbe(null);
    setCompilerProbeErr('');
    try {
      const res = await apiClient.testCompiler({
        profile_name: draft.profileName.trim() || 'default',
        api_key: draft.apiKey.trim(),
        base_url: draft.baseUrl.trim(),
        model: draft.model.trim(),
        disable_thinking: draft.disableThinking,
        reasoning_effort: draft.reasoningEffort,
      });
      setCompilerProbe(res);
      pushToast({
        tone: res.ok ? 'ok' : 'error',
        title: res.ok ? '编译模型连通性正常' : '编译模型连接失败',
        description: res.ok ? `${res.detail} · ${res.latency_ms} ms` : res.detail || `HTTP ${res.status_code ?? 'error'}`,
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '编译模型探测失败';
      setCompilerProbeErr(msg);
      pushToast({ tone: 'error', title: '编译模型探测失败', description: msg });
    } finally {
      setTestingCompiler(false);
    }
  };

  const handleTestUpstream = async (protocol: ProxyProtocolId) => {
    if (testingUpstreamProto || isSubmitting || isOffline) return;
    const urlMap: Record<ProxyProtocolId, string> = {
      anthropic: draft.upstreamAnthropic.trim(),
      openai: draft.upstreamOpenAI.trim(),
      gemini: draft.upstreamGemini.trim(),
    };
    setTestingUpstreamProto(protocol);
    setUpstreamProbe(null);
    setUpstreamProbeErr('');
    try {
      const res = await apiClient.testUpstream({
        protocol,
        upstream_url: urlMap[protocol] || draft.upstreamUrl.trim() || undefined,
        profile_name: draft.profileName.trim() || 'default',
      });
      setUpstreamProbe(res);
      pushToast({
        tone: res.ok ? 'ok' : 'error',
        title: res.ok ? `${protocol} 上游连通正常` : `${protocol} 上游连接失败`,
        description: res.detail,
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '上游连接测试失败';
      setUpstreamProbeErr(msg);
      pushToast({ tone: 'error', title: '上游连接测试失败', description: msg });
    } finally {
      setTestingUpstreamProto(null);
    }
  };

  const handleSaveConfig = async () => {
    if (isSubmitting || isOffline) return;
    const profileName = draft.profileName.trim() || 'default';

    const parsePrice = (raw: string): number => {
      const trimmed = raw.trim();
      if (!trimmed) return 0;
      const num = Number(trimmed);
      return Number.isFinite(num) && num >= 0 ? num : NaN;
    };

    const compIn = parsePrice(draft.compilerInputPrice);
    const compOut = parsePrice(draft.compilerOutputPrice);
    const consIn = parsePrice(draft.consumerInputPrice);
    const cacheDisc = parsePrice(draft.cacheReadDiscount);

    if ([compIn, compOut, consIn, cacheDisc].some(Number.isNaN) || cacheDisc > 1) {
      const msg = '费率参数必须为非负数字，且缓存读取折扣率须在 0 到 1 之间。';
      setStatusBanner({ tone: 'error', text: msg });
      pushToast({ tone: 'error', title: '配置参数校验失败', description: msg });
      return;
    }

    const safeFallback = draft.fallbackProfile.trim() === profileName ? '' : draft.fallbackProfile.trim();
    if (draft.fallbackProfile.trim() === profileName) {
      setSelfLoopWarning(true);
    }

    setIsSubmitting(true);
    setStatusBanner(null);

    try {
      await apiClient.saveConfig({
        action: 'save',
        profile_name: profileName,
        api_key: draft.apiKey.trim(),
        base_url: draft.baseUrl.trim(),
        model: draft.model.trim(),
        upstream_url: draft.upstreamUrl.trim(),
        upstream_openai: draft.upstreamOpenAI.trim(),
        upstream_anthropic: draft.upstreamAnthropic.trim(),
        upstream_gemini: draft.upstreamGemini.trim(),
        token_encoding: draft.tokenEncoding || 'estimate',
        validation_mode: draft.validationMode || 'compare',
        reader_profile: draft.readerProfile.trim(),
        audit_profile: draft.auditProfile.trim(),
        fallback_profile: safeFallback,
        disable_thinking: draft.disableThinking,
        reasoning_effort: draft.reasoningEffort,
        compiler_input_usd_per_1m: compIn,
        compiler_output_usd_per_1m: compOut,
        consumer_input_usd_per_1m: consIn,
        cache_read_discount: cacheDisc,
        strategy_preset: draft.strategyPreset,
      });

      notifyHealthRefresh(onRefreshHealth);

      try {
        const refreshed = await apiClient.getConfig();
        configQuery.setData(refreshed);
        hydrateFromConfig(refreshed, profileName, true);
        const okMsg = `方案 [${profileName}] 已保存并激活，回读校验一致。`;
        setStatusBanner({ tone: 'ok', text: okMsg });
        pushToast({ tone: 'ok', title: `方案 [${profileName}] 已保存并激活`, description: '配置回读校验一致。' });
      } catch (verifyErr) {
        setDirty(true);
        const verifyMsg = verifyErr instanceof Error ? verifyErr.message : '未知错误';
        setStatusBanner({
          tone: 'warn',
          text: `配置已提交保存，但回读验证失败：${verifyMsg}。已保留未保存标记，请刷新确认。`,
        });
        pushToast({ tone: 'warn', title: '保存后回读验证失败', description: verifyMsg });
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : '未知错误';
      setStatusBanner({ tone: 'error', text: `保存失败：${msg}` });
      pushToast({ tone: 'error', title: '保存配置失败', description: msg });
    } finally {
      setIsSubmitting(false);
    }
  };

  const executeClearCache = useCallback(async () => {
    setClearingCache(true);
    try {
      const res = await apiClient.saveConfig({ action: 'clear_cache' });
      notifyHealthRefresh(onRefreshHealth);
      configQuery.setData((prev) =>
        prev
          ? {
              ...prev,
              cache_count: res.cache_count ?? 0,
              cache_bytes: res.cache_bytes ?? 0,
              cache_path: res.cache_path ?? prev.cache_path,
            }
          : prev,
      );
      const cleared = res.cleared_entries ?? 0;
      const msg = `已清空 ${cleared} 条磁盘编译缓存及内存校验缓存。`;
      setStatusBanner({ tone: 'ok', text: msg });
      pushToast({ tone: 'ok', title: '已清空本地缓存', description: msg });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '未知错误';
      setStatusBanner({ tone: 'error', text: `清空缓存失败：${msg}` });
      pushToast({ tone: 'error', title: '清空缓存失败', description: msg });
    } finally {
      setClearingCache(false);
    }
  }, [configQuery, onRefreshHealth, pushToast]);

  const handleApplyAuthToken = (token: string) => {
    const cleaned = setBabelAuthToken(token);
    setHasAuthToken(Boolean(cleaned));
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('babel:auth-change', { detail: { hasToken: Boolean(cleaned) } }));
    }
    setStatusBanner({ tone: 'ok', text: '已将 BABEL_AUTH_TOKEN 写入当前会话并刷新配置。' });
    pushToast({ tone: 'ok', title: '已应用会话管理令牌' });
    void configQuery.refetch({ silent: false });
  };

  const handleClearAuthToken = () => {
    clearBabelAuthToken();
    setHasAuthToken(false);
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('babel:auth-change', { detail: { hasToken: false } }));
    }
    setStatusBanner({ tone: 'warn', text: '已清除当前会话 BABEL_AUTH_TOKEN。' });
    pushToast({ tone: 'warn', title: '已清除会话管理令牌' });
    void configQuery.refetch({ silent: false });
  };

  const handleThemeChange = (nextTheme: ResolvedTheme) => {
    setTheme(nextTheme);
    try {
      localStorage.setItem(THEME_STORAGE_KEY, nextTheme);
    } catch {
      // Ignore storage errors.
    }
    if (typeof document !== 'undefined') {
      document.documentElement.setAttribute('data-theme', nextTheme);
    }
    if (typeof window !== 'undefined') {
      window.dispatchEvent(
        new CustomEvent('babel:theme-change', {
          detail: { preference: nextTheme, resolved: nextTheme },
        }),
      );
    }
  };

  const executeShutdown = useCallback(async () => {
    setShuttingDown(true);
    try {
      await apiClient.shutdown();
      const msg = '已向本地服务发送停止指令，连接即将断开。';
      setStatusBanner({ tone: 'warn', text: msg });
      pushToast({ tone: 'warn', title: '已发送停止服务指令', description: '本地代理与 Web 控制台即将退出。' });
    } catch (err) {
      setShuttingDown(false);
      const msg = err instanceof Error ? err.message : '未知错误';
      setStatusBanner({ tone: 'error', text: `关闭服务失败：${msg}` });
      pushToast({ tone: 'error', title: '停止服务失败', description: msg });
    }
  }, [pushToast]);

  const handleConfirmDialog = async () => {
    const current = pendingConfirm;
    if (!current) return;
    if (current.kind === 'switch_profile') {
      setPendingConfirm(null);
      executeSelectProfile(current.targetName);
      return;
    }
    if (current.kind === 'create_profile') {
      setPendingConfirm(null);
      executeCreateProfile();
      return;
    }
    if (current.kind === 'delete_profile') {
      try {
        await executeDeleteProfile(current.targetName);
      } finally {
        setPendingConfirm(null);
      }
      return;
    }
    if (current.kind === 'clear_cache') {
      try {
        await executeClearCache();
      } finally {
        setPendingConfirm(null);
      }
      return;
    }
    if (current.kind === 'shutdown') {
      try {
        await executeShutdown();
      } finally {
        setPendingConfirm(null);
      }
    }
  };

  const profiles = config?.profiles ?? {};
  const profileNames = Object.keys(profiles);
  const canDeleteProfile = profileNames.length > 1 && Boolean(profiles[selectedProfile]);
  const encodingOptions =
    config?.token_encodings && config.token_encodings.length > 0
      ? config.token_encodings
      : ['estimate', 'cl100k_base', 'o200k_base'];
  const validationOptions =
    config?.validation_modes && config.validation_modes.length > 0
      ? config.validation_modes
      : ['compare', 'blind'];

  const configuredUpstreams = [
    draft.upstreamAnthropic.trim(),
    draft.upstreamOpenAI.trim(),
    draft.upstreamGemini.trim(),
  ].filter(Boolean).length;

  const hasCompilerCreds = Boolean(draft.baseUrl.trim() && draft.model.trim() && (draft.apiKey.trim() || draft.hasSavedKey));
  const compilerStatus = !hasCompilerCreds
    ? { label: '未配置（仅本地压缩）', tone: 'neutral' as const }
    : compilerProbe?.ok
      ? { label: '已验证可用', tone: 'ok' as const }
      : { label: '待测试', tone: 'info' as const };

  return (
    <section className="space-y-4">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">方案与上游设置</h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            按 7 个清晰模块管理上游接入、编译模型、压缩策略预设、校验回退与成本计量
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <StatusTag
            tone="info"
            label={`当前方案 ${config?.active_profile || health?.profile?.name || 'default'}`}
          />
          {dirty && <StatusTag tone="warn" label="有未保存更改" />}
          <Button
            size="sm"
            variant="primary"
            loading={isSubmitting}
            disabled={isOffline || isSubmitting || configQuery.loading}
            onClick={() => void handleSaveConfig()}
          >
            <Save className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{isSubmitting ? '保存中…' : '保存并激活方案'}</span>
          </Button>
        </div>
      </div>

      {statusBanner && (
        <div
          role={statusBanner.tone === 'error' ? 'alert' : 'status'}
          aria-live="polite"
          className={[
            'flex items-start gap-2 rounded-[4px] border px-3 py-2 text-xs',
            statusBanner.tone === 'error'
              ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : statusBanner.tone === 'warn'
                ? 'border-[var(--status-warn)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]'
                : 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
          ].join(' ')}
        >
          {statusBanner.tone === 'ok' ? (
            <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
          ) : (
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
          )}
          <span>{statusBanner.text}</span>
        </div>
      )}

      {configQuery.error && !isOffline && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2 text-xs text-[var(--status-error)]"
        >
          <span>加载配置失败：{configQuery.error}</span>
          <Button size="sm" variant="secondary" onClick={() => void configQuery.refetch({ silent: false })}>
            重试
          </Button>
        </div>
      )}

      {configQuery.loading && !config ? (
        <div className="babel-hairline-panel p-4">
          <Skeleton lines={6} />
        </div>
      ) : (
        <div className="space-y-4">
          {/* Section 1: 接入与上游 (Role 1) */}
          <section className="babel-hairline-panel space-y-4 p-4" aria-label="接入与上游">
            <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
              <div>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono text-xs font-medium text-[var(--accent-cyan)]">
                    01 · UPSTREAM PROFILE
                  </span>
                  <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">接入与上游</h2>
                </div>
                <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                  客户端原本访问的官方或中转站地址（客户端 API Key 原样透传）；未配置 OpenAI 上游时不会静默回退到编译器地址。
                </p>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <StatusTag
                  tone={configuredUpstreams > 0 ? 'ok' : 'warn'}
                  label={configuredUpstreams > 0 ? `已配置 ${configuredUpstreams}/3 协议` : '尚未配置上游'}
                />
                <Button
                  size="sm"
                  variant={proxyChainTestOpen ? 'primary' : 'secondary'}
                  disabled={isOffline}
                  aria-expanded={proxyChainTestOpen}
                  onClick={() => setProxyChainTestOpen((v) => !v)}
                >
                  <Stethoscope className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>{proxyChainTestOpen ? '收起完整代理链路测试' : '完整代理链路测试'}</span>
                </Button>
              </div>
            </div>

            <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
              {(
                [
                  {
                    proto: 'anthropic' as const,
                    label: 'Anthropic 上游地址',
                    title: 'Anthropic (/v1/messages)',
                    value: draft.upstreamAnthropic,
                    placeholder: 'https://api.anthropic.com',
                    patchKey: 'upstreamAnthropic' as const,
                  },
                  {
                    proto: 'openai' as const,
                    label: 'OpenAI 上游地址',
                    title: 'OpenAI (/v1/*)',
                    value: draft.upstreamOpenAI,
                    placeholder: 'https://api.openai.com/v1',
                    patchKey: 'upstreamOpenAI' as const,
                  },
                  {
                    proto: 'gemini' as const,
                    label: 'Gemini 上游地址',
                    title: 'Gemini (/v1beta/*)',
                    value: draft.upstreamGemini,
                    placeholder: 'https://generativelanguage.googleapis.com',
                    patchKey: 'upstreamGemini' as const,
                  },
                ]
              ).map((item) => {
                const configured = Boolean(item.value.trim() || draft.upstreamUrl.trim());
                return (
                  <div key={item.proto} className="space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs font-medium text-[var(--text-muted)]">{item.title}</span>
                      <StatusTag
                        tone={item.value.trim() ? 'ok' : draft.upstreamUrl.trim() ? 'info' : 'neutral'}
                        label={item.value.trim() ? '已配置' : draft.upstreamUrl.trim() ? '通用回退' : '未配置'}
                      />
                    </div>
                    <div className="flex items-center gap-1.5">
                      <input
                        type="text"
                        aria-label={item.label}
                        disabled={isSubmitting}
                        value={item.value}
                        onChange={(e) => updateDraft({ [item.patchKey]: e.target.value })}
                        placeholder={item.placeholder}
                        className="h-8 min-w-0 flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                      />
                      <Button
                        size="sm"
                        variant="secondary"
                        disabled={isOffline || isSubmitting || testingUpstreamProto !== null || !configured}
                        loading={testingUpstreamProto === item.proto}
                        onClick={() => void handleTestUpstream(item.proto)}
                        aria-label={`测试 ${item.proto} 上游连接`}
                      >
                        <Globe className="h-3 w-3" aria-hidden="true" />
                        <span>测上游</span>
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>

            {(upstreamProbe || upstreamProbeErr) && (
              <div
                role="status"
                aria-live="polite"
                className={[
                  'rounded-[4px] border px-3 py-2 text-xs',
                  upstreamProbeErr || !upstreamProbe?.ok
                    ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
                    : 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
                ].join(' ')}
              >
                {upstreamProbeErr
                  ? `上游连接测试失败：${upstreamProbeErr}`
                  : upstreamProbe
                    ? `${upstreamProbe.protocol} 上游${upstreamProbe.ok ? '连通正常' : '连接异常'}：${upstreamProbe.detail} (${upstreamProbe.latency_ms} ms)`
                    : null}
              </div>
            )}

            {proxyChainTestOpen && (
              <ProxyDiagnosticsPanel
                defaultProtocol={
                  draft.upstreamAnthropic.trim()
                    ? 'anthropic'
                    : draft.upstreamOpenAI.trim()
                      ? 'openai'
                      : 'gemini'
                }
                onCompleted={() => {
                  if (onRefreshHealth) void onRefreshHealth();
                }}
              />
            )}
          </section>

          {/* Section 2: 编译模型 (Role 2) */}
          <section className="babel-hairline-panel space-y-4 p-4" aria-label="编译模型">
            <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
              <div>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono text-xs font-medium text-[var(--accent-primary)]">
                    02 · COMPILER PROFILE
                  </span>
                  <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">编译模型</h2>
                </div>
                <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                  可选的廉价 OpenAI 兼容模型（如 DeepSeek、gpt-4o-mini、Ollama），仅用于后台语义编译与校验；留空仍支持本地无损压缩。
                </p>
              </div>
              <StatusTag tone={compilerStatus.tone} label={compilerStatus.label} />
            </div>

            {/* Provider quick presets */}
            <div className="flex flex-wrap items-center gap-2">
              <span className="inline-flex items-center gap-1 text-xs text-[var(--text-muted)]">
                <Sparkles className="h-3 w-3 text-[var(--accent-cyan)]" aria-hidden="true" />
                <span>常用服务商快速填充：</span>
              </span>
              {PROVIDER_PRESETS.map((preset) => (
                <Button
                  key={preset.id}
                  size="sm"
                  variant="secondary"
                  disabled={isSubmitting}
                  onClick={() => handleApplyProviderPreset(preset)}
                >
                  {preset.label}
                </Button>
              ))}
            </div>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
              <label className="block space-y-1 sm:col-span-3">
                <span className="text-xs font-medium text-[var(--text-muted)]">编译接口 URL (base_url)</span>
                <input
                  type="text"
                  aria-label="编译接口 URL"
                  disabled={isSubmitting}
                  value={draft.baseUrl}
                  onChange={(e) => updateDraft({ baseUrl: e.target.value })}
                  placeholder="https://api.deepseek.com/chat/completions"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">编译模型名称 (model)</span>
                <input
                  type="text"
                  aria-label="编译模型名称"
                  disabled={isSubmitting}
                  value={draft.model}
                  onChange={(e) => updateDraft({ model: e.target.value })}
                  placeholder="deepseek-chat / gpt-4o-mini"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </label>

              <label className="block space-y-1 sm:col-span-2">
                <span className="text-xs font-medium text-[var(--text-muted)]">编译器 API Key（仅写入，不回显明文）</span>
                <input
                  type="password"
                  aria-label="API Key"
                  autoComplete="off"
                  disabled={isSubmitting}
                  value={draft.apiKey}
                  onChange={(e) => updateDraft({ apiKey: e.target.value })}
                  placeholder={
                    draft.hasSavedKey
                      ? `已保存 (${draft.apiKeyMasked || '***'})，留空保持不变`
                      : '请输入 API Key（sk-... 或 env:VAR_NAME）'
                  }
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                />
              </label>
            </div>

            <div className="space-y-2 border-t border-[var(--border-subtle)] pt-3">
              <div className="flex flex-wrap items-center gap-3">
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={isOffline || isSubmitting || testingCompiler}
                  onClick={() => void handleTestCompiler()}
                >
                  {testingCompiler ? (
                    <Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
                  ) : (
                    <PlugZap className="h-3.5 w-3.5" aria-hidden="true" />
                  )}
                  <span>{testingCompiler ? '测试中…' : '测试编译器'}</span>
                </Button>
                <span className="text-xs text-[var(--text-muted)]">
                  独立探测当前编译模型接口（不涉及上游通道，无需先保存）。
                </span>
              </div>

              {(compilerProbe || compilerProbeErr || testingCompiler) && (
                <div
                  role="status"
                  aria-live="polite"
                  className={[
                    'rounded-[4px] border px-3 py-2 text-xs',
                    compilerProbeErr || (compilerProbe && !compilerProbe.ok)
                      ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
                      : compilerProbe?.ok
                        ? 'border-[var(--status-ok)] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                        : 'border-[var(--border-strong)] bg-[var(--bg-inset)] text-[var(--text-secondary)]',
                  ].join(' ')}
                >
                  {testingCompiler ? (
                    <span>正在探测编译模型连通性…</span>
                  ) : compilerProbeErr ? (
                    <div className="flex items-start gap-2">
                      <XCircle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                      <span>连接失败：{compilerProbeErr}</span>
                    </div>
                  ) : compilerProbe ? (
                    <div className="space-y-1">
                      <div className="flex flex-wrap items-center gap-2 font-medium">
                        {compilerProbe.ok ? (
                          <CheckCircle2 className="h-4 w-4 shrink-0" aria-hidden="true" />
                        ) : (
                          <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
                        )}
                        <span>
                          {compilerProbe.ok ? '连接正常' : '连接失败'}：{compilerProbe.detail}
                        </span>
                      </div>
                      <div className="flex flex-wrap gap-3 font-mono text-xs opacity-90 tabular-nums">
                        {compilerProbe.status_code !== undefined && <span>HTTP {compilerProbe.status_code}</span>}
                        <span>{compilerProbe.latency_ms} ms</span>
                        {compilerProbe.model && <span>model={compilerProbe.model}</span>}
                        {compilerProbe.target_url && <span>{compilerProbe.target_url}</span>}
                      </div>
                      {compilerProbe.hint && <div>建议：{compilerProbe.hint}</div>}
                    </div>
                  ) : null}
                </div>
              )}
            </div>
          </section>

          {/* Section 3: 压缩策略 (3 Out-of-the-Box Strategy Presets) */}
          <section className="babel-hairline-panel space-y-3 p-4" aria-label="压缩策略">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
              <div>
                <div className="flex items-center gap-2">
                  <span className="font-mono text-xs font-medium text-[var(--accent-cyan)]">03 · STRATEGY</span>
                  <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">压缩策略</h2>
                </div>
                <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                  选择开箱即用的运行策略预设，免去手动组合十余项底层开关。
                </p>
              </div>
              <StatusTag
                tone={draft.strategyPreset === 'local_only' ? 'local' : 'ok'}
                label={STRATEGY_PRESET_CARDS.find((c) => c.id === draft.strategyPreset)?.label || draft.strategyPreset}
              />
            </div>

            <div className="grid grid-cols-1 gap-3 md:grid-cols-3" role="radiogroup" aria-label="压缩策略预设">
              {STRATEGY_PRESET_CARDS.map((card) => {
                const selected = draft.strategyPreset === card.id;
                return (
                  <button
                    key={card.id}
                    type="button"
                    role="radio"
                    aria-checked={selected}
                    disabled={isSubmitting}
                    onClick={() => handleSelectStrategyPreset(card.id)}
                    className={[
                      'flex flex-col items-start justify-between gap-2 rounded-[6px] border p-3.5 text-left transition-colors',
                      selected
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)]'
                        : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] hover:border-[var(--border-strong)]',
                    ].join(' ')}
                  >
                    <div className="w-full space-y-1.5">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-sm font-semibold text-[var(--text-primary)]">{card.label}</span>
                        {card.badge && <StatusTag tone="ok" label={card.badge} />}
                      </div>
                      <p className="m-0 text-xs leading-relaxed text-[var(--text-secondary)]">{card.summary}</p>
                    </div>
                    <ul className="m-0 list-disc space-y-0.5 pl-4 text-xs text-[var(--text-muted)]">
                      {card.bullets.map((b) => (
                        <li key={b}>{b}</li>
                      ))}
                    </ul>
                  </button>
                );
              })}
            </div>
          </section>

          {/* Section 4: 校验与回退 */}
          <section className="babel-hairline-panel space-y-4 p-4" aria-label="校验与回退">
            <div className="border-b border-[var(--border-hairline)] pb-2.5">
              <div className="flex items-center gap-2">
                <span className="font-mono text-xs font-medium text-[var(--accent-primary)]">04 · VERIFICATION</span>
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">校验与回退</h2>
              </div>
              <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                配置语义等价门禁与溢出故障转移方案；任何校验不通过均安全回退为原文发送。
              </p>
            </div>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">严格校验模式 (validation_mode)</span>
                <select
                  aria-label="严格校验模式"
                  disabled={isSubmitting}
                  value={draft.validationMode}
                  onChange={(e) => updateDraft({ validationMode: e.target.value })}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                >
                  {validationOptions.map((mode) => (
                    <option key={mode} value={mode}>
                      {mode === 'blind' ? 'blind · 独立盲读后对照' : mode === 'compare' ? 'compare · 原文对照' : mode}
                    </option>
                  ))}
                </select>
              </label>
            </div>

            <LinkedProfilesSection
              currentProfileName={draft.profileName}
              profiles={profiles}
              fallbackProfile={draft.fallbackProfile}
              auditProfile={draft.auditProfile}
              readerProfile={draft.readerProfile}
              validationMode={draft.validationMode}
              selfLoopWarning={selfLoopWarning}
              busy={isSubmitting}
              embedded
              onChange={(patch) => updateDraft(patch)}
            />
          </section>

          {/* Section 5: 成本与计量 */}
          <section className="babel-hairline-panel space-y-4 p-4" aria-label="成本与计量">
            <div className="border-b border-[var(--border-hairline)] pb-2.5">
              <div className="flex items-center gap-2">
                <span className="font-mono text-xs font-medium text-[var(--status-ok)]">05 · COST LEDGER</span>
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">成本与计量</h2>
              </div>
              <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                单价将在请求发生时刻写入成本账本价格快照，后续修改不会篡改历史净节省记录。
              </p>
            </div>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-5">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">Token 编码</span>
                <select
                  aria-label="目标 Token 编码"
                  disabled={isSubmitting}
                  value={draft.tokenEncoding}
                  onChange={(e) => updateDraft({ tokenEncoding: e.target.value })}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                >
                  {encodingOptions.map((enc) => (
                    <option key={enc} value={enc}>
                      {enc}
                    </option>
                  ))}
                </select>
              </label>

              <label className="block space-y-1">
                <span className="text-xs text-[var(--text-muted)]">消费输入 USD/1M</span>
                <input
                  type="number"
                  min={0}
                  step="0.001"
                  aria-label="消费输入单价"
                  disabled={isSubmitting}
                  value={draft.consumerInputPrice}
                  onChange={(e) => updateDraft({ consumerInputPrice: e.target.value })}
                  placeholder="3.00"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs text-[var(--text-muted)]">编译输入 USD/1M</span>
                <input
                  type="number"
                  min={0}
                  step="0.001"
                  aria-label="编译输入单价"
                  disabled={isSubmitting}
                  value={draft.compilerInputPrice}
                  onChange={(e) => updateDraft({ compilerInputPrice: e.target.value })}
                  placeholder="0.14"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs text-[var(--text-muted)]">编译输出 USD/1M</span>
                <input
                  type="number"
                  min={0}
                  step="0.001"
                  aria-label="编译输出单价"
                  disabled={isSubmitting}
                  value={draft.compilerOutputPrice}
                  onChange={(e) => updateDraft({ compilerOutputPrice: e.target.value })}
                  placeholder="0.28"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
                />
              </label>

              <label className="block space-y-1">
                <span className="text-xs text-[var(--text-muted)]">缓存读取折扣 [0..1]</span>
                <input
                  type="number"
                  min={0}
                  max={1}
                  step="0.05"
                  aria-label="缓存读取折扣率"
                  disabled={isSubmitting}
                  value={draft.cacheReadDiscount}
                  onChange={(e) => updateDraft({ cacheReadDiscount: e.target.value })}
                  placeholder="0.9"
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
                />
              </label>
            </div>
          </section>

          {/* Section 6: 数据与缓存 (Cache + Theme + Low-Power Mode + Session Auth Token) */}
          <section className="babel-hairline-panel space-y-4 p-4" aria-label="数据与缓存">
            <div className="border-b border-[var(--border-hairline)] pb-2.5">
              <div className="flex items-center gap-2">
                <span className="font-mono text-xs font-medium text-[var(--text-muted)]">06 · DATA & RUNTIME</span>
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">数据与缓存</h2>
              </div>
            </div>

            <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
              {/* Disk Cache + Low-Power Mode + Theme */}
              <div className="space-y-3">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <HardDrive className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
                    <span className="text-sm font-semibold text-[var(--text-primary)]">磁盘与校验缓存</span>
                  </div>
                  <Button
                    size="sm"
                    variant="danger"
                    loading={clearingCache}
                    disabled={isOffline || isSubmitting || clearingCache}
                    onClick={() =>
                      setPendingConfirm({
                        kind: 'clear_cache',
                        cacheCount: config?.cache_count ?? health?.cache?.entries ?? 0,
                      })
                    }
                  >
                    <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>清空缓存</span>
                  </Button>
                </div>
                <div className="rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 font-mono text-xs text-[var(--text-secondary)] tabular-nums">
                  <div>
                    编译缓存条目：{(config?.cache_count ?? health?.cache?.entries ?? 0).toLocaleString()} 条 · 体积{' '}
                    {formatBytes(config?.cache_bytes ?? health?.cache?.bytes ?? 0)}
                  </div>
                  {config?.cache_path && (
                    <div className="mt-1 truncate text-[var(--text-muted)]">{config.cache_path}</div>
                  )}
                </div>

                {/* Low-Power Mode Toggle */}
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
                  <div>
                    <div className="flex items-center gap-1.5 text-sm font-semibold text-[var(--text-primary)]">
                      <BatteryCharging className="h-4 w-4 text-[var(--status-ok)]" aria-hidden="true" />
                      <span>低功耗模式 (Low-Power Mode)</span>
                    </div>
                    <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                      停用 3D WebGL 与过渡动画、降低后台轮询频率，适合全天常驻后台。
                    </p>
                  </div>
                  <Button
                    size="sm"
                    variant={lowPower ? 'primary' : 'secondary'}
                    aria-pressed={lowPower}
                    onClick={() => setLowPower(!lowPower)}
                  >
                    <span>{lowPower ? '已开启低功耗' : '开启低功耗'}</span>
                  </Button>
                </div>

                {/* Theme Switcher */}
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
                  <div>
                    <span className="text-sm font-semibold text-[var(--text-primary)]">外观主题</span>
                    <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">仅保存在当前浏览器 localStorage</p>
                  </div>
                  <div
                    role="group"
                    aria-label="外观主题选择"
                    className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
                  >
                    {(
                      [
                        { id: 'night', label: '星夜 night', icon: <Sparkles className="h-3 w-3" aria-hidden="true" /> },
                        { id: 'dark', label: '暗黑 dark', icon: <Moon className="h-3 w-3" aria-hidden="true" /> },
                        { id: 'light', label: '浅色 light', icon: <Sun className="h-3 w-3" aria-hidden="true" /> },
                      ] as const
                    ).map((opt) => {
                      const active = theme === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          aria-pressed={active}
                          onClick={() => handleThemeChange(opt.id)}
                          className={[
                            'inline-flex items-center gap-1 rounded-[3px] px-2.5 py-1 text-xs font-medium transition-colors',
                            active
                              ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                              : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                          ].join(' ')}
                        >
                          {opt.icon}
                          <span>{opt.label}</span>
                        </button>
                      );
                    })}
                  </div>
                </div>
              </div>

              {/* Session Auth Token */}
              <div className="space-y-3 border-t border-[var(--border-subtle)] pt-3 lg:border-t-0 lg:border-l lg:pt-0 lg:pl-4">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <KeyRound className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
                    <span className="text-sm font-semibold text-[var(--text-primary)]">管理接口鉴权 (BABEL_AUTH_TOKEN)</span>
                  </div>
                  <StatusTag
                    tone={hasAuthToken ? 'ok' : 'neutral'}
                    label={hasAuthToken ? '当前会话已设置' : '当前会话未设置'}
                  />
                </div>
                <p className="m-0 text-xs text-[var(--text-muted)]">
                  凭据仅保存在当前标签页 sessionStorage，随 /api/* 请求自动附带 X-Babel-Auth-Token；不影响 /v1/* 代理转发流量。
                </p>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    type="password"
                    aria-label="会话 BABEL_AUTH_TOKEN"
                    autoComplete="off"
                    value={tokenInput}
                    onChange={(e) => setTokenInput(e.target.value)}
                    placeholder="输入管理令牌"
                    className="h-8 min-w-[180px] flex-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                  />
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={!tokenInput.trim()}
                    onClick={() => {
                      handleApplyAuthToken(tokenInput);
                      setTokenInput('');
                    }}
                  >
                    应用凭据
                  </Button>
                  <Button size="sm" variant="ghost" disabled={!hasAuthToken} onClick={handleClearAuthToken}>
                    清除凭据
                  </Button>
                </div>
              </div>
            </div>
          </section>

          {/* Section 7: 高级设置 (Collapsed by default for progressive disclosure!) */}
          <section className="babel-hairline-panel overflow-hidden" aria-label="高级设置">
            <button
              type="button"
              aria-expanded={advancedOpen}
              onClick={() => setAdvancedOpen((v) => !v)}
              className="flex w-full items-center justify-between gap-2 bg-[var(--bg-surface-2)] px-4 py-3 text-left hover:bg-[var(--bg-surface-3)]"
            >
              <div className="flex items-center gap-2">
                <SlidersHorizontal className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
                <span className="font-mono text-xs font-medium text-[var(--text-muted)]">07 · ADVANCED</span>
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">高级设置</h2>
                <span className="hidden text-xs text-[var(--text-muted)] sm:inline">
                  多方案管理、推理深度、通用回退基址与服务关闭
                </span>
              </div>
              {advancedOpen ? (
                <ChevronUp className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
              ) : (
                <ChevronDown className="h-4 w-4 text-[var(--text-muted)]" aria-hidden="true" />
              )}
            </button>

            {advancedOpen && (
              <div className="space-y-4 border-t border-[var(--border-hairline)] p-4">
                {/* Multi-Profile Management */}
                <div className="space-y-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-xs font-semibold text-[var(--text-primary)]">多配置方案管理</span>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Button size="sm" variant="secondary" disabled={isSubmitting} onClick={handleCreateProfile}>
                        <Plus className="h-3.5 w-3.5" aria-hidden="true" />
                        <span>新建方案</span>
                      </Button>
                      <Button size="sm" variant="secondary" disabled={isSubmitting} onClick={handleDuplicateProfile}>
                        <Copy className="h-3.5 w-3.5" aria-hidden="true" />
                        <span>复制方案</span>
                      </Button>
                      <Button
                        size="sm"
                        variant="danger"
                        disabled={isOffline || isSubmitting || !canDeleteProfile}
                        onClick={handleDeleteProfile}
                      >
                        <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                        <span>删除方案</span>
                      </Button>
                    </div>
                  </div>

                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <label className="block space-y-1">
                      <span className="text-xs font-medium text-[var(--text-muted)]">选择并切换已有方案</span>
                      <select
                        aria-label="选择已有方案"
                        disabled={isSubmitting}
                        value={profiles[selectedProfile] ? selectedProfile : ''}
                        onChange={(e) => handleSelectProfile(e.target.value)}
                        className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                      >
                        {!profiles[selectedProfile] && <option value="">（新建未保存草稿）</option>}
                        {profileNames.map((name) => {
                          const prof = profiles[name];
                          return (
                            <option key={name} value={name}>
                              {name} · {prof.model || '未设模型'}
                              {prof.has_api_key ? '' : '（缺 Key）'}
                            </option>
                          );
                        })}
                      </select>
                    </label>

                    <label className="block space-y-1">
                      <span className="text-xs font-medium text-[var(--text-muted)]">方案名称（保存或新建）</span>
                      <input
                        type="text"
                        aria-label="方案名称"
                        disabled={isSubmitting}
                        value={draft.profileName}
                        onChange={(e) => updateDraft({ profileName: e.target.value })}
                        placeholder="例如 main / deepseek"
                        className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                      />
                    </label>
                  </div>
                </div>

                {/* Advanced Compiler & Fallback Parameters */}
                <div className="grid grid-cols-1 gap-3 border-t border-[var(--border-subtle)] pt-3 sm:grid-cols-3">
                  <label className="block space-y-1">
                    <span className="text-xs font-medium text-[var(--text-muted)]">推理深度上限 (reasoning_effort)</span>
                    <select
                      aria-label="推理深度上限"
                      disabled={isSubmitting}
                      value={draft.reasoningEffort}
                      onChange={(e) => updateDraft({ reasoningEffort: e.target.value })}
                      className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                    >
                      <option value="">默认不注入（保持上游默认）</option>
                      <option value="none">none · 关闭推理</option>
                      <option value="minimal">minimal · 极低</option>
                      <option value="low">low · 低耗时</option>
                    </select>
                  </label>

                  <label className="block space-y-1">
                    <span className="text-xs font-medium text-[var(--text-muted)]">通用回退上游基址 (upstream_url)</span>
                    <input
                      type="text"
                      aria-label="通用回退上游基址"
                      disabled={isSubmitting}
                      value={draft.upstreamUrl}
                      onChange={(e) => updateDraft({ upstreamUrl: e.target.value })}
                      placeholder="可选；协议专属上游留空时回退"
                      className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
                    />
                  </label>

                  <div className="flex items-end pb-1">
                    <label className="inline-flex items-center gap-2 text-xs text-[var(--text-secondary)]">
                      <input
                        type="checkbox"
                        disabled={isSubmitting}
                        checked={draft.disableThinking}
                        onChange={(e) => updateDraft({ disableThinking: e.target.checked })}
                        className="h-3.5 w-3.5 accent-[var(--accent-primary)]"
                      />
                      <span>关闭思考模式 (disable_thinking)</span>
                    </label>
                  </div>
                </div>

                {/* Service Lifecycle Shutdown */}
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3">
                  <div>
                    <h3 className="m-0 text-sm font-semibold text-[var(--text-primary)]">本地服务生命周期</h3>
                    <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
                      安全停止本机 Babel 代理与 Web 控制台进程
                    </p>
                  </div>
                  <Button
                    size="sm"
                    variant="danger"
                    loading={shuttingDown}
                    disabled={isOffline || shuttingDown}
                    onClick={() => setPendingConfirm({ kind: 'shutdown' })}
                  >
                    <Power className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>{shuttingDown ? '正在关闭…' : '关闭服务'}</span>
                  </Button>
                </div>
              </div>
            )}
          </section>

          {/* Footer Save Bar */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] pt-3">
            <span className="font-mono text-xs text-[var(--text-muted)]">
              配置文件：{config?.config_path || '~/.babel_config.json'}
            </span>
            <Button
              size="md"
              variant="primary"
              loading={isSubmitting}
              disabled={isOffline || isSubmitting}
              onClick={() => void handleSaveConfig()}
            >
              <Save className="h-4 w-4" aria-hidden="true" />
              <span>{isSubmitting ? '正在保存并校验…' : '保存配置'}</span>
            </Button>
          </div>
        </div>
      )}

      <ConfirmDialog
        open={pendingConfirm !== null}
        title={
          pendingConfirm?.kind === 'switch_profile'
            ? `放弃修改并切换到方案 [${pendingConfirm.targetName}]？`
            : pendingConfirm?.kind === 'create_profile'
              ? '放弃修改并新建方案？'
              : pendingConfirm?.kind === 'delete_profile'
                ? `删除配置方案 [${pendingConfirm.targetName}]？`
                : pendingConfirm?.kind === 'clear_cache'
                  ? '清空本地编译与校验缓存？'
                  : '停止本机 Babel 服务与透明代理？'
        }
        description={
          pendingConfirm?.kind === 'switch_profile' || pendingConfirm?.kind === 'create_profile'
            ? '当前方案存在未保存的更改。继续操作将丢失这些未保存编辑。'
            : pendingConfirm?.kind === 'delete_profile'
              ? '删除后将从配置文件中移除该方案，操作不可撤销。'
              : pendingConfirm?.kind === 'clear_cache'
                ? `将清空当前 ${pendingConfirm.cacheCount.toLocaleString()} 条磁盘编译缓存、内存校验缓存与负缓存。已保存的密钥与方案不受影响。`
                : '将向本地 Babel 进程发送安全停止指令，代理端口与 Web 控制台连接将立即断开。'
        }
        confirmLabel={
          pendingConfirm?.kind === 'delete_profile'
            ? '确认删除'
            : pendingConfirm?.kind === 'clear_cache'
              ? '确认清空'
              : pendingConfirm?.kind === 'shutdown'
                ? '确认停止服务'
                : '放弃并继续'
        }
        cancelLabel={
          pendingConfirm?.kind === 'switch_profile' || pendingConfirm?.kind === 'create_profile'
            ? '保留编辑'
            : '取消'
        }
        variant="danger"
        loading={
          pendingConfirm?.kind === 'delete_profile'
            ? isSubmitting
            : pendingConfirm?.kind === 'clear_cache'
              ? clearingCache
              : pendingConfirm?.kind === 'shutdown'
                ? shuttingDown
                : false
        }
        onConfirm={() => void handleConfirmDialog()}
        onCancel={() => {
          if (!isSubmitting && !clearingCache && !shuttingDown) {
            setPendingConfirm(null);
          }
        }}
      />
    </section>
  );
}
