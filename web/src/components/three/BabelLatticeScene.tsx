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
}

interface Palette {
  primary: string;
  secondary: string;
  node: string;
  lossless: string;
  llm: string;
  ring: string;
}

const THEME_PALETTES: Record<ResolvedTheme, Palette> = {
  night: {
    primary: '#6c8cff',
    secondary: '#38d9f5',
    node: '#b9a6ff',
    lossless: '#34d399',
    llm: '#6c8cff',
    ring: '#38d9f5',
  },
  dark: {
    primary: '#5e6ad2',
    secondary: '#828fff',
    node: '#d0d6e0',
    lossless: '#27a644',
    llm: '#7a88ff',
    ring: '#7a88ff',
  },
  light: {
    primary: '#2f45c5',
    secondary: '#0b6b7a',
    node: '#141413',
    lossless: '#0f6b3d',
    llm: '#2f45c5',
    ring: '#2f45c5',
  },
};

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

/**
 * Data-driven 3-zone compression lattice:
 * Left dense nodes (original tokens) -> Contracted center waist (compression) -> Right sparse nodes (sent tokens)
 */
function CompressionFlowLattice({
  theme,
  interactive,
  compressionRatioPct,
  paused,
  orbitRef,
  inspectedIdx,
  onInspectNode,
}: {
  theme: ResolvedTheme;
  interactive: boolean;
  compressionRatioPct: number;
  paused: boolean;
  orbitRef: React.MutableRefObject<OrbitState>;
  inspectedIdx: number | null;
  onInspectNode: (idx: number | null) => void;
}) {
  const groupRef = useRef<THREE.Group>(null);
  const ringRef = useRef<THREE.Mesh>(null);
  const pulseRefs = useRef<Array<THREE.Mesh | null>>([]);
  const autoYawRef = useRef(0.18);
  const palette = THEME_PALETTES[theme];
  const lineOpacity = theme === 'light' ? 0.34 : 0.46;

  const clampedRatio = Math.max(5, Math.min(85, Number.isFinite(compressionRatioPct) ? compressionRatioPct : 32));
  const retainedFactor = 1 - clampedRatio / 100;

  const { primaryGeometry, secondaryGeometry, nodeData, lanes } = useMemo(() => {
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

    // Right sparse output cluster scaled by retained token ratio (4..12 nodes)
    const rightCount = Math.max(4, Math.min(12, Math.round(14 * retainedFactor)));
    const rightRadius = 0.45 + 0.5 * retainedFactor;
    for (let i = 0; i < rightCount; i++) {
      const a = (i / rightCount) * Math.PI * 2 + 0.2;
      const x = 1.45 + (i % 2) * 0.55;
      rightNodes.push([x, Math.sin(a) * rightRadius, Math.cos(a) * rightRadius]);
    }

    const primaryCoords: number[] = [];
    const secondaryCoords: number[] = [];
    const flowLanes: Array<{ start: [number, number, number]; mid: [number, number, number]; end: [number, number, number]; isLossless: boolean }> = [];

    // Connect dense left nodes into center contraction waist
    leftNodes.forEach((ln, idx) => {
      const cn = centerNodes[idx % centerNodes.length];
      const target = idx % 2 === 0 ? primaryCoords : secondaryCoords;
      target.push(ln[0], ln[1], ln[2], cn[0], cn[1], cn[2]);
      // Ring adjacency on left
      const nextLeft = leftNodes[(idx + 1) % leftNodes.length];
      if (Math.abs(ln[0] - nextLeft[0]) < 0.1) {
        primaryCoords.push(ln[0], ln[1], ln[2], nextLeft[0], nextLeft[1], nextLeft[2]);
      }
    });

    // Center contraction hexagon
    for (let i = 0; i < centerNodes.length; i++) {
      const a = centerNodes[i];
      const b = centerNodes[(i + 1) % centerNodes.length];
      secondaryCoords.push(a[0], a[1], a[2], b[0], b[1], b[2]);
    }

    // Connect center waist out to sparse right nodes
    rightNodes.forEach((rn, idx) => {
      const cn = centerNodes[idx % centerNodes.length];
      secondaryCoords.push(cn[0], cn[1], cn[2], rn[0], rn[1], rn[2]);
      const ln = leftNodes[(idx * 2) % leftNodes.length];
      flowLanes.push({ start: ln, mid: cn, end: rn, isLossless: idx % 2 === 0 });
    });

    const allNodes: Array<{ pos: [number, number, number]; zone: 'original' | 'compress' | 'sent' }> = [
      ...leftNodes.map((pos) => ({ pos, zone: 'original' as const })),
      ...centerNodes.map((pos) => ({ pos, zone: 'compress' as const })),
      ...rightNodes.map((pos) => ({ pos, zone: 'sent' as const })),
    ];

    return {
      primaryGeometry: buildSegmentsGeometry(primaryCoords),
      secondaryGeometry: buildSegmentsGeometry(secondaryCoords),
      nodeData: allNodes,
      lanes: flowLanes,
    };
  }, [retainedFactor]);

  useEffect(() => {
    return () => {
      primaryGeometry.dispose();
      secondaryGeometry.dispose();
    };
  }, [primaryGeometry, secondaryGeometry]);

  const { primaryMaterial, secondaryMaterial } = useMemo(
    () => ({
      primaryMaterial: new THREE.LineBasicMaterial({
        color: palette.primary,
        transparent: true,
        opacity: lineOpacity,
      }),
      secondaryMaterial: new THREE.LineBasicMaterial({
        color: palette.secondary,
        transparent: true,
        opacity: lineOpacity,
      }),
    }),
    [palette.primary, palette.secondary, lineOpacity],
  );

  useEffect(() => {
    return () => {
      primaryMaterial.dispose();
      secondaryMaterial.dispose();
    };
  }, [primaryMaterial, secondaryMaterial]);

  useFrame((state, delta) => {
    if (paused || (typeof document !== 'undefined' && document.hidden)) return;
    const group = groupRef.current;
    if (!group) return;

    const orbit = orbitRef.current;
    const clampedDelta = Math.min(0.05, delta);
    if (!orbit.dragging) {
      autoYawRef.current += clampedDelta * 0.05;
    }

    const desiredYaw = autoYawRef.current + (interactive ? orbit.targetYaw + orbit.hoverX * 0.25 : 0);
    const desiredPitch = 0.14 + (interactive ? orbit.targetPitch + orbit.hoverY * 0.15 : 0);
    group.rotation.y = THREE.MathUtils.damp(group.rotation.y, desiredYaw, 6, clampedDelta);
    group.rotation.x = THREE.MathUtils.damp(group.rotation.x, desiredPitch, 6, clampedDelta);

    const t = state.clock.getElapsedTime();
    lanes.forEach((lane, idx) => {
      const mesh = pulseRefs.current[idx];
      if (!mesh) return;
      const progress = (t * (lane.isLossless ? 0.28 : 0.2) + idx / Math.max(1, lanes.length)) % 1;
      const p0 = progress < 0.5 ? lane.start : lane.mid;
      const p1 = progress < 0.5 ? lane.mid : lane.end;
      const localF = progress < 0.5 ? progress * 2 : (progress - 0.5) * 2;
      mesh.position.set(
        p0[0] + (p1[0] - p0[0]) * localF,
        p0[1] + (p1[1] - p0[1]) * localF,
        p0[2] + (p1[2] - p0[2]) * localF,
      );
      mesh.rotation.y = t * 1.2 + idx;
    });

    if (ringRef.current && inspectedIdx !== null) {
      const pulse = 1 + 0.1 * Math.sin(t * 4);
      ringRef.current.scale.set(pulse, pulse, pulse);
      ringRef.current.rotation.z += clampedDelta;
    }
  });

  const activeNode = inspectedIdx !== null ? nodeData[inspectedIdx] : null;

  return (
    <group ref={groupRef} rotation={[0.14, 0.18, 0]}>
      <lineSegments geometry={primaryGeometry} material={primaryMaterial} />
      <lineSegments geometry={secondaryGeometry} material={secondaryMaterial} />

      {lanes.map((lane, idx) => (
        <mesh
          key={`pulse-${idx}`}
          ref={(el) => {
            pulseRefs.current[idx] = el;
          }}
        >
          <octahedronGeometry args={[0.045, 0]} />
          <meshBasicMaterial color={lane.isLossless ? palette.lossless : palette.llm} transparent opacity={0.9} />
        </mesh>
      ))}

      {nodeData.map((node, idx) => {
        const isInspected = interactive && inspectedIdx === idx;
        const color = isInspected
          ? palette.ring
          : node.zone === 'compress'
            ? palette.secondary
            : node.zone === 'sent'
              ? palette.lossless
              : palette.node;
        return (
          <mesh
            key={idx}
            position={node.pos}
            scale={isInspected ? 1.55 : node.zone === 'compress' ? 1.15 : 1}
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
            <meshBasicMaterial color={color} transparent opacity={isInspected ? 1 : 0.78} />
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
}: BabelLatticeSceneProps) {
  const [inspectedIdx, setInspectedIdx] = useState<number | null>(null);
  const lastDragRef = useRef<{ x: number; y: number } | null>(null);
  const orbitRef = useRef<OrbitState>({
    targetYaw: 0,
    targetPitch: 0,
    hoverX: 0,
    hoverY: 0,
    dragging: false,
  });

  const palette = THEME_PALETTES[theme];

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
      aria-label="Babel 3D 压缩晶格拓扑"
      onPointerDown={
        interactive
          ? (e) => {
              orbitRef.current.dragging = true;
              lastDragRef.current = { x: e.clientX, y: e.clientY };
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
          ? () => {
              orbitRef.current.dragging = false;
              lastDragRef.current = null;
            }
          : undefined
      }
      onPointerLeave={
        interactive
          ? () => {
              orbitRef.current.dragging = false;
              orbitRef.current.hoverX = 0;
              orbitRef.current.hoverY = 0;
              lastDragRef.current = null;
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
          <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.secondary }} />
          <span>压缩收敛核心</span>
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.lossless }} />
          <span>实际发送节点</span>
        </span>
      </div>
    </div>
  );
}
