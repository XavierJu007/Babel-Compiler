import { redactDiagnosticText } from '../../api/client';
import type { AuditHistoryEntry, AuditHistoryStorage, AuditHistorySummary } from '../../api/types';

export function formatBytes(bytes?: number): string {
  const n = Math.max(0, Number(bytes) || 0);
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(2)} MB`;
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${Math.round(n)} B`;
}

export function neutralizeCSVFormula(value: string): string {
  if (!value) return '';
  if (/^[\t\r\n]|^\s*[=+\-@|]/.test(value)) {
    return `'${value}`;
  }
  return value;
}

export function escapeCSVCell(value: unknown): string {
  const raw = neutralizeCSVFormula(String(value ?? ''));
  if (/[",\n\r]/.test(raw)) {
    return `"${raw.replace(/"/g, '""')}"`;
  }
  return raw;
}

function redactDiagnosticValue<T>(value: T): T {
  if (typeof value === 'string') {
    return redactDiagnosticText(value) as T;
  }
  if (Array.isArray(value)) {
    return value.map((item) => redactDiagnosticValue(item)) as T;
  }
  if (value !== null && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      out[k] = redactDiagnosticValue(v);
    }
    return out as T;
  }
  return value;
}

export function sanitizeAuditEntry(entry: AuditHistoryEntry): AuditHistoryEntry {
  const redacted = redactDiagnosticValue(entry);
  return {
    ...redacted,
    reason: redactDiagnosticText(entry.reason || ''),
    original: redactDiagnosticText(entry.original || ''),
    compiled: redactDiagnosticText(entry.compiled || ''),
  };
}

export function buildAuditCSV(entries: AuditHistoryEntry[]): string {
  const cols: Array<keyof AuditHistoryEntry> = [
    'id',
    'created_at',
    'source',
    'protocol',
    'role',
    'decision',
    'upstream_status',
    'elapsed_ms',
    'strategy',
    'cache_hit',
    'redacted',
    'ratio',
    'validation_method',
    'saved_tokens',
    'real_prompt_tokens',
    'upstream_cached_tokens',
    'original_chars',
    'compiled_chars',
    'body_evicted',
    'domains',
    'reason',
    'original',
    'compiled',
  ];

  const rows = [cols.join(',')];
  for (const raw of entries) {
    const item = sanitizeAuditEntry(raw);
    rows.push(
      cols
        .map((col) => {
          const val = col === 'domains' ? (item.domains ?? []).join('|') : item[col];
          return escapeCSVCell(val);
        })
        .join(','),
    );
  }
  return `\uFEFF${rows.join('\n')}`;
}

export function buildAuditJSON(
  entries: AuditHistoryEntry[],
  filters: Record<string, string>,
  summary?: AuditHistorySummary | null,
  storage?: AuditHistoryStorage | null,
): string {
  return JSON.stringify(
    {
      exported_at: new Date().toISOString(),
      filters,
      summary: summary ?? {},
      storage: storage ?? {},
      count: entries.length,
      entries: entries.map(sanitizeAuditEntry),
    },
    (_key, value) => (typeof value === 'string' ? redactDiagnosticText(value) : value),
    2,
  );
}
