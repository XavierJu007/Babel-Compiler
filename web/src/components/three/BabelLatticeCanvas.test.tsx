import { fireEvent, render, renderHook, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import BabelLatticeCanvas from './BabelLatticeCanvas';
import {
  computeLaneLosslessAllocation,
  computeLosslessWeight,
  computeQuantizedLatticeCounts,
  resolveCircuitWaistTint,
  useQuantizedLatticeResources,
  type BabelLatticeSceneProps,
} from './BabelLatticeScene';

vi.mock('@react-three/fiber', () => ({
  Canvas: ({ style }: { style?: React.CSSProperties }) => (
    <div data-testid="r3f-canvas-mock" style={style} />
  ),
  useFrame: vi.fn(),
}));

const scenePropsSpy = vi.fn<(props: BabelLatticeSceneProps) => void>();

vi.mock('./BabelLatticeScene', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./BabelLatticeScene')>();
  return {
    ...actual,
    default: (props: BabelLatticeSceneProps) => {
      scenePropsSpy(props);
      return (
        <div
          data-testid="three-lattice-scene-stub"
          data-requests-total={String(props.requestsTotal ?? 0)}
          data-adopted-total={String(props.adoptedTotal ?? 0)}
          data-fast-path-total={String(props.fastPathTotal ?? 0)}
          data-circuit-state={String(props.circuitState ?? 'CLOSED')}
        />
      );
    },
  };
});

