import React from 'react';

export type SpotlightShape = 'circle' | 'beam';

export type SpotlightCardProps = React.HTMLAttributes<HTMLDivElement> & {
  spotlightColor?: string;
  intensity?: number;
  spotlightSize?: number;
  softness?: number;
  shape?: SpotlightShape;
  borderGlow?: number;
  proximity?: number;
  smoothing?: number;
  ambient?: boolean;
  flare?: boolean;
};

const CARD_BASE =
  'relative overflow-hidden rounded-[6px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-4 transition-[border-color,background-color] duration-150 hover:border-[var(--border-strong)] hover:bg-[var(--bg-surface-2)] focus-within:border-[var(--border-strong)]';

/**
 * Architectural telemetry card with hairline border elevation and flat tonal hover tint.
 */
export default function SpotlightCard({
  children,
  className = '',
  style,
  spotlightColor: _spotlightColor,
  intensity: _intensity,
  spotlightSize: _spotlightSize,
  softness: _softness,
  shape: _shape,
  borderGlow: _borderGlow,
  proximity: _proximity,
  smoothing: _smoothing,
  ambient: _ambient,
  flare: _flare,
  ...rest
}: SpotlightCardProps) {
  return (
    <div className={`${CARD_BASE}${className ? ` ${className}` : ''}`} style={style} {...rest}>
      {children}
    </div>
  );
}
