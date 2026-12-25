import { memo, useState } from 'react';
import { Box, ChevronDown, ChevronUp, Maximize2, Minimize2, Sparkles } from 'lucide-react';
import { useLowPower } from '../../runtime/LowPowerContext';
import BabelLatticeCanvas from '../three/BabelLatticeCanvas';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';
import { useResolvedTheme } from './formatters';

export interface ProxyLatticeShowcaseProps {
  requestsTotal: number;
  adoptedTotal: number;
  fastPathTotal: number;
  circuitState?: string;
  origTokens?: number;
  sentTokens?: number;
  savingsRatePct?: number;
  defaultOpen?: boolean;
}

function ProxyLatticeShowcaseInner({
  requestsTotal,
  adoptedTotal,
  fastPathTotal,
  circuitState = 'CLOSED',
  origTokens = 0,
  sentTokens = 0,
  savingsRatePct = 0,
  defaultOpen = false,
}: ProxyLatticeShowcaseProps) {
  const theme = useResolvedTheme();
  const { lowPower } = useLowPower();
  const [visible, setVisible] = useState(defaultOpen);
  const [expanded, setExpanded] = useState(false);
  const [interactive3D, setInteractive3D] = useState(false);

  const effective3D = interactive3D && !lowPower;
  const normalizedCircuit = String(circuitState || 'CLOSED').toUpperCase();
  const isCircuitDegraded = normalizedCircuit !== 'CLOSED';

  return (
    <section
      aria-label="3D 语义晶格拓扑视图"
      data-testid="proxy-lattice-showcase"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2">
        <div className="flex flex-wrap items-center gap-3">
          <div className="flex items-center gap-2">
            <Box className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
            <h2 className="m-0 text-xs font-semibold text-[var(--text-primary)]">
              压缩收敛拓扑 (Semantic Lattice)
            </h2>
          </div>
          <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2 w-2 rounded-[1px] bg-[var(--status-local)]" aria-hidden="true" />
              <span>本地无损 {fastPathTotal.toLocaleString()}</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2 w-2 rounded-[1px] bg-[var(--status-ok)]" aria-hidden="true" />
              <span>语义压缩 {adoptedTotal.toLocaleString()}</span>
            </span>
            <span>总样本 {requestsTotal.toLocaleString()}</span>
            {isCircuitDegraded && (
              <StatusTag
                tone={normalizedCircuit === 'HALF-OPEN' ? 'warn' : 'degraded'}
                label={normalizedCircuit === 'HALF-OPEN' ? '熔断试探' : '熔断直通'}
              />
            )}
            {lowPower && <StatusTag tone="neutral" label="低功耗静态" />}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {visible && (
            <>
              <Button
                size="sm"
                variant={effective3D ? 'primary' : 'secondary'}
                disabled={lowPower}
                aria-pressed={effective3D}
                onClick={() => setInteractive3D((v) => !v)}
              >
                <Sparkles className="h-3 w-3" aria-hidden="true" />
                <span>{effective3D ? '切换静态视图' : '启用交互式 3D'}</span>
              </Button>
              <Button
                size="sm"
                variant="ghost"
                aria-pressed={expanded}
                onClick={() => setExpanded((v) => !v)}
              >
                {expanded ? (
                  <>
                    <Minimize2 className="h-3 w-3" aria-hidden="true" />
                    <span>紧凑高度</span>
                  </>
                ) : (
                  <>
                    <Maximize2 className="h-3 w-3" aria-hidden="true" />
                    <span>放大画布</span>
                  </>
                )}
              </Button>
            </>
          )}
          <Button
            size="sm"
            variant="ghost"
            aria-expanded={visible}
            onClick={() => setVisible((v) => !v)}
          >
            {visible ? (
              <>
                <ChevronUp className="h-3.5 w-3.5" aria-hidden="true" />
                <span>收起</span>
              </>
            ) : (
              <>
                <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
                <span>展开压缩拓扑</span>
              </>
            )}
          </Button>
        </div>
      </div>

      {visible && (
        <div
          className={`relative w-full bg-[var(--bg-inset)] transition-[height] duration-200 ${
            expanded ? 'h-72' : 'h-44'
          }`}
        >
          <BabelLatticeCanvas
            theme={theme}
            interactive={effective3D}
            enable3D={effective3D}
            compressionRatioPct={savingsRatePct}
            origTokens={origTokens}
            sentTokens={sentTokens}
            requestsTotal={requestsTotal}
            adoptedTotal={adoptedTotal}
            fastPathTotal={fastPathTotal}
            circuitState={normalizedCircuit}
            className="h-full w-full"
          />
          <div className="pointer-events-none absolute top-2 right-3 hidden font-mono text-xs text-[var(--text-muted)] sm:block">
            {effective3D
              ? '交互式 WebGL 已按需加载（支持拖拽旋转）'
              : '默认低功耗静态拓扑 · 点击「启用交互式 3D」按需加载 WebGL'}
          </div>
        </div>
      )}
    </section>
  );
}

const ProxyLatticeShowcase = memo(ProxyLatticeShowcaseInner);
ProxyLatticeShowcase.displayName = 'ProxyLatticeShowcase';

export default ProxyLatticeShowcase;
