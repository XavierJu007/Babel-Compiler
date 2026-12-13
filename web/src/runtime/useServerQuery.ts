import { useCallback, useEffect, useRef, useState } from 'react';
import { BabelApiError } from '../api/client';
import { useLowPower } from './LowPowerContext';
import { isLikelyNetworkFailure, useRuntime } from './RuntimeContext';

export type QueryKeyPart = string | number | boolean | null | undefined;
export type QueryKey = string | readonly QueryKeyPart[];

export function serializeQueryKey(key: QueryKey | undefined): string {
  if (key === undefined) return '';
  if (typeof key === 'string') return key;
  return JSON.stringify(key);
}

export interface QueryResultMeta {
  startedAt: number;
}

export interface UseServerQueryOptions<T, K extends QueryKey = QueryKey> {
  queryFn: (signal: AbortSignal) => Promise<T>;
  queryKey?: K;
  deps?: readonly unknown[];
  enabled?: boolean;
  pollIntervalMs?: number;
  paused?: boolean;
  acceptResult?: (data: T, meta: QueryResultMeta) => boolean;
  onSuccess?: (data: T) => void;
  reportOfflineOnNetworkError?: boolean;
}

export interface UseServerQueryResult<T, K extends QueryKey = QueryKey> {
  data: T | null;
  dataKey: K | null;
  requestedKey: K | null;
  isPreviousData: boolean;
  loading: boolean;
  refreshing: boolean;
  error: string | null;
  isAuthError: boolean;
  stale: boolean;
  lastUpdatedAt: number | null;
  refetch: (options?: { silent?: boolean }) => Promise<T | null>;
  setData: React.Dispatch<React.SetStateAction<T | null>>;
}

/**
 * Unified server-data query & visibility-aware polling lifecycle hook.
 * Eliminates duplicated AbortController, reqSeqRef, inFlight, and document.hidden boilerplate.
 * Supports explicit queryKey identity so callers never mislabel previous-key data during switches or failures.
 */
export function useServerQuery<T, K extends QueryKey = QueryKey>({
  queryFn,
  queryKey,
  deps = [],
  enabled = true,
  pollIntervalMs = 0,
  paused = false,
  acceptResult,
  onSuccess,
  reportOfflineOnNetworkError = true,
}: UseServerQueryOptions<T, K>): UseServerQueryResult<T, K> {
  const { lowPower } = useLowPower();
  const { isOffline, reportConnectivityFailure } = useRuntime();

  const requestedKey: K | null = queryKey !== undefined ? queryKey : null;
  const serializedRequestedKey = serializeQueryKey(queryKey);

  const [data, setData] = useState<T | null>(null);
  const [dataKey, setDataKey] = useState<K | null>(null);
  const [dataSerializedKey, setDataSerializedKey] = useState<string>('');
  const [loading, setLoading] = useState<boolean>(enabled);
  const [refreshing, setRefreshing] = useState<boolean>(false);
  const [error, setError] = useState<string | null>(null);
  const [isAuthError, setIsAuthError] = useState<boolean>(false);
  const [lastUpdatedAt, setLastUpdatedAt] = useState<number | null>(null);

  const queryFnRef = useRef(queryFn);
  queryFnRef.current = queryFn;
  const acceptResultRef = useRef(acceptResult);
  acceptResultRef.current = acceptResult;
  const onSuccessRef = useRef(onSuccess);
  onSuccessRef.current = onSuccess;
  const requestedKeyRef = useRef<K | null>(requestedKey);
  requestedKeyRef.current = requestedKey;
  const serializedRequestedKeyRef = useRef<string>(serializedRequestedKey);
  serializedRequestedKeyRef.current = serializedRequestedKey;

  const seqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);
  const inFlightRef = useRef(false);
  const hasDataRef = useRef(false);
  hasDataRef.current = data !== null;

  const refetch = useCallback(
    async ({ silent = false }: { silent?: boolean } = {}): Promise<T | null> => {
      if (silent && inFlightRef.current) return null;
      abortRef.current?.abort();
      const controller = new AbortController();
      abortRef.current = controller;
      const seq = ++seqRef.current;
      const targetKey = requestedKeyRef.current;
      const targetSerializedKey = serializedRequestedKeyRef.current;
      inFlightRef.current = true;

      if (!silent) {
        if (!hasDataRef.current) setLoading(true);
        else setRefreshing(true);
      }

      const startedAt = Date.now();
      try {
        const res = await queryFnRef.current(controller.signal);
        if (seq !== seqRef.current || controller.signal.aborted) return null;
        if (acceptResultRef.current && !acceptResultRef.current(res, { startedAt })) {
          return null;
        }
        setData(res);
        setDataKey(targetKey);
        setDataSerializedKey(targetSerializedKey);
        setError(null);
        setIsAuthError(false);
        setLastUpdatedAt(Date.now());
        onSuccessRef.current?.(res);
        return res;
      } catch (err) {
        if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
          return null;
        }
        if (seq !== seqRef.current) return null;
        const apiErr = err instanceof BabelApiError ? err : null;
        setIsAuthError(Boolean(apiErr?.authRequired));
        const msg = err instanceof Error ? err.message : '数据加载失败';
        setError(msg);
        if (reportOfflineOnNetworkError && isLikelyNetworkFailure(err)) {
          reportConnectivityFailure(msg);
        }
        return null;
      } finally {
        if (seq === seqRef.current) {
          inFlightRef.current = false;
          if (!controller.signal.aborted) {
            setLoading(false);
            setRefreshing(false);
          }
        }
      }
    },
    [reportConnectivityFailure, reportOfflineOnNetworkError],
  );

  useEffect(() => {
    if (!enabled) {
      setLoading(false);
      return undefined;
    }
    void refetch({ silent: false });
    return () => {
      abortRef.current?.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, refetch, serializedRequestedKey, ...deps]);

  useEffect(() => {
    if (!enabled || paused || pollIntervalMs <= 0) return undefined;
    const effectiveInterval = lowPower ? Math.max(pollIntervalMs * 2, 10000) : pollIntervalMs;

    const timer = window.setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void refetch({ silent: true });
    }, effectiveInterval);

    const onVisibilityChange = () => {
      if (typeof document !== 'undefined' && !document.hidden) {
        void refetch({ silent: true });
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
    };
  }, [enabled, lowPower, paused, pollIntervalMs, refetch]);

  const effectiveDataKey = data !== null ? dataKey : null;
  const isPreviousData =
    data !== null &&
    requestedKey !== null &&
    dataSerializedKey !== serializedRequestedKey;

  return {
    data,
    dataKey: effectiveDataKey,
    requestedKey,
    isPreviousData,
    loading,
    refreshing,
    error,
    isAuthError,
    stale: isOffline && data !== null,
    lastUpdatedAt,
    refetch,
    setData,
  };
}
