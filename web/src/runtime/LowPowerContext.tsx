import React, { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';

export const LOW_POWER_STORAGE_KEY = 'babel_low_power_mode';

export interface LowPowerContextValue {
  lowPower: boolean;
  systemReducedMotion: boolean;
  setLowPower: (next: boolean) => void;
  toggleLowPower: () => void;
}

const LowPowerContext = createContext<LowPowerContextValue>({
  lowPower: false,
  systemReducedMotion: false,
  setLowPower: () => {},
  toggleLowPower: () => {},
});

function readSystemReducedMotion(): boolean {
  if (typeof window === 'undefined' || !window.matchMedia) return false;
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
}

function readStoredLowPower(): boolean | null {
  try {
    const raw = localStorage.getItem(LOW_POWER_STORAGE_KEY);
    if (raw === '1') return true;
    if (raw === '0') return false;
  } catch {
    // Ignore storage read failures in private mode.
  }
  return null;
}

export function LowPowerProvider({ children }: { children: React.ReactNode }) {
  const [systemReducedMotion, setSystemReducedMotion] = useState<boolean>(readSystemReducedMotion);
  const [storedPref, setStoredPref] = useState<boolean | null>(readStoredLowPower);

  const lowPower = storedPref ?? systemReducedMotion;

  useEffect(() => {
    if (typeof document !== 'undefined') {
      document.documentElement.setAttribute('data-low-power', lowPower ? 'true' : 'false');
    }
  }, [lowPower]);

  useEffect(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return undefined;
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)');
    const onChange = () => setSystemReducedMotion(mql.matches);
    mql.addEventListener?.('change', onChange);
    return () => mql.removeEventListener?.('change', onChange);
  }, []);

  const setLowPower = useCallback((next: boolean) => {
    setStoredPref(next);
    try {
      localStorage.setItem(LOW_POWER_STORAGE_KEY, next ? '1' : '0');
    } catch {
      // Ignore storage write failures.
    }
  }, []);

  const toggleLowPower = useCallback(() => {
    setLowPower(!lowPower);
  }, [lowPower, setLowPower]);

  const value = useMemo<LowPowerContextValue>(
    () => ({ lowPower, systemReducedMotion, setLowPower, toggleLowPower }),
    [lowPower, systemReducedMotion, setLowPower, toggleLowPower],
  );

  return <LowPowerContext.Provider value={value}>{children}</LowPowerContext.Provider>;
}

export function useLowPower(): LowPowerContextValue {
  return useContext(LowPowerContext);
}
