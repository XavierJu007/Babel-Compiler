import { useEffect, useMemo, useRef, useState } from 'react';
import { Canvas, useFrame } from '@react-three/fiber';
import * as THREE from 'three';
import type { ResolvedTheme } from '../../api/types';

export interface BabelLatticeSceneProps {
  theme: ResolvedTheme;
  className?: string;
  interactive?: boolean;
  compressionRatioPct?: number;
  paused?: boolean;
  requestsTotal?: number;
  adoptedTotal?: number;
  fastPathTotal?: number;
  circuitState?: string;
}

interface Palette {
  primary: string;
  secondary: string;
  node: string;
  lossless: string;
  llm: string;
  ring: string;
  waistWarn: string;
  waistOpen: string;
}

const THEME_PALETTES: Record<ResolvedTheme, Palette> = {
  night: {
    primary: '#6c8cff',
    secondary: '#38d9f5',
    node: '#b9a6ff',
    lossless: '#34d399',
    llm: '#6c8cff',
    ring: '#38d9f5',
    waistWarn: '#f59e0b',
    waistOpen: '#fb923c',
  },
  dark: {
    primary: '#5e6ad2',
    secondary: '#828fff',
    node: '#d0d6e0',
    lossless: '#27a644',
    llm: '#7a88ff',
    ring: '#7a88ff',
    waistWarn: '#e5a00d',
    waistOpen: '#f97316',
  },
  light: {
    primary: '#2f45c5',
    secondary: '#0b6b7a',
    node: '#141413',
    lossless: '#0f6b3d',
    llm: '#2f45c5',
    ring: '#2f45c5',
    waistWarn: '#8f4b04',
    waistOpen: '#9a3412',
  },
};

export function computeLosslessWeight(fastPathTotal: number, adoptedTotal: number): number {
  const safeFast = Number.isFinite(fastPathTotal) ? Math.max(0, fastPathTotal) : 0;
  const safeAdopted = Number.isFinite(adoptedTotal) ? Math.max(0, adoptedTotal) : 0;
  return Math.max(0, Math.min(1, safeFast / Math.max(1, safeAdopted)));
}

export function computeLaneLosslessAllocationFromCounts(
  laneCount: number,
  losslessCount: number,
): boolean[] {
  const count = Math.max(0, Math.floor(laneCount));
  if (count === 0) return [];
  const clamped = Math.max(0, Math.min(count, Math.round(losslessCount)));
  return Array.from({ length: count }, (_, idx) => {
    if (clamped <= 0) return false;
    if (clamped >= count) return true;
    return Math.floor(((idx + 1) * clamped) / count) > Math.floor((idx * clamped) / count);
  });
}

export function computeLaneLosslessAllocation(
  laneCount: number,
  fastPathTotal: number,
  adoptedTotal: number,
): boolean[] {
  const count = Math.max(0, Math.floor(laneCount));
  if (count === 0) return [];
  const weight = computeLosslessWeight(fastPathTotal, adoptedTotal);
  return computeLaneLosslessAllocationFromCounts(count, Math.round(count * weight));
}

export function computeQuantizedLatticeCounts(
  compressionRatioPct: number,
  fastPathTotal: number,
  adoptedTotal: number,
): {
  rightCount: number;
  losslessCount: number;
  losslessWeight: number;
  quantizedLosslessWeight: number;
} {
  const clampedRatio = Math.max(5, Math.min(85, Number.isFinite(compressionRatioPct) ? compressionRatioPct : 32));
  const retainedFactor = 1 - clampedRatio / 100;
  const rightCount = Math.max(4, Math.min(12, Math.round(14 * retainedFactor)));
  const losslessWeight = computeLosslessWeight(fastPathTotal, adoptedTotal);
  const losslessCount = Math.max(0, Math.min(rightCount, Math.round(rightCount * losslessWeight)));
  const quantizedLosslessWeight = rightCount > 0 ? losslessCount / rightCount : 0;
  return { rightCount, losslessCount, losslessWeight, quantizedLosslessWeight };
}

