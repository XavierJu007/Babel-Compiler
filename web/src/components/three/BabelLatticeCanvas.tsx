import React, { Component, Suspense, lazy, useEffect, useState } from 'react';
import type { ResolvedTheme } from '../../api/types';

export interface BabelLatticeCanvasProps {
  theme: ResolvedTheme;
  className?: string;
}

interface ErrorBoundaryState {
  hasError: boolean;
}

class LatticeErrorBoundary extends Component<
  { fallback: React.ReactNode; children: React.ReactNode },
  ErrorBoundaryState
> {
  state: ErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): ErrorBoundaryState {
    return { hasError: true };
  }

  render() {
    if (this.state.hasError) {
      return this.props.fallback;
    }
    return this.props.children;
  }
}

const LazyThreeLatticeScene = lazy(() => import('./BabelLatticeScene'));

function StaticLatticeFallback({ theme, className = '' }: BabelLatticeCanvasProps) {
  const strokePrimary =
    theme === 'light'
      ? 'rgba(47, 69, 197, 0.22)'
      : theme === 'dark'
        ? 'rgba(94, 106, 210, 0.25)'
        : 'rgba(108, 140, 255, 0.24)';
  const strokeSecondary =
    theme === 'light'
      ? 'rgba(20, 20, 19, 0.08)'
      : theme === 'dark'
        ? 'rgba(255, 255, 255, 0.06)'
        : 'rgba(56, 217, 245, 0.16)';

  return (
    <svg
      viewBox="0 0 640 240"
      className={`pointer-events-none h-full w-full select-none ${className}`.trim()}
      fill="none"
      aria-hidden="true"
      data-lattice-mode="static-fallback"
    >
      <g stroke={strokeSecondary} strokeWidth="1">
        <line x1="80" y1="210" x2="560" y2="210" />
        <line x1="130" y1="168" x2="510" y2="168" />
        <line x1="185" y1="126" x2="455" y2="126" />
        <line x1="235" y1="84" x2="405" y2="84" />
        <line x1="280" y1="42" x2="360" y2="42" />
      </g>
      <g stroke={strokePrimary} strokeWidth="1">
        <polygon points="100,210 540,210 490,168 150,168" />
        <polygon points="150,168 490,168 440,126 200,126" />
        <polygon points="200,126 440,126 390,84 250,84" />
        <polygon points="250,84 390,84 350,42 290,42" />
        <line x1="320" y1="18" x2="320" y2="210" strokeDasharray="3 3" />
      </g>
    </svg>
  );
}

function canUseWebGL(): boolean {
  if (typeof window === 'undefined' || typeof document === 'undefined') return false;
  if (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) return false;
  try {
    const canvas = document.createElement('canvas');
    return Boolean(canvas.getContext('webgl2') || canvas.getContext('webgl'));
  } catch {
    return false;
  }
}

export default function BabelLatticeCanvas({ theme, className = '' }: BabelLatticeCanvasProps) {
  const [webglSupported, setWebglSupported] = useState(false);

  useEffect(() => {
    setWebglSupported(canUseWebGL());
  }, []);

  const fallback = <StaticLatticeFallback theme={theme} className={className} />;

  if (!webglSupported) {
    return fallback;
  }

  return (
    <div className="pointer-events-none h-full w-full" aria-hidden="true">
      <LatticeErrorBoundary fallback={fallback}>
        <Suspense fallback={fallback}>
          <LazyThreeLatticeScene theme={theme} className={className} />
        </Suspense>
      </LatticeErrorBoundary>
    </div>
  );
}
