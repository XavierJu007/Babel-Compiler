import { useMemo, useState } from 'react';
import Button from './Button';

export type DiffMode = 'side-by-side' | 'unified';

export interface DiffViewerProps {
  original: string;
  compiled: string;
  originalLabel?: string;
  compiledLabel?: string;
  defaultMode?: DiffMode;
  className?: string;
}

interface DiffLine {
  kind: 'same' | 'remove' | 'add';
  text: string;
}

function computeLineDiff(original: string, compiled: string): DiffLine[] {
  const a = original.split('\n');
  const b = compiled.split('\n');
  const m = a.length;
  const n = b.length;

  // Guard huge prompts with a fast linear prefix/suffix fallback so UI stays responsive.
  if (m * n > 250000) {
    const out: DiffLine[] = [];
    for (const line of a) out.push({ kind: 'remove', text: line });
    for (const line of b) out.push({ kind: 'add', text: line });
    return out;
  }

  const dp: number[][] = Array.from({ length: m + 1 }, () => new Array<number>(n + 1).fill(0));
  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      dp[i][j] = a[i] === b[j] ? 1 + dp[i + 1][j + 1] : Math.max(dp[i + 1][j], dp[i][j + 1]);
    }
  }

  const result: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (a[i] === b[j]) {
      result.push({ kind: 'same', text: a[i] });
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      result.push({ kind: 'remove', text: a[i] });
      i++;
    } else {
      result.push({ kind: 'add', text: b[j] });
      j++;
    }
  }
  while (i < m) {
    result.push({ kind: 'remove', text: a[i++] });
  }
  while (j < n) {
    result.push({ kind: 'add', text: b[j++] });
  }
  return result;
}

export default function DiffViewer({
  original,
  compiled,
  originalLabel = '原文 (Original)',
  compiledLabel = '编译候选 (Compiled)',
  defaultMode = 'side-by-side',
  className = '',
}: DiffViewerProps) {
  const [mode, setMode] = useState<DiffMode>(defaultMode);
  const diffLines = useMemo(() => computeLineDiff(original, compiled), [original, compiled]);

  return (
    <div className={`babel-hairline-panel overflow-hidden ${className}`.trim()}>
      <div className="flex items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-1.5">
        <span className="font-mono text-xs text-[var(--text-secondary)]">
          对比视图 · {mode === 'side-by-side' ? '并排对照' : '统一差异'}
        </span>
        <div className="flex items-center gap-1">
          <Button
            size="sm"
            variant={mode === 'side-by-side' ? 'primary' : 'ghost'}
            onClick={() => setMode('side-by-side')}
          >
            并排
          </Button>
          <Button
            size="sm"
            variant={mode === 'unified' ? 'primary' : 'ghost'}
            onClick={() => setMode('unified')}
          >
            统一
          </Button>
        </div>
      </div>

      {mode === 'side-by-side' ? (
        <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] md:grid-cols-2 md:divide-x md:divide-y-0">
          <div className="min-w-0">
            <div className="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1 font-mono text-[11px] text-[var(--text-muted)]">
              {originalLabel}
            </div>
            <pre className="m-0 max-h-96 overflow-auto p-3 font-mono text-xs leading-relaxed text-[var(--text-secondary)] whitespace-pre-wrap break-words">
              {original}
            </pre>
          </div>
          <div className="min-w-0">
            <div className="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1 font-mono text-[11px] text-[var(--text-muted)]">
              {compiledLabel}
            </div>
            <pre className="m-0 max-h-96 overflow-auto p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] whitespace-pre-wrap break-words">
              {compiled}
            </pre>
          </div>
        </div>
      ) : (
        <div className="max-h-96 overflow-auto bg-[var(--bg-inset)] p-2 font-mono text-xs leading-relaxed">
          {diffLines.map((line, index) => {
            const prefix = line.kind === 'remove' ? '-' : line.kind === 'add' ? '+' : ' ';
            const rowStyle =
              line.kind === 'remove'
                ? 'bg-[var(--status-error-tint)] text-[var(--status-error)]'
                : line.kind === 'add'
                  ? 'bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                  : 'text-[var(--text-secondary)]';
            return (
              <div key={index} className={`flex gap-2 rounded-[4px] px-2 py-0.5 ${rowStyle}`}>
                <span className="select-none opacity-70">{prefix}</span>
                <span className="whitespace-pre-wrap break-words">{line.text || ' '}</span>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