export function resolveCircuitWaistTint(
  theme: ResolvedTheme,
  circuitState?: string,
): { color: string; isDegraded: boolean; normalizedState: string } {
  const palette = THEME_PALETTES[theme];
  const normalizedState = String(circuitState || 'CLOSED').trim().toUpperCase() || 'CLOSED';
  if (normalizedState === 'CLOSED') {
    return { color: palette.secondary, isDegraded: false, normalizedState };
  }
  if (normalizedState === 'HALF-OPEN') {
    return { color: palette.waistWarn, isDegraded: true, normalizedState };
  }
  return { color: palette.waistOpen, isDegraded: true, normalizedState };
}

interface OrbitState {
  targetYaw: number;
  targetPitch: number;
  hoverX: number;
  hoverY: number;
  dragging: boolean;
}

function buildSegmentsGeometry(coords: number[]): THREE.BufferGeometry {
  const geometry = new THREE.BufferGeometry();
  geometry.setAttribute('position', new THREE.Float32BufferAttribute(coords, 3));
  return geometry;
}

export function useQuantizedLatticeResources({
  theme,
  compressionRatioPct,
  fastPathTotal,
  adoptedTotal,
  circuitState,
}: {
  theme: ResolvedTheme;
  compressionRatioPct: number;
  fastPathTotal: number;
  adoptedTotal: number;
  circuitState: string;
}) {
  const palette = THEME_PALETTES[theme];
  const lineOpacity = theme === 'light' ? 0.34 : 0.46;
  const waistTint = resolveCircuitWaistTint(theme, circuitState);
  const { rightCount, losslessCount, quantizedLosslessWeight } = computeQuantizedLatticeCounts(
    compressionRatioPct,
    fastPathTotal,
    adoptedTotal,
  );

  const {
    primaryGeometry,
    losslessGeometry,
    llmGeometry,
    waistGeometry,
    nodeData,
    lanes,
  } = useMemo(() => {
    const leftNodes: Array<[number, number, number]> = [];
    const centerNodes: Array<[number, number, number]> = [];
    const rightNodes: Array<[number, number, number]> = [];

    // Left dense cloud (18 nodes representing original prompt tokens)
    for (let ring = 0; ring < 2; ring++) {
      const x = -2.1 + ring * 0.55;
      const count = 9;
      const radius = ring === 0 ? 1.15 : 0.92;
      for (let i = 0; i < count; i++) {
        const a = (i / count) * Math.PI * 2 + ring * 0.35;
        leftNodes.push([x, Math.sin(a) * radius, Math.cos(a) * radius]);
      }
    }

    // Center contraction waist (6 core semantic-gate nodes)
    for (let i = 0; i < 6; i++) {
      const a = (i / 6) * Math.PI * 2;
      const waistRadius = 0.36;
      centerNodes.push([0, Math.sin(a) * waistRadius, Math.cos(a) * waistRadius]);
    }

    // Right sparse output cluster scaled by quantized retained node count (4..12 nodes)
    const rightRadius = 0.45 + 0.5 * (rightCount / 14);
    for (let i = 0; i < rightCount; i++) {
      const a = (i / rightCount) * Math.PI * 2 + 0.2;
      const x = 1.45 + (i % 2) * 0.55;
      rightNodes.push([x, Math.sin(a) * rightRadius, Math.cos(a) * rightRadius]);
    }

    const laneAllocation = computeLaneLosslessAllocationFromCounts(rightCount, losslessCount);

    const primaryCoords: number[] = [];
    const losslessCoords: number[] = [];
    const llmCoords: number[] = [];
    const waistCoords: number[] = [];
    const flowLanes: Array<{
      start: [number, number, number];
      mid: [number, number, number];
      end: [number, number, number];
      isLossless: boolean;
    }> = [];

    // Connect dense left nodes into center contraction waist
    leftNodes.forEach((ln, idx) => {
      const cn = centerNodes[idx % centerNodes.length];
      primaryCoords.push(ln[0], ln[1], ln[2], cn[0], cn[1], cn[2]);
      const nextLeft = leftNodes[(idx + 1) % leftNodes.length];
      if (Math.abs(ln[0] - nextLeft[0]) < 0.1) {
        primaryCoords.push(ln[0], ln[1], ln[2], nextLeft[0], nextLeft[1], nextLeft[2]);
      }
    });

    // Center contraction hexagon (tinted amber/coral when circuit !== CLOSED)
    for (let i = 0; i < centerNodes.length; i++) {
      const a = centerNodes[i];
      const b = centerNodes[(i + 1) % centerNodes.length];
      waistCoords.push(a[0], a[1], a[2], b[0], b[1], b[2]);
    }

    // Connect center waist out to sparse right nodes, weighted emerald (lossless) vs indigo (LLM)
    rightNodes.forEach((rn, idx) => {
      const cn = centerNodes[idx % centerNodes.length];
      const isLossless = Boolean(laneAllocation[idx]);
      const targetCoords = isLossless ? losslessCoords : llmCoords;
      targetCoords.push(cn[0], cn[1], cn[2], rn[0], rn[1], rn[2]);
      const ln = leftNodes[(idx * 2) % leftNodes.length];
      flowLanes.push({ start: ln, mid: cn, end: rn, isLossless });
    });

    const allNodes: Array<{
      pos: [number, number, number];
      zone: 'original' | 'compress' | 'sent';
      isLossless?: boolean;
    }> = [
      ...leftNodes.map((pos) => ({ pos, zone: 'original' as const })),
      ...centerNodes.map((pos) => ({ pos, zone: 'compress' as const })),
      ...rightNodes.map((pos, idx) => ({
        pos,
        zone: 'sent' as const,
        isLossless: Boolean(laneAllocation[idx]),
      })),
    ];

    return {
      primaryGeometry: buildSegmentsGeometry(primaryCoords),
      losslessGeometry: buildSegmentsGeometry(losslessCoords),
      llmGeometry: buildSegmentsGeometry(llmCoords),
      waistGeometry: buildSegmentsGeometry(waistCoords),
      nodeData: allNodes,
      lanes: flowLanes,
    };
  }, [rightCount, losslessCount]);

  useEffect(() => {
    return () => {
      primaryGeometry.dispose();
      losslessGeometry.dispose();
      llmGeometry.dispose();
      waistGeometry.dispose();
    };
  }, [llmGeometry, losslessGeometry, primaryGeometry, waistGeometry]);

  const { primaryMaterial, losslessMaterial, llmMaterial, waistMaterial } = useMemo(
    () => ({
      primaryMaterial: new THREE.LineBasicMaterial({
        color: palette.primary,
        transparent: true,
        opacity: lineOpacity * 0.85,
      }),
      losslessMaterial: new THREE.LineBasicMaterial({
        color: palette.lossless,
        transparent: true,
        opacity: lineOpacity,
      }),
      llmMaterial: new THREE.LineBasicMaterial({
        color: palette.llm,
        transparent: true,
        opacity: lineOpacity,
      }),
      waistMaterial: new THREE.LineBasicMaterial({
        color: waistTint.color,
        transparent: true,
        opacity: waistTint.isDegraded ? Math.min(0.95, lineOpacity + 0.35) : Math.min(0.85, lineOpacity + 0.2),
      }),
    }),
    [lineOpacity, palette.llm, palette.lossless, palette.primary, waistTint.color, waistTint.isDegraded],
  );

  useEffect(() => {
    losslessMaterial.opacity = Math.min(0.95, lineOpacity + quantizedLosslessWeight * 0.14);
    llmMaterial.opacity = Math.min(0.95, lineOpacity + (1 - quantizedLosslessWeight) * 0.14);
  }, [lineOpacity, llmMaterial, losslessMaterial, quantizedLosslessWeight]);

  useEffect(() => {
    return () => {
      primaryMaterial.dispose();
      losslessMaterial.dispose();
      llmMaterial.dispose();
      waistMaterial.dispose();
    };
  }, [llmMaterial, losslessMaterial, primaryMaterial, waistMaterial]);

  return {
    palette,
    lineOpacity,
    waistTint,
    rightCount,
    losslessCount,
    quantizedLosslessWeight,
    primaryGeometry,
    losslessGeometry,
    llmGeometry,
    waistGeometry,
    primaryMaterial,
    losslessMaterial,
    llmMaterial,
    waistMaterial,
    nodeData,
    lanes,
  };
}

