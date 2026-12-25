import { describe, expect, it } from 'vitest';
import type { AuditHistoryEntry, ProxyLog, RequestMetering } from '../../api/types';
import {
  extractCompactBlockDelta,
  formatSiblingBlockLabels,
  groupRecordsByRequest,
  normalizeRoleBucket,
  parseBlockTokenPair,
  pickRepresentativeEntry,
} from './requestGroups';

function makeProxyLog(overrides: Partial<ProxyLog> = {}): ProxyLog {
  return {
    id: '1700000000-1',
    timestamp: '2026-12-24 12:00:00',
    protocol: 'anthropic',
    client_name: 'Claude Code',
    dialect: 'babel',
    role: 'system',
    decision: 'adopted',
    ratio: '文本 Token（估算）1000→600 (减少40.0%)',
    cache_hit: false,
    redacted: false,
    elapsed_ms: 45,
    original: 'orig',
    compiled: 'comp',
    ...overrides,
  };
}

function makeMetering(overrides: Partial<RequestMetering> = {}): RequestMetering {
  return {
    original_tokens: 4000,
    sent_tokens: 2400,
    saved_tokens: 1600,
    candidate_tokens: 2400,
    compiler_input_tokens: 0,
    compiler_output_tokens: 0,
    validator_input_tokens: 0,
    validator_output_tokens: 0,
    precision: 'exact',
    gross_saved_usd: 0.01,
    compiler_cost_usd: 0,
    validator_cost_usd: 0,
    net_saved_usd: 0.01,
    ...overrides,
  };
}

