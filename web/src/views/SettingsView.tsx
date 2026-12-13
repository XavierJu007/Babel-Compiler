import { useCallback, useEffect, useRef, useState } from 'react';
import { AlertTriangle, CheckCircle2, Save } from 'lucide-react';
import {
  apiClient,
  clearBabelAuthToken,
  getBabelAuthToken,
  setBabelAuthToken,
} from '../api/client';
import type { ConfigResponse, ProbeResult, ResolvedTheme, SafeProfile } from '../api/types';
import LinkedProfilesSection from '../components/settings/LinkedProfilesSection';
import ModelConnectivitySection from '../components/settings/ModelConnectivitySection';
import ProfilePresetsSection, { type ProviderPreset } from '../components/settings/ProfilePresetsSection';
import SystemControlsSection from '../components/settings/SystemControlsSection';
import UpstreamUrlsSection from '../components/settings/UpstreamUrlsSection';
import Button from '../components/ui/Button';
import ConfirmDialog from '../components/ui/ConfirmDialog';
import Skeleton from '../components/ui/Skeleton';
import StatusTag from '../components/ui/StatusTag';
import { useToast } from '../components/ui/ToastProvider';
import { notifyHealthRefresh, type ViewProps } from './ProxyView';

type PendingSettingsConfirm =
  | { kind: 'switch_profile'; targetName: string }
  | { kind: 'create_profile' }
  | { kind: 'delete_profile'; targetName: string }
  | { kind: 'clear_cache'; cacheCount: number }
  | { kind: 'shutdown' };

const THEME_STORAGE_KEY = 'babel_theme';

interface ProfileDraft {
  profileName: string;
  baseUrl: string;
  model: string;
  apiKey: string;
  hasSavedKey: boolean;
  apiKeyMasked: string;
  upstreamAnthropic: string;
  upstreamOpenAI: string;
  upstreamGemini: string;
  upstreamUrl: string;
  tokenEncoding: string;
  validationMode: string;
  readerProfile: string;
  auditProfile: string;
  fallbackProfile: string;
  disableThinking: boolean;
  reasoningEffort: string;
  compilerInputPrice: string;
  compilerOutputPrice: string;
  consumerInputPrice: string;
  cacheReadDiscount: string;
}

function formatPriceField(val?: number): string {
  return typeof val === 'number' && Number.isFinite(val) && val > 0 ? String(val) : '';
}

function profileToDraft(name: string, prof?: SafeProfile): { draft: ProfileDraft; hadSelfLoop: boolean } {
  const rawFallback = prof?.fallback_profile || '';
  const hadSelfLoop = Boolean(rawFallback && rawFallback.trim() === name.trim());
  return {
    hadSelfLoop,
    draft: {
      profileName: prof?.name || name,
      baseUrl: prof?.base_url || '',
      model: prof?.model || '',
      apiKey: '',
      hasSavedKey: Boolean(prof?.has_api_key),
      apiKeyMasked: prof?.api_key_masked || '',
      upstreamAnthropic: prof?.upstream_anthropic || '',
      upstreamOpenAI: prof?.upstream_openai || '',
      upstreamGemini: prof?.upstream_gemini || '',
      upstreamUrl: prof?.upstream_url || '',
      tokenEncoding: prof?.token_encoding || 'estimate',
      validationMode: prof?.validation_mode || 'compare',
      readerProfile: prof?.reader_profile || '',
      auditProfile: prof?.audit_profile || '',
      fallbackProfile: hadSelfLoop ? '' : rawFallback,
      disableThinking: Boolean(prof?.disable_thinking),
      reasoningEffort: prof?.reasoning_effort || '',
      compilerInputPrice: formatPriceField(prof?.compiler_input_usd_per_1m),
      compilerOutputPrice: formatPriceField(prof?.compiler_output_usd_per_1m),
      consumerInputPrice: formatPriceField(prof?.consumer_input_usd_per_1m),
      cacheReadDiscount: formatPriceField(prof?.cache_read_discount),
    },
  };
}