/**
 * Data-driven 3-zone compression lattice:
 * Left dense nodes (original tokens) -> Contracted center waist (compression) -> Right sparse nodes (sent tokens)
 */
function CompressionFlowLattice({
  theme,
  interactive,
  compressionRatioPct,
  paused,
  requestsTotal,
  adoptedTotal,
  fastPathTotal,
  circuitState,
  orbitRef,
  inspectedIdx,
  onInspectNode,
}: {
  theme: ResolvedTheme;
  interactive: boolean;
  compressionRatioPct: number;
  paused: boolean;
  requestsTotal: number;
  adoptedTotal: number;
  fastPathTotal: number;
  circuitState: string;
  orbitRef: React.MutableRefObject<OrbitState>;
  inspectedIdx: number | null;
  onInspectNode: (idx: number | null) => void;
}) {
  const groupRef = useRef<THREE.Group>(null);
  const ringRef = useRef<THREE.Mesh>(null);
  const pulseRefs = useRef<Array<THREE.Mesh | null>>([]);
  const pulseMatRefs = useRef<Array<THREE.MeshBasicMaterial | null>>([]);
  const autoYawRef = useRef(0.18);
  const phaseRef = useRef(0);
  const prevRequestsRef = useRef(requestsTotal);
  const burstRef = useRef(0);
  const reducedMotionRef = useRef(
    typeof window !== 'undefined' &&
      Boolean(window.matchMedia?.('(prefers-reduced-motion: reduce)').matches),
  );

  useEffect(() => {
    if (typeof window === 'undefined' || !window.matchMedia) return undefined;
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)');
    reducedMotionRef.current = mql.matches;
    const onChange = (event: MediaQueryListEvent) => {
      reducedMotionRef.current = event.matches;
      if (event.matches) {
        burstRef.current = 0;
      }
    };
    mql.addEventListener?.('change', onChange);
    return () => mql.removeEventListener?.('change', onChange);
  }, []);

  useEffect(() => {
    if (requestsTotal > prevRequestsRef.current && !reducedMotionRef.current) {
      burstRef.current = 1;
    }
    prevRequestsRef.current = requestsTotal;
  }, [requestsTotal]);

  const {
    palette,
    lineOpacity,
    waistTint,
    quantizedLosslessWeight,
    primaryGeometry,
    losslessGeometry,
    llmGeometry,
    waistGeometry,
    primaryMaterial,
    losslessMaterial,
    llmMaterial,
    waistMaterial,
    nodeData,
    lanes,
  } = useQuantizedLatticeResources({
    theme,
    compressionRatioPct,
    fastPathTotal,
    adoptedTotal,
    circuitState,
  });

  useFrame((state, delta) => {
    if (paused || (typeof document !== 'undefined' && document.hidden)) return;
    const group = groupRef.current;
    if (!group) return;

    const orbit = orbitRef.current;
    const clampedDelta = Math.min(0.05, delta);
    const reducedMotion = reducedMotionRef.current;

    if (reducedMotion) {
      burstRef.current = 0;
    } else if (burstRef.current > 0) {
      burstRef.current = THREE.MathUtils.damp(burstRef.current, 0, 2.8, clampedDelta);
      if (burstRef.current < 0.005) {
        burstRef.current = 0;
      }
    }

    const burst = burstRef.current;

    if (!orbit.dragging && !reducedMotion) {
      autoYawRef.current += clampedDelta * (0.05 + burst * 0.08);
    }

    const desiredYaw = autoYawRef.current + (interactive ? orbit.targetYaw + orbit.hoverX * 0.25 : 0);
    const desiredPitch = 0.14 + (interactive ? orbit.targetPitch + orbit.hoverY * 0.15 : 0);
    group.rotation.y = THREE.MathUtils.damp(group.rotation.y, desiredYaw, 6, clampedDelta);
    group.rotation.x = THREE.MathUtils.damp(group.rotation.x, desiredPitch, 6, clampedDelta);

    // Accumulate phase smoothly so burst accelerates flow without phase discontinuity.
    if (!reducedMotion) {
      phaseRef.current += clampedDelta * (1 + burst * 2.4);
    }
    const flowClock = phaseRef.current;
    const pulseScale = 1 + burst * 0.45;
    const pulseOpacity = Math.min(1, 0.84 + burst * 0.16);

    losslessMaterial.opacity = Math.min(0.95, lineOpacity + quantizedLosslessWeight * 0.14 + burst * 0.22);
    llmMaterial.opacity = Math.min(0.95, lineOpacity + (1 - quantizedLosslessWeight) * 0.14 + burst * 0.22);
    waistMaterial.opacity = Math.min(
      0.98,
      (waistTint.isDegraded ? lineOpacity + 0.35 : lineOpacity + 0.2) + burst * 0.2,
    );

    const t = state.clock.getElapsedTime();
    lanes.forEach((lane, idx) => {
      const mesh = pulseRefs.current[idx];
      if (!mesh) return;
      const progress = (flowClock * (lane.isLossless ? 0.28 : 0.2) + idx / Math.max(1, lanes.length)) % 1;
      const p0 = progress < 0.5 ? lane.start : lane.mid;
      const p1 = progress < 0.5 ? lane.mid : lane.end;
      const localF = progress < 0.5 ? progress * 2 : (progress - 0.5) * 2;
      mesh.position.set(
        p0[0] + (p1[0] - p0[0]) * localF,
        p0[1] + (p1[1] - p0[1]) * localF,
        p0[2] + (p1[2] - p0[2]) * localF,
      );
      mesh.scale.setScalar(pulseScale);
      if (!reducedMotion) {
        mesh.rotation.y = flowClock * 1.2 + idx;
      }
      const mat = pulseMatRefs.current[idx];
      if (mat) {
        mat.opacity = pulseOpacity;
      }
    });

    if (ringRef.current && inspectedIdx !== null) {
      const pulse = reducedMotion ? 1 : 1 + 0.1 * Math.sin(t * 4);
      ringRef.current.scale.set(pulse, pulse, pulse);
      if (!reducedMotion) {
        ringRef.current.rotation.z += clampedDelta;
      }
    }
  });

  const activeNode = inspectedIdx !== null ? nodeData[inspectedIdx] : null;

  return (
    <group ref={groupRef} rotation={[0.14, 0.18, 0]}>
      <lineSegments geometry={primaryGeometry} material={primaryMaterial} />
      <lineSegments geometry={losslessGeometry} material={losslessMaterial} />
      <lineSegments geometry={llmGeometry} material={llmMaterial} />
      <lineSegments geometry={waistGeometry} material={waistMaterial} />

      {lanes.map((lane, idx) => (
        <mesh
          key={`pulse-${idx}`}
          ref={(el) => {
            pulseRefs.current[idx] = el;
          }}
        >
          <octahedronGeometry args={[0.045, 0]} />
          <meshBasicMaterial
            ref={(el) => {
              pulseMatRefs.current[idx] = el;
            }}
            color={lane.isLossless ? palette.lossless : palette.llm}
            transparent
            opacity={0.86}
          />
        </mesh>
      ))}

      {nodeData.map((node, idx) => {
        const isInspected = interactive && inspectedIdx === idx;
        const color = isInspected
          ? palette.ring
          : node.zone === 'compress'
            ? waistTint.color
            : node.zone === 'sent'
              ? node.isLossless
                ? palette.lossless
                : palette.llm
              : palette.node;
        return (
          <mesh
            key={idx}
            position={node.pos}
            scale={isInspected ? 1.55 : node.zone === 'compress' ? (waistTint.isDegraded ? 1.28 : 1.15) : 1}
            onPointerOver={
              interactive
                ? (e) => {
                    e.stopPropagation();
                    onInspectNode(idx);
                  }
                : undefined
            }
            onPointerOut={interactive ? () => onInspectNode(null) : undefined}
          >
            <boxGeometry args={[0.055, 0.055, 0.055]} />
            <meshBasicMaterial
              color={color}
              transparent
              opacity={isInspected ? 1 : node.zone === 'compress' && waistTint.isDegraded ? 0.94 : 0.78}
            />
          </mesh>
        );
      })}

      {interactive && activeNode && (
        <mesh ref={ringRef} position={activeNode.pos} rotation={[Math.PI / 2, 0, 0]}>
          <ringGeometry args={[0.09, 0.125, 16]} />
          <meshBasicMaterial color={palette.ring} side={THREE.DoubleSide} transparent opacity={0.92} />
        </mesh>
      )}
    </group>
  );
}

