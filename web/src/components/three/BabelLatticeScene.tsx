import { useEffect, useMemo, useRef, useState } from 'react';
import { Canvas, useFrame } from '@react-three/fiber';
import * as THREE from 'three';
import type { ResolvedTheme } from '../../api/types';

interface BabelLatticeSceneProps {
  theme: ResolvedTheme;
  className?: string;
  interactive?: boolean;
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
    secondary: '#4c63e6',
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

const PULSE_COUNT = 12;

function DualColorPulses({
  tiers,
  ringRings,
  palette,
}: {
  tiers: number;
  ringRings: Array<Array<[number, number, number]>>;
  palette: Palette;
}) {
  const pulseRefs = useRef<Array<THREE.Mesh | null>>([]);
  const seeds = useMemo(
    () =>
      Array.from({ length: PULSE_COUNT }, (_, idx) => ({
        lane: idx % 6,
        offset: idx / PULSE_COUNT,
        speed: idx % 2 === 0 ? 0.24 : 0.17,
        isLossless: idx % 2 === 0,
      })),
    [],
  );

  useFrame((state) => {
    const t = state.clock.getElapsedTime();
    seeds.forEach((seed, idx) => {
      const mesh = pulseRefs.current[idx];
      if (!mesh) return;
      const progress = (t * seed.speed + seed.offset) % 1;
      const maxTier = tiers - 1;
      const exactTier = progress * maxTier;
      const lo = Math.floor(exactTier);
      const hi = Math.min(maxTier, lo + 1);
      const frac = exactTier - lo;
      const p0 = ringRings[lo][seed.lane];
      const p1 = ringRings[hi][seed.lane];
      mesh.position.set(
        p0[0] + (p1[0] - p0[0]) * frac,
        p0[1] + (p1[1] - p0[1]) * frac,
        p0[2] + (p1[2] - p0[2]) * frac,
      );
      mesh.rotation.y = t * 1.4 + idx;
    });
  });

  return (
    <group>
      {seeds.map((seed, idx) => (
        <mesh
          key={idx}
          ref={(el) => {
            pulseRefs.current[idx] = el;
          }}
        >
          <octahedronGeometry args={[0.04, 0]} />
          <meshBasicMaterial
            color={seed.isLossless ? palette.lossless : palette.llm}
            transparent
            opacity={0.88}
          />
        </mesh>
      ))}
    </group>
  );
}

function buildSegmentsGeometry(coords: number[]): THREE.BufferGeometry {
  const geometry = new THREE.BufferGeometry();
  geometry.setAttribute('position', new THREE.Float32BufferAttribute(coords, 3));
  return geometry;
}

function TowerLattice({
  theme,
  interactive,
  orbitRef,
  inspectedIdx,
  onInspectNode,
}: {
  theme: ResolvedTheme;
  interactive: boolean;
  orbitRef: React.MutableRefObject<OrbitState>;
  inspectedIdx: number | null;
  onInspectNode: (idx: number | null) => void;
}) {
  const groupRef = useRef<THREE.Group>(null);
  const ringRef = useRef<THREE.Mesh>(null);
  const autoYawRef = useRef(0.3);
  const palette = THEME_PALETTES[theme];
  const lineOpacity = theme === 'light' ? 0.32 : 0.44;

  const { primaryGeometry, secondaryGeometry, nodePositions, ringRings, tiers } = useMemo(() => {
    const tierCount = 5;
    const segs: Array<[number, number, number][]> = [];
    const nodes: Array<[number, number, number]> = [];
    const rings: Array<Array<[number, number, number]>> = [];

    for (let t = 0; t < tierCount; t++) {
      const y = -1.1 + t * 0.56;
      const radius = 1.55 - t * 0.25;
      const sides = 6;
      const ring: Array<[number, number, number]> = [];
      for (let s = 0; s < sides; s++) {
        const angle = (s / sides) * Math.PI * 2 + t * 0.14;
        const pt: [number, number, number] = [Math.cos(angle) * radius, y, Math.sin(angle) * radius];
        ring.push(pt);
        nodes.push(pt);
      }
      rings.push(ring);
      for (let s = 0; s < sides; s++) {
        segs.push([ring[s], ring[(s + 1) % sides]]);
      }
    }

    for (let t = 0; t < tierCount - 1; t++) {
      for (let s = 0; s < 6; s++) {
        segs.push([rings[t][s], rings[t + 1][s]]);
      }
    }

    const primaryCoords: number[] = [];
    const secondaryCoords: number[] = [];
    segs.forEach(([p0, p1], idx) => {
      const target = idx % 2 === 0 ? primaryCoords : secondaryCoords;
      target.push(p0[0], p0[1], p0[2], p1[0], p1[1], p1[2]);
    });

    return {
      primaryGeometry: buildSegmentsGeometry(primaryCoords),
      secondaryGeometry: buildSegmentsGeometry(secondaryCoords),
      nodePositions: nodes,
      ringRings: rings,
      tiers: tierCount,
    };
  }, []);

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
    const group = groupRef.current;
    if (!group) return;

    const orbit = orbitRef.current;
    const clampedDelta = Math.min(0.05, delta);
    if (!orbit.dragging) {
      autoYawRef.current += clampedDelta * (interactive ? 0.06 : 0.08);
    }

    const desiredYaw = autoYawRef.current + (interactive ? orbit.targetYaw + orbit.hoverX * 0.28 : 0);
    const desiredPitch = 0.24 + (interactive ? orbit.targetPitch + orbit.hoverY * 0.18 : 0);

    group.rotation.y = THREE.MathUtils.damp(group.rotation.y, desiredYaw, 6, clampedDelta);
    group.rotation.x = THREE.MathUtils.damp(group.rotation.x, desiredPitch, 6, clampedDelta);

    if (ringRef.current && inspectedIdx !== null) {
      const pulse = 1 + 0.12 * Math.sin(state.clock.getElapsedTime() * 4);
      ringRef.current.scale.set(pulse, pulse, pulse);
      ringRef.current.rotation.z += clampedDelta * 1.1;
    }
  });

  const activeNodePos = inspectedIdx !== null ? nodePositions[inspectedIdx] : null;

  return (
    <group ref={groupRef} rotation={[0.24, 0.3, 0]}>
      <lineSegments geometry={primaryGeometry} material={primaryMaterial} />
      <lineSegments geometry={secondaryGeometry} material={secondaryMaterial} />

      <DualColorPulses tiers={tiers} ringRings={ringRings} palette={palette} />

      {nodePositions.map((pos, idx) => {
        const isInspected = interactive && inspectedIdx === idx;
        return (
          <mesh
            key={idx}
            position={pos}
            scale={isInspected ? 1.6 : 1}
            onPointerOver={
              interactive
                ? (e) => {
                    e.stopPropagation();
                    onInspectNode(idx);
                  }
                : undefined
            }
            onPointerOut={
              interactive
                ? () => {
                    onInspectNode(null);
                  }
                : undefined
            }
          >
            <boxGeometry args={[0.048, 0.048, 0.048]} />
            <meshBasicMaterial
              color={isInspected ? palette.ring : palette.node}
              transparent
              opacity={isInspected ? 1 : theme === 'light' ? 0.58 : 0.74}
            />
          </mesh>
        );
      })}

      {interactive && activeNodePos && (
        <mesh ref={ringRef} position={activeNodePos} rotation={[Math.PI / 2, 0, 0]}>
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
  interactive = false,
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
      aria-hidden={interactive ? undefined : true}
      aria-label={interactive ? 'Babel 语义晶格 3D 交互展示' : undefined}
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
        camera={{ position: [0, 0.6, 4.4], fov: 40 }}
        gl={{ antialias: true, alpha: true, powerPreference: 'low-power' }}
      >
        <TowerLattice
          theme={theme}
          interactive={interactive}
          orbitRef={orbitRef}
          inspectedIdx={inspectedIdx}
          onInspectNode={setInspectedIdx}
        />
      </Canvas>

      {interactive && (
        <div className="pointer-events-none absolute left-3 bottom-2 flex items-center gap-3 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)]/85 px-2.5 py-1 font-mono text-xs text-[var(--text-secondary)]">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.lossless }} />
            <span>无损脉冲</span>
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-1.5 w-1.5 rounded-[1px]" style={{ backgroundColor: palette.llm }} />
            <span>LLM 编译</span>
          </span>
          {inspectedIdx !== null && (
            <span className="text-[var(--accent-cyan)] tabular-nums">
              节点 #{inspectedIdx + 1} · Tier {Math.floor(inspectedIdx / 6) + 1}
            </span>
          )}
        </div>
      )}
    </div>
  );
}
