import { useState } from 'react';
import { Box, ChevronDown, ChevronUp, Maximize2, Minimize2 } from 'lucide-react';
import BabelLatticeCanvas from '../three/BabelLatticeCanvas';
import Button from '../ui/Button';
import { useResolvedTheme } from './formatters';

export interface ProxyLatticeShowcaseProps {
  requestsTotal: number;
  adoptedTotal: number;
  fastPathTotal: number;
}

export default function ProxyLatticeShowcase({
  requestsTotal,
  adoptedTotal,
  fastPathTotal,
}: ProxyLatticeShowcaseProps) {
  const theme = useResolvedTheme();
  const [visible, setVisible] = useState(true);
  const [expanded, setExpanded] = useState(false);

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
              交互式 3D 语义晶格 (Semantic Lattice)
            </h2>
          </div>
          <div className="flex flex-wrap items-center gap-3 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2 w-2 rounded-[1px] bg-[var(--status-ok)]" aria-hidden="true" />
              <span>极速无损 {fastPathTotal.toLocaleString()}</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2 w-2 rounded-[1px] bg-[var(--accent-primary)]" aria-hidden="true" />
              <span>语义压缩 {adoptedTotal.toLocaleString()}</span>
            </span>
            <span>总样本 {requestsTotal.toLocaleString()}</span>
          </div>
        </div>

        <div className="flex items-center gap-1.5">
          {visible && (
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
                <span>展开 3D 晶格</span>
              </>
            )}
          </Button>
        </div>
      </div>

      {visible && (
        <div
          className={`relative w-full bg-[var(--bg-inset)] transition-[height] duration-200 ${
            expanded ? 'h-72' : 'h-36'
          }`}
        >
          <BabelLatticeCanvas theme={theme} interactive className="h-full w-full" />
          <div className="pointer-events-none absolute bottom-2 right-3 hidden font-mono text-xs text-[var(--text-muted)] sm:block">
            支持鼠标悬停与拖拽旋转（减弱动画偏好自动切换静态矢量图）
          </div>
        </div>
      )}
    </section>
  );
}
