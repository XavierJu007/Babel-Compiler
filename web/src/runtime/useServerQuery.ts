import { useCallback, useEffect, useRef, useState } from 'react';
import { BabelApiError } from '../api/client';
import { useLowPower } from './LowPowerContext';
import { isLikelyNetworkFailure, useRuntime } from './RuntimeContext';

export interface UseServerQueryOptions<T> {
  queryFn: (signal: AbortSignal) => Promise<T>;
  deps?: readonly unknown[];
  enabled?: boolean;
  pollIntervalMs?: number;
  paused?: boolean;
  onSuccess?: (data: T) => void;
  reportOfflineOnNetworkError?: boolean;
}

export interface UseServerQueryResult<T> {
  data: T | null;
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
 */
export function useServerQuery<T>({
  queryFn,
  deps = [],
  enabled = true,
  pollIntervalMs = 0,
  paused = false,
  onSuccess,
  reportOfflineOnNetworkError = true,
}: UseServerQueryOptions<T>): UseServerQueryResult<T> {
  const { lowPower } = useLowPower();
  const { isOffline, reportConnectivityFailure } = useRuntime();

  const [data, setData] = useState<T | null>(null);
  const [loading, setLoading] = useState<boolean>(enabled);
  const [refreshing, setRefreshing] = useState<boolean>(false);
  const [error, setError] = useState<string | null>(null);
  const [isAuthError, setIsAuthError] = useState<boolean>(false);
  const [lastUpdatedAt, setLastUpdatedAt] = useState<number | null>(null);

  const queryFnRef = useRef(queryFn);
  queryFnRef.current = queryFn;
  const onSuccessRef = useRef(onSuccess);
  onSuccessRef.current = onSuccess;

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
      inFlightRef.current = true;

      if (!silent) {
        if (!hasDataRef.current) setLoading(true);
        else setRefreshing(true);
      }

      try {
        const res = await queryFnRef.current(controller.signal);
        if (seq !== seqRef.current || controller.signal.aborted) return null;
        setData(res);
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
  }, [enabled, refetch, ...deps]);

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

  return {
    data,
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
