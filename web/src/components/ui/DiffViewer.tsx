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

export interface TokenSpan {
  kind: 'same' | 'remove' | 'add';
  text: string;
}

interface PairedRow {
  kind: 'same' | 'change' | 'remove' | 'add';
  leftText?: string;
  rightText?: string;
  leftSpans?: TokenSpan[];
  rightSpans?: TokenSpan[];
}

interface UnifiedRow {
  kind: 'same' | 'remove' | 'add';
  text: string;
  spans?: TokenSpan[];
}

const LINE_LCS_CELL_LIMIT = 250_000;
const TOKEN_LCS_CELL_LIMIT = 25_000;
const TOKEN_REGEX = /\s+|[A-Za-z0-9_.-]+|[\u4e00-\u9fff]|./g;

function tokenizeLine(line: string): string[] {
  if (!line) return [];
  return line.match(TOKEN_REGEX) ?? [line];
}

function mergeSpans(spans: TokenSpan[]): TokenSpan[] {
  const merged: TokenSpan[] = [];
  for (const span of spans) {
    if (!span.text) continue;
    const prev = merged[merged.length - 1];
    if (prev && prev.kind === span.kind) {
      prev.text += span.text;
    } else {
      merged.push({ ...span });
    }
  }
  return merged;
}

function fallbackPrefixSuffixTokens(
  a: string[],
  b: string[],
): { left: TokenSpan[]; right: TokenSpan[] } {
  let prefix = 0;
  const minLen = Math.min(a.length, b.length);
  while (prefix < minLen && a[prefix] === b[prefix]) prefix++;

  let suffix = 0;
  while (
    suffix < minLen - prefix &&
    a[a.length - 1 - suffix] === b[b.length - 1 - suffix]
  ) {
    suffix++;
  }

  const left: TokenSpan[] = [];
  const right: TokenSpan[] = [];
  if (prefix > 0) {
    const sharedPrefix = a.slice(0, prefix).join('');
    left.push({ kind: 'same', text: sharedPrefix });
    right.push({ kind: 'same', text: sharedPrefix });
  }
  const midLeft = a.slice(prefix, a.length - suffix).join('');
  const midRight = b.slice(prefix, b.length - suffix).join('');
  if (midLeft) left.push({ kind: 'remove', text: midLeft });
  if (midRight) right.push({ kind: 'add', text: midRight });
  if (suffix > 0) {
    const sharedSuffix = a.slice(a.length - suffix).join('');
    left.push({ kind: 'same', text: sharedSuffix });
    right.push({ kind: 'same', text: sharedSuffix });
  }
  return { left: mergeSpans(left), right: mergeSpans(right) };
}

export function computeTokenDiff(
  leftLine: string,
  rightLine: string,
): { left: TokenSpan[]; right: TokenSpan[] } {
  if (leftLine === rightLine) {
    const same: TokenSpan[] = leftLine ? [{ kind: 'same', text: leftLine }] : [];
    return { left: same, right: same };
  }
  const a = tokenizeLine(leftLine);
  const b = tokenizeLine(rightLine);
  const m = a.length;
  const n = b.length;

  if (m === 0 || n === 0 || m * n > TOKEN_LCS_CELL_LIMIT) {
    return fallbackPrefixSuffixTokens(a, b);
  }

  const dp: Uint32Array[] = Array.from({ length: m + 1 }, () => new Uint32Array(n + 1));
  for (let i = m - 1; i >= 0; i--) {
    const row = dp[i];
    const nextRow = dp[i + 1];
    for (let j = n - 1; j >= 0; j--) {
      row[j] = a[i] === b[j] ? 1 + nextRow[j + 1] : Math.max(nextRow[j], row[j + 1]);
    }
  }

  const left: TokenSpan[] = [];
  const right: TokenSpan[] = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (a[i] === b[j]) {
      left.push({ kind: 'same', text: a[i] });
      right.push({ kind: 'same', text: b[j] });
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      left.push({ kind: 'remove', text: a[i++] });
    } else {
      right.push({ kind: 'add', text: b[j++] });
    }
  }
  while (i < m) left.push({ kind: 'remove', text: a[i++] });
  while (j < n) right.push({ kind: 'add', text: b[j++] });

  return { left: mergeSpans(left), right: mergeSpans(right) };
}

