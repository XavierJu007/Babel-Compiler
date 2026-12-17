import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import BabelLatticeCanvas from './BabelLatticeCanvas';

vi.mock('./BabelLatticeScene', () => ({
  default: () => <div data-testid="three-lattice-scene-stub" />,
}));

describe('BabelLatticeCanvas WebGL probe lifecycle', () => {
  afterEach(() => {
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
});
