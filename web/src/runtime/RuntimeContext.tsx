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
  type RuntimeDataSource,
  type RuntimeState,
} from './types';

export type RuntimePolicyOptimisticPatch = Partial<
  Pick<
    ProxyLogsResponse,
    | 'proxy_speed'
    | 'proxy_mode'
    | 'policy_mode'
    | 'experiment_state'
    | 'strategy_preset'
    | 'configured_preset'
    | 'effective_policy'
    | 'override_sources'
    | 'policy_revision'
    | 'circuit'
  >
>;

export interface RuntimeContextValue extends RuntimeState {
  isProvided: boolean;
  isOffline: boolean;
  reconnecting: boolean;
  authRevision: number;
  refreshHealth: () => Promise<boolean>;
  reconnect: () => Promise<boolean>;
  syncFromLogsSnapshot: (snapshot: ProxyLogsResponse, startedAt?: number) => boolean;
  patchRuntimePolicy: (patch: RuntimePolicyOptimisticPatch) => void;
  reportConnectivityFailure: (reason?: string) => void;
  bumpAuthRevision: () => void;
}

export interface SnapshotOrderMetadata {
  instance_id?: string;
  snapshot_seq?: number;
  server_time_unix?: number;
}

export interface SnapshotOrderCursor {
  instanceId: string | null;
  snapshotSeq: number | null;
  serverTimeUnix: number | null;
  startedAt: number | null;
}

export function isServerTimestampOlder(candidateUnix?: number, currentUnix?: number | null): boolean {
  return (
    typeof candidateUnix === 'number' &&
    candidateUnix > 0 &&
    typeof currentUnix === 'number' &&
    currentUnix > 0 &&
    candidateUnix < currentUnix
  );
}

export function extractSnapshotCursor(
  snapshot: SnapshotOrderMetadata | null | undefined,
  startedAt?: number | null,
): SnapshotOrderCursor {
  const instanceId =
    typeof snapshot?.instance_id === 'string' && snapshot.instance_id.trim() !== ''
      ? snapshot.instance_id.trim()
      : null;
  const snapshotSeq =
    typeof snapshot?.snapshot_seq === 'number' &&
    Number.isFinite(snapshot.snapshot_seq) &&
    snapshot.snapshot_seq > 0
      ? snapshot.snapshot_seq
      : null;
  const serverTimeUnix =
    typeof snapshot?.server_time_unix === 'number' &&
    Number.isFinite(snapshot.server_time_unix) &&
    snapshot.server_time_unix > 0
      ? snapshot.server_time_unix
      : null;
  const validStartedAt =
    typeof startedAt === 'number' && Number.isFinite(startedAt) ? startedAt : null;

  return {
    instanceId,
    snapshotSeq,
    serverTimeUnix,
    startedAt: validStartedAt,
  };
}

export const MAX_RETIRED_INSTANCES = 32;

export function recordRetiredInstance(
  retired: Set<string>,
  instanceId: string | null | undefined,
  maxEntries = MAX_RETIRED_INSTANCES,
): void {
  if (!instanceId) return;
  if (retired.has(instanceId)) {
    retired.delete(instanceId);
  }
  retired.add(instanceId);
  while (retired.size > maxEntries) {
    const oldest = retired.values().next().value;
    if (oldest === undefined) break;
    retired.delete(oldest);
  }
}

