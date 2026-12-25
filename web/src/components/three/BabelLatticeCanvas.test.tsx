import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import BabelLatticeCanvas from './BabelLatticeCanvas';
import {
  computeLaneLosslessAllocation,
  computeLosslessWeight,
  resolveCircuitWaistTint,
  type BabelLatticeSceneProps,
} from './BabelLatticeScene';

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
});
