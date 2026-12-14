import type {
  CompilerRuntimeStatus,
  HealthResponse,
  PolicyMode,
  ProxyLogsResponse,
  StrategyPresetId,
} from '../api/types';

export type ConnectionState = 'connecting' | 'online' | 'degraded' | 'offline';
export type RuntimeDataSource = 'health' | 'logs' | null;

export interface RuntimeState {
  connection: ConnectionState;
  lastUpdatedAt: number | null;
  healthFetchedAt: number | null;
  logsSnapshotFetchedAt: number | null;
  activeDataSource: RuntimeDataSource;
  compiler: CompilerRuntimeStatus;
  policy: PolicyMode;
  strategyPreset: StrategyPresetId;
  stale: boolean;
  staleSeconds: number;
  error: string | null;
  health: HealthResponse | null;
  logsSnapshot: ProxyLogsResponse | null;
}

export function deriveCompilerStatus(health: HealthResponse | null): CompilerRuntimeStatus {
  if (!health) return 'unconfigured';
  if (health.circuit?.state === 'OPEN') return 'circuit_open';
  const explicit = health.compiler_status;
  if (
    explicit === 'ready' ||
    explicit === 'local_only' ||
    explicit === 'unconfigured' ||
    explicit === 'circuit_open'
  ) {
    return explicit;
  }
  if (health.strategy_preset === 'local_only') return 'local_only';
  if (health.compiler_profile) {
    return health.compiler_profile.configured ? 'ready' : 'local_only';
  }
  if (health.profile?.model) return 'ready';
  return 'local_only';
}

export function derivePolicyMode(health: HealthResponse | null): PolicyMode {
  if (!health) return 'active';
  const explicit = health.proxy_mode ?? health.proxy_speed?.proxy_mode ?? health.policy_mode;
  if (explicit === 'dry_run') return 'dry_run';
  if (explicit === 'passthrough') return 'passthrough';
  if (explicit === 'active') return 'active';
  if (health.proxy_speed?.dry_run) {
    return 'dry_run';
  }
  return 'active';
}

export function deriveStrategyPreset(health: HealthResponse | null): StrategyPresetId {
  const raw = health?.strategy_preset;
  if (raw === 'local_only' || raw === 'instant' || raw === 'balanced' || raw === 'custom') {
    return raw;
  }
  if (health?.proxy_speed && health.proxy_speed.local_fast_path && !health.compiler_profile?.configured && !health.profile?.model) {
    return 'local_only';
  }
  return 'balanced';
}

export function deriveConnectionFromHealth(health: HealthResponse): ConnectionState {
  if (health.circuit?.state === 'OPEN' || health.circuit?.state === 'HALF-OPEN') {
    return 'degraded';
  }
  if (health.status && health.status !== 'ok') {
    return 'degraded';
  }
  return 'online';
}
