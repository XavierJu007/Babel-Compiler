import React, { Component, Suspense, lazy, useEffect, useState } from 'react';
import type { ResolvedTheme } from '../../api/types';

export interface BabelLatticeCanvasProps {
  theme: ResolvedTheme;
  className?: string;
  interactive?: boolean;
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

function StaticLatticeFallback({
  theme,
  className = '',
  interactive = false,
}: BabelLatticeCanvasProps) {
  const strokePrimary =
    theme === 'light'
      ? 'rgba(47, 69, 197, 0.24)'
      : theme === 'dark'
        ? 'rgba(94, 106, 210, 0.26)'
        : 'rgba(108, 140, 255, 0.25)';
  const strokeSecondary =
    theme === 'light'
      ? 'rgba(15, 107, 61, 0.28)'
      : theme === 'dark'
        ? 'rgba(39, 166, 68, 0.30)'
        : 'rgba(56, 217, 245, 0.24)';
  const losslessColor = theme === 'light' ? '#0f6b3d' : theme === 'dark' ? '#27a644' : '#38d9f5';
  const llmColor = theme === 'light' ? '#2f45c5' : theme === 'dark' ? '#5e6ad2' : '#6c8cff';

  return (
    <svg
      viewBox="0 0 640 240"
      className={`pointer-events-none h-full w-full select-none transition-opacity duration-300 ${className}`.trim()}
      fill="none"
      aria-hidden={interactive ? undefined : true}
      aria-label={interactive ? 'Babel 语义晶格静态视图' : undefined}
      data-lattice-mode="static-fallback"
      data-lattice-interactive={interactive ? 'true' : 'false'}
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
      {/* Dual-color lossless vs LLM node markers + inspection ring */}
      <g>
        <circle cx="200" cy="126" r="9" stroke={losslessColor} strokeWidth="1" strokeDasharray="2 2" opacity="0.7" />
        <rect x="197.5" y="123.5" width="5" height="5" fill={losslessColor} />
        <rect x="437.5" y="123.5" width="5" height="5" fill={llmColor} />
        <rect x="287.5" y="39.5" width="5" height="5" fill={llmColor} />
        <rect x="347.5" y="39.5" width="5" height="5" fill={losslessColor} />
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

export default function BabelLatticeCanvas({
  theme,
  className = '',
  interactive = false,
}: BabelLatticeCanvasProps) {
  const [webglSupported, setWebglSupported] = useState(false);

  useEffect(() => {
    setWebglSupported(canUseWebGL());
    if (typeof window === 'undefined' || !window.matchMedia) return undefined;
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)');
    const onChange = () => setWebglSupported(canUseWebGL());
    mql.addEventListener?.('change', onChange);
    return () => mql.removeEventListener?.('change', onChange);
  }, []);

  const fallback = <StaticLatticeFallback theme={theme} className={className} interactive={interactive} />;

  if (!webglSupported) {
    return fallback;
  }

  return (
    <div
      className={`${interactive ? 'pointer-events-auto' : 'pointer-events-none'} h-full w-full`}
      aria-hidden={interactive ? undefined : true}
    >
      <LatticeErrorBoundary fallback={fallback}>
        <Suspense fallback={fallback}>
          <LazyThreeLatticeScene theme={theme} className={className} interactive={interactive} />
        </Suspense>
      </LatticeErrorBoundary>
    </div>
  );
}
