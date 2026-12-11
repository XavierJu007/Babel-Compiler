import { useEffect, useRef, type CSSProperties } from 'react';

export interface ParticlesProps {
  particleCount?: number;
  particleColors?: string[];
  speed?: number;
  opacity?: number;
  paused?: boolean;
  className?: string;
  style?: CSSProperties;
}

interface Dot {
  x: number;
  y: number;
  vx: number;
  vy: number;
  r: number;
  color: string;
}

export default function Particles({
  particleCount = 42,
  particleColors = ['#6c8cff', '#38d9f5', '#b9a6ff'],
  speed = 0.25,
  opacity = 0.45,
  paused = false,
  className = '',
  style,
}: ParticlesProps) {
  const containerRef = useRef<HTMLDivElement>(null);
  const canvasRef = useRef<HTMLCanvasElement>(null);

  useEffect(() => {
    const container = containerRef.current;
    const canvas = canvasRef.current;
    if (!container || !canvas) return undefined;

    let ctx: CanvasRenderingContext2D | null = null;
    try {
      ctx = canvas.getContext('2d');
    } catch {
      ctx = null;
    }
    if (!ctx) return undefined;

    const reduce = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false;
    let raf = 0;
    let width = Math.max(1, container.clientWidth);
    let height = Math.max(1, container.clientHeight);
    const palette = particleColors.length ? particleColors : ['#6c8cff'];

    const dots: Dot[] = Array.from({ length: Math.max(1, particleCount) }, (_, idx) => ({
      x: ((idx * 73) % 100) * 0.01 * width,
      y: ((idx * 41) % 100) * 0.01 * height,
      vx: (((idx % 5) - 2) * 0.25 || 0.2) * speed,
      vy: ((((idx + 2) % 5) - 2) * 0.25 || -0.2) * speed,
      r: (idx % 2) + 1,
      color: palette[idx % palette.length],
    }));

    const resize = () => {
      width = Math.max(1, container.clientWidth);
      height = Math.max(1, container.clientHeight);
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      canvas.width = Math.round(width * dpr);
      canvas.height = Math.round(height * dpr);
      ctx?.setTransform(dpr, 0, 0, dpr, 0, 0);
    };

    const draw = () => {
      if (!ctx) return;
      ctx.clearRect(0, 0, width, height);
      ctx.globalAlpha = opacity;
      for (const dot of dots) {
        if (!paused && !reduce) {
          dot.x = (dot.x + dot.vx + width) % width;
          dot.y = (dot.y + dot.vy + height) % height;
        }
        ctx.fillStyle = dot.color;
        ctx.fillRect(Math.round(dot.x), Math.round(dot.y), dot.r, dot.r);
      }
    };

    const tick = () => {
      draw();
      if (!paused && !reduce) {
        raf = requestAnimationFrame(tick);
      }
    };

    const ro = new ResizeObserver(() => {
      resize();
      draw();
    });
    ro.observe(container);
    resize();
    tick();

    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
    };
  }, [particleCount, particleColors, speed, opacity, paused]);

  return (
    <div
      ref={containerRef}
      className={['pointer-events-none relative h-full w-full overflow-hidden', className].filter(Boolean).join(' ')}
      style={style}
      aria-hidden="true"
    >
      <canvas ref={canvasRef} className="absolute inset-0 block h-full w-full" />
    </div>
  );
}
