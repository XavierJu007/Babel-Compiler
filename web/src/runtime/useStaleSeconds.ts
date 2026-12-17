import { useEffect, useState } from 'react';
import { useLowPower } from './LowPowerContext';

export function computeStaleSeconds(lastUpdatedAt: number | null, now = Date.now()): number {
  if (lastUpdatedAt === null) return 0;
  return Math.max(0, Math.floor((now - lastUpdatedAt) / 1000));
}

export function useStaleSeconds(lastUpdatedAt: number | null, isOffline: boolean): number {
  const { lowPower } = useLowPower();
  const [staleSeconds, setStaleSeconds] = useState<number>(() => computeStaleSeconds(lastUpdatedAt));

  useEffect(() => {
    setStaleSeconds(computeStaleSeconds(lastUpdatedAt));
    if (lastUpdatedAt === null) return undefined;

    const tickMs = isOffline ? 1000 : lowPower ? 10000 : 5000;
    const update = () => {
      if (typeof document !== 'undefined' && document.hidden) return;
      setStaleSeconds(computeStaleSeconds(lastUpdatedAt));
    };

    const timer = window.setInterval(update, tickMs);
    const onVisibilityChange = () => {
      if (typeof document !== 'undefined' && !document.hidden) {
        setStaleSeconds(computeStaleSeconds(lastUpdatedAt));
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
  }, [isOffline, lastUpdatedAt, lowPower]);

  return staleSeconds;
}
