import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { apiClient, BabelApiError } from '../api/client';
import type { HealthResponse, ProxyLogsResponse } from '../api/types';
import { useLowPower } from './LowPowerContext';
import {
  deriveCompilerStatus,
  deriveConnectionFromHealth,
  derivePolicyMode,
  deriveStrategyPreset,
  type ConnectionState,
  type RuntimeState,
} from './types';

export interface RuntimeContextValue extends RuntimeState {
  isProvided: boolean;
  isOffline: boolean;
  reconnecting: boolean;
  authRevision: number;
  refreshHealth: () => Promise<boolean>;
  reconnect: () => Promise<boolean>;
  syncFromLogsSnapshot: (snapshot: ProxyLogsResponse) => void;
  reportConnectivityFailure: (reason?: string) => void;
  bumpAuthRevision: () => void;
}

const DEFAULT_RUNTIME: RuntimeContextValue = {
  isProvided: false,
  connection: 'online',
  lastUpdatedAt: null,
  compiler: 'local_only',
  policy: 'active',
  strategyPreset: 'balanced',
  stale: false,
  staleSeconds: 0,
  error: null,
  health: null,
  isOffline: false,
  reconnecting: false,
  authRevision: 0,
  refreshHealth: async () => true,
  reconnect: async () => true,
  syncFromLogsSnapshot: () => {},
  reportConnectivityFailure: () => {},
  bumpAuthRevision: () => {},
};

const RuntimeContext = createContext<RuntimeContextValue>(DEFAULT_RUNTIME);

export function isLikelyNetworkFailure(err: unknown): boolean {
  if (err instanceof BabelApiError) {
    return err.status === 0 || err.status >= 502;
  }
  if (err instanceof DOMException && err.name === 'AbortError') {
    return false;
  }
  if (err instanceof TypeError) {
    return true;
  }
  if (err instanceof Error) {
    const msg = err.message.toLowerCase();
    return (
      msg.includes('failed to fetch') ||
      msg.includes('networkerror') ||
      msg.includes('load failed') ||
      msg.includes('network request failed') ||
      msg.includes('econnrefused')
    );
  }
  return false;
}

export interface RuntimeProviderProps {
  children: React.ReactNode;
  initialHealth?: HealthResponse | null;
  disableAutoPolling?: boolean;
  pollIntervalMs?: number;
}

