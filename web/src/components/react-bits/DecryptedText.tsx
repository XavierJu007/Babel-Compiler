import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type MouseEvent as ReactMouseEvent,
} from 'react';
import { motion, type HTMLMotionProps } from 'motion/react';

const FADE_FLOOR = 0.16;
const FADE_PEAK = 0.62;
const FADE_LEAD = 6;
const SETTLE = 'color 0.45s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.4s cubic-bezier(0.22, 1, 0.36, 1)';

export interface DecryptedTextProps extends HTMLMotionProps<'span'> {
  text: string;
  speed?: number;
  maxIterations?: number;
  sequential?: boolean;
  revealDirection?: 'start' | 'end' | 'center' | 'random';
  useOriginalCharsOnly?: boolean;
  characters?: string;
  className?: string;
  parentClassName?: string;
  encryptedClassName?: string;
  animateOn?: 'view' | 'hover' | 'inViewHover' | 'click';
  clickMode?: 'once' | 'toggle';
  effect?: 'scramble' | 'fade';
  scrambleColor?: string;
  loop?: boolean;
  loopDelay?: number;
  hoverRadius?: number;
}

interface Frame {
  shown: string[];
  revealed: boolean[];
  tint: number[];
  dim: number[];
}

interface Run {
  forward: boolean;
  cycle: boolean;
  iteration: number;
  queue: (number | null)[];
}

interface Engine {
  tick: () => void;
  paint: () => void;
  startRun: (forward: boolean, options?: { from?: boolean[]; cycle?: boolean; lead?: number }) => void;
  stopRun: () => void;
  ensureTicker: () => void;
}

type Group = string | { key: number; letters: number[] };

const useIsomorphicLayoutEffect = typeof window !== 'undefined' ? useLayoutEffect : useEffect;
const isSpace = (char: string) => /\s/.test(char);
const prefersReducedMotion = () =>
  typeof window !== 'undefined' && (window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false);

