import type { InspectorRecord } from '../components/RequestInspectorDrawer';
import { clampNonNegative, formatExactTokens } from '../formatting/tokens';

export type RequestViewMode = 'grouped' | 'flat';

export type RoleBucketKey = 'system' | 'tools' | 'tool_result' | 'history' | 'user' | 'other';

export const ROLE_BUCKET_ORDER: RoleBucketKey[] = [
  'system',
  'tools',
  'tool_result',
  'history',
  'user',
  'other',
];

const ROLE_RANK: Record<RoleBucketKey, number> = {
  system: 0,
  tools: 1,
  tool_result: 2,
  history: 3,
  user: 4,
  other: 5,
};

export function normalizeRoleBucket(rawRole?: string): RoleBucketKey {
  const r = String(rawRole || '').trim().toLowerCase();
  if (!r) return 'other';
  if (r === 'system' || r === 'developer' || r === 'instructions' || r.startsWith('system')) {
    return 'system';
  }
  if (
    r === 'tools' ||
    r.startsWith('tool:') ||
    r.startsWith('tools') ||
    r.includes('tool_schema') ||
    r.includes('tool_def')
  ) {
    return 'tools';
  }
  if (r === 'tool_result' || r === 'tool_results' || r === 'tool' || r.includes('tool_result')) {
    return 'tool_result';
  }
  if (r === 'history' || r === 'assistant' || r.includes('history')) {
    return 'history';
  }
  if (r === 'user' || r.startsWith('user')) {
    return 'user';
  }
  return 'other';
}

export function isDryRunRecord(record: InspectorRecord): boolean {
  return (
    record.mode === 'dry_run' ||
    record.decision === 'dry_run' ||
    record.decision === 'dry_run_would_adopt' ||
    record.reason_code === 'dry_run'
  );
}

export function isRejectedRecord(record: InspectorRecord): boolean {
  const decision = String(record.decision || '').trim().toLowerCase();
  return decision === 'failed' || decision === 'error';
}

function isNonSavedTerminalDecision(decision?: string): boolean {
  const d = String(decision || '').trim().toLowerCase();
  return d === 'failed' || d === 'error' || d === 'upstream_error' || d === 'canceled';
}

export interface ParsedBlockTokenPair {
  origTokens: number;
  afterTokens: number;
  savedTokens: number;
  pct: number | null;
}

export function parseBlockTokenPair(ratio?: string): ParsedBlockTokenPair | null {
  const raw = String(ratio || '').trim();
  if (!raw) return null;
  const match = raw.match(/(\d[\d,]*)\s*(?:→|->)\s*(\d[\d,]*)/);
  if (!match) return null;
  const origTokens = Number.parseInt(match[1].replace(/,/g, ''), 10);
  const afterTokens = Number.parseInt(match[2].replace(/,/g, ''), 10);
  if (!Number.isFinite(origTokens) || !Number.isFinite(afterTokens) || origTokens <= 0 || afterTokens < 0) {
    return null;
  }
  const savedTokens = Math.max(0, origTokens - afterTokens);
  const pct = savedTokens > 0 ? Math.min(100, (savedTokens / origTokens) * 100) : 0;
  return { origTokens, afterTokens, savedTokens, pct };
}

function parseCompactPctFromRatio(ratio?: string): number | null {
  const raw = String(ratio || '').trim();
  if (!raw) return null;
  const reducedMatch = raw.match(/(?:减少\s*|-)(\d+(?:\.\d+)?)%/);
  if (reducedMatch) {
    const pct = Number.parseFloat(reducedMatch[1]);
    return Number.isFinite(pct) && pct > 0 ? Math.min(100, pct) : null;
  }
  return null;
}

export interface CompactBlockDelta {
  origTokens: number;
  afterTokens: number;
  savedTokens: number;
  tokenPair: string | null;
  pctLabel: string | null;
  isDryRun: boolean;
  isRejected: boolean;
}

/**
 * Computes strictly per-block delta for expanded child sub-rows and Inspector switcher buttons.
 * NEVER reads request-level `metering`, `est_orig_tokens`, or `real_prompt_tokens`, preventing
 * full-request totals from being repeated on every child block.
 */
