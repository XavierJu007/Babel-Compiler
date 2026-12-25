import React, { Component, Suspense, lazy, useEffect, useState } from 'react';
import type { ResolvedTheme } from '../../api/types';

export interface BabelLatticeCanvasProps {
  theme: ResolvedTheme;
  className?: string;
  interactive?: boolean;
  enable3D?: boolean;
  compressionRatioPct?: number;
  origTokens?: number;
  sentTokens?: number;
  requestsTotal?: number;
  adoptedTotal?: number;
  fastPathTotal?: number;
  circuitState?: string;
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

/**
 * Low-power, data-driven static SVG visualization of prompt compression:
 * Dense left nodes (original tokens) -> Contracted center -> Sparse right nodes (actual sent tokens)
 */
function StaticCompressionLattice({
  theme,
  className = '',
  interactive = false,
  compressionRatioPct = 0,
  origTokens = 0,
  sentTokens = 0,
  requestsTotal = 0,
  adoptedTotal = 0,
  fastPathTotal = 0,
  circuitState = 'CLOSED',
}: BabelLatticeCanvasProps) {
  const strokePrimary =
    theme === 'light'
      ? 'rgba(47, 69, 197, 0.28)'
      : theme === 'dark'
        ? 'rgba(94, 106, 210, 0.34)'
        : 'rgba(108, 140, 255, 0.32)';
  const losslessColor = theme === 'light' ? '#0f6b3d' : theme === 'dark' ? '#2eb44d' : '#34d399';
  const llmColor = theme === 'light' ? '#2f45c5' : theme === 'dark' ? '#8c96ff' : '#6c8cff';

  const normalizedCircuit = String(circuitState || 'CLOSED').toUpperCase();
  const isCircuitDegraded = normalizedCircuit !== 'CLOSED';
  const coreColor = isCircuitDegraded
    ? normalizedCircuit === 'HALF-OPEN'
      ? theme === 'light'
        ? '#8f4b04'
        : theme === 'dark'
          ? '#e5a00d'
          : '#f59e0b'
      : theme === 'light'
        ? '#9a3412'
        : theme === 'dark'
          ? '#f97316'
          : '#fb923c'
    : theme === 'light'
      ? '#0b6b7a'
      : theme === 'dark'
        ? '#38bdf8'
        : '#38d9f5';

  const safeFast = Number.isFinite(fastPathTotal) ? Math.max(0, fastPathTotal) : 0;
  const safeAdopted = Number.isFinite(adoptedTotal) ? Math.max(0, adoptedTotal) : 0;
  const losslessWeight = Math.max(0, Math.min(1, safeFast / Math.max(1, safeAdopted)));
  const ratio = Math.max(0, Math.min(85, Number.isFinite(compressionRatioPct) ? compressionRatioPct : 0));
  const retained =
    Number.isFinite(origTokens) && origTokens > 0 && Number.isFinite(sentTokens)
      ? Math.max(0.15, Math.min(1, sentTokens / origTokens))
      : 1 - ratio / 100;
  const rightNodeCount = Math.max(3, Math.min(9, Math.round(9 * retained)));
  const losslessEdgeCount = Math.round(rightNodeCount * losslessWeight);

  const leftYs = [34, 56, 78, 100, 122, 144, 166, 188, 210];
  const centerYs = [92, 112, 132, 152];
  const rightStep = rightNodeCount > 1 ? 150 / (rightNodeCount - 1) : 0;
  const rightYs = Array.from({ length: rightNodeCount }, (_, i) =>
    rightNodeCount === 1 ? 122 : 47 + i * rightStep,
  );

  return (
    <svg
      viewBox="0 0 640 244"
      className={`pointer-events-none h-full w-full select-none ${className}`.trim()}
      fill="none"
      role="img"
      aria-label="Babel 语义晶格静态视图"
      data-lattice-mode="static-fallback"
      data-lattice-interactive={interactive ? 'true' : 'false'}
      data-circuit-state={normalizedCircuit}
      data-lossless-weight={losslessWeight.toFixed(2)}
      data-requests-total={String(requestsTotal)}
    >
      {/* Left dense original edges converging into compression waist */}
      <g stroke={strokePrimary} strokeWidth="1">
        {leftYs.map((ly, i) => {
          const cy = centerYs[i % centerYs.length];
          return <line key={`l-${i}`} x1="92" y1={ly} x2="320" y2={cy} />;
        })}
        {leftYs.map((ly, i) => {
          const cy = centerYs[(i + 1) % centerYs.length];
          return <line key={`l2-${i}`} x1="152" y1={ly} x2="320" y2={cy} opacity="0.6" />;
        })}
      </g>

      {/* Center waist expanding out to sparse actual sent nodes (weighted lossless vs LLM lanes) */}
      <g strokeWidth="1.25">
        {rightYs.map((ry, i) => {
          const cy = centerYs[i % centerYs.length];
          const isLossless =
            losslessEdgeCount >= rightNodeCount
              ? true
              : losslessEdgeCount <= 0
                ? false
                : Math.floor(((i + 1) * losslessEdgeCount) / rightNodeCount) >
                  Math.floor((i * losslessEdgeCount) / rightNodeCount);
          return (
            <line
              key={`r-${i}`}
              x1="320"
              y1={cy}
              x2="528"
              y2={ry}
              stroke={isLossless ? losslessColor : llmColor}
              opacity="0.48"
            />
          );
        })}
      </g>

      {/* Zone dividers */}
      <line x1="320" y1="24" x2="320" y2="218" stroke={coreColor} strokeWidth="1" strokeDasharray="3 3" opacity="0.55" />

      {/* Left dense nodes (original tokens) */}
      <g>
        {leftYs.map((ly, i) => (
          <g key={`ln-${i}`}>
            <rect x="89" y={ly - 3} width="6" height="6" rx="1" fill={llmColor} opacity="0.88" />
            {i % 2 === 0 && (
              <rect x="149" y={ly - 2.5} width="5" height="5" rx="1" fill={llmColor} opacity="0.6" />
            )}
          </g>
        ))}
      </g>

      {/* Center compression core (amber/coral when circuitState !== CLOSED) */}
      <g data-testid="static-lattice-waist" data-waist-color={coreColor}>
        <rect x="302" y="76" width="36" height="92" rx="4" stroke={coreColor} strokeWidth="1.2" opacity="0.78" />
        {centerYs.map((cy, i) => (
          <rect key={`cn-${i}`} x="317" y={cy - 3} width="6" height="6" rx="1" fill={coreColor} />
        ))}
      </g>

      {/* Right sparse nodes (actual sent tokens) */}
      <g>
        {rightYs.map((ry, i) => {
          const isLossless =
            losslessEdgeCount >= rightNodeCount
              ? true
              : losslessEdgeCount <= 0
                ? false
                : Math.floor(((i + 1) * losslessEdgeCount) / rightNodeCount) >
                  Math.floor((i * losslessEdgeCount) / rightNodeCount);
          return (
            <rect
              key={`rn-${i}`}
              x="525"
              y={ry - 3.5}
              width="7"
              height="7"
              rx="1"
              fill={isLossless ? losslessColor : llmColor}
            />
          );
        })}
      </g>

      {/* Zone labels */}
      <text x="92" y="234" fill="var(--text-muted)" fontSize="12" fontFamily="var(--font-mono)">
        原始文本 Token（密集）
      </text>
      <text x="320" y="234" textAnchor="middle" fill={isCircuitDegraded ? coreColor : 'var(--text-secondary)'} fontSize="12" fontFamily="var(--font-mono)">
        {isCircuitDegraded
          ? `压缩核心 ${normalizedCircuit === 'HALF-OPEN' ? '熔断试探' : '熔断直通'}`
          : `压缩收敛 ${ratio > 0 ? `-${ratio.toFixed(1)}%` : '待机'}`}
      </text>
      <text x="540" y="234" textAnchor="end" fill="var(--text-muted)" fontSize="12" fontFamily="var(--font-mono)">
        实际发送 Token（稀疏）
      </text>
    </svg>
  );
}

function canUseWebGL(): boolean {
  if (typeof window === 'undefined' || typeof document === 'undefined') return false;
  if (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) return false;
  try {
    const canvas = document.createElement('canvas');
    const gl = canvas.getContext('webgl2') || canvas.getContext('webgl');
    if (!gl) return false;
    gl.getExtension('WEBGL_lose_context')?.loseContext();
    return true;
  } catch {
    return false;
  }
}

export default function BabelLatticeCanvas({
  theme,
  className = '',
  interactive = false,
  enable3D = false,
  compressionRatioPct = 0,
  origTokens = 0,
  sentTokens = 0,
  requestsTotal = 0,
  adoptedTotal = 0,
  fastPathTotal = 0,
  circuitState = 'CLOSED',
}: BabelLatticeCanvasProps) {
  const [webglSupported, setWebglSupported] = useState(false);

  useEffect(() => {
    if (!enable3D) {
      setWebglSupported(false);
      return undefined;
    }
    setWebglSupported(canUseWebGL());
    if (typeof window === 'undefined' || !window.matchMedia) return undefined;
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)');
    const onChange = () => setWebglSupported(canUseWebGL());
    mql.addEventListener?.('change', onChange);
    return () => mql.removeEventListener?.('change', onChange);
  }, [enable3D]);

  const fallback = (
    <StaticCompressionLattice
      theme={theme}
      className={className}
      interactive={interactive}
      compressionRatioPct={compressionRatioPct}
      origTokens={origTokens}
      sentTokens={sentTokens}
      requestsTotal={requestsTotal}
      adoptedTotal={adoptedTotal}
      fastPathTotal={fastPathTotal}
      circuitState={circuitState}
    />
  );

  // Never eagerly mount Three.js unless user explicitly opted into 3D mode.
  if (!enable3D || !webglSupported) {
    return fallback;
  }

  return (
    <div
      className={`${interactive ? 'pointer-events-auto' : 'pointer-events-none'} h-full w-full`}
      aria-hidden={interactive ? undefined : true}
    >
      <LatticeErrorBoundary fallback={fallback}>
        <Suspense fallback={fallback}>
          <LazyThreeLatticeScene
            theme={theme}
            className={className}
            interactive={interactive}
            compressionRatioPct={compressionRatioPct}
            requestsTotal={requestsTotal}
            adoptedTotal={adoptedTotal}
            fastPathTotal={fastPathTotal}
            circuitState={circuitState}
          />
        </Suspense>
      </LatticeErrorBoundary>
    </div>
  );
}