export function shouldAcceptSnapshot(
  candidate: SnapshotOrderCursor,
  current: SnapshotOrderCursor | null,
  retiredInstances?: ReadonlySet<string>,
): { accept: boolean; instanceChanged: boolean } {
  // R5-P2-05: A delayed response from a retired backend instance must NEVER
  // replace the currently active instance.
  if (candidate.instanceId !== null && retiredInstances?.has(candidate.instanceId)) {
    return { accept: false, instanceChanged: false };
  }

  if (!current) {
    return { accept: true, instanceChanged: false };
  }

  // R4-P2-06 / R5-P2-05: Server restart (instance_id changed to a non-retired instance).
  if (
    candidate.instanceId !== null &&
    current.instanceId !== null &&
    candidate.instanceId !== current.instanceId
  ) {
    // Reject cross-instance swap if the candidate is strictly older by server clock,
    // or was started earlier than the active instance's request without a strictly newer
    // server_time_unix (blocks unseen pre-restart in-flight responses from overwriting B).
    if (isServerTimestampOlder(candidate.serverTimeUnix ?? undefined, current.serverTimeUnix)) {
      return { accept: false, instanceChanged: false };
    }
    const strictlyNewerServerTime =
      candidate.serverTimeUnix !== null &&
      current.serverTimeUnix !== null &&
      candidate.serverTimeUnix > current.serverTimeUnix;
    if (
      !strictlyNewerServerTime &&
      candidate.startedAt !== null &&
      current.startedAt !== null &&
      candidate.startedAt < current.startedAt
    ) {
      return { accept: false, instanceChanged: false };
    }
    return { accept: true, instanceChanged: true };
  }

  // R4-P2-06: Within the same instance, monotonic snapshot_seq is strictly authoritative,
  // ignoring equal-second server_time_unix ties and local wall-clock receipt time.
  if (candidate.snapshotSeq !== null && current.snapshotSeq !== null) {
    if (candidate.snapshotSeq < current.snapshotSeq) {
      return { accept: false, instanceChanged: false };
    }
    if (candidate.snapshotSeq > current.snapshotSeq) {
      return { accept: true, instanceChanged: false };
    }
    if (
      candidate.startedAt !== null &&
      current.startedAt !== null &&
      candidate.startedAt < current.startedAt
    ) {
      return { accept: false, instanceChanged: false };
    }
    return { accept: true, instanceChanged: false };
  }

  // Fallback when snapshot_seq is absent on either side (legacy server compatibility):
  // 1. Strictly older server_time_unix is always rejected.
  if (isServerTimestampOlder(candidate.serverTimeUnix ?? undefined, current.serverTimeUnix)) {
    return { accept: false, instanceChanged: false };
  }
  // 2. Strictly newer server_time_unix is always accepted.
  if (
    candidate.serverTimeUnix !== null &&
    current.serverTimeUnix !== null &&
    candidate.serverTimeUnix > current.serverTimeUnix
  ) {
    return { accept: true, instanceChanged: false };
  }
  // 3. Equal or absent server_time_unix -> order by request-start timestamp (startedAt).
  if (
    candidate.startedAt !== null &&
    current.startedAt !== null &&
    candidate.startedAt < current.startedAt
  ) {
    return { accept: false, instanceChanged: false };
  }
  return { accept: true, instanceChanged: false };
}

export function advanceSnapshotCursor(
  current: SnapshotOrderCursor | null,
  candidate: SnapshotOrderCursor,
  resetOnReplace = false,
): SnapshotOrderCursor {
  const instanceChanged =
    current !== null &&
    current.instanceId !== null &&
    candidate.instanceId !== null &&
    candidate.instanceId !== current.instanceId;
  if (!current || resetOnReplace || instanceChanged) {
    return { ...candidate };
  }
  return {
    instanceId: candidate.instanceId ?? current.instanceId,
    snapshotSeq:
      candidate.snapshotSeq !== null
        ? Math.max(current.snapshotSeq ?? 0, candidate.snapshotSeq)
        : current.snapshotSeq,
    serverTimeUnix:
      candidate.serverTimeUnix !== null
        ? Math.max(current.serverTimeUnix ?? 0, candidate.serverTimeUnix)
        : current.serverTimeUnix,
    startedAt:
      candidate.startedAt !== null
        ? Math.max(current.startedAt ?? -Infinity, candidate.startedAt)
        : current.startedAt,
  };
}