describe('BabelLatticeCanvas WebGL probe lifecycle & live telemetry', () => {
  afterEach(() => {
    scenePropsSpy.mockClear();
    vi.restoreAllMocks();
  });

  it('immediately releases the probed WebGL context via WEBGL_lose_context on every 3D enable/toggle', async () => {
    const loseContext = vi.fn();
    const getExtension = vi.fn((name: string) =>
      name === 'WEBGL_lose_context' ? { loseContext } : null,
    );
    const getContextSpy = vi
      .spyOn(HTMLCanvasElement.prototype, 'getContext')
      .mockImplementation(((contextId: string) => {
        if (contextId === 'webgl2') {
          return { getExtension } as unknown as WebGL2RenderingContext;
        }
        return null;
      }) as HTMLCanvasElement['getContext']);

    const { rerender } = render(<BabelLatticeCanvas theme="night" enable3D />);

    expect(await screen.findByTestId('three-lattice-scene-stub')).toBeInTheDocument();
    expect(getContextSpy).toHaveBeenCalledWith('webgl2');
    expect(getExtension).toHaveBeenCalledWith('WEBGL_lose_context');
    expect(loseContext).toHaveBeenCalledTimes(1);

    // Toggling 3D off and back on must release the newly probed context again.
    rerender(<BabelLatticeCanvas theme="night" enable3D={false} />);
    rerender(<BabelLatticeCanvas theme="night" enable3D />);

    expect(await screen.findByTestId('three-lattice-scene-stub')).toBeInTheDocument();
    expect(loseContext).toHaveBeenCalledTimes(2);
  });

  it('forwards live telemetry props to BabelLatticeScene and tints static fallback waist when circuit is degraded', async () => {
    const loseContext = vi.fn();
    const getExtension = vi.fn(() => ({ loseContext }));
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(((contextId: string) => {
      if (contextId === 'webgl2') {
        return { getExtension } as unknown as WebGL2RenderingContext;
      }
      return null;
    }) as HTMLCanvasElement['getContext']);

    const { rerender, container } = render(
      <BabelLatticeCanvas
        theme="night"
        enable3D={false}
        requestsTotal={28}
        adoptedTotal={20}
        fastPathTotal={15}
        circuitState="OPEN"
      />,
    );

    const staticSvg = container.querySelector('svg[data-lattice-mode="static-fallback"]');
    expect(staticSvg).not.toBeNull();
    expect(staticSvg).toHaveAttribute('data-circuit-state', 'OPEN');
    expect(staticSvg).toHaveAttribute('data-lossless-weight', '0.75');
    expect(screen.getByTestId('static-lattice-waist')).toHaveAttribute('data-waist-color', '#fb923c');

    rerender(
      <BabelLatticeCanvas
        theme="night"
        enable3D
        requestsTotal={29}
        adoptedTotal={20}
        fastPathTotal={15}
        circuitState="HALF-OPEN"
      />,
    );

    const stub = await screen.findByTestId('three-lattice-scene-stub');
    expect(stub).toHaveAttribute('data-requests-total', '29');
    expect(stub).toHaveAttribute('data-adopted-total', '20');
    expect(stub).toHaveAttribute('data-fast-path-total', '15');
    expect(stub).toHaveAttribute('data-circuit-state', 'HALF-OPEN');
    expect(scenePropsSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        requestsTotal: 29,
        adoptedTotal: 20,
        fastPathTotal: 15,
        circuitState: 'HALF-OPEN',
      }),
    );
  });

  it('computes lossless lane weighting and circuit waist tints accurately across states', () => {
    expect(computeLosslessWeight(0, 0)).toBe(0);
    expect(computeLosslessWeight(6, 10)).toBeCloseTo(0.6);
    expect(computeLosslessWeight(15, 10)).toBe(1);

    const allLossless = computeLaneLosslessAllocation(8, 10, 10);
    expect(allLossless.every(Boolean)).toBe(true);
    const noneLossless = computeLaneLosslessAllocation(8, 0, 10);
    expect(noneLossless.every((v) => !v)).toBe(true);
    const halfLossless = computeLaneLosslessAllocation(8, 5, 10);
    expect(halfLossless.filter(Boolean)).toHaveLength(4);

    expect(resolveCircuitWaistTint('night', 'CLOSED')).toEqual({
      color: '#38d9f5',
      isDegraded: false,
      normalizedState: 'CLOSED',
    });
    expect(resolveCircuitWaistTint('night', 'HALF-OPEN')).toEqual({
      color: '#f59e0b',
      isDegraded: true,
      normalizedState: 'HALF-OPEN',
    });
    expect(resolveCircuitWaistTint('night', 'OPEN')).toEqual({
      color: '#fb923c',
      isDegraded: true,
      normalizedState: 'OPEN',
    });
  });

  it('quantizes GPU geometry and material memos to integer rightCount/losslessCount so incoming requests do not churn GPU objects (P2-16)', () => {
    const q1 = computeQuantizedLatticeCounts(35.0, 50, 100);
    const q2 = computeQuantizedLatticeCounts(35.4, 51, 101);
    expect(q1.rightCount).toBe(q2.rightCount);
    expect(q1.losslessCount).toBe(q2.losslessCount);

    const { result, rerender, unmount } = renderHook(
      (props: { compressionRatioPct: number; fastPathTotal: number; adoptedTotal: number }) =>
        useQuantizedLatticeResources({
          theme: 'night',
          circuitState: 'CLOSED',
          ...props,
        }),
      {
        initialProps: { compressionRatioPct: 35.0, fastPathTotal: 50, adoptedTotal: 100 },
      },
    );

    const initial = result.current;
    const disposePrimarySpy = vi.spyOn(initial.primaryGeometry, 'dispose');
    const disposeLosslessMatSpy = vi.spyOn(initial.losslessMaterial, 'dispose');

    // Incoming request increments with unchanged quantized (rightCount, losslessCount)
    // must keep ALL 4 GPU geometries and ALL 4 GPU materials identical!
    rerender({ compressionRatioPct: 35.4, fastPathTotal: 51, adoptedTotal: 101 });
    expect(result.current.primaryGeometry).toBe(initial.primaryGeometry);
    expect(result.current.losslessGeometry).toBe(initial.losslessGeometry);
    expect(result.current.llmGeometry).toBe(initial.llmGeometry);
    expect(result.current.waistGeometry).toBe(initial.waistGeometry);
    expect(result.current.primaryMaterial).toBe(initial.primaryMaterial);
    expect(result.current.losslessMaterial).toBe(initial.losslessMaterial);
    expect(result.current.llmMaterial).toBe(initial.llmMaterial);
    expect(result.current.waistMaterial).toBe(initial.waistMaterial);
    expect(disposePrimarySpy).not.toHaveBeenCalled();
    expect(disposeLosslessMatSpy).not.toHaveBeenCalled();

    // Crossing an integer losslessCount boundary rebuilds geometries once and updates material opacity in place
    rerender({ compressionRatioPct: 35.4, fastPathTotal: 100, adoptedTotal: 101 });
    expect(result.current.primaryGeometry).not.toBe(initial.primaryGeometry);
    expect(disposePrimarySpy).toHaveBeenCalledTimes(1);
    expect(result.current.losslessMaterial).toBe(initial.losslessMaterial);
    expect(disposeLosslessMatSpy).not.toHaveBeenCalled();

    unmount();
    expect(disposeLosslessMatSpy).toHaveBeenCalledTimes(1);
  });

  it('captures and releases pointer cleanly on pointerup and pointercancel so dragging out of canvas never sticks (P2-16)', async () => {
    const { default: Scene } = await vi.importActual<typeof import('./BabelLatticeScene')>('./BabelLatticeScene');
    const { container } = render(<Scene theme="night" interactive />);
    const root = container.querySelector('[data-lattice-mode="r3f-webgl"]') as HTMLDivElement;
    expect(root).not.toBeNull();

    let capturedId: number | null = null;
    const setPointerCapture = vi.fn((id: number) => {
      capturedId = id;
    });
    const releasePointerCapture = vi.fn((id: number) => {
      if (capturedId === id) capturedId = null;
    });
    const hasPointerCapture = vi.fn((id: number) => capturedId === id);

    Object.defineProperty(root, 'setPointerCapture', { configurable: true, value: setPointerCapture });
    Object.defineProperty(root, 'releasePointerCapture', { configurable: true, value: releasePointerCapture });
    Object.defineProperty(root, 'hasPointerCapture', { configurable: true, value: hasPointerCapture });

    const makePointerEvent = (type: string, pointerId: number, clientX = 0, clientY = 0) => {
      const ev = new MouseEvent(type, { bubbles: true, cancelable: true, clientX, clientY });
      Object.defineProperty(ev, 'pointerId', { value: pointerId });
      return ev;
    };

    // Start drag -> pointer captured; cancel releases capture cleanly
    fireEvent(root, makePointerEvent('pointerdown', 7, 10, 10));
    expect(setPointerCapture).toHaveBeenCalledWith(7);
    expect(capturedId).toBe(7);

    fireEvent(root, makePointerEvent('pointercancel', 7));
    expect(releasePointerCapture).toHaveBeenCalledWith(7);
    expect(capturedId).toBeNull();

    // Start drag again -> pointerUp releases capture cleanly
    fireEvent(root, makePointerEvent('pointerdown', 9, 20, 20));
    expect(setPointerCapture).toHaveBeenCalledWith(9);
    fireEvent(root, makePointerEvent('pointerup', 9));
    expect(releasePointerCapture).toHaveBeenCalledWith(9);
    expect(capturedId).toBeNull();
  });
});