export function RuntimeProvider({
  children,
  initialHealth = null,
  disableAutoPolling = false,
  pollIntervalMs = 15000,
}: RuntimeProviderProps) {
  const { lowPower } = useLowPower();
  const [health, setHealth] = useState<HealthResponse | null>(initialHealth);
  const [connection, setConnection] = useState<ConnectionState>(
    initialHealth ? deriveConnectionFromHealth(initialHealth) : 'connecting',
  );
  const [lastUpdatedAt, setLastUpdatedAt] = useState<number | null>(initialHealth ? Date.now() : null);
  const [staleSeconds, setStaleSeconds] = useState<number>(0);
  const [error, setError] = useState<string | null>(null);
  const [reconnecting, setReconnecting] = useState(false);
  const [authRevision, setAuthRevision] = useState(0);

  const healthAbortRef = useRef<AbortController | null>(null);
  const seqRef = useRef(0);
  const lastUpdatedAtRef = useRef<number | null>(lastUpdatedAt);
  lastUpdatedAtRef.current = lastUpdatedAt;

  const refreshHealth = useCallback(async (): Promise<boolean> => {
    healthAbortRef.current?.abort();
    const controller = new AbortController();
    healthAbortRef.current = controller;
    const seq = ++seqRef.current;

    try {
      const data = await apiClient.healthz(controller.signal);
      if (controller.signal.aborted || seq !== seqRef.current) return false;
      const now = Date.now();
      const nextConn = deriveConnectionFromHealth(data);
      healthRef.current = data;
      connectionRef.current = nextConn;
      setHealth(data);
      setConnection(nextConn);
      setLastUpdatedAt(now);
      setStaleSeconds(0);
      setError(null);
      return true;
    } catch (err) {
      if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
        return false;
      }
      if (seq !== seqRef.current) return false;
      connectionRef.current = 'offline';
      setConnection('offline');
      setError(err instanceof Error ? err.message : '无法连接到 Babel 本地服务');
      if (lastUpdatedAtRef.current) {
        setStaleSeconds(Math.max(0, Math.floor((Date.now() - lastUpdatedAtRef.current) / 1000)));
      }
      return false;
    }
  }, []);

  const reconnect = useCallback(async (): Promise<boolean> => {
    setReconnecting(true);
    try {
      return await refreshHealth();
    } finally {
      setReconnecting(false);
    }
  }, [refreshHealth]);

  const healthRef = useRef<HealthResponse | null>(health);
  healthRef.current = health;
  const connectionRef = useRef<ConnectionState>(connection);
  connectionRef.current = connection;

  const syncFromLogsSnapshot = useCallback((snapshot: ProxyLogsResponse) => {
    // Authoritative P1-02 guard: once /healthz or a network failure marks the server offline,
    // an older in-flight /api/logs response resolving slightly later must NEVER flip the UI
    // back to "online". Only a fresh /healthz check (refreshHealth / reconnect) recovers from offline.
    if (connectionRef.current === 'offline') {
      return;
    }
    const now = Date.now();
    const prev = healthRef.current;
    const next: HealthResponse = prev
      ? {
          ...prev,
          server_time_unix: snapshot.server_time_unix ?? prev.server_time_unix,
          compiler_status: snapshot.compiler_status ?? prev.compiler_status,
          policy_mode: snapshot.policy_mode ?? prev.policy_mode,
          strategy_preset: snapshot.strategy_preset ?? prev.strategy_preset,
          circuit: snapshot.circuit ?? prev.circuit,
          concurrency: snapshot.concurrency ?? prev.concurrency,
          adaptive_concurrency: snapshot.adaptive_concurrency ?? prev.adaptive_concurrency,
          proxy_speed: snapshot.proxy_speed ?? prev.proxy_speed,
          metrics: snapshot.metrics ?? prev.metrics,
          roi: snapshot.roi ?? prev.roi,
          breakdown: snapshot.breakdown ?? prev.breakdown,
          dry_run_lab: snapshot.dry_run_lab ?? prev.dry_run_lab,
          upstream_profile: snapshot.setup?.upstream_profile ?? prev.upstream_profile,
          compiler_profile: snapshot.setup?.compiler_profile ?? prev.compiler_profile,
        }
      : {
          status: 'ok',
          version: '',
          server_time_unix: snapshot.server_time_unix,
          compiler_status: snapshot.compiler_status,
          policy_mode: snapshot.policy_mode,
          strategy_preset: snapshot.strategy_preset,
          circuit: snapshot.circuit,
          concurrency: snapshot.concurrency,
          adaptive_concurrency: snapshot.adaptive_concurrency,
          proxy_speed: snapshot.proxy_speed,
          metrics: snapshot.metrics,
          roi: snapshot.roi,
          breakdown: snapshot.breakdown,
          upstream_profile: snapshot.setup?.upstream_profile,
          compiler_profile: snapshot.setup?.compiler_profile,
          dry_run_lab: snapshot.dry_run_lab,
          profile: {
            name: snapshot.setup?.compiler_profile?.name || 'default',
            model: snapshot.setup?.compiler_profile?.model || '',
            fallback_profile: snapshot.setup?.fallback_profile || '',
            disable_thinking: Boolean(snapshot.setup?.compiler_profile?.disable_thinking),
            reasoning_effort: snapshot.setup?.compiler_profile?.reasoning_effort || '',
            token_encoding: snapshot.roi?.token_encoding || 'estimate',
            upstream_url: snapshot.setup?.upstream_url || '',
            upstream_openai: snapshot.setup?.upstream_openai || '',
            upstream_anthropic: snapshot.setup?.upstream_anthropic || '',
            upstream_gemini: snapshot.setup?.upstream_gemini || '',
            compiler_input_usd_per_1m: snapshot.setup?.compiler_profile?.compiler_input_usd_per_1m ?? 0,
            compiler_output_usd_per_1m: snapshot.setup?.compiler_profile?.compiler_output_usd_per_1m ?? 0,
            consumer_input_usd_per_1m: snapshot.setup?.upstream_profile?.consumer_input_usd_per_1m ?? 0,
            cache_read_discount: snapshot.setup?.upstream_profile?.cache_read_discount ?? 0,
          },
          cache: { entries: 0, bytes: 0 },
        };

    setLastUpdatedAt(now);
    setStaleSeconds(0);
    setError(null);
    setHealth(next);
    setConnection((curr) => (curr === 'offline' ? curr : deriveConnectionFromHealth(next)));
  }, []);

  const reportConnectivityFailure = useCallback((reason?: string) => {
    connectionRef.current = 'offline';
    setConnection('offline');
    if (reason) setError(reason);
    if (lastUpdatedAtRef.current) {
      setStaleSeconds(Math.max(0, Math.floor((Date.now() - lastUpdatedAtRef.current) / 1000)));
    }
  }, []);

  const bumpAuthRevision = useCallback(() => {
    setAuthRevision((r) => r + 1);
  }, []);

  // Health polling (visibility-aware & low-power scaled)
  useEffect(() => {
    if (disableAutoPolling) return undefined;
    void refreshHealth();
    const effectiveInterval = lowPower ? Math.max(pollIntervalMs * 2, 30000) : pollIntervalMs;
    const timer = window.setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void refreshHealth();
    }, effectiveInterval);

    const onVisibilityChange = () => {
      if (typeof document !== 'undefined' && !document.hidden) {
        void refreshHealth();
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
      healthAbortRef.current?.abort();
    };
  }, [disableAutoPolling, lowPower, pollIntervalMs, refreshHealth]);

  // Listen for legacy custom events so all views stay synchronized
  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onHealthRefresh = () => {
      void refreshHealth();
    };
    const onAuthChange = () => {
      setAuthRevision((r) => r + 1);
      void refreshHealth();
    };
    window.addEventListener('babel:health-refresh', onHealthRefresh);
    window.addEventListener('babel:auth-change', onAuthChange);
    return () => {
      window.removeEventListener('babel:health-refresh', onHealthRefresh);
      window.removeEventListener('babel:auth-change', onAuthChange);
    };
  }, [refreshHealth]);

  // Update relative age counter while page is visible
  useEffect(() => {
    if (disableAutoPolling || lastUpdatedAt === null) return undefined;
    const tickMs = connection === 'offline' ? 1000 : lowPower ? 10000 : 5000;
    const timer = window.setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      setStaleSeconds(Math.max(0, Math.floor((Date.now() - lastUpdatedAt) / 1000)));
    }, tickMs);
    return () => window.clearInterval(timer);
  }, [connection, disableAutoPolling, lastUpdatedAt, lowPower]);

  const stale = connection === 'offline';
  const isOffline = connection === 'offline';
  const compiler = useMemo(() => deriveCompilerStatus(health), [health]);
  const policy = useMemo(() => derivePolicyMode(health), [health]);
  const strategyPreset = useMemo(() => deriveStrategyPreset(health), [health]);

  const value = useMemo<RuntimeContextValue>(
    () => ({
      isProvided: true,
      connection,
      lastUpdatedAt,
      compiler,
      policy,
      strategyPreset,
      stale,
      staleSeconds,
      error,
      health,
      isOffline,
      reconnecting,
      authRevision,
      refreshHealth,
      reconnect,
      syncFromLogsSnapshot,
      reportConnectivityFailure,
      bumpAuthRevision,
    }),
    [
      authRevision,
      bumpAuthRevision,
      compiler,
      connection,
      error,
      health,
      isOffline,
      lastUpdatedAt,
      policy,
      reconnect,
      reconnecting,
      refreshHealth,
      reportConnectivityFailure,
      stale,
      staleSeconds,
      strategyPreset,
      syncFromLogsSnapshot,
    ],
  );

  return <RuntimeContext.Provider value={value}>{children}</RuntimeContext.Provider>;
}

export function useRuntime(): RuntimeContextValue {
  return useContext(RuntimeContext);
}
