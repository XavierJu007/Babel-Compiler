import { useCallback, useEffect, useRef, useState } from 'react';
import { AlertTriangle, CheckCircle2, Save } from 'lucide-react';
import {
  apiClient,
  BabelApiError,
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
import type { ProviderPreset } from '../../components/settings/ProfilePresetsSection';
import GuardrailsAndTierSection from '../../components/settings/GuardrailsAndTierSection';
import ProjectRulesSection from '../../components/settings/ProjectRulesSection';
import {
  defaultPolicyControlsForPreset,
  resolvePolicyControlsFromServer,
  validateAdaptiveBudgetTokens,
  type ProxyPolicyControlDraft,
} from '../../components/settings/ProxyPolicyControlsSection';
import UpstreamRoutesSection from '../../components/settings/UpstreamRoutesSection';
import Button from '../../components/ui/Button';
import ConfirmDialog from '../../components/ui/ConfirmDialog';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag from '../../components/ui/StatusTag';
import { useToast } from '../../components/ui/ToastProvider';
import { useOptionalDrafts } from '../../runtime/DraftsContext';
import { useLowPower } from '../../runtime/LowPowerContext';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import { notifyHealthRefresh, type ViewProps } from '../proxy/ProxyPage';
import AdvancedSettings from './sections/AdvancedSettings';
import CompilerSettings from './sections/CompilerSettings';
import PricingSettings from './sections/PricingSettings';
import StorageSettings from './sections/StorageSettings';
import StrategySettings from './sections/StrategySettings';
import UpstreamSettings from './sections/UpstreamSettings';
import VerificationSettings from './sections/VerificationSettings';
import {
  createEmptyDraft,
  createEmptyMCPToolPolicyDraft,
  duplicateRouteDraftsForNewProfile,
  hasMCPPolicyConfigured,
  mcpPolicyDraftToInput,
  profileToDraft,
  routeDraftToInput,
  safeMCPPolicyToDraft,
  validateMaxDynamicTools,
  type MCPToolPolicyDraft,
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
  const [draft, setDraft] = useState<ProfileDraft>(() =>
    restoredDraft
      ? {
          ...createEmptyDraft(restoredDraft.profileName || 'default'),
          ...restoredDraft,
          mcpToolPolicy: restoredDraft.mcpToolPolicy ?? createEmptyMCPToolPolicyDraft(),
        }
      : createEmptyDraft('default'),
  );
  const [profileDirty, setProfileDirty] = useState<boolean>(Boolean(drafts?.settingsDraft?.dirty));
  const [policyControls, setPolicyControls] = useState<ProxyPolicyControlDraft>(() =>
    resolvePolicyControlsFromServer(
      (restoredDraft ?? createEmptyDraft('default')).strategyPreset,
      health?.effective_policy ?? health?.proxy_speed,
    ),
  );
  const [policyControlsDirty, setPolicyControlsDirty] = useState(false);
  const [applyingPolicy, setApplyingPolicy] = useState(false);
  const [policyStatus, setPolicyStatus] = useState<{ tone: 'ok' | 'warn' | 'error'; text: string } | null>(null);
  const [mcpPolicyDirty, setMcpPolicyDirty] = useState<boolean>(() =>
    Boolean(restoredDraft?.mcpToolPolicyTouched),
  );
  const [applyingMcpPolicy, setApplyingMcpPolicy] = useState(false);
  const [mcpPolicyStatus, setMcpPolicyStatus] = useState<{ tone: 'ok' | 'warn' | 'error'; text: string } | null>(null);
  const [selfLoopWarning, setSelfLoopWarning] = useState(false);

  const dirty = profileDirty || policyControlsDirty || mcpPolicyDirty;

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
  const profileDirtyRef = useRef(profileDirty);
  profileDirtyRef.current = profileDirty;
  const policyControlsDirtyRef = useRef(policyControlsDirty);
  policyControlsDirtyRef.current = policyControlsDirty;
  const mcpPolicyDirtyRef = useRef(mcpPolicyDirty);
  mcpPolicyDirtyRef.current = mcpPolicyDirty;
  const healthRef = useRef(health);
  healthRef.current = health;
  const selectedProfileRef = useRef(selectedProfile);
  selectedProfileRef.current = selectedProfile;

  const setSettingsDirty = drafts?.setSettingsDirty;
  const setSettingsDraft = drafts?.setSettingsDraft;

  useEffect(() => {
    setSettingsDirty?.(dirty);
    setSettingsDraft?.({
      selectedProfile,
      dirty: profileDirty,
      draft: draft as unknown as Record<string, unknown>,
    });
  }, [dirty, draft, profileDirty, selectedProfile, setSettingsDirty, setSettingsDraft]);

  const hydrateFromConfig = useCallback((data: ConfigResponse, preferredProfile?: string, forceHydrate = false) => {
    const profiles = data.profiles || {};
    const names = Object.keys(profiles);
    const targetName =
      (preferredProfile && profiles[preferredProfile] ? preferredProfile : '') ||
      (data.active_profile && profiles[data.active_profile] ? data.active_profile : '') ||
      names[0] ||
      'default';

    const { draft: hydrated, hadSelfLoop } = profileToDraft(targetName, profiles[targetName]);

    if (!profileDirtyRef.current || forceHydrate) {
      setSelectedProfile(profiles[targetName] ? targetName : '');
      setDraft((prev) => ({
        ...hydrated,
        ...(!forceHydrate && mcpPolicyDirtyRef.current
          ? {
              mcpToolPolicy: prev.mcpToolPolicy,
              mcpToolPolicyTouched: prev.mcpToolPolicyTouched,
            }
          : {}),
      }));
      setSelfLoopWarning(hadSelfLoop);
      setProfileDirty(false);
      setCompilerProbe(null);
      setCompilerProbeErr('');
      if (forceHydrate) {
        setMcpPolicyDirty(false);
        setMcpPolicyStatus(null);
      }
    } else if (!mcpPolicyDirtyRef.current) {
      setDraft((prev) => ({
        ...prev,
        mcpToolPolicy: hydrated.mcpToolPolicy,
        mcpToolPolicyTouched: false,
      }));
    }
    if (!policyControlsDirtyRef.current || forceHydrate) {
      setPolicyControls(
        resolvePolicyControlsFromServer(
          hydrated.strategyPreset,
          data.effective_policy ?? healthRef.current?.effective_policy ?? healthRef.current?.proxy_speed,
          profiles[targetName],
        ),
      );
      setPolicyControlsDirty(false);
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
    setProfileDirty(true);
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
      setProfileDirty(false);
      setPolicyControls(
        resolvePolicyControlsFromServer(
          hydrated.strategyPreset,
          config.effective_policy ?? healthRef.current?.effective_policy ?? healthRef.current?.proxy_speed,
          prof,
        ),
      );
      setPolicyControlsDirty(false);
      setPolicyStatus(null);
      setMcpPolicyDirty(false);
      setMcpPolicyStatus(null);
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
    const empty = createEmptyDraft(candidate);
    setDraft(empty);
    setSelfLoopWarning(false);
    setProfileDirty(true);
    setPolicyControls(defaultPolicyControlsForPreset(empty.strategyPreset));
    setPolicyControlsDirty(false);
    setPolicyStatus(null);
    setMcpPolicyDirty(false);
    setMcpPolicyStatus(null);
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
      upstreamRoutes: duplicateRouteDraftsForNewProfile(prev.upstreamRoutes),
      upstreamRoutesTouched: prev.upstreamRoutes.length > 0,
      mcpToolPolicyTouched: hasMCPPolicyConfigured(prev.mcpToolPolicy),
      fallbackProfile: prev.fallbackProfile === candidate ? '' : prev.fallbackProfile,
    }));
    setProfileDirty(true);
    setMcpPolicyDirty(false);
    setMcpPolicyStatus(null);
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
    setProfileDirty(true);
    setStatusBanner({
      tone: 'warn',
      text: `已填充 ${preset.label} 编译模型预设，并清空旧密钥占位与关联方案字段。请填写 API Key 后保存。`,
    });
  };

  const handleSelectStrategyPreset = (presetId: StrategyPresetId) => {
    updateDraft({ strategyPreset: presetId });
    if (!policyControlsDirtyRef.current && presetId !== 'custom') {
      setPolicyControls(defaultPolicyControlsForPreset(presetId));
    }
    if (presetId === 'custom') {
      setAdvancedOpen(true);
    }
  };

  const handleChangePolicyControls = (patch: Partial<ProxyPolicyControlDraft>) => {
    setPolicyControls((prev) => ({ ...prev, ...patch }));
    setPolicyControlsDirty(true);
    setPolicyStatus(null);
  };

  const handleResetPolicyControls = () => {
    setPolicyControls(
      resolvePolicyControlsFromServer(
        draft.strategyPreset,
        config?.effective_policy ?? health?.effective_policy ?? health?.proxy_speed,
        config?.profiles?.[selectedProfile],
      ),
    );
    setPolicyControlsDirty(false);
    setPolicyStatus(null);
  };

  const handleApplyPolicyControls = async () => {
    if (applyingPolicy || isSubmitting || isOffline) return;
    const budgetCheck = validateAdaptiveBudgetTokens(policyControls.adaptiveBudgetInput);
    if (!budgetCheck.valid) {
      setPolicyStatus({ tone: 'error', text: budgetCheck.error });
      pushToast({ tone: 'error', title: '策略参数校验失败', description: budgetCheck.error });
      return;
    }

    const currentRevision = config?.policy_revision ?? health?.policy_revision;
    setApplyingPolicy(true);
    setPolicyStatus(null);
    try {
      const res = await apiClient.postLogAction({
        action: 'update_policy',
        slim_tool_descriptions: policyControls.slimToolDescriptions,
        adaptive_budget_tokens: budgetCheck.value,
        bypass_prefix_cache_guard: policyControls.bypassPrefixCacheGuard,
        ...(typeof currentRevision === 'number' ? { expected_policy_revision: currentRevision } : {}),
      });
      const nextEffPolicy = res.effective_policy ?? res.proxy_speed;
      configQuery.setData((prev) =>
        prev
          ? {
              ...prev,
              effective_policy: nextEffPolicy ?? prev.effective_policy,
              configured_preset: res.configured_preset ?? prev.configured_preset,
              effective_preset: res.effective_preset ?? prev.effective_preset,
              override_sources: res.override_sources ?? prev.override_sources,
              policy_revision: typeof res.policy_revision === 'number' ? res.policy_revision : prev.policy_revision,
            }
          : prev,
      );
      runtime.patchRuntimePolicy({
        proxy_speed: res.proxy_speed,
        effective_policy: nextEffPolicy,
        ...(res.override_sources ? { override_sources: res.override_sources } : {}),
        ...(typeof res.policy_revision === 'number' ? { policy_revision: res.policy_revision } : {}),
      });
      setPolicyControls(
        resolvePolicyControlsFromServer(draft.strategyPreset, nextEffPolicy, config?.profiles?.[selectedProfile]),
      );
      setPolicyControlsDirty(false);
      const okMsg = '运行时代理策略已更新并立即生效。';
      setPolicyStatus({ tone: 'ok', text: okMsg });
      pushToast({ tone: 'ok', title: '运行时代理策略已更新', description: okMsg });
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const msg = err instanceof Error ? err.message : '更新运行时策略失败';
      setPolicyStatus({ tone: 'error', text: `应用策略失败：${msg}` });
      pushToast({ tone: 'error', title: '应用运行时策略失败', description: msg });
      if (err instanceof BabelApiError && err.status === 409) {
        void configQuery.refetch({ silent: true });
      }
    } finally {
      setApplyingPolicy(false);
    }
  };

  const handleChangeMcpToolPolicy = (next: MCPToolPolicyDraft) => {
    setDraft((prev) => ({
      ...prev,
      mcpToolPolicy: next,
      mcpToolPolicyTouched: true,
    }));
    setMcpPolicyDirty(true);
    setMcpPolicyStatus(null);
  };

  const handleResetMcpToolPolicy = () => {
    const savedPolicy = config?.profiles?.[selectedProfile]?.mcp_tool_policy;
    setDraft((prev) => ({
      ...prev,
      mcpToolPolicy: safeMCPPolicyToDraft(savedPolicy),
      mcpToolPolicyTouched: false,
    }));
    setMcpPolicyDirty(false);
    setMcpPolicyStatus(null);
  };

  const handleApplyMcpToolPolicy = async () => {
    if (applyingMcpPolicy || isSubmitting || isOffline || !selectedProfile) return;
    const maxCheck = validateMaxDynamicTools(
      draft.mcpToolPolicy.maxDynamicToolsInput,
      draft.mcpToolPolicy.dynamicMode,
    );
    if (!maxCheck.valid) {
      setMcpPolicyStatus({ tone: 'error', text: maxCheck.error });
      pushToast({ tone: 'error', title: 'MCP 过滤参数校验失败', description: maxCheck.error });
      return;
    }

    setApplyingMcpPolicy(true);
    setMcpPolicyStatus(null);
    try {
      const policyPayload = mcpPolicyDraftToInput(draft.mcpToolPolicy);
      const res = await apiClient.updateMCPPolicy({
        action: 'set_policy',
        policy: policyPayload,
        profile: selectedProfile,
      });
      const resolvedPolicy = res?.mcp_tool_policy ?? policyPayload;
      configQuery.setData((prev) => {
        if (!prev) return prev;
        const existing = prev.profiles?.[selectedProfile];
        if (!existing) return prev;
        return {
          ...prev,
          profiles: {
            ...prev.profiles,
            [selectedProfile]: {
              ...existing,
              mcp_tool_policy: resolvedPolicy,
            },
          },
        };
      });
      setDraft((prev) => ({
        ...prev,
        mcpToolPolicy: safeMCPPolicyToDraft(resolvedPolicy),
        mcpToolPolicyTouched: false,
      }));
      setMcpPolicyDirty(false);
      const okMsg = 'MCP 工具过滤与动态注入策略已更新并立即生效。';
      setMcpPolicyStatus({ tone: 'ok', text: okMsg });
      pushToast({ tone: 'ok', title: 'MCP 过滤策略已生效', description: okMsg });
      notifyHealthRefresh(onRefreshHealth);
    } catch (err) {
      const msg = err instanceof Error ? err.message : '更新 MCP 过滤策略失败';
      setMcpPolicyStatus({ tone: 'error', text: `应用 MCP 过滤策略失败：${msg}` });
      pushToast({ tone: 'error', title: '应用 MCP 过滤策略失败', description: msg });
    } finally {
      setApplyingMcpPolicy(false);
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

    const shouldApplyPolicyControls = policyControlsDirtyRef.current;
    const budgetCheck = shouldApplyPolicyControls
      ? validateAdaptiveBudgetTokens(policyControls.adaptiveBudgetInput)
      : { valid: true, value: 0, error: '' };
    if (shouldApplyPolicyControls && !budgetCheck.valid) {
      setPolicyStatus({ tone: 'error', text: budgetCheck.error });
      setStatusBanner({ tone: 'error', text: budgetCheck.error });
      pushToast({ tone: 'error', title: '策略参数校验失败', description: budgetCheck.error });
      return;
    }

    const mcpToolsCheck = validateMaxDynamicTools(
      draft.mcpToolPolicy.maxDynamicToolsInput,
      draft.mcpToolPolicy.dynamicMode,
    );
    if (!mcpToolsCheck.valid) {
      setMcpPolicyStatus({ tone: 'error', text: mcpToolsCheck.error });
      setStatusBanner({ tone: 'error', text: mcpToolsCheck.error });
      pushToast({ tone: 'error', title: 'MCP 过滤参数校验失败', description: mcpToolsCheck.error });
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
        ...(draft.upstreamRoutesTouched || draft.upstreamRoutes.length > 0
          ? { upstream_routes: draft.upstreamRoutes.map(routeDraftToInput) }
          : {}),
        ...(draft.mcpToolPolicyTouched || mcpPolicyDirtyRef.current || hasMCPPolicyConfigured(draft.mcpToolPolicy)
          ? { mcp_tool_policy: mcpPolicyDraftToInput(draft.mcpToolPolicy) }
          : {}),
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
        ...(draft.strategyPreset !== 'compat_default' ? { strategy_preset: draft.strategyPreset } : {}),
      });

      if (shouldApplyPolicyControls) {
        try {
          const policyRes = await apiClient.postLogAction({
            action: 'update_policy',
            slim_tool_descriptions: policyControls.slimToolDescriptions,
            adaptive_budget_tokens: budgetCheck.value,
            bypass_prefix_cache_guard: policyControls.bypassPrefixCacheGuard,
          });
          runtime.patchRuntimePolicy({
            proxy_speed: policyRes.proxy_speed,
            effective_policy: policyRes.effective_policy ?? policyRes.proxy_speed,
            ...(policyRes.override_sources ? { override_sources: policyRes.override_sources } : {}),
            ...(typeof policyRes.policy_revision === 'number'
              ? { policy_revision: policyRes.policy_revision }
              : {}),
          });
          setPolicyStatus({ tone: 'ok', text: '运行时代理策略已随方案保存同步生效。' });
        } catch (policyErr) {
          const policyMsg = policyErr instanceof Error ? policyErr.message : '未知错误';
          setPolicyControlsDirty(true);
          setPolicyStatus({ tone: 'error', text: `应用运行时策略失败：${policyMsg}` });
          setStatusBanner({
            tone: 'warn',
            text: `方案配置已保存，但运行时策略开关更新失败：${policyMsg}。请重试应用策略。`,
          });
          pushToast({ tone: 'warn', title: '策略开关更新失败', description: policyMsg });
          return;
        }
      }

      notifyHealthRefresh(onRefreshHealth);

      try {
        const refreshed = await apiClient.getConfig();
        configQuery.setData(refreshed);
        hydrateFromConfig(refreshed, profileName, true);
        const okMsg = `方案 [${profileName}] 已保存并激活，回读校验一致。`;
        setStatusBanner({ tone: 'ok', text: okMsg });
        pushToast({ tone: 'ok', title: `方案 [${profileName}] 已保存并激活`, description: '配置回读校验一致。' });
      } catch (verifyErr) {
        setProfileDirty(true);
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
      if (res.retry_pending) {
        const msg = `已清空 ${cleared} 条内存缓存，但磁盘写入暂未落盘（${res.error || '等待重试'}）。`;
        setStatusBanner({ tone: 'warn', text: msg });
        pushToast({ tone: 'warn', title: '内存缓存已清空，磁盘待重试', description: msg });
      } else if (res.persistence_committed === false) {
        const msg = `已清空 ${cleared} 条内存缓存（当前实例处于只读隔离模式，未修改磁盘文件）。`;
        setStatusBanner({ tone: 'ok', text: msg });
        pushToast({ tone: 'info', title: '已清空当前实例内存缓存', description: msg });
      } else {
        const msg = `已清空 ${cleared} 条磁盘编译缓存及内存校验缓存。`;
        setStatusBanner({ tone: 'ok', text: msg });
        pushToast({ tone: 'ok', title: '已清空本地缓存', description: msg });
      }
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
  const canDeleteProfile = Object.keys(profiles).length > 1 && Boolean(profiles[selectedProfile]);
  const encodingOptions =
    config?.token_encodings && config.token_encodings.length > 0
      ? config.token_encodings
      : ['estimate', 'cl100k_base', 'o200k_base'];
  const validationOptions =
    config?.validation_modes && config.validation_modes.length > 0
      ? config.validation_modes
      : ['compare', 'blind'];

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
          <UpstreamSettings
            draft={draft}
            isOffline={isOffline}
            isSubmitting={isSubmitting}
            testingUpstreamProto={testingUpstreamProto}
            upstreamProbe={upstreamProbe}
            upstreamProbeErr={upstreamProbeErr}
            proxyChainTestOpen={proxyChainTestOpen}
            onToggleProxyChainTest={() => setProxyChainTestOpen((v) => !v)}
            onUpdateDraft={updateDraft}
            onTestUpstream={(proto) => void handleTestUpstream(proto)}
            onRefreshHealth={onRefreshHealth}
          />

          <UpstreamRoutesSection
            key={selectedProfile || '__new_profile__'}
            routes={draft.upstreamRoutes}
            profileName={draft.profileName}
            isOffline={isOffline}
            isSubmitting={isSubmitting}
            onChangeRoutes={(nextRoutes) =>
              updateDraft({
                upstreamRoutes: nextRoutes,
                upstreamRoutesTouched: true,
              })
            }
          />

          <CompilerSettings
            draft={draft}
            isOffline={isOffline}
            isSubmitting={isSubmitting}
            testingCompiler={testingCompiler}
            compilerProbe={compilerProbe}
            compilerProbeErr={compilerProbeErr}
            onUpdateDraft={updateDraft}
            onApplyProviderPreset={handleApplyProviderPreset}
            onTestCompiler={() => void handleTestCompiler()}
          />

          <StrategySettings
            strategyPreset={draft.strategyPreset}
            isOffline={isOffline}
            isSubmitting={isSubmitting}
            configuredPreset={config?.configured_preset ?? health?.configured_preset}
            effectivePreset={config?.effective_preset ?? health?.effective_preset}
            effectivePolicy={config?.effective_policy ?? health?.effective_policy ?? health?.proxy_speed}
            overrideSources={config?.override_sources ?? health?.override_sources}
            policyRevision={config?.policy_revision ?? health?.policy_revision}
            policyControls={policyControls}
            policyControlsDirty={policyControlsDirty}
            applyingPolicy={applyingPolicy}
            policyStatus={policyStatus}
            mcpToolPolicy={draft.mcpToolPolicy}
            mcpPolicyDirty={mcpPolicyDirty}
            canQuickApplyMcpPolicy={Boolean(selectedProfile && profiles[selectedProfile])}
            applyingMcpPolicy={applyingMcpPolicy}
            mcpPolicyStatus={mcpPolicyStatus}
            onSelectStrategyPreset={handleSelectStrategyPreset}
            onChangePolicyControls={handleChangePolicyControls}
            onApplyPolicyControls={() => void handleApplyPolicyControls()}
            onResetPolicyControls={handleResetPolicyControls}
            onChangeMcpToolPolicy={handleChangeMcpToolPolicy}
            onApplyMcpToolPolicy={() => void handleApplyMcpToolPolicy()}
            onResetMcpToolPolicy={handleResetMcpToolPolicy}
          />

          <GuardrailsAndTierSection
            authRevision={authRevision}
            isOffline={isOffline}
            onRefreshHealth={onRefreshHealth}
          />

          <ProjectRulesSection authRevision={authRevision} isOffline={isOffline} />

          <VerificationSettings
            draft={draft}
            profiles={profiles}
            validationOptions={validationOptions}
            selfLoopWarning={selfLoopWarning}
            isSubmitting={isSubmitting}
            onUpdateDraft={updateDraft}
          />

          <PricingSettings
            draft={draft}
            encodingOptions={encodingOptions}
            isSubmitting={isSubmitting}
            onUpdateDraft={updateDraft}
          />

          <StorageSettings
            cacheCount={config?.cache_count ?? health?.cache?.entries ?? 0}
            cacheBytes={config?.cache_bytes ?? health?.cache?.bytes ?? 0}
            cachePath={config?.cache_path}
            persistenceHealth={health?.persistence_health}
            effectivePolicy={config?.effective_policy ?? health?.effective_policy ?? health?.proxy_speed}
            compilerConfigured={
              Boolean(draft.baseUrl.trim() && draft.model.trim()) && draft.strategyPreset !== 'local_only'
            }
            validationMode={draft.validationMode}
            pricingConfigured={
              Number(draft.consumerInputPrice) > 0 ||
              Number(draft.compilerInputPrice) > 0 ||
              Number(draft.compilerOutputPrice) > 0
            }
            lowPower={lowPower}
            theme={theme}
            hasAuthToken={hasAuthToken}
            tokenInput={tokenInput}
            isOffline={isOffline}
            isSubmitting={isSubmitting}
            clearingCache={clearingCache}
            onRequestClearCache={() =>
              setPendingConfirm({
                kind: 'clear_cache',
                cacheCount: config?.cache_count ?? health?.cache?.entries ?? 0,
              })
            }
            onToggleLowPower={setLowPower}
            onThemeChange={handleThemeChange}
            onTokenInputChange={setTokenInput}
            onApplyAuthToken={handleApplyAuthToken}
            onClearAuthToken={handleClearAuthToken}
          />

          <AdvancedSettings
            open={advancedOpen}
            onToggleOpen={() => setAdvancedOpen((v) => !v)}
            draft={draft}
            profiles={profiles}
            selectedProfile={selectedProfile}
            canDeleteProfile={canDeleteProfile}
            isOffline={isOffline}
            isSubmitting={isSubmitting}
            shuttingDown={shuttingDown}
            onUpdateDraft={updateDraft}
            onSelectProfile={handleSelectProfile}
            onCreateProfile={handleCreateProfile}
            onDuplicateProfile={handleDuplicateProfile}
            onDeleteProfile={handleDeleteProfile}
            onRequestShutdown={() => setPendingConfirm({ kind: 'shutdown' })}
          />

          {/* Footer Save Bar */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] pt-3">
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 font-mono text-xs text-[var(--text-muted)]">
              <span data-testid="settings-config-path" className="min-w-0 break-all">
                配置文件：{config?.config_path || '~/.babel_config.json'}
              </span>
              {health?.update_check?.update_available && health.update_check.latest_version && (
                <span
                  data-testid="settings-update-hint"
                  className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--status-info-tint)] px-2 py-0.5 text-xs text-[var(--status-info)]"
                >
                  可升级至 {health.update_check.latest_version} · babel upgrade
                </span>
              )}
            </div>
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