describe('requestGroups shared grouping & anti-double-counting logic', () => {
  it('groups interleaved concurrent requests by request_id while preserving first-seen page order and canonical sibling order', () => {
    // Newest-first API order with interleaved concurrent req-A and req-B
    const records: ProxyLog[] = [
      makeProxyLog({ id: '1700-14', request_id: 'req-A', role: 'user', timestamp: '12:00:04' }),
      makeProxyLog({ id: '1700-13', request_id: 'req-B', role: 'user', timestamp: '12:00:03' }),
      makeProxyLog({ id: '1700-12', request_id: 'req-A', role: 'tool_result', timestamp: '12:00:02' }),
      makeProxyLog({ id: '1700-11', request_id: 'req-A', role: 'tool_result', timestamp: '12:00:02' }),
      makeProxyLog({ id: '1700-10', request_id: 'req-B', role: 'system', timestamp: '12:00:01' }),
      makeProxyLog({ id: '1700-09', request_id: 'req-A', role: 'tools', timestamp: '12:00:01' }),
      makeProxyLog({ id: '1700-08', request_id: 'req-A', role: 'system', timestamp: '12:00:00' }),
    ];

    const groups = groupRecordsByRequest(records);
    expect(groups).toHaveLength(2);

    // First-seen page order: req-A appeared at index 0, req-B at index 1
    expect(groups[0].groupKey).toBe('req:req-A');
    expect(groups[0].isGrouped).toBe(true);
    expect(groups[0].newestEntry.id).toBe('1700-14');
    // Canonical order: system (0) -> tools (1) -> tool_result seq 11 then seq 12 (2) -> user (4)
    expect(groups[0].entries.map((e) => e.id)).toEqual([
      '1700-08',
      '1700-09',
      '1700-11',
      '1700-12',
      '1700-14',
    ]);
    expect(groups[0].blockLabels).toEqual([
      'system',
      'tools',
      'tool_result #1',
      'tool_result #2',
      'user',
    ]);
    expect(groups[0].summary.rolesLabel).toBe('system · tools · tool_result×2 +1');
    expect(groups[0].summary.rolesFullTitle).toBe('system · tools · tool_result×2 · user');

    expect(groups[1].groupKey).toBe('req:req-B');
    expect(groups[1].entries.map((e) => e.id)).toEqual(['1700-10', '1700-13']);
  });

  it('keeps records without request_id (or blank request_id) strictly standalone and never merges them', () => {
    const records: ProxyLog[] = [
      makeProxyLog({ id: 'legacy-1', request_id: undefined }),
      makeProxyLog({ id: 'legacy-2', request_id: '' }),
      makeProxyLog({ id: 'legacy-3', request_id: '   ' }),
      makeProxyLog({ id: 'single-req-1', request_id: 'req-only-one' }),
    ];

    const groups = groupRecordsByRequest(records);
    expect(groups).toHaveLength(4);
    expect(groups.every((g) => !g.isGrouped)).toBe(true);
    expect(groups[0].groupKey).toBe('entry:legacy-1');
    expect(groups[1].groupKey).toBe('entry:legacy-2');
    expect(groups[2].groupKey).toBe('entry:legacy-3');
    expect(groups[3].groupKey).toBe('req:req-only-one');
  });

  it('Tier 1: reads shared request-level metering ONCE (zero double-counting) and takes max elapsed_ms', () => {
    const sharedMetering = makeMetering({
      original_tokens: 5000,
      sent_tokens: 3000,
      saved_tokens: 2000,
      precision: 'exact',
    });
    const records: ProxyLog[] = [
      makeProxyLog({
        id: '1700-3',
        request_id: 'req-tier1',
        role: 'user',
        decision: 'kept_original',
        ratio: '0.0%',
        elapsed_ms: 12,
        metering: sharedMetering,
      }),
      makeProxyLog({
        id: '1700-2',
        request_id: 'req-tier1',
        role: 'tools',
        decision: 'local_fast',
        ratio: '文本 Token（精确）2000→1000 (减少50.0%)',
        elapsed_ms: 8,
        metering: sharedMetering,
      }),
      makeProxyLog({
        id: '1700-1',
        request_id: 'req-tier1',
        role: 'system',
        decision: 'adopted',
        cache_hit: true,
        ratio: '文本 Token（精确）3000→2000 (减少33.3%)',
        elapsed_ms: 185,
        metering: sharedMetering,
      }),
    ];

    const [group] = groupRecordsByRequest(records);
    // MUST NOT multiply 5000*3 = 15000 or sum 12+8+185 = 205
    expect(group.summary.originalTokens).toBe(5000);
    expect(group.summary.sentTokens).toBe(3000);
    expect(group.summary.savedTokens).toBe(2000);
    expect(group.summary.savedPctLabel).toBe('-40.0%');
    expect(group.summary.tokenSummaryText).toBe('5,000 → 3,000');
    expect(group.summary.elapsedMs).toBe(185);
    expect(group.summary.decision).toBe('adopted');
    expect(group.summary.cacheHit).toBe(true);
    expect(group.representative.id).toBe('1700-1');
  });

  it('Tier 1 reconciles mixed metering mismatch identically to RequestInspectorDrawer', () => {
    const mixedMetering = makeMetering({
      original_tokens: 2000,
      sent_tokens: 1800,
      saved_tokens: 500,
      precision: 'mixed',
    });
    const [group] = groupRecordsByRequest([
      makeProxyLog({ id: 'm-1', request_id: 'req-mix', role: 'system', metering: mixedMetering }),
      makeProxyLog({ id: 'm-2', request_id: 'req-mix', role: 'user', metering: mixedMetering }),
    ]);

    expect(group.summary.displayAfterTokens).toBe(1500);
    expect(group.summary.tokenSummaryText).toBe('2,000 → 1,500');
    expect(group.summary.savedPctLabel).toBe('-25.0%');
  });

  it('Tier 2: takes max of shared est_orig_tokens/real_prompt_tokens and reads ONE sibling block_reasons without double-counting', () => {
    const sharedReasons = [
      { role: 'system', strategy: 'llm_compile', reason_code: 'adopted', reason_label: '已采用', orig_tokens: 1200, saved_tokens: 400 },
      { role: 'tools', strategy: 'local_fast', reason_code: 'adopted_local', reason_label: '本地压缩', orig_tokens: 800, saved_tokens: 200 },
    ];
    const [group] = groupRecordsByRequest([
      makeProxyLog({
        id: 't2-2',
        request_id: 'req-t2',
        role: 'tools',
        decision: 'local_fast',
        est_orig_tokens: 2000,
        real_prompt_tokens: 1400,
        block_reasons: sharedReasons,
      }),
      makeProxyLog({
        id: 't2-1',
        request_id: 'req-t2',
        role: 'system',
        decision: 'adopted',
        est_orig_tokens: 2000,
        real_prompt_tokens: 1400,
        block_reasons: sharedReasons,
      }),
    ]);

    expect(group.summary.originalTokens).toBe(2000);
    expect(group.summary.sentTokens).toBe(1400);
    expect(group.summary.savedTokens).toBe(600);
    expect(group.summary.savedPctLabel).toBe('-30.0%');
  });

  it('Tier 3: sums per-block ratios cleanly when request-level totals are absent, excluding rejected blocks', () => {
    const entries: AuditHistoryEntry[] = [
      {
        id: 't3-1',
        request_id: 'req-t3',
        created_at: '2026-12-24T12:00:00Z',
        unix_ts: 1700000000,
        timestamp: '12:00:00',
        source: 'proxy',
        protocol: 'openai',
        role: 'system',
        decision: 'adopted',
        ratio: '文本 Token（估算）1000→600 (减少40.0%)',
        original: 'a',
        compiled: 'b',
      },
      {
        id: 't3-2',
        request_id: 'req-t3',
        created_at: '2026-12-24T12:00:00Z',
        unix_ts: 1700000000,
        timestamp: '12:00:00',
        source: 'proxy',
        protocol: 'openai',
        role: 'tools',
        decision: 'local_fast',
        ratio: '文本 Token（估算）500→350 (减少30.0%)',
        original: 'c',
        compiled: 'd',
      },
      {
        id: 't3-3',
        request_id: 'req-t3',
        created_at: '2026-12-24T12:00:00Z',
        unix_ts: 1700000000,
        timestamp: '12:00:00',
        source: 'proxy',
        protocol: 'openai',
        role: 'user',
        decision: 'failed',
        ratio: '未采纳候选 400→200 tok',
        original: 'e',
        compiled: 'f',
      },
    ];

    const [group] = groupRecordsByRequest(entries);
    expect(group.summary.originalTokens).toBe(1500);
    expect(group.summary.sentTokens).toBe(950);
    expect(group.summary.savedTokens).toBe(550);
    expect(group.summary.tokenSummaryText).toBe('1,500 → 950');
  });

  it('handles Dry-Run and all-rejected groups honestly without claiming realized savings', () => {
    const dryMetering = makeMetering({
      original_tokens: 3000,
      sent_tokens: 3000,
      candidate_tokens: 1800,
      saved_tokens: 1200,
    });
    const [dryGroup] = groupRecordsByRequest([
      makeProxyLog({
        id: 'dr-1',
        request_id: 'req-dry',
        mode: 'dry_run',
        decision: 'dry_run_would_adopt',
        metering: dryMetering,
      }),
      makeProxyLog({
        id: 'dr-2',
        request_id: 'req-dry',
        role: 'user',
        mode: 'dry_run',
        decision: 'dry_run',
        metering: dryMetering,
      }),
    ]);

    expect(dryGroup.summary.isDryRun).toBe(true);
    expect(dryGroup.summary.sentTokens).toBe(3000);
    expect(dryGroup.summary.candidateTokens).toBe(1800);
    expect(dryGroup.summary.savedTokens).toBe(1200);
    expect(dryGroup.summary.tokenSummaryText).toBe('透传 3,000 (候选 1,800)');

    const [rejGroup] = groupRecordsByRequest([
      makeProxyLog({
        id: 'rj-1',
        request_id: 'req-rej',
        decision: 'failed',
        metering: makeMetering({ original_tokens: 1000, sent_tokens: 600, saved_tokens: 400 }),
      }),
      makeProxyLog({
        id: 'rj-2',
        request_id: 'req-rej',
        role: 'user',
        decision: 'kept_original',
      }),
    ]);

    expect(rejGroup.summary.decision).toBe('failed');
    expect(rejGroup.summary.isRejected).toBe(true);
    expect(rejGroup.summary.savedTokens).toBe(0);
    expect(rejGroup.summary.savedPctLabel).toBeNull();
  });

  it('extractCompactBlockDelta ignores request-level metering and suppresses rejected savings', () => {
    const blockWithHugeRequestMetering = makeProxyLog({
      id: 'blk-1',
      role: 'tool_result',
      decision: 'local_fast',
      ratio: '文本 Token（精确）500→300 (减少40.0%)',
      metering: makeMetering({ original_tokens: 99999, sent_tokens: 10000, saved_tokens: 89999 }),
    });
    const delta = extractCompactBlockDelta(blockWithHugeRequestMetering);
    expect(delta.origTokens).toBe(500);
    expect(delta.afterTokens).toBe(300);
    expect(delta.savedTokens).toBe(200);
    expect(delta.tokenPair).toBe('500 → 300');
    expect(delta.pctLabel).toBe('-40.0%');

    const rejectedBlock = makeProxyLog({
      id: 'blk-2',
      decision: 'failed',
      ratio: '未采纳候选 500→300 tok',
    });
    const rejDelta = extractCompactBlockDelta(rejectedBlock);
    expect(rejDelta.isRejected).toBe(true);
    expect(rejDelta.savedTokens).toBe(0);
    expect(rejDelta.pctLabel).toBeNull();
    expect(rejDelta.tokenPair).toBeNull();
  });

  it('disambiguates duplicate roles while leaving unique roles exact and classifies tool:* into tools bucket', () => {
    expect(normalizeRoleBucket('tool:read_file')).toBe('tools');
    expect(normalizeRoleBucket('tool:get_tool_result')).toBe('tools');
    expect(normalizeRoleBucket('tool_result')).toBe('tool_result');
    expect(normalizeRoleBucket('developer')).toBe('system');

    const labels = formatSiblingBlockLabels([
      makeProxyLog({ id: '1', role: 'system' }),
      makeProxyLog({ id: '2', role: 'tool:read_file' }),
      makeProxyLog({ id: '3', role: 'tool_result' }),
      makeProxyLog({ id: '4', role: 'tool_result' }),
      makeProxyLog({ id: '5', role: 'user' }),
    ]);
    expect(labels).toEqual(['system', 'tool:read_file', 'tool_result #1', 'tool_result #2', 'user']);

    expect(parseBlockTokenPair('文本 Token（估算）1,500→900 (减少40.0%)')).toEqual({
      origTokens: 1500,
      afterTokens: 900,
      savedTokens: 600,
      pct: 40,
    });
  });

  it('pickRepresentativeEntry prefers payload-carrying entry, then highest decision priority, tie-breaking to first canonical block', () => {
    const s1 = makeProxyLog({ id: '1', role: 'system', decision: 'kept_original' });
    const s2 = makeProxyLog({
      id: '2',
      role: 'tools',
      decision: 'local_fast',
      metering: makeMetering(),
    });
    const s3 = makeProxyLog({
      id: '3',
      role: 'user',
      decision: 'adopted',
      metering: makeMetering(),
    });
    expect(pickRepresentativeEntry([s1, s2, s3], s3).id).toBe('3');

    // Equal payload and priority tie-breaks to first canonical block (system)
    const eq1 = makeProxyLog({ id: 'a', role: 'system', decision: 'adopted', metering: makeMetering() });
    const eq2 = makeProxyLog({ id: 'b', role: 'tools', decision: 'adopted', metering: makeMetering() });
    expect(pickRepresentativeEntry([eq1, eq2], eq2).id).toBe('a');
  });
});