export default function DecryptedText({
  text,
  speed = 40,
  maxIterations = 8,
  sequential = false,
  revealDirection = 'start',
  useOriginalCharsOnly = false,
  characters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789∀∃∧∨→├└',
  className = '',
  parentClassName = '',
  encryptedClassName = '',
  animateOn = 'hover',
  clickMode = 'once',
  effect = 'scramble',
  scrambleColor = 'var(--accent-cyan)',
  loop = false,
  loopDelay = 2000,
  ...props
}: DecryptedTextProps) {
  const chars = useMemo(() => Array.from(String(text ?? '')), [text]);

  const pool = useMemo(() => {
    const letters = chars.filter((char) => !isSpace(char));
    const source = useOriginalCharsOnly ? Array.from(new Set(letters)) : Array.from(characters);
    return source.length ? source : letters;
  }, [useOriginalCharsOnly, chars, characters]);

  const startsHidden = animateOn === 'click' || animateOn === 'view' || animateOn === 'inViewHover';
  const hoverable = animateOn === 'hover' || animateOn === 'inViewHover';
  const step = Math.max(16, speed);

  const [frame, setFrame] = useState<Frame>(() => {
    const revealed = chars.map((char) => !startsHidden || isSpace(char));
    return {
      shown: chars.map((char, index) =>
        revealed[index] ? char : pool[((char.codePointAt(0) ?? 0) + index * 7) % pool.length],
      ),
      revealed,
      tint: revealed.map((shown) => (shown ? 0 : 1)),
      dim: revealed.map((shown) => (shown ? 1 : FADE_FLOOR)),
    };
  });

  const containerRef = useRef<HTMLSpanElement>(null);
  const maskRef = useRef<boolean[]>(frame.revealed);
  const runRef = useRef<Run | null>(null);
  const timerRef = useRef<ReturnType<typeof setInterval> | undefined>(undefined);
  const holdRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const visibleRef = useRef(true);
  const targetRef = useRef(!startsHidden);
  const playedRef = useRef(false);
  const engineRef = useRef<Engine | null>(null);

  const revealOrder = () => {
    const order: number[] = [];
    chars.forEach((char, index) => {
      if (!isSpace(char)) order.push(index);
    });
    if (revealDirection === 'end') return order.reverse();
    if (revealDirection === 'center') {
      const middle = Math.floor(chars.length / 2);
      return order.sort((a, b) => Math.abs(a - middle) - Math.abs(b - middle));
    }
    if (revealDirection === 'random') {
      for (let i = order.length - 1; i > 0; i--) {
        const j = Math.floor(Math.random() * (i + 1));
        [order[i], order[j]] = [order[j], order[i]];
      }
    }
    return order;
  };

  const paint = () => {
    const mask = maskRef.current;
    const run = runRef.current;
    const ranks = run?.forward && sequential ? new Map(run.queue.map((index, rank) => [index, rank])) : null;
    const ramp = run?.forward && !sequential ? Math.min(1, run.iteration / Math.max(1, maxIterations)) : 0;
    const next: Frame = { shown: [], revealed: [], tint: [], dim: [] };

    chars.forEach((char, index) => {
      const blank = isSpace(char);
      const scrambled = !blank && !mask[index];
      const glyph = scrambled ? pool[Math.floor(Math.random() * pool.length)] : char;
      next.revealed.push(!scrambled);
      next.shown.push(glyph);
      if (!scrambled) {
        next.tint.push(0);
        next.dim.push(1);
      } else {
        const rank = ranks?.get(index);
        const lift = rank === undefined ? ramp : Math.max(0, 1 - rank / FADE_LEAD);
        next.tint.push(1);
        next.dim.push(FADE_FLOOR + (FADE_PEAK - FADE_FLOOR) * lift);
      }
    });

    setFrame(next);
  };

  const stopTicker = () => {
    clearInterval(timerRef.current);
    timerRef.current = undefined;
  };

  const ensureTicker = () => {
    if (timerRef.current) return;
    timerRef.current = setInterval(() => engineRef.current?.tick(), step);
  };

  const stopRun = () => {
    runRef.current = null;
    clearTimeout(holdRef.current);
    holdRef.current = undefined;
  };

  const startRun = (forward: boolean, { from, cycle = false, lead = 0 }: { from?: boolean[]; cycle?: boolean; lead?: number } = {}) => {
    stopRun();
    targetRef.current = forward;
    if (from) maskRef.current = from;

    if (prefersReducedMotion()) {
      maskRef.current = chars.map((char) => forward || isSpace(char));
      paint();
      return;
    }

    const mask = maskRef.current;
    const order = forward ? revealOrder() : revealOrder().reverse();
    const queue = sequential ? order.filter((index) => mask[index] !== forward) : [];
    runRef.current = {
      forward,
      cycle,
      iteration: 0,
      queue: [...new Array<null>(lead).fill(null), ...queue],
    };
    paint();
    ensureTicker();
  };

  const tick = () => {
    const run = runRef.current;
    if (run) {
      run.iteration += 1;
      let mask = maskRef.current;
      let done: boolean;

      if (sequential) {
        const index = run.queue.shift();
        if (index !== undefined && index !== null) {
          mask = mask.slice();
          mask[index] = run.forward;
        }
        done = run.queue.length === 0;
      } else if (run.forward) {
        done = run.iteration >= maxIterations;
        if (done) mask = chars.map(() => true);
      } else {
        done = run.iteration >= maxIterations;
        if (done) mask = chars.map((char) => isSpace(char));
      }

      maskRef.current = mask;
      if (done) {
        runRef.current = null;
        if (loop && run.forward) {
          holdRef.current = setTimeout(() => {
            if (visibleRef.current) engineRef.current?.startRun(false, { cycle: true });
          }, Math.max(0, loopDelay));
        }
      }
    }
    paint();
    if (!runRef.current) stopTicker();
  };

  useIsomorphicLayoutEffect(() => {
    engineRef.current = { tick, paint, startRun, stopRun, ensureTicker };
  });

  useIsomorphicLayoutEffect(() => {
    const engine = engineRef.current;
    if (!engine) return;
    engine.stopRun();
    playedRef.current = false;
    const hidden =
      animateOn === 'click' || ((animateOn === 'view' || animateOn === 'inViewHover') && !prefersReducedMotion());
    targetRef.current = !hidden;
    maskRef.current = chars.map((char) => !hidden || isSpace(char));
    engine.paint();
  }, [animateOn, chars]);

  useEffect(
    () => () => {
      clearInterval(timerRef.current);
      clearTimeout(holdRef.current);
    },
    [],
  );

  useEffect(() => {
    const viewTrigger = animateOn === 'view' || animateOn === 'inViewHover';
    if (!viewTrigger && !loop) return;
    const node = containerRef.current;
    if (!node || typeof IntersectionObserver === 'undefined') return;
    const observer = new IntersectionObserver(
      (entries) => {
        const visible = entries.some((entry) => entry.isIntersecting);
        visibleRef.current = visible;
        if (!visible) return;
        if (viewTrigger && !playedRef.current) {
          playedRef.current = true;
          engineRef.current?.startRun(true);
        }
        if (!loop) observer.disconnect();
      },
      { threshold: 0.1 },
    );
    observer.observe(node);
    return () => {
      observer.disconnect();
      visibleRef.current = true;
    };
  }, [animateOn, loop, chars]);

  const handleMouseEnter = (_event: ReactMouseEvent<HTMLSpanElement>) => {
    if (runRef.current) return;
    startRun(true, { from: chars.map((char) => isSpace(char)) });
  };

  const handleMouseLeave = () => {
    stopRun();
    targetRef.current = true;
    maskRef.current = chars.map(() => true);
    paint();
  };

  const handleClick = () => {
    if (clickMode === 'toggle') {
      startRun(!targetRef.current);
      return;
    }
    if (!targetRef.current) startRun(true);
  };

  const groups = useMemo(() => {
    const result: Group[] = [];
    let word: { key: number; letters: number[] } | null = null;
    chars.forEach((char, index) => {
      if (isSpace(char)) {
        result.push(char);
        word = null;
        return;
      }
      if (!word) {
        word = { key: index, letters: [] };
        result.push(word);
      }
      word.letters.push(index);
    });
    return result;
  }, [chars]);

  const tinted = Boolean(scrambleColor);
  const fading = effect === 'fade';
  const cellStyle = (index: number, revealed: boolean): CSSProperties => {
    const style: CSSProperties = {};
    if (tinted || fading) {
      style.transition = revealed ? SETTLE : `color 0.12s linear, opacity ${step}ms linear`;
    }
    if (tinted && !revealed) {
      style.color = scrambleColor;
    }
    if (fading) {
      style.opacity = revealed ? 1 : (frame.dim[index] ?? FADE_FLOOR);
    }
    return style;
  };

  const animateProps = hoverable
    ? { onMouseEnter: handleMouseEnter, onMouseLeave: handleMouseLeave }
    : animateOn === 'click'
      ? { onClick: handleClick }
      : {};

  return (
    <motion.span
      ref={containerRef}
      className={`inline-block whitespace-pre-wrap ${parentClassName}`}
      {...animateProps}
      {...props}
    >
      <span className="sr-only">{chars.join('')}</span>
      <span aria-hidden="true">
        {groups.map((group) =>
          typeof group === 'string' ? (
            group
          ) : (
            <span key={group.key} className="whitespace-nowrap">
              {group.letters.map((index) => {
                const char = chars[index];
                const revealed = frame.revealed[index] ?? true;
                return (
                  <span
                    key={index}
                    className={[revealed ? className : `relative inline-block ${encryptedClassName}`]
                      .filter(Boolean)
                      .join(' ')}
                    style={cellStyle(index, revealed)}
                  >
                    {revealed ? (
                      char
                    ) : (
                      <>
                        <span className="invisible">{char}</span>
                        <span className="absolute top-0 left-1/2 -translate-x-1/2">
                          {frame.shown[index] ?? char}
                        </span>
                      </>
                    )}
                  </span>
                );
              })}
            </span>
          ),
        )}
      </span>
    </motion.span>
  );
}
