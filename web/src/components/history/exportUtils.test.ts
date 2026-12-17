import { describe, expect, it } from 'vitest';
import type { AuditHistoryEntry } from '../../api/types';
import { buildAuditCSV, buildAuditJSON, sanitizeAuditEntry } from './exportUtils';

const SECRET_QUERY = 'AIzaSySecret1234567890';
const SECRET_SK = 'sk-proj-secret1234567890abcdef';
const SECRET_BEARER = 'secret-tok-99999999';
const SECRET_ASSIGN = 'mySuperSecretKey99';

function makeEntryWithNestedSecrets(): AuditHistoryEntry {
  return {
    id: 'aud-sec02-1',
    created_at: '2026-12-17T10:00:00Z',
    unix_ts: 1700000000,
    timestamp: '2026-12-17 10:00:00',
    source: 'proxy',
    protocol: 'gemini',
    role: `tool:?key=${SECRET_QUERY}`,
    decision: 'kept_original',
    reason: `reason ${SECRET_SK}`,
    reason_code: 'validation_failed_fallback',
    reason_label: `校验失败 Bearer ${SECRET_BEARER}`,
    reason_detail: `dropped literal "https://generativelanguage.googleapis.com/v1beta/models?key=${SECRET_QUERY}" and api_key="${SECRET_ASSIGN}"`,
    why_adopted: [`evidence ${SECRET_SK} and Bearer ${SECRET_BEARER}`],
    block_reasons: [
      {
        role: `tool:?key=${SECRET_QUERY}`,
        strategy: 'deep',
        reason_code: 'validation_failed_fallback',
        reason_label: `fallback ${SECRET_SK}`,
        validation_method: 'local_guards',
      },
    ],
    stages: [
      {
        name: 'validate',
        label: '语义校验',
        executed: true,
        status: 'failed',
        duration_ms: 14,
        method: 'local_guards',
        detail: `stage detail Bearer ${SECRET_BEARER} & ${SECRET_SK}`,
        evidence: [
          `missing "https://host/v1?key=${SECRET_QUERY}"`,
          `api_key="${SECRET_ASSIGN}"`,
        ],
        attempts: [
          {
            attempt: 1,
            method: 'local_guards',
            status: 'failed',
            duration_ms: 14,
            detail: `attempt detail ${SECRET_SK}`,
            issues: [
              `dropped literal: "https://host/v1?key=${SECRET_QUERY}"`,
              `header Bearer ${SECRET_BEARER}`,
            ],
          },
        ],
      },
    ],
    original: `prompt with ${SECRET_SK}`,
    compiled: `prompt with ?key=${SECRET_QUERY}`,
  };
}

describe('exportUtils redaction (SEC-02)', () => {
  it('redacts secrets nested inside stages, block_reasons, reason_detail, why_adopted, and filters while keeping valid JSON', () => {
    const entry = makeEntryWithNestedSecrets();
    const jsonText = buildAuditJSON([entry], {
      source: 'proxy',
      q: `Bearer ${SECRET_BEARER}`,
    });

    for (const secret of [SECRET_QUERY, SECRET_SK, SECRET_BEARER, SECRET_ASSIGN]) {
      expect(jsonText).not.toContain(secret);
    }
    expect(jsonText).toContain('***[REDACTED]');

    // Must remain strictly valid JSON even when quoted URLs with ?key=... were redacted.
    const parsed = JSON.parse(jsonText) as {
      filters: Record<string, string>;
      entries: AuditHistoryEntry[];
    };
    expect(parsed.filters.q).toBe('Bearer ***[REDACTED]');
    expect(parsed.entries).toHaveLength(1);
    const out = parsed.entries[0];
    expect(out.reason_detail).toContain('?key=***[REDACTED]');
    expect(out.reason_detail).toContain('api_key="***[REDACTED]"');
    expect(out.block_reasons?.[0]?.role).toContain('?key=***[REDACTED]');
    expect(out.stages?.[0]?.evidence?.[0]).toBe('missing "https://host/v1?key=***[REDACTED]"');
    expect(out.stages?.[0]?.attempts?.[0]?.issues?.[0]).toBe('dropped literal: "https://host/v1?key=***[REDACTED]"');
    expect(out.stages?.[0]?.attempts?.[0]?.issues?.[1]).toBe('header Bearer ***[REDACTED]');
  });

  it('redacts nested fields in sanitizeAuditEntry and buildAuditCSV', () => {
    const entry = makeEntryWithNestedSecrets();
    const sanitized = sanitizeAuditEntry(entry);
    const serialized = JSON.stringify(sanitized);
    for (const secret of [SECRET_QUERY, SECRET_SK, SECRET_BEARER, SECRET_ASSIGN]) {
      expect(serialized).not.toContain(secret);
    }

    const csv = buildAuditCSV([entry]);
    for (const secret of [SECRET_QUERY, SECRET_SK, SECRET_BEARER, SECRET_ASSIGN]) {
      expect(csv).not.toContain(secret);
    }
  });
});