const DEFAULT_RUNTIME: RuntimeContextValue = {
  isProvided: false,
  connection: 'online',
  lastUpdatedAt: null,
  healthFetchedAt: null,
  logsSnapshotFetchedAt: null,
  activeDataSource: null,
  compiler: 'local_only',
  policy: 'active',
  strategyPreset: 'balanced',
  stale: false,
  staleSeconds: 0,
  error: null,
  health: null,
  logsSnapshot: null,
  isOffline: false,
  reconnecting: false,
  authRevision: 0,
  refreshHealth: async () => true,
  reconnect: async () => true,
  syncFromLogsSnapshot: () => true,
  patchRuntimePolicy: () => {},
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
  const [logsSnapshot, setLogsSnapshot] = useState<ProxyLogsResponse | null>(null);
  const [connection, setConnection] = useState<ConnectionState>(
    initialHealth ? deriveConnectionFromHealth(initialHealth) : 'connecting',
  );
  const initialNow = initialHealth ? Date.now() : null;
  const [lastUpdatedAt, setLastUpdatedAt] = useState<number | null>(initialNow);
  const [healthFetchedAt, setHealthFetchedAt] = useState<number | null>(initialNow);
  const [logsSnapshotFetchedAt, setLogsSnapshotFetchedAt] = useState<number | null>(null);
  const [activeDataSource, setActiveDataSource] = useState<RuntimeDataSource>(initialHealth ? 'health' : null);
  const [staleSeconds, setStaleSeconds] = useState<number>(0);
  const [error, setError] = useState<string | null>(null);
  const [reconnecting, setReconnecting] = useState(false);
  const [authRevision, setAuthRevision] = useState(0);

  const healthAbortRef = useRef<AbortController | null>(null);
  const seqRef = useRef(0);
  const lastUpdatedAtRef = useRef<number | null>(lastUpdatedAt);
  lastUpdatedAtRef.current = lastUpdatedAt;
  const lastAcceptedCursorRef = useRef<SnapshotOrderCursor | null>(
    initialHealth ? extractSnapshotCursor(initialHealth, initialNow) : null,
  );
  const retiredInstancesRef = useRef<Set<string>>(new Set());
  const healthRef = useRef<HealthResponse | null>(health);
  healthRef.current = health;
  const logsSnapshotRef = useRef<ProxyLogsResponse | null>(logsSnapshot);
  logsSnapshotRef.current = logsSnapshot;
  const connectionRef = useRef<ConnectionState>(connection);
  connectionRef.current = connection;

  const refreshHealth = useCallback(async (): Promise<boolean> => {
    healthAbortRef.current?.abort();
    const controller = new AbortController();
    healthAbortRef.current = controller;
    const seq = ++seqRef.current;
    const startedAt = Date.now();

    try {
      const data = await apiClient.healthz(controller.signal);
      if (controller.signal.aborted || seq !== seqRef.current) return false;
      const wasOffline = connectionRef.current === 'offline';
      const candidate = extractSnapshotCursor(data, startedAt);
      const prevCursor = lastAcceptedCursorRef.current;
      // A-P2-07 / R4-P2-06 / R5-P2-05: Single acceptance authority — reject retired instances,
      // order within an instance by snapshot_seq, and prevent retired-instance swap-back.
      const decision = wasOffline
        ? candidate.instanceId !== null && retiredInstancesRef.current.has(candidate.instanceId)
          ? { accept: false, instanceChanged: false }
          : {
              accept: true,
              instanceChanged:
                prevCursor !== null &&
                prevCursor.instanceId !== null &&
                candidate.instanceId !== null &&
                candidate.instanceId !== prevCursor.instanceId,
            }
        : shouldAcceptSnapshot(candidate, prevCursor, retiredInstancesRef.current);
      if (!decision.accept) {
        return false;
      }
      if (decision.instanceChanged && prevCursor?.instanceId) {
        recordRetiredInstance(retiredInstancesRef.current, prevCursor.instanceId);
      }
      const receivedAt = Date.now();
      const nextConn = deriveConnectionFromHealth(data);
      lastAcceptedCursorRef.current = advanceSnapshotCursor(
        prevCursor,
        candidate,
        wasOffline || decision.instanceChanged,
      );
      healthRef.current = data;
      connectionRef.current = nextConn;
      lastUpdatedAtRef.current = receivedAt;
      setHealth(data);
      setConnection(nextConn);
      setHealthFetchedAt(startedAt);
      setActiveDataSource('health');
      setLastUpdatedAt(receivedAt);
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

  const syncFromLogsSnapshot = useCallback((snapshot: ProxyLogsResponse, startedAt?: number): boolean => {
    // Authoritative P1-02 / A-P2-07 guard: once /healthz or a network failure marks the server offline,
    // an older in-flight /api/logs response resolving slightly later must NEVER flip the UI
    // back to "online". Only a fresh /healthz check (refreshHealth / reconnect) recovers from offline.
    if (connectionRef.current === 'offline') {
      return false;
    }
    const effectiveStartedAt =
      typeof startedAt === 'number' && Number.isFinite(startedAt) ? startedAt : Date.now();
    const candidate = extractSnapshotCursor(snapshot, effectiveStartedAt);
    const prevCursor = lastAcceptedCursorRef.current;
    const decision = shouldAcceptSnapshot(candidate, prevCursor, retiredInstancesRef.current);
    if (!decision.accept) {
      return false;
    }

    const prev = healthRef.current;

    const next: HealthResponse = prev
      ? {
          ...prev,
          instance_id: snapshot.instance_id ?? prev.instance_id,
          snapshot_seq: decision.instanceChanged
            ? snapshot.snapshot_seq
            : (snapshot.snapshot_seq ?? prev.snapshot_seq),
          server_time_unix: snapshot.server_time_unix ?? prev.server_time_unix,
          compiler_status: snapshot.compiler_status ?? prev.compiler_status,
          proxy_mode: snapshot.proxy_mode ?? snapshot.proxy_speed?.proxy_mode ?? prev.proxy_mode,
          policy_mode: snapshot.policy_mode ?? snapshot.proxy_mode ?? prev.policy_mode,
          experiment_state: snapshot.experiment_state ?? snapshot.dry_run_lab?.experiment_state ?? prev.experiment_state,
          strategy_preset: snapshot.strategy_preset ?? prev.strategy_preset,
          configured_preset: snapshot.configured_preset ?? prev.configured_preset,
          effective_policy: snapshot.effective_policy ?? prev.effective_policy,
          override_sources: snapshot.override_sources ?? prev.override_sources,
          policy_revision: snapshot.policy_revision ?? prev.policy_revision,
          persistence_health: snapshot.persistence_health ?? prev.persistence_health,
          circuit: snapshot.circuit ?? prev.circuit,
          concurrency: snapshot.concurrency ?? prev.concurrency,
          adaptive_concurrency: snapshot.adaptive_concurrency ?? prev.adaptive_concurrency,
          proxy_speed: snapshot.proxy_speed ?? prev.proxy_speed,
          metrics: snapshot.metrics ?? prev.metrics,
          roi: snapshot.roi ?? prev.roi,
          session_roi: snapshot.session_roi ?? prev.session_roi,
          ledger_roi: snapshot.ledger_roi ?? prev.ledger_roi,
          breakdown: snapshot.breakdown ?? prev.breakdown,
          dry_run_lab: snapshot.dry_run_lab ?? prev.dry_run_lab,
          upstream_profile: snapshot.setup?.upstream_profile ?? prev.upstream_profile,
          compiler_profile: snapshot.setup?.compiler_profile ?? prev.compiler_profile,
        }
      : {
          status: 'ok',
          version: '',
          instance_id: snapshot.instance_id,
          snapshot_seq: snapshot.snapshot_seq,
          server_time_unix: snapshot.server_time_unix,
          compiler_status: snapshot.compiler_status,
          proxy_mode: snapshot.proxy_mode ?? snapshot.proxy_speed?.proxy_mode,
          policy_mode: snapshot.policy_mode ?? snapshot.proxy_mode,
          experiment_state: snapshot.experiment_state ?? snapshot.dry_run_lab?.experiment_state,
          strategy_preset: snapshot.strategy_preset,
          configured_preset: snapshot.configured_preset,
          effective_policy: snapshot.effective_policy,
          override_sources: snapshot.override_sources,
          policy_revision: snapshot.policy_revision,
          persistence_health: snapshot.persistence_health,
          circuit: snapshot.circuit,
          concurrency: snapshot.concurrency,
          adaptive_concurrency: snapshot.adaptive_concurrency,
          proxy_speed: snapshot.proxy_speed,
          metrics: snapshot.metrics,
          roi: snapshot.roi,
          session_roi: snapshot.session_roi,
          ledger_roi: snapshot.ledger_roi,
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

    if (decision.instanceChanged && prevCursor?.instanceId) {
      recordRetiredInstance(retiredInstancesRef.current, prevCursor.instanceId);
    }
    const receivedAt = Date.now();
    lastAcceptedCursorRef.current = advanceSnapshotCursor(
      prevCursor,
      candidate,
      decision.instanceChanged,
    );
    const nextConn = deriveConnectionFromHealth(next);
    healthRef.current = next;
    logsSnapshotRef.current = snapshot;
    lastUpdatedAtRef.current = receivedAt;
    connectionRef.current = nextConn;
    setLogsSnapshot(snapshot);
    setLogsSnapshotFetchedAt(effectiveStartedAt);
    setActiveDataSource('logs');
    setLastUpdatedAt(receivedAt);
    setStaleSeconds(0);
    setError(null);
    setHealth(next);
    setConnection((curr) => (curr === 'offline' ? curr : nextConn));
    return true;
  }, []);

  const patchRuntimePolicy = useCallback((patch: RuntimePolicyOptimisticPatch) => {
    const prevHealth = healthRef.current;
    if (prevHealth) {
      const nextHealth: HealthResponse = {
        ...prevHealth,
        ...patch,
      };
      healthRef.current = nextHealth;
      setHealth(nextHealth);
    }
    const prevSnap = logsSnapshotRef.current;
    if (prevSnap) {
      const nextSnap: ProxyLogsResponse = {
        ...prevSnap,
        ...patch,
      };
      logsSnapshotRef.current = nextSnap;
      setLogsSnapshot(nextSnap);
    }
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
      healthFetchedAt,
      logsSnapshotFetchedAt,
      activeDataSource,
      compiler,
      policy,
      strategyPreset,
      stale,
      staleSeconds,
      error,
      health,
      logsSnapshot,
      isOffline,
      reconnecting,
      authRevision,
      refreshHealth,
      reconnect,
      syncFromLogsSnapshot,
      patchRuntimePolicy,
      reportConnectivityFailure,
      bumpAuthRevision,
    }),
    [
      activeDataSource,
      authRevision,
      bumpAuthRevision,
      compiler,
      connection,
      error,
      health,
      healthFetchedAt,
      isOffline,
      lastUpdatedAt,
      logsSnapshot,
      logsSnapshotFetchedAt,
      patchRuntimePolicy,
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