export function extractCompactBlockDelta(entry: InspectorRecord): CompactBlockDelta {
  const dryRun = isDryRunRecord(entry);
  const rejected = isRejectedRecord(entry);
  if (rejected || isNonSavedTerminalDecision(entry.decision)) {
    return {
      origTokens: 0,
      afterTokens: 0,
      savedTokens: 0,
      tokenPair: null,
      pctLabel: null,
      isDryRun: dryRun,
      isRejected: rejected,
    };
  }

  const parsedPair = parseBlockTokenPair(entry.ratio);
  if (parsedPair) {
    const tokenPair =
      parsedPair.savedTokens > 0 || parsedPair.origTokens !== parsedPair.afterTokens
        ? `${formatExactTokens(parsedPair.origTokens)} → ${formatExactTokens(parsedPair.afterTokens)}`
        : null;
    const pctLabel =
      parsedPair.pct !== null && parsedPair.pct > 0 ? `-${parsedPair.pct.toFixed(1)}%` : null;
    return {
      origTokens: parsedPair.origTokens,
      afterTokens: parsedPair.afterTokens,
      savedTokens: parsedPair.savedTokens,
      tokenPair,
      pctLabel,
      isDryRun: dryRun,
      isRejected: false,
    };
  }

  const blockOrig = clampNonNegative(entry.original_tokens);
  const explicitSaved = clampNonNegative(entry.saved_tokens);
  if (blockOrig > 0) {
    const blockAfter =
      typeof entry.compiled_tokens === 'number' &&
      Number.isFinite(entry.compiled_tokens) &&
      entry.compiled_tokens >= 0
        ? Math.round(entry.compiled_tokens)
        : Math.max(0, Math.round(blockOrig - explicitSaved));
    const savedTokens = explicitSaved > 0 ? Math.round(explicitSaved) : Math.max(0, Math.round(blockOrig - blockAfter));
    const pct = savedTokens > 0 ? Math.min(100, (savedTokens / blockOrig) * 100) : null;
    return {
      origTokens: Math.round(blockOrig),
      afterTokens: blockAfter,
      savedTokens,
      tokenPair:
        savedTokens > 0 || blockOrig !== blockAfter
          ? `${formatExactTokens(blockOrig)} → ${formatExactTokens(blockAfter)}`
          : null,
      pctLabel: pct !== null && pct > 0 ? `-${pct.toFixed(1)}%` : null,
      isDryRun: dryRun,
      isRejected: false,
    };
  }

  const ratioPct = parseCompactPctFromRatio(entry.ratio);
  return {
    origTokens: 0,
    afterTokens: 0,
    savedTokens: Math.round(explicitSaved),
    tokenPair: null,
    pctLabel: ratioPct !== null ? `-${ratioPct.toFixed(1)}%` : null,
    isDryRun: dryRun,
    isRejected: false,
  };
}

function extractNumericIdSeq(id?: string): number | null {
  const match = String(id || '').trim().match(/-(\d+)$/);
  if (!match) return null;
  const num = Number.parseInt(match[1], 10);
  return Number.isSafeInteger(num) ? num : null;
}

function sortSiblingsCanonically<T extends InspectorRecord>(items: T[]): T[] {
  return items
    .map((entry, originalIndex) => ({
      entry,
      originalIndex,
      roleRank: ROLE_RANK[normalizeRoleBucket(entry.role)],
      seq: extractNumericIdSeq(entry.id),
    }))
    .sort((a, b) => {
      if (a.roleRank !== b.roleRank) {
        return a.roleRank - b.roleRank;
      }
      if (a.seq !== null && b.seq !== null && a.seq !== b.seq) {
        return a.seq - b.seq;
      }
      return a.originalIndex - b.originalIndex;
    })
    .map((item) => item.entry);
}

/**
 * Formats human-readable labels for sibling blocks in a request.
 * Roles appearing once keep their exact name; duplicate roles receive `#1`, `#2`, ... suffixes.
 */