export function computeLineDiff(original: string, compiled: string): DiffLine[] {
  const a = original.split('\n');
  const b = compiled.split('\n');
  const m = a.length;
  const n = b.length;

  // Guard huge prompts with a fast linear prefix/suffix fallback so UI stays responsive.
  if (m * n > LINE_LCS_CELL_LIMIT) {
    let prefix = 0;
    const minLen = Math.min(m, n);
    while (prefix < minLen && a[prefix] === b[prefix]) prefix++;
    let suffix = 0;
    while (suffix < minLen - prefix && a[m - 1 - suffix] === b[n - 1 - suffix]) suffix++;

    const out: DiffLine[] = [];
    for (let i = 0; i < prefix; i++) out.push({ kind: 'same', text: a[i] });
    for (let i = prefix; i < m - suffix; i++) out.push({ kind: 'remove', text: a[i] });
    for (let j = prefix; j < n - suffix; j++) out.push({ kind: 'add', text: b[j] });
    for (let i = m - suffix; i < m; i++) out.push({ kind: 'same', text: a[i] });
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

function buildDiffViews(original: string, compiled: string): {
  paired: PairedRow[];
  unified: UnifiedRow[];
  removedLines: number;
  addedLines: number;
} {
  const lines = computeLineDiff(original, compiled);
  const paired: PairedRow[] = [];
  const unified: UnifiedRow[] = [];
  let removedLines = 0;
  let addedLines = 0;

  let idx = 0;
  while (idx < lines.length) {
    const current = lines[idx];
    if (current.kind === 'same') {
      paired.push({ kind: 'same', leftText: current.text, rightText: current.text });
      unified.push({ kind: 'same', text: current.text });
      idx++;
      continue;
    }

    const removes: string[] = [];
    const adds: string[] = [];
    while (idx < lines.length && lines[idx].kind === 'remove') {
      removes.push(lines[idx].text);
      removedLines++;
      idx++;
    }
    while (idx < lines.length && lines[idx].kind === 'add') {
      adds.push(lines[idx].text);
      addedLines++;
      idx++;
    }

    const pairCount = Math.min(removes.length, adds.length);
    const leftTokensByIdx: Array<TokenSpan[] | undefined> = [];
    const rightTokensByIdx: Array<TokenSpan[] | undefined> = [];

    for (let k = 0; k < pairCount; k++) {
      const { left, right } = computeTokenDiff(removes[k], adds[k]);
      leftTokensByIdx[k] = left;
      rightTokensByIdx[k] = right;
      paired.push({
        kind: 'change',
        leftText: removes[k],
        rightText: adds[k],
        leftSpans: left,
        rightSpans: right,
      });
    }
    for (let k = pairCount; k < removes.length; k++) {
      paired.push({
        kind: 'remove',
        leftText: removes[k],
        leftSpans: removes[k] ? [{ kind: 'remove', text: removes[k] }] : [],
      });
    }
    for (let k = pairCount; k < adds.length; k++) {
      paired.push({
        kind: 'add',
        rightText: adds[k],
        rightSpans: adds[k] ? [{ kind: 'add', text: adds[k] }] : [],
      });
    }

    for (let k = 0; k < removes.length; k++) {
      unified.push({
        kind: 'remove',
        text: removes[k],
        spans: leftTokensByIdx[k] ?? (removes[k] ? [{ kind: 'remove', text: removes[k] }] : []),
      });
    }
    for (let k = 0; k < adds.length; k++) {
      unified.push({
        kind: 'add',
        text: adds[k],
        spans: rightTokensByIdx[k] ?? (adds[k] ? [{ kind: 'add', text: adds[k] }] : []),
      });
    }
  }

  return { paired, unified, removedLines, addedLines };
}

function renderSpans(spans: TokenSpan[] | undefined, fallbackText: string) {
  if (!spans || spans.length === 0) {
    return fallbackText || ' ';
  }
  return spans.map((span, idx) => {
    if (span.kind === 'remove') {
      return (
        <del
          key={idx}
          data-diff-token="remove"
          className="rounded-[2px] bg-[var(--status-error-tint)] px-0.5 text-[var(--status-error)] no-underline font-medium"
        >
          {span.text}
        </del>
      );
    }
    if (span.kind === 'add') {
      return (
        <ins
          key={idx}
          data-diff-token="add"
          className="rounded-[2px] bg-[var(--status-ok-tint)] px-0.5 text-[var(--status-ok)] no-underline font-medium"
        >
          {span.text}
        </ins>
      );
    }
    return <span key={idx}>{span.text}</span>;
  });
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
  const { paired, unified, removedLines, addedLines } = useMemo(
    () => buildDiffViews(original, compiled),
    [original, compiled],
  );

  return (
    <div className={`babel-hairline-panel overflow-hidden ${className}`.trim()}>
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-1.5">
        <div className="flex items-center gap-2 font-mono text-xs tabular-nums">
          <span className="text-[var(--text-secondary)]">
            对比视图 · {mode === 'side-by-side' ? '并排对照' : '统一差异'}
          </span>
          {(removedLines > 0 || addedLines > 0) && (
            <span className="inline-flex items-center gap-1.5 text-xs">
              <span className="text-[var(--status-error)]">-{removedLines}</span>
              <span className="text-[var(--status-ok)]">+{addedLines}</span>
            </span>
          )}
        </div>
        <div className="flex items-center gap-1">
          <Button
            size="sm"
            variant={mode === 'side-by-side' ? 'primary' : 'ghost'}
            aria-pressed={mode === 'side-by-side'}
            onClick={() => setMode('side-by-side')}
          >
            并排
          </Button>
          <Button
            size="sm"
            variant={mode === 'unified' ? 'primary' : 'ghost'}
            aria-pressed={mode === 'unified'}
            onClick={() => setMode('unified')}
          >
            统一
          </Button>
        </div>
      </div>

      {mode === 'side-by-side' ? (
        <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] md:grid-cols-2 md:divide-x md:divide-y-0">
          <div className="min-w-0">
            <div className="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1 font-mono text-xs text-[var(--text-muted)]">
              {originalLabel}
            </div>
            <div className="max-h-96 overflow-auto p-2 font-mono text-xs leading-relaxed text-[var(--text-secondary)]">
              {paired.map((row, idx) => {
                if (row.kind === 'add') {
                  return (
                    <div
                      key={idx}
                      className="min-h-[1.35rem] rounded-[3px] bg-[var(--bg-inset)]/40 px-1.5 py-0.5 select-none"
                      aria-hidden="true"
                    >
                      {' '}
                    </div>
                  );
                }
                const hasRemoval = row.kind === 'remove' || row.kind === 'change';
                return (
                  <div
                    key={idx}
                    className={`rounded-[3px] px-1.5 py-0.5 whitespace-pre-wrap break-words ${
                      hasRemoval ? 'bg-[var(--status-error-tint)]/45' : ''
                    }`.trim()}
                  >
                    {row.leftSpans ? renderSpans(row.leftSpans, row.leftText ?? '') : row.leftText || ' '}
                  </div>
                );
              })}
            </div>
          </div>
          <div className="min-w-0">
            <div className="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1 font-mono text-xs text-[var(--text-muted)]">
              {compiledLabel}
            </div>
            <div className="max-h-96 overflow-auto p-2 font-mono text-xs leading-relaxed text-[var(--text-primary)]">
              {paired.map((row, idx) => {
                if (row.kind === 'remove') {
                  return (
                    <div
                      key={idx}
                      className="min-h-[1.35rem] rounded-[3px] bg-[var(--bg-inset)]/40 px-1.5 py-0.5 select-none"
                      aria-hidden="true"
                    >
                      {' '}
                    </div>
                  );
                }
                const hasAddition = row.kind === 'add' || row.kind === 'change';
                return (
                  <div
                    key={idx}
                    className={`rounded-[3px] px-1.5 py-0.5 whitespace-pre-wrap break-words ${
                      hasAddition ? 'bg-[var(--status-ok-tint)]/45' : ''
                    }`.trim()}
                  >
                    {row.rightSpans ? renderSpans(row.rightSpans, row.rightText ?? '') : row.rightText || ' '}
                  </div>
                );
              })}
            </div>
          </div>
        </div>
      ) : (
        <div className="max-h-96 overflow-auto bg-[var(--bg-inset)] p-2 font-mono text-xs leading-relaxed">
          {unified.map((line, index) => {
            const prefix = line.kind === 'remove' ? '-' : line.kind === 'add' ? '+' : ' ';
            const rowStyle =
              line.kind === 'remove'
                ? 'bg-[var(--status-error-tint)]/45 text-[var(--text-primary)]'
                : line.kind === 'add'
                  ? 'bg-[var(--status-ok-tint)]/45 text-[var(--text-primary)]'
                  : 'text-[var(--text-secondary)]';
            const prefixStyle =
              line.kind === 'remove'
                ? 'text-[var(--status-error)]'
                : line.kind === 'add'
                  ? 'text-[var(--status-ok)]'
                  : 'opacity-70';
            return (
              <div key={index} className={`flex gap-2 rounded-[4px] px-2 py-0.5 ${rowStyle}`}>
                <span className={`select-none ${prefixStyle}`}>{prefix}</span>
                <div className="min-w-0 flex-1 whitespace-pre-wrap break-words">
                  {line.spans ? renderSpans(line.spans, line.text) : line.text || ' '}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