function createEmptyDraft(name: string): ProfileDraft {
  return {
    profileName: name,
    baseUrl: '',
    model: '',
    apiKey: '',
    hasSavedKey: false,
    apiKeyMasked: '',
    upstreamAnthropic: '',
    upstreamOpenAI: '',
    upstreamGemini: '',
    upstreamUrl: '',
    tokenEncoding: 'estimate',
    validationMode: 'compare',
    readerProfile: '',
    auditProfile: '',
    fallbackProfile: '',
    disableThinking: false,
    reasoningEffort: '',
    compilerInputPrice: '',
    compilerOutputPrice: '',
    consumerInputPrice: '',
    cacheReadDiscount: '',
  };
}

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

export default function SettingsView({ health, authRevision, onRefreshHealth }: ViewProps) {
  const { pushToast } = useToast();
  const [config, setConfig] = useState<ConfigResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [selectedProfile, setSelectedProfile] = useState('');
  const [draft, setDraft] = useState<ProfileDraft>(() => createEmptyDraft('default'));
  const [dirty, setDirty] = useState(false);
  const [selfLoopWarning, setSelfLoopWarning] = useState(false);

  const [isSubmitting, setIsSubmitting] = useState(false);
  const [testing, setTesting] = useState(false);
  const [clearingCache, setClearingCache] = useState(false);
  const [shuttingDown, setShuttingDown] = useState(false);

  const [probeResult, setProbeResult] = useState<ProbeResult | null>(null);
  const [probeError, setProbeError] = useState('');
  const [statusBanner, setStatusBanner] = useState<{ tone: 'ok' | 'warn' | 'error'; text: string } | null>(null);
  const [hasAuthToken, setHasAuthToken] = useState(() => Boolean(getBabelAuthToken()));
  const [theme, setTheme] = useState<ResolvedTheme>(readThemeFromDocumentOrStorage);
  const [pendingConfirm, setPendingConfirm] = useState<PendingSettingsConfirm | null>(null);

  const configLoadSeqRef = useRef(0);
  const dirtyRef = useRef(false);
  dirtyRef.current = dirty;
  const selectedProfileRef = useRef('');
  selectedProfileRef.current = selectedProfile;

  const hydrateFromConfig = useCallback((data: ConfigResponse, preferredProfile?: string, forceHydrate = false) => {
    setConfig(data);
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
      setProbeResult(null);
      setProbeError('');
    }
  }, []);

  const loadConfig = useCallback(
    async (preferredProfile?: string, forceHydrate = false): Promise<ConfigResponse | null> => {
      const seq = ++configLoadSeqRef.current;
      setLoading(true);
      try {
        const data = await apiClient.getConfig();
        if (seq !== configLoadSeqRef.current) return null;
        hydrateFromConfig(data, preferredProfile, forceHydrate);
        return data;
      } catch (err) {
        if (seq !== configLoadSeqRef.current) return null;
        setStatusBanner({
          tone: 'error',
          text: err instanceof Error ? `加载配置失败：${err.message}` : '加载配置失败',
        });
        return null;
      } finally {
        if (seq === configLoadSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [hydrateFromConfig],
  );

  useEffect(() => {
    setHasAuthToken(Boolean(getBabelAuthToken()));
    void loadConfig(selectedProfileRef.current || undefined);
  }, [loadConfig, authRevision]);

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
      setProbeResult(null);
      setProbeError('');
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
      setProbeResult(null);
      setProbeError('');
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
    setProbeResult(null);
    setProbeError('');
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
    setProbeResult(null);
    setProbeError('');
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
    [hydrateFromConfig, onRefreshHealth, pushToast],
  );

  const handleDeleteProfile = () => {
    if (!config || isSubmitting) return;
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

  const handleApplyPreset = (preset: ProviderPreset) => {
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
    setProbeResult(null);
    setProbeError('');
    setDirty(true);
    setStatusBanner({
      tone: 'warn',
      text: `已填充 ${preset.label} 预设，并重置旧密钥占位与关联方案字段。请填写 API Key 后保存。`,
    });
  };

  const handleTestConnection = async () => {
    if (testing || isSubmitting) return;
    setTesting(true);
    setProbeResult(null);
    setProbeError('');
    try {
      const res = await apiClient.testConfig({
        profile_name: draft.profileName.trim() || 'default',
        api_key: draft.apiKey.trim(),
        base_url: draft.baseUrl.trim(),
        model: draft.model.trim(),
        disable_thinking: draft.disableThinking,
        reasoning_effort: draft.reasoningEffort,
      });
      setProbeResult(res);
      if (res.ok) {
        pushToast({
          tone: 'ok',
          title: '编译模型连通性正常',
          description: `${res.detail} · ${res.latency_ms} ms`,
        });
      } else {
        pushToast({
          tone: 'error',
          title: '编译模型连接失败',
          description: res.detail || `HTTP ${res.status_code ?? 'error'}`,
        });
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : '连接探测失败';
      setProbeError(msg);
      pushToast({ tone: 'error', title: '连接探测失败', description: msg });
    } finally {
      setTesting(false);
    }
  };

  const handleSaveConfig = async () => {
    if (isSubmitting) return;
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

    const safeFallback =
      draft.fallbackProfile.trim() === profileName ? '' : draft.fallbackProfile.trim();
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
      });

      notifyHealthRefresh(onRefreshHealth);

      // Post-save verification: keep dirty state & warn if re-read fails.
      try {
        const refreshed = await apiClient.getConfig();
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
      setConfig((prev) =>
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
  }, [onRefreshHealth, pushToast]);

  const handleClearCache = () => {
    if (clearingCache || isSubmitting) return;
    setPendingConfirm({
      kind: 'clear_cache',
      cacheCount: config?.cache_count ?? health?.cache?.entries ?? 0,
    });
  };

  const handleApplyAuthToken = (token: string) => {
    const cleaned = setBabelAuthToken(token);
    setHasAuthToken(Boolean(cleaned));
    if (typeof window !== 'undefined') {
      window.dispatchEvent(
        new CustomEvent('babel:auth-change', { detail: { hasToken: Boolean(cleaned) } }),
      );
    }
    setStatusBanner({ tone: 'ok', text: '已将 BABEL_AUTH_TOKEN 写入当前会话并刷新配置。' });
    pushToast({ tone: 'ok', title: '已应用会话管理令牌' });
    void loadConfig(selectedProfile || undefined, !dirty);
  };

  const handleClearAuthToken = () => {
    clearBabelAuthToken();
    setHasAuthToken(false);
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new CustomEvent('babel:auth-change', { detail: { hasToken: false } }));
    }
    setStatusBanner({ tone: 'warn', text: '已清除当前会话 BABEL_AUTH_TOKEN。' });
    pushToast({ tone: 'warn', title: '已清除会话管理令牌' });
    void loadConfig(selectedProfile || undefined, !dirty);
  };

  const handleThemeChange = (nextTheme: ResolvedTheme) => {
    setTheme(nextTheme);
    try {
      localStorage.setItem(THEME_STORAGE_KEY, nextTheme);
    } catch {
      // Ignore storage write errors.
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

  const handleShutdown = () => {
    if (shuttingDown) return;
    setPendingConfirm({ kind: 'shutdown' });
  };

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

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">方案与上游设置</h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            配置编译模型、协议上游路由、故障转移关联方案与本地会话凭据
          </p>
        </div>
        <div className="flex items-center gap-2">
          <StatusTag
            tone="info"
            label={`当前方案 ${config?.active_profile || health?.profile?.name || 'default'}`}
          />
          <Button
            size="sm"
            variant="primary"
            loading={isSubmitting}
            disabled={isSubmitting || loading}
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

      {loading && !config ? (
        <div className="babel-hairline-panel p-4">
          <Skeleton lines={6} />
        </div>
      ) : (
        <>
          <ProfilePresetsSection
            profiles={profiles}
            activeProfile={config?.active_profile || health?.profile?.name || 'default'}
            selectedProfile={selectedProfile}
            profileNameInput={draft.profileName}
            dirty={dirty}
            busy={isSubmitting}
            onSelectProfile={handleSelectProfile}
            onProfileNameChange={(name) => updateDraft({ profileName: name })}
            onCreateProfile={handleCreateProfile}
            onDuplicateProfile={handleDuplicateProfile}
            onDeleteProfile={handleDeleteProfile}
            onApplyPreset={handleApplyPreset}
          />

          {/* Role Separation Architectural Boundary */}
          <div
            className="babel-hairline-panel grid grid-cols-1 divide-y divide-[var(--border-hairline)] overflow-hidden md:grid-cols-2 md:divide-x md:divide-y-0"
            aria-label="双角色架构边界说明"
          >
            <div className="space-y-1 bg-[var(--bg-surface)] px-4 py-3">
              <div className="font-mono text-xs font-medium text-[var(--accent-cyan)]">
                ROLE 1 · UPSTREAM PROVIDER ENDPOINTS
              </div>
              <div className="text-xs text-[var(--text-secondary)]">
                客户端流量原本访问的官方或中转站地址（Anthropic / OpenAI / Gemini）；客户端自有 API Key 原样透传，计费渠道不变。
              </div>
            </div>
            <div className="space-y-1 bg-[var(--bg-surface)] px-4 py-3">
              <div className="font-mono text-xs font-medium text-[var(--accent-primary)]">
                ROLE 2 · COMPILER / AUDIT MODEL
              </div>
              <div className="text-xs text-[var(--text-secondary)]">
                可选的廉价 OpenAI 兼容模型，仅在后台执行提示词语义重写与对照校验（独立 Key；留空仍支持 &lt;1ms 本地无损压实）。
              </div>
            </div>
          </div>

          <UpstreamUrlsSection
            upstreamAnthropic={draft.upstreamAnthropic}
            upstreamOpenAI={draft.upstreamOpenAI}
            upstreamGemini={draft.upstreamGemini}
            upstreamUrl={draft.upstreamUrl}
            compilerBaseUrl={draft.baseUrl}
            compilerInputPrice={draft.compilerInputPrice}
            compilerOutputPrice={draft.compilerOutputPrice}
            consumerInputPrice={draft.consumerInputPrice}
            cacheReadDiscount={draft.cacheReadDiscount}
            busy={isSubmitting}
            onChange={(patch) => updateDraft(patch)}
          />

          <ModelConnectivitySection
            baseUrl={draft.baseUrl}
            model={draft.model}
            apiKey={draft.apiKey}
            hasSavedKey={draft.hasSavedKey}
            apiKeyMasked={draft.apiKeyMasked}
            disableThinking={draft.disableThinking}
            reasoningEffort={draft.reasoningEffort}
            tokenEncoding={draft.tokenEncoding}
            validationMode={draft.validationMode}
            supportedEncodings={config?.token_encodings ?? []}
            supportedValidationModes={config?.validation_modes ?? []}
            testing={testing}
            busy={isSubmitting}
            probeResult={probeResult}
            probeError={probeError}
            onFieldChange={(patch) => updateDraft(patch)}
            onTestConnection={() => void handleTestConnection()}
          />

          <LinkedProfilesSection
            currentProfileName={draft.profileName}
            profiles={profiles}
            fallbackProfile={draft.fallbackProfile}
            auditProfile={draft.auditProfile}
            readerProfile={draft.readerProfile}
            validationMode={draft.validationMode}
            selfLoopWarning={selfLoopWarning}
            busy={isSubmitting}
            onChange={(patch) => updateDraft(patch)}
          />

          <SystemControlsSection
            cacheCount={config?.cache_count ?? health?.cache?.entries ?? 0}
            cacheBytes={config?.cache_bytes ?? health?.cache?.bytes ?? 0}
            cachePath={config?.cache_path || ''}
            clearingCache={clearingCache}
            hasAuthToken={hasAuthToken}
            theme={theme}
            shuttingDown={shuttingDown}
            busy={isSubmitting}
            onClearCache={handleClearCache}
            onApplyAuthToken={handleApplyAuthToken}
            onClearAuthToken={handleClearAuthToken}
            onThemeChange={handleThemeChange}
            onShutdown={handleShutdown}
          />

          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] pt-3">
            <span className="font-mono text-xs text-[var(--text-muted)]">
              配置文件：{config?.config_path || '~/.babel_config.json'}
            </span>
            <Button
              size="md"
              variant="primary"
              loading={isSubmitting}
              disabled={isSubmitting}
              onClick={() => void handleSaveConfig()}
            >
              <Save className="h-4 w-4" aria-hidden="true" />
              <span>{isSubmitting ? '正在保存并校验…' : '保存配置'}</span>
            </Button>
          </div>
        </>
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