export function formatSiblingBlockLabels(entries: InspectorRecord[]): string[] {
  const normalized = entries.map((entry) => entry.role?.trim() || 'block');
  const totals = new Map<string, number>();
  for (const role of normalized) {
    totals.set(role, (totals.get(role) ?? 0) + 1);
  }
  const seen = new Map<string, number>();
  return normalized.map((role) => {
    if ((totals.get(role) ?? 0) <= 1) {
      return role;
    }
    const next = (seen.get(role) ?? 0) + 1;
    seen.set(role, next);
    return `${role} #${next}`;
  });
}

function hasRequestInspectorPayload(entry: InspectorRecord): boolean {
  return Boolean(
    entry.metering ||
      (Array.isArray(entry.stages) && entry.stages.length > 0) ||
      (Array.isArray(entry.block_reasons) && entry.block_reasons.length > 0),
  );
}

function representativeDecisionPriority(entry: InspectorRecord): number {
  if (
    entry.decision === 'upstream_error' ||
    (typeof entry.upstream_status === 'number' && entry.upstream_status >= 400)
  ) {
    return 70;
  }
  switch (String(entry.decision || '').trim().toLowerCase()) {
    case 'canceled':
      return 65;
    case 'adopted':
      return 60;
    case 'local_fast':
      return 50;
    case 'dry_run_would_adopt':
      return 45;
    case 'dry_run':
      return 40;
    case 'failed':
    case 'error':
      return 30;
    case 'budget_timeout':
      return 20;
    case 'kept_original':
    default:
      return 10;
  }
}

export function pickRepresentativeEntry<T extends InspectorRecord>(entries: T[], newestEntry: T): T {
  if (entries.length === 0) return newestEntry;
  let best = entries[0];
  let bestHasPayload = hasRequestInspectorPayload(best);
  let bestPriority = representativeDecisionPriority(best);

  for (let i = 1; i < entries.length; i += 1) {
    const candidate = entries[i];
    const candHasPayload = hasRequestInspectorPayload(candidate);
    const candPriority = representativeDecisionPriority(candidate);
    if (
      (candHasPayload && !bestHasPayload) ||
      (candHasPayload === bestHasPayload && candPriority > bestPriority)
    ) {
      best = candidate;
      bestHasPayload = candHasPayload;
      bestPriority = candPriority;
    }
  }
  return best;
}

export interface GroupedRequestSummary {
  decision: string;
  cacheHit: boolean;
  isDryRun: boolean;
  isRejected: boolean;
  reasonEntry: InspectorRecord;
  originalTokens: number;
  sentTokens: number;
  displayAfterTokens: number;
  candidateTokens: number;
  savedTokens: number;
  savedPct: number | null;
  precision: string | undefined;
  elapsedMs: number | undefined;
  upstreamStatus: number | undefined;
  rolesLabel: string;
  rolesFullTitle: string;
  totalBlockReasonsCount: number;
  tokenSummaryText: string | null;
  savedPctLabel: string | null;
}

export interface GroupedRequest<T extends InspectorRecord> {
  groupKey: string;
  requestId: string | null;
  isGrouped: boolean;
  entries: T[];
  blockLabels: string[];
  newestEntry: T;
  representative: T;
  summary: GroupedRequestSummary;
}

function buildRolesSummary(entries: InspectorRecord[]): { rolesLabel: string; rolesFullTitle: string } {
  const counts = new Map<RoleBucketKey, number>();
  for (const entry of entries) {
    const bucket = normalizeRoleBucket(entry.role);
    counts.set(bucket, (counts.get(bucket) ?? 0) + 1);
  }
  const parts: string[] = [];
  for (const key of ROLE_BUCKET_ORDER) {
    const count = counts.get(key) ?? 0;
    if (count <= 0) continue;
    parts.push(count > 1 ? `${key}×${count}` : key);
  }
  const rolesFullTitle = parts.join(' · ');
  const rolesLabel =
    parts.length <= 3 ? rolesFullTitle : `${parts.slice(0, 3).join(' · ')} +${parts.length - 3}`;
  return { rolesLabel, rolesFullTitle };
}

