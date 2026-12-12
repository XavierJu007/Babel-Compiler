import { useMemo, useRef } from 'react';
import { Canvas, useFrame } from '@react-three/fiber';
import { Line } from '@react-three/drei';
import * as THREE from 'three';
import type { ResolvedTheme } from '../../api/types';

interface BabelLatticeSceneProps {
  theme: ResolvedTheme;
  className?: string;
}

const THEME_PALETTES: Record<ResolvedTheme, { primary: string; secondary: string; node: string }> = {
  night: { primary: '#6c8cff', secondary: '#38d9f5', node: '#b9a6ff' },
  dark: { primary: '#5e6ad2', secondary: '#828fff', node: '#d0d6e0' },
  light: { primary: '#2f45c5', secondary: '#4c63e6', node: '#141413' },
};

function TowerLattice({ theme }: { theme: ResolvedTheme }) {
  const groupRef = useRef<THREE.Group>(null);
  const palette = THEME_PALETTES[theme];

  const { segments, nodePositions } = useMemo(() => {
    const tiers = 5;
    const segs: Array<[number, number, number][]> = [];
    const nodes: Array<[number, number, number]> = [];
    const ringRings: Array<Array<[number, number, number]>> = [];

    for (let t = 0; t < tiers; t++) {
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
      ringRings.push(ring);
      for (let s = 0; s < sides; s++) {
        segs.push([ring[s], ring[(s + 1) % sides]]);
      }
    }

    for (let t = 0; t < tiers - 1; t++) {
      for (let s = 0; s < 6; s++) {
        segs.push([ringRings[t][s], ringRings[t + 1][s]]);
      }
    }

    return { segments: segs, nodePositions: nodes };
  }, []);

  useFrame((_, delta) => {
    if (groupRef.current) {
      groupRef.current.rotation.y += delta * 0.08;
    }
  });

  return (
    <group ref={groupRef} rotation={[0.24, 0.3, 0]}>
      {segments.map((pts, idx) => (
        <Line
          key={idx}
          points={pts}
          color={idx % 2 === 0 ? palette.primary : palette.secondary}
          lineWidth={1}
          transparent
          opacity={theme === 'light' ? 0.3 : 0.42}
        />
      ))}
      {nodePositions.map((pos, idx) => (
        <mesh key={idx} position={pos}>
          <boxGeometry args={[0.045, 0.045, 0.045]} />
          <meshBasicMaterial color={palette.node} transparent opacity={theme === 'light' ? 0.55 : 0.72} />
        </mesh>
      ))}
    </group>
  );
}

export default function BabelLatticeScene({ theme, className = '' }: BabelLatticeSceneProps) {
  return (
    <div
      className={`pointer-events-none h-full w-full ${className}`.trim()}
      data-lattice-mode="r3f-webgl"
      aria-hidden="true"
    >
      <Canvas
        style={{ pointerEvents: 'none' }}
        dpr={[1, 1.5]}
        camera={{ position: [0, 0.6, 4.4], fov: 40 }}
        gl={{ antialias: true, alpha: true, powerPreference: 'low-power' }}
      >
        <TowerLattice theme={theme} />
      </Canvas>
    </div>
  );
}