export default function BabelLatticeScene({
  theme,
  className = '',
  interactive = true,
  compressionRatioPct = 32,
  paused = false,
  requestsTotal = 0,
  adoptedTotal = 0,
  fastPathTotal = 0,
  circuitState = 'CLOSED',
}: BabelLatticeSceneProps) {
  const [inspectedIdx, setInspectedIdx] = useState<number | null>(null);
  const lastDragRef = useRef<{ x: number; y: number } | null>(null);
  const activePointerIdRef = useRef<number | null>(null);
  const orbitRef = useRef<OrbitState>({
    targetYaw: 0,
    targetPitch: 0,
    hoverX: 0,
    hoverY: 0,
    dragging: false,
  });

  const releaseDrag = (target?: HTMLDivElement | null, pointerId?: number) => {
    const pid = typeof pointerId === 'number' ? pointerId : activePointerIdRef.current;
    if (target && typeof pid === 'number') {
      try {
        if (target.hasPointerCapture?.(pid)) {
          target.releasePointerCapture?.(pid);
        }
      } catch {
        // Ignore release errors when pointer capture was already released.
      }
    }
    activePointerIdRef.current = null;
    orbitRef.current.dragging = false;
    lastDragRef.current = null;
  };

  useEffect(() => {
    if (!interactive) {
      activePointerIdRef.current = null;
      orbitRef.current.dragging = false;
      lastDragRef.current = null;
      setInspectedIdx(null);
      return undefined;
    }
    if (typeof window === 'undefined') return undefined;
    const onBlur = () => {
      activePointerIdRef.current = null;
      orbitRef.current.dragging = false;
      lastDragRef.current = null;
    };
    window.addEventListener('blur', onBlur);
    return () => window.removeEventListener('blur', onBlur);
  }, [interactive]);

  const palette = THEME_PALETTES[theme];
  const waistTint = resolveCircuitWaistTint(theme, circuitState);
  const losslessWeight = computeLosslessWeight(fastPathTotal, adoptedTotal);

  return (
    <div
      className={[
        'relative h-full w-full',
        interactive ? 'pointer-events-auto cursor-grab active:cursor-grabbing select-none' : 'pointer-events-none',
        className,
      ]
        .filter(Boolean)
        .join(' ')}
      data-lattice-mode="r3f-webgl"
      data-lattice-interactive={interactive ? 'true' : 'false'}
      data-circuit-state={waistTint.normalizedState}
      data-lossless-weight={losslessWeight.toFixed(2)}
      data-requests-total={String(requestsTotal)}
      aria-label="Babel 3D 压缩晶格拓扑"
      onPointerDown={
        interactive
          ? (e) => {
              orbitRef.current.dragging = true;
              lastDragRef.current = { x: e.clientX, y: e.clientY };
              if (typeof e.pointerId === 'number') {
                activePointerIdRef.current = e.pointerId;
                try {
                  e.currentTarget.setPointerCapture?.(e.pointerId);
                } catch {
                  // Ignore unsupported synthetic pointer capture calls.
                }
              }
            }
          : undefined
      }
      onPointerMove={
        interactive
          ? (e) => {
              const rect = e.currentTarget.getBoundingClientRect();
              if (rect.width > 0 && rect.height > 0) {
                orbitRef.current.hoverX = ((e.clientX - rect.left) / rect.width - 0.5) * 2;
                orbitRef.current.hoverY = ((e.clientY - rect.top) / rect.height - 0.5) * 2;
              }
              if (orbitRef.current.dragging && lastDragRef.current) {
                const dx = e.clientX - lastDragRef.current.x;
                const dy = e.clientY - lastDragRef.current.y;
                orbitRef.current.targetYaw += dx * 0.008;
                orbitRef.current.targetPitch = THREE.MathUtils.clamp(
                  orbitRef.current.targetPitch + dy * 0.006,
                  -0.65,
                  0.65,
                );
                lastDragRef.current = { x: e.clientX, y: e.clientY };
              }
            }
          : undefined
      }
      onPointerUp={
        interactive
          ? (e) => {
              releaseDrag(e.currentTarget, e.pointerId);
            }
          : undefined
      }
      onPointerCancel={
        interactive
          ? (e) => {
              releaseDrag(e.currentTarget, e.pointerId);
              orbitRef.current.hoverX = 0;
              orbitRef.current.hoverY = 0;
              setInspectedIdx(null);
            }
          : undefined
      }
      onLostPointerCapture={
        interactive
          ? () => {
              activePointerIdRef.current = null;
              orbitRef.current.dragging = false;
              lastDragRef.current = null;
            }
          : undefined
      }
      onPointerLeave={
        interactive
          ? (e) => {
              const captured =
                activePointerIdRef.current !== null &&
                Boolean(e.currentTarget.hasPointerCapture?.(activePointerIdRef.current));
              if (!captured) {
                releaseDrag(e.currentTarget);
              }
              orbitRef.current.hoverX = 0;
              orbitRef.current.hoverY = 0;
              setInspectedIdx(null);
            }
          : undefined
      }
    >
      <Canvas
        style={{ pointerEvents: interactive ? 'auto' : 'none' }}
        dpr={[1, 1.5]}
        camera={{ position: [0, 0.35, 4.6], fov: 38 }}
        gl={{ antialias: true, alpha: true, powerPreference: 'low-power' }}
      >
        <CompressionFlowLattice
          theme={theme}
          interactive={interactive}
          compressionRatioPct={compressionRatioPct}
          paused={paused}
          requestsTotal={requestsTotal}
          adoptedTotal={adoptedTotal}
          fastPathTotal={fastPathTotal}
          circuitState={waistTint.normalizedState}
          orbitRef={orbitRef}
          inspectedIdx={inspectedIdx}
          onInspectNode={setInspectedIdx}
        />
      </Canvas>

      <div className="pointer-events-none absolute left-3 bottom-2 flex flex-wrap items-center gap-3 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)]/85 px-2.5 py-1 font-mono text-xs text-[var(--text-secondary)]">
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.node }} />
          <span>原始输入节点</span>
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: waistTint.color }} />
          <span>
            {waistTint.isDegraded
              ? `压缩核心 (${waistTint.normalizedState})`
              : '压缩收敛核心'}
          </span>
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.lossless }} />
          <span>无损快路径 {Math.round(losslessWeight * 100)}%</span>
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.llm }} />
          <span>语义编译 {Math.round((1 - losslessWeight) * 100)}%</span>
        </span>
      </div>
    </div>
  );
}