function buildGroupSummary<T extends InspectorRecord>(
  entries: T[],
  representative: T,
): GroupedRequestSummary {
  // 1. Roll up request-level decision with explicit precedence
  const upstreamErrEntry = entries.find(
    (e) =>
      e.decision === 'upstream_error' ||
      (typeof e.upstream_status === 'number' && e.upstream_status >= 400),
  );
  const canceledEntry = entries.find((e) => e.decision === 'canceled');
  const dryRunEntries = entries.filter((e) => isDryRunRecord(e));
  const adoptedEntries = entries.filter((e) => e.decision === 'adopted');
  const localFastEntry = entries.find((e) => e.decision === 'local_fast');
  const rejectedEntry = entries.find((e) => isRejectedRecord(e));

  let decision: string;
  let cacheHit = false;
  let reasonEntry: InspectorRecord = representative;

  if (upstreamErrEntry) {
    decision = 'upstream_error';
    reasonEntry = upstreamErrEntry;
  } else if (canceledEntry) {
    decision = 'canceled';
    reasonEntry = canceledEntry;
  } else if (dryRunEntries.length > 0) {
    const wouldAdopt = dryRunEntries.find((e) => e.decision === 'dry_run_would_adopt');
    decision = wouldAdopt ? 'dry_run_would_adopt' : 'dry_run';
    reasonEntry = wouldAdopt ?? dryRunEntries[0];
  } else if (adoptedEntries.length > 0) {
    decision = 'adopted';
    cacheHit = adoptedEntries.every((e) => Boolean(e.cache_hit));
    reasonEntry = adoptedEntries[0];
  } else if (localFastEntry) {
    decision = 'local_fast';
    reasonEntry = localFastEntry;
  } else if (rejectedEntry) {
    decision = 'failed';
    reasonEntry = rejectedEntry;
  } else {
    decision = representative.decision || 'kept_original';
    cacheHit = Boolean(representative.cache_hit);
    reasonEntry = representative;
  }

  const isDryRun = decision === 'dry_run' || decision === 'dry_run_would_adopt';
  const isRejected = decision === 'failed' || decision === 'error';
  const isNonSavedTerminal = isNonSavedTerminalDecision(decision);

  // 2. Honest Request-Level Tokens (strict 3-tier precedence — ZERO double-counting!)
  const meteringSource = representative.metering ?? entries.find((e) => Boolean(e.metering))?.metering;
  const blockReasonsSource =
    Array.isArray(representative.block_reasons) && representative.block_reasons.length > 0
      ? representative.block_reasons
      : entries.find((e) => Array.isArray(e.block_reasons) && e.block_reasons.length > 0)?.block_reasons;

  let originalTokens = 0;
  let sentTokens = 0;
  let displayAfterTokens = 0;
  let candidateTokens = 0;
  let savedTokens = 0;
  let precision: string | undefined;

  if (meteringSource) {
    // Tier 1: Read ONCE from a single request-level metering object
    originalTokens = Math.round(clampNonNegative(meteringSource.original_tokens));
    precision = meteringSource.precision;

    if (isNonSavedTerminal) {
      sentTokens = originalTokens;
      displayAfterTokens = originalTokens;
      savedTokens = 0;
      candidateTokens =
        Math.round(clampNonNegative(meteringSource.candidate_tokens)) ||
        Math.round(clampNonNegative(meteringSource.sent_tokens)) ||
        originalTokens;
    } else if (isDryRun) {
      sentTokens = originalTokens;
      displayAfterTokens = originalTokens;
      const explicitSaved = Math.round(clampNonNegative(meteringSource.saved_tokens));
      const explicitCand = Math.round(clampNonNegative(meteringSource.candidate_tokens));
      candidateTokens =
        explicitCand > 0 ? explicitCand : Math.max(0, originalTokens - explicitSaved);
      savedTokens =
        explicitSaved > 0
          ? explicitSaved
          : originalTokens > candidateTokens && candidateTokens > 0
            ? originalTokens - candidateTokens
            : 0;
    } else {
      sentTokens = Math.round(clampNonNegative(meteringSource.sent_tokens));
      savedTokens = Math.round(clampNonNegative(meteringSource.saved_tokens));
      const explicitCand = Math.round(clampNonNegative(meteringSource.candidate_tokens));
      candidateTokens = explicitCand > 0 ? explicitCand : sentTokens;
      const isMixedMismatch =
        String(meteringSource.precision || '').toLowerCase() === 'mixed' &&
        originalTokens > 0 &&
        originalTokens - sentTokens !== savedTokens;
      displayAfterTokens = isMixedMismatch
        ? Math.max(0, originalTokens - savedTokens)
        : sentTokens;
    }
  } else {
    // Tier 2: Request-level est_orig_tokens / real_prompt_tokens (max, never sum!) or ONE sibling's block_reasons
    let maxEstOrig = 0;
    let maxRealPrompt = 0;
    for (const entry of entries) {
      maxEstOrig = Math.max(maxEstOrig, Math.round(clampNonNegative(entry.est_orig_tokens)));
      maxRealPrompt = Math.max(maxRealPrompt, Math.round(clampNonNegative(entry.real_prompt_tokens)));
    }
    let brOrig = 0;
    let brSaved = 0;
    if (Array.isArray(blockReasonsSource)) {
      for (const br of blockReasonsSource) {
        brOrig += Math.round(clampNonNegative(br.orig_tokens));
        brSaved += Math.round(clampNonNegative(br.saved_tokens));
      }
    }

    if (maxEstOrig > 0 || maxRealPrompt > 0 || brOrig > 0) {
      originalTokens = maxEstOrig > 0 ? maxEstOrig : brOrig > 0 ? brOrig : maxRealPrompt;
      precision = representative.measurement_kind === 'exact' ? 'exact' : 'estimated';
      if (isNonSavedTerminal) {
        sentTokens = originalTokens;
        displayAfterTokens = originalTokens;
        candidateTokens = originalTokens;
        savedTokens = 0;
      } else if (isDryRun) {
        sentTokens = originalTokens;
        displayAfterTokens = originalTokens;
        savedTokens = brSaved;
        candidateTokens = Math.max(0, originalTokens - savedTokens);
      } else {
        savedTokens =
          brSaved > 0
            ? brSaved
            : maxEstOrig > 0 && maxRealPrompt > 0
              ? Math.max(0, maxEstOrig - maxRealPrompt)
              : 0;
        sentTokens =
          maxRealPrompt > 0 ? maxRealPrompt : Math.max(0, originalTokens - savedTokens);
        displayAfterTokens = sentTokens;
        candidateTokens = sentTokens;
      }
    } else {
      // Tier 3: Legacy / fixture entries with only per-block ratio or original_tokens/saved_tokens
      let sumOrig = 0;
      let sumAfter = 0;
      let sumSaved = 0;
      for (const entry of entries) {
        if (isNonSavedTerminalDecision(entry.decision)) continue;
        const delta = extractCompactBlockDelta(entry);
        if (delta.origTokens > 0 || delta.savedTokens > 0) {
          sumOrig += delta.origTokens;
          sumAfter += delta.afterTokens;
          sumSaved += delta.savedTokens;
        }
      }
      originalTokens = sumOrig;
      if (isNonSavedTerminal) {
        sentTokens = originalTokens;
        displayAfterTokens = originalTokens;
        candidateTokens = originalTokens;
        savedTokens = 0;
      } else if (isDryRun) {
        sentTokens = originalTokens;
        displayAfterTokens = originalTokens;
        savedTokens = sumSaved;
        candidateTokens = sumAfter > 0 ? sumAfter : Math.max(0, originalTokens - sumSaved);
      } else {
        sentTokens = sumAfter;
        displayAfterTokens = sumAfter;
        candidateTokens = sumAfter;
        savedTokens = sumSaved;
      }
    }
  }

  const savedPct =
    originalTokens > 0 && savedTokens > 0
      ? Math.min(100, (savedTokens / originalTokens) * 100)
      : null;
  const savedPctLabel = savedPct !== null ? `-${savedPct.toFixed(1)}%` : null;

  let tokenSummaryText: string | null = null;
  if (isDryRun) {
    if (originalTokens > 0) {
      tokenSummaryText =
        candidateTokens < originalTokens && candidateTokens > 0
          ? `透传 ${formatExactTokens(originalTokens)} (候选 ${formatExactTokens(candidateTokens)})`
          : `透传 ${formatExactTokens(originalTokens)}`;
    }
  } else if (originalTokens > 0 && displayAfterTokens > 0) {
    tokenSummaryText = `${formatExactTokens(originalTokens)} → ${formatExactTokens(displayAfterTokens)}`;
  }

  // 3. Group latency: max(elapsed_ms) across siblings — NEVER sum parallel/shared latencies!
  let elapsedMs: number | undefined;
  for (const entry of entries) {
    if (typeof entry.elapsed_ms === 'number' && Number.isFinite(entry.elapsed_ms) && entry.elapsed_ms >= 0) {
      elapsedMs = elapsedMs === undefined ? entry.elapsed_ms : Math.max(elapsedMs, entry.elapsed_ms);
    }
  }

  // 4. Upstream status: prioritize >= 400 error code, else first valid status
  let upstreamStatus: number | undefined;
  for (const entry of entries) {
    if (typeof entry.upstream_status === 'number' && entry.upstream_status > 0) {
      if (entry.upstream_status >= 400) {
        upstreamStatus = entry.upstream_status;
        break;
      }
      if (upstreamStatus === undefined) {
        upstreamStatus = entry.upstream_status;
      }
    }
  }

  const { rolesLabel, rolesFullTitle } = buildRolesSummary(entries);
  const totalBlockReasonsCount = entries.reduce(
    (max, e) => Math.max(max, Array.isArray(e.block_reasons) ? e.block_reasons.length : 0),
    entries.length,
  );

  return {
    decision,
    cacheHit,
    isDryRun,
    isRejected,
    reasonEntry,
    originalTokens,
    sentTokens,
    displayAfterTokens,
    candidateTokens,
    savedTokens,
    savedPct,
    precision,
    elapsedMs,
    upstreamStatus,
    rolesLabel,
    rolesFullTitle,
    totalBlockReasonsCount,
    tokenSummaryText,
    savedPctLabel,
  };
}

/**
 * Groups page records by non-empty `request_id` while preserving first-seen page order.
 * Records without `request_id` stay standalone (`isGrouped = false`) and are never merged.
 */
export function groupRecordsByRequest<T extends InspectorRecord>(records: T[]): GroupedRequest<T>[] {
  const buckets = new Map<string, { requestId: string | null; items: T[] }>();

  records.forEach((entry, idx) => {
    const trimmedReqId = typeof entry.request_id === 'string' ? entry.request_id.trim() : '';
    if (trimmedReqId) {
      const key = `req:${trimmedReqId}`;
      const existing = buckets.get(key);
      if (existing) {
        existing.items.push(entry);
      } else {
        buckets.set(key, { requestId: trimmedReqId, items: [entry] });
      }
      return;
    }

    const baseKey = `entry:${entry.id}`;
    const standaloneKey = buckets.has(baseKey) ? `${baseKey}:${idx}` : baseKey;
    buckets.set(standaloneKey, { requestId: null, items: [entry] });
  });

  const groups: GroupedRequest<T>[] = [];
  for (const [groupKey, bucket] of buckets.entries()) {
    const newestEntry = bucket.items[0];
    const entries = bucket.items.length > 1 ? sortSiblingsCanonically(bucket.items) : bucket.items;
    const blockLabels = formatSiblingBlockLabels(entries);
    const representative =
      entries.length > 1 ? pickRepresentativeEntry(entries, newestEntry) : newestEntry;
    const summary = buildGroupSummary(entries, representative);

    groups.push({
      groupKey,
      requestId: bucket.requestId,
      isGrouped: entries.length > 1,
      entries,
      blockLabels,
      newestEntry,
      representative,
      summary,
    });
  }

  return groups;
}
