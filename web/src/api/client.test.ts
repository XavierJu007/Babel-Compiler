import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  AUTH_TOKEN_STORAGE_KEY,
  BabelApiError,
  apiClient,
  clearBabelAuthToken,
  countCodePoints,
  fetchCompileStream,
  fetchJSON,
  fetchPaginatedDeduplicated,
  redactDiagnosticText,
  setBabelAuthToken,
  subscribeAuthRequired,
} from './client';

function makeStreamResponse(chunks: string[], contentType = 'text/event-stream; charset=utf-8'): Response {
  const encoder = new TextEncoder();
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(encoder.encode(chunk));
      }
      controller.close();
    },
  });
  return new Response(stream, {
    status: 200,
    headers: { 'Content-Type': contentType },
  });
}

describe('api/client', () => {
  beforeEach(() => {
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  afterEach(() => {
    clearBabelAuthToken();
  });

  it('parses SSE stage, delta reset, and final result events', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      makeStreamResponse([
        'event: stage\ndata: {"stage":"generating"}\n\n',
        'event: delta\ndata: {"chunk":"draft-1 ","reset":false}\n\n',
        'event: delta\ndata: {"chunk":"draft-2","reset":false}\n\n',
        'event: delta\ndata: {"chunk":"","reset":true}\n\n',
        'event: stage\ndata: {"stage":"rewriting"}\n\n',
        'event: delta\ndata: {"chunk":"∀ok","reset":false}\n\n',
        'event: result\ndata: {"compiled":"∀ok","dialect":"mixed","cache_hit":false,"elapsed_ms":42,"validation":{"status":"passed","method":"llm_compare","policy_version":"semantic-gate-v2","issues":[]},"stats":{"original_chars":20,"compiled_chars":3,"original_tokens":10,"compiled_tokens":2,"compression_ratio":"80.0%","measurement_kind":"exact","measurement_source":"local","measurement_scope":"prompt","measurement_encoding":"o200k_base","measurement_version":"v1"}}\n\n',
      ]),
    );

    const stages: string[] = [];
    let buffer = '';
    const res = await fetchCompileStream(
      { text: 'hello world' },
      {
        onStage: (stage) => stages.push(stage),
        onDelta: (chunk, reset) => {
          if (reset) buffer = '';
          if (chunk) buffer += chunk;
        },
      },
    );

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(stages).toEqual(['generating', 'rewriting']);
    expect(buffer).toBe('∀ok');
    expect(res.compiled).toBe('∀ok');
    expect(res.validation.status).toBe('passed');
  });

  it('maps SSE error event validation status to 422 or 502 BabelApiError', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      makeStreamResponse([
        'event: error\ndata: {"error":"校验未通过","compiled":"bad","validation":{"status":"failed","method":"llm_compare","policy_version":"semantic-gate-v2","issues":["missing bound"]}}\n\n',
      ]),
    );

    await expect(fetchCompileStream({ text: 'test' })).rejects.toMatchObject({
      name: 'BabelApiError',
      status: 422,
      message: '校验未通过',
    });

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      makeStreamResponse([
        'event: error\ndata: {"error":"上游超时","validation":{"status":"error","method":"none","policy_version":"semantic-gate-v2","issues":[]}}\n\n',
      ]),
    );

    await expect(fetchCompileStream({ text: 'test' })).rejects.toMatchObject({
      name: 'BabelApiError',
      status: 502,
    });
  });

  it('handles 401 auth challenge via auth event bus without console.error noise and sends X-Babel-Auth-Token', async () => {
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const events: Array<{ status: number; url: string; hasStoredToken: boolean }> = [];
    const unsubscribe = subscribeAuthRequired((ev) => events.push(ev));

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ detail: '未授权访问管理接口' }), {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await expect(fetchJSON('/api/config')).rejects.toBeInstanceOf(BabelApiError);
    expect(events).toHaveLength(1);
    expect(events[0].status).toBe(401);
    expect(events[0].url).toBe('/api/config');
    expect(errorSpy).not.toHaveBeenCalled();

    setBabelAuthToken('secret-token-123');
    expect(sessionStorage.getItem(AUTH_TOKEN_STORAGE_KEY)).toBe('secret-token-123');

    const okFetch = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ active_profile: 'main' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    const cfg = await fetchJSON<{ active_profile: string }>('/api/config');
    expect(cfg.active_profile).toBe('main');
    const initArg = okFetch.mock.calls[0]?.[1];
    expect((initArg?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('secret-token-123');

    unsubscribe();
  });

  it('deduplicates paginated items by id across shifting live pages', async () => {
    const pages: Record<number, { items: Array<{ id: string; v: number }>; total_pages: number }> = {
      1: {
        items: [
          { id: 'log-3', v: 3 },
          { id: 'log-2', v: 2 },
        ],
        total_pages: 2,
      },
      2: {
        items: [
          { id: 'log-2', v: 2 }, // shifted down while user paged
          { id: 'log-1', v: 1 },
        ],
        total_pages: 2,
      },
    };

    const collected = await fetchPaginatedDeduplicated({
      pageSize: 2,
      fetchPage: async (page) => pages[page],
      extractItems: (p) => p.items,
      extractTotalPages: (p) => p.total_pages,
      getId: (item) => item.id,
    });

    expect(collected.map((i) => i.id)).toEqual(['log-3', 'log-2', 'log-1']);
  });

  it('redacts secrets in diagnostic text and counts Unicode code points accurately', () => {
    const raw =
      'Authorization: Bearer abcdefghijklmnop12345 key=AIzaSyDummyTokenValue1234567890 sk-ant-secret123456789012';
    const clean = redactDiagnosticText(raw);
    expect(clean).not.toContain('abcdefghijklmnop12345');
    expect(clean).not.toContain('AIzaSyDummyTokenValue1234567890');
    expect(clean).not.toContain('sk-ant-secret123456789012');
    expect(clean).toContain('[REDACTED]');

    // Astral plane emoji counts as 1 code point (not 2 UTF-16 code units).
    expect(countCodePoints('∀A🚀')).toBe(3);
  });

  it('sends Content-Type: application/json on mutating requests without body (clearLogs, clearHistory, shutdown) and omits on GET', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
      new Response(JSON.stringify({ status: 'ok' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await apiClient.clearLogs();
    await apiClient.clearHistory();
    await apiClient.shutdown();
    await apiClient.getConfig();

    expect(fetchMock).toHaveBeenCalledTimes(4);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/logs');
    expect(fetchMock.mock.calls[0]?.[1]?.method).toBe('DELETE');
    expect((fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>)['Content-Type']).toBe(
      'application/json',
    );

    expect(fetchMock.mock.calls[1]?.[0]).toBe('/api/history');
    expect(fetchMock.mock.calls[1]?.[1]?.method).toBe('DELETE');
    expect((fetchMock.mock.calls[1]?.[1]?.headers as Record<string, string>)['Content-Type']).toBe(
      'application/json',
    );

    expect(fetchMock.mock.calls[2]?.[0]).toBe('/api/shutdown');
    expect(fetchMock.mock.calls[2]?.[1]?.method).toBe('POST');
    expect((fetchMock.mock.calls[2]?.[1]?.headers as Record<string, string>)['Content-Type']).toBe(
      'application/json',
    );

    expect(fetchMock.mock.calls[3]?.[0]).toBe('/api/config');
    expect(fetchMock.mock.calls[3]?.[1]?.headers).toBeUndefined();
  });

  it('captures weak ETag on 200 and reuses cached data on 304 without JSON parse while keeping cache: no-store', async () => {
    setBabelAuthToken('tok-alpha');

    const firstPayload = { logs: [{ id: 'l1' }], pagination: { page: 1 } };
    const secondQueryPayload = { logs: [{ id: 'l2' }], pagination: { page: 2 } };
    const historyPayload = { entries: [{ id: 'h1' }] };
    const savingsPayload = { range: '24h', buckets: [1, 2] };

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(firstPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"logs-p1"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(null, {
          status: 304,
          headers: { ETag: 'W/"logs-p1"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(secondQueryPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"logs-p2"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(historyPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"hist-1"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(null, {
          status: 304,
          headers: { ETag: 'W/"hist-1"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(savingsPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"sav-24h"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(null, {
          status: 304,
          headers: { ETag: 'W/"sav-24h"' },
        }),
      );

    const parseSpy = vi.spyOn(JSON, 'parse');

    const logs1 = await apiClient.getLogs({ page: 1 });
    expect(logs1).toEqual(firstPayload);
    expect(fetchMock.mock.calls[0]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    const callsBefore304 = parseSpy.mock.calls.length;
    const logs1Cached = await apiClient.getLogs({ page: 1 });
    expect(logs1Cached).toEqual(firstPayload);
    expect(parseSpy.mock.calls.length).toBe(callsBefore304);
    expect(fetchMock.mock.calls[1]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[1]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBe('W/"logs-p1"');

    // Different query string uses its own cache slot and does not send page 1 ETag.
    const logs2 = await apiClient.getLogs({ page: 2 });
    expect(logs2).toEqual(secondQueryPayload);
    expect((fetchMock.mock.calls[2]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    // /api/history and /api/savings also support weak ETag + 304.
    expect(await apiClient.getHistory({ page: 1 })).toEqual(historyPayload);
    expect(await apiClient.getHistory({ page: 1 })).toEqual(historyPayload);
    expect((fetchMock.mock.calls[4]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBe('W/"hist-1"');

    expect(await apiClient.getSavings('24h')).toEqual(savingsPayload);
    expect(await apiClient.getSavings('24h')).toEqual(savingsPayload);
    expect((fetchMock.mock.calls[6]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBe('W/"sav-24h"');
  });

  it('caches /api/ledger and /api/dry-run/lab with If-None-Match + 304 reuse and isolates cache by auth scope', async () => {
    setBabelAuthToken('tok-ledger-a');

    const ledger24hPayload = { range: '24h', ledger_total_saved_tokens: 4200 };
    const ledger7dPayload = { range: '7d', ledger_total_saved_tokens: 18900 };
    const dryRunPayload = { active: true, observed_requests: 12, potential_saved_tokens: 960 };
    const ledgerAfterTokenSwitch = { range: '24h', ledger_total_saved_tokens: 4300 };
    const dryRunAfterDirectStorageMutation = { active: false, observed_requests: 15, potential_saved_tokens: 1120 };

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      // 1. Prime /api/ledger?range=24h
      .mockResolvedValueOnce(
        new Response(JSON.stringify(ledger24hPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"ledger-24h-v1"' },
        }),
      )
      // 2. 304 hit for /api/ledger?range=24h
      .mockResolvedValueOnce(
        new Response(null, {
          status: 304,
          headers: { ETag: 'W/"ledger-24h-v1"' },
        }),
      )
      // 3. Separate query slot /api/ledger?range=7d -> must not send 24h ETag
      .mockResolvedValueOnce(
        new Response(JSON.stringify(ledger7dPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"ledger-7d-v1"' },
        }),
      )
      // 4. Prime /api/dry-run/lab
      .mockResolvedValueOnce(
        new Response(JSON.stringify(dryRunPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"dryrun-v1"' },
        }),
      )
      // 5. 304 hit for /api/dry-run/lab
      .mockResolvedValueOnce(
        new Response(null, {
          status: 304,
          headers: { ETag: 'W/"dryrun-v1"' },
        }),
      )
      // 6. Auth token switch via setBabelAuthToken clears /api/ledger cache
      .mockResolvedValueOnce(
        new Response(JSON.stringify(ledgerAfterTokenSwitch), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"ledger-24h-v2"' },
        }),
      )
      // 7. Prime /api/dry-run/lab under new token before direct sessionStorage mutation
      .mockResolvedValueOnce(
        new Response(JSON.stringify(dryRunPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"dryrun-v2"' },
        }),
      )
      // 8. Direct sessionStorage mutation isolates /api/dry-run/lab cache across auth scopes
      .mockResolvedValueOnce(
        new Response(JSON.stringify(dryRunAfterDirectStorageMutation), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"dryrun-v3"' },
        }),
      )
      // 9. Mutating POST /api/dry-run/lab invalidates cache
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 'ok', lab: dryRunAfterDirectStorageMutation }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      // 10. Subsequent GET /api/dry-run/lab must NOT send stale If-None-Match
      .mockResolvedValueOnce(
        new Response(JSON.stringify(dryRunAfterDirectStorageMutation), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"dryrun-v4"' },
        }),
      );

    const parseSpy = vi.spyOn(JSON, 'parse');

    expect(await apiClient.getLedger('24h')).toEqual(ledger24hPayload);
    expect(fetchMock.mock.calls[0]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    const parsesBeforeLedger304 = parseSpy.mock.calls.length;
    expect(await apiClient.getLedger('24h')).toEqual(ledger24hPayload);
    expect(parseSpy.mock.calls.length).toBe(parsesBeforeLedger304);
    expect(fetchMock.mock.calls[1]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[1]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBe(
      'W/"ledger-24h-v1"',
    );

    expect(await apiClient.getLedger('7d')).toEqual(ledger7dPayload);
    expect((fetchMock.mock.calls[2]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    expect(await apiClient.getDryRunLab()).toEqual(dryRunPayload);
    expect((fetchMock.mock.calls[3]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    const parsesBeforeDryRun304 = parseSpy.mock.calls.length;
    expect(await apiClient.getDryRunLab()).toEqual(dryRunPayload);
    expect(parseSpy.mock.calls.length).toBe(parsesBeforeDryRun304);
    expect(fetchMock.mock.calls[4]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[4]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBe('W/"dryrun-v1"');

    // Auth-scope isolation via setBabelAuthToken
    setBabelAuthToken('tok-ledger-b');
    expect(await apiClient.getLedger('24h')).toEqual(ledgerAfterTokenSwitch);
    expect((fetchMock.mock.calls[5]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();
    expect((fetchMock.mock.calls[5]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe(
      'tok-ledger-b',
    );

    // Prime /api/dry-run/lab under tok-ledger-b, then mutate sessionStorage directly to tok-ledger-c
    expect(await apiClient.getDryRunLab()).toEqual(dryRunPayload);
    sessionStorage.setItem(AUTH_TOKEN_STORAGE_KEY, 'tok-ledger-c');
    expect(await apiClient.getDryRunLab()).toEqual(dryRunAfterDirectStorageMutation);
    expect((fetchMock.mock.calls[7]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();
    expect((fetchMock.mock.calls[7]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe(
      'tok-ledger-c',
    );

    // Mutation clears cached /api/dry-run/lab ETag
    await apiClient.mutateDryRunLab({ action: 'reset' });
    await apiClient.getDryRunLab();
    expect((fetchMock.mock.calls[9]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();
  });

  it('invalidates ETag cache on mutating requests, 401 responses, and auth token changes', async () => {
    setBabelAuthToken('tok-one');

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      // 1. Prime /api/logs
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ logs: [{ id: 'a' }] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"v1"' },
        }),
      )
      // 2. Mutation: clearLogs
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ status: 'cleared' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      // 3. Read /api/logs after mutation -> must NOT send If-None-Match
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ logs: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"v2"' },
        }),
      )
      // 4. 401 on another endpoint clears ETag cache
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ detail: 'unauthorized' }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      // 5. Read /api/logs after 401 -> must NOT send If-None-Match
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ logs: [{ id: 'b' }] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"v3"' },
        }),
      )
      // 6. Read /api/logs after setBabelAuthToken -> must NOT send If-None-Match
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ logs: [{ id: 'c' }] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"v4"' },
        }),
      )
      // 7. Read /api/logs after direct sessionStorage mutation -> must NOT send If-None-Match
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ logs: [{ id: 'd' }] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"v5"' },
        }),
      );

    await apiClient.getLogs();
    await apiClient.clearLogs();
    await apiClient.getLogs();
    expect((fetchMock.mock.calls[2]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    await expect(apiClient.getConfig()).rejects.toBeInstanceOf(BabelApiError);
    await apiClient.getLogs();
    expect((fetchMock.mock.calls[4]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    setBabelAuthToken('tok-two');
    await apiClient.getLogs();
    expect((fetchMock.mock.calls[5]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();
    expect((fetchMock.mock.calls[5]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('tok-two');

    // Even direct external sessionStorage mutation must never leak cached data across tokens.
    sessionStorage.setItem(AUTH_TOKEN_STORAGE_KEY, 'tok-three');
    await apiClient.getLogs();
    expect((fetchMock.mock.calls[6]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();
    expect((fetchMock.mock.calls[6]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('tok-three');
  });

  it('handles unexpected 304 without cached entry cleanly by retrying once or throwing BabelApiError', async () => {
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      // Unexpected 304 on cold cache -> retries once and gets 200
      .mockResolvedValueOnce(new Response(null, { status: 304 }))
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ logs: [{ id: 'recovered' }] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"ok"' },
        }),
      )
      // Persistent 304 on retry -> throws BabelApiError rather than returning undefined
      .mockResolvedValueOnce(new Response(null, { status: 304 }))
      .mockResolvedValueOnce(new Response(null, { status: 304 }));

    const recovered = await apiClient.getLogs({ page: 1 });
    expect(recovered).toEqual({ logs: [{ id: 'recovered' }] });
    expect(fetchMock).toHaveBeenCalledTimes(2);

    await expect(apiClient.getLogs({ page: 2 })).rejects.toMatchObject({
      name: 'BabelApiError',
      status: 304,
    });
  });

  it('evicts oldest ETag cache entries when exceeding max capacity (64)', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = String(input);
      return new Response(JSON.stringify({ url }), {
        status: 200,
        headers: { 'Content-Type': 'application/json', ETag: `W/"${url}"` },
      });
    });

    for (let i = 0; i < 65; i++) {
      await apiClient.getLogDetail(`id-${i}`);
    }

    // id-0 should have been evicted when id-64 was inserted, while id-64 remains cached.
    await apiClient.getLogDetail('id-64');
    await apiClient.getLogDetail('id-0');

    const call64 = fetchMock.mock.calls[65];
    const call0 = fetchMock.mock.calls[66];
    expect((call64?.[1]?.headers as Record<string, string> | undefined)?.['If-None-Match']).toBe('W/"/api/logs?id=id-64"');
    expect((call0?.[1]?.headers as Record<string, string> | undefined)?.['If-None-Match']).toBeUndefined();
  });

  it('aborts fetchPaginatedDeduplicated cleanly via AbortSignal without fetching remaining pages', async () => {
    const controller = new AbortController();
    const fetchPage = vi.fn(async (page: number) => {
      if (page === 1) {
        controller.abort();
      }
      return { items: [{ id: `id-${page}` }], total_pages: 5 };
    });

    await expect(
      fetchPaginatedDeduplicated({
        pageSize: 1,
        signal: controller.signal,
        fetchPage,
        extractItems: (p) => p.items,
        extractTotalPages: (p) => p.total_pages,
        getId: (item) => item.id,
      }),
    ).rejects.toMatchObject({ name: 'AbortError' });

    expect(fetchPage).toHaveBeenCalledTimes(1);
    expect(fetchPage).toHaveBeenCalledWith(1, 1, controller.signal);
  });

  it('sends v2 contract endpoints: protocol query param, decoupled 3 test endpoints, dry-run lab, and ledger', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => {
      return new Response(JSON.stringify({ ok: true, status: 'ok' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    });

    await apiClient.getLogs({ page: 2, page_size: 25, protocol: 'anthropic', filter: 'adopted' });
    await apiClient.testUpstream({ protocol: 'openai', api_key: 'sk-temp' });
    await apiClient.testCompiler({ profile_name: 'main' });
    await apiClient.testProxy({ protocol: 'anthropic', dry_run: true });
    await apiClient.getDryRunLab();
    await apiClient.mutateDryRunLab({ action: 'enable_compression' });
    await apiClient.getLedger('7d');

    const urls = fetchMock.mock.calls.map((c) => String(c[0]));
    expect(urls[0]).toContain('/api/logs?');
    expect(urls[0]).toContain('protocol=anthropic');
    expect(urls[0]).toContain('filter=adopted');
    expect(urls[1]).toBe('/api/test/upstream');
    expect(urls[2]).toBe('/api/test/compiler');
    expect(urls[3]).toBe('/api/test/proxy');
    expect(urls[4]).toBe('/api/dry-run/lab');
    expect(urls[5]).toBe('/api/dry-run/lab');
    expect(urls[6]).toBe('/api/ledger?range=7d');

    const upstreamInit = fetchMock.mock.calls[1]?.[1];
    expect(upstreamInit?.method).toBe('POST');
    expect(JSON.parse(String(upstreamInit?.body))).toEqual({ protocol: 'openai', api_key: 'sk-temp' });

    const labMutInit = fetchMock.mock.calls[5]?.[1];
    expect(labMutInit?.method).toBe('POST');
    expect(JSON.parse(String(labMutInit?.body))).toEqual({ action: 'enable_compression' });
  });

  it('invalidates ETag cache both before and after mutating responses so concurrent GET polls cannot repopulate stale ETags (P2-13)', async () => {
    let resolveMutation!: (res: Response) => void;
    let resolveLateGet!: (res: Response) => void;
    let callIdx = 0;

    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
      callIdx++;
      const method = (init?.method || 'GET').toUpperCase();
      if (method === 'POST' && String(input) === '/api/dry-run/lab') {
        return new Promise<Response>((res) => {
          resolveMutation = res;
        });
      }
      if (callIdx === 2) {
        // Concurrent GET #1 resolves BEFORE POST completes with a pre-mutation ETag
        return Promise.resolve(
          new Response(JSON.stringify({ active: true, observed_requests: 1 }), {
            status: 200,
            headers: { 'Content-Type': 'application/json', ETag: 'W/"stale-before-commit"' },
          }),
        );
      }
      if (callIdx === 3) {
        // Concurrent GET #2 starts BEFORE POST completes, resolves AFTER POST completes
        return new Promise<Response>((res) => {
          resolveLateGet = res;
        });
      }
      return Promise.resolve(
        new Response(JSON.stringify({ active: false, observed_requests: 0 }), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"fresh-post-commit"' },
        }),
      );
    });

    // 1. Start mutating POST (in-flight)
    const mutPromise = apiClient.mutateDryRunLab({ action: 'reset' });

    // 2. Concurrent GET #1 finishes before POST settles, populating stale ETag
    await apiClient.getDryRunLab();

    // 3. Concurrent GET #2 starts while POST is still in-flight
    const lateGetPromise = apiClient.getDryRunLab();

    // 4. POST completes -> post-mutation invalidation clears stale ETag and bumps epoch
    resolveMutation(
      new Response(JSON.stringify({ status: 'ok', lab: { active: false, observed_requests: 0 } }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    await mutPromise;

    // 5. Late GET #2 now settles with a pre-mutation ETag -> bumped epoch prevents repopulation
    resolveLateGet(
      new Response(JSON.stringify({ active: true, observed_requests: 2 }), {
        status: 200,
        headers: { 'Content-Type': 'application/json', ETag: 'W/"stale-late-get"' },
      }),
    );
    await lateGetPromise;

    // 6. Fresh GET after mutation must NOT send any stale If-None-Match header
    await apiClient.getDryRunLab();
    const finalCallHeaders = (fetchMock.mock.calls[3]?.[1]?.headers ?? {}) as Record<string, string>;
    expect(finalCallHeaders['If-None-Match']).toBeUndefined();
  });

  it('redacts URL userinfo, sensitive query params, and PEM private key blocks without corrupting benign URLs (P2-15)', () => {
    const pemBlock = [
      '-----BEGIN RSA PRIVATE KEY-----',
      'MIIEowIBAAKCAQEAtokenBodySecretLine1',
      'MIIEowIBAAKCAQEAtokenBodySecretLine2',
      '-----END RSA PRIVATE KEY-----',
    ].join('\n');
    const ecPem = '-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIsecretKeyData\n-----END EC PRIVATE KEY-----';

    const raw = [
      'relay=https://admin:superSecretPass@relay.example.com:8443/v1?token=tok123&auth=auth456&sig=sig789&api_key=ak999&key=myKey000&model=claude',
      'benign=https://example.com/users/alice@example.com?author=bob&email=alice@example.com',
      pemBlock,
      ecPem,
    ].join('\n');

    const clean = redactDiagnosticText(raw);

    expect(clean).toContain('https://[REDACTED]@relay.example.com:8443/v1');
    expect(clean).not.toContain('admin:superSecretPass');
    expect(clean).toContain('?token=***[REDACTED]');
    expect(clean).toContain('&auth=***[REDACTED]');
    expect(clean).toContain('&sig=***[REDACTED]');
    expect(clean).toContain('&api_key=***[REDACTED]');
    expect(clean).toContain('&key=***[REDACTED]');
    expect(clean).toContain('&model=claude');
    expect(clean).not.toContain('tok123');
    expect(clean).not.toContain('auth456');
    expect(clean).not.toContain('sig789');
    expect(clean).not.toContain('ak999');
    expect(clean).not.toContain('myKey000');

    // Benign URL paths and email query params must remain intact
    expect(clean).toContain('https://example.com/users/alice@example.com?author=bob&email=alice@example.com');

    // PEM private key blocks completely removed
    expect(clean).not.toContain('BEGIN RSA PRIVATE KEY');
    expect(clean).not.toContain('tokenBodySecretLine1');
    expect(clean).not.toContain('BEGIN EC PRIVATE KEY');
    expect(clean).not.toContain('MHcCAQEEIsecretKeyData');
  });

  it('posts Milestone 1 A/B fidelity eval to /api/compile/ab-eval and v2.7 policy fields to /api/logs without persisting upstream_api_key', async () => {
    setBabelAuthToken('tok-m1-auth');
    localStorage.clear();

    const abResp = {
      original: 'You must never skip checks.',
      compiled: 'NEVER skip checks.',
      orig_tokens: 120,
      comp_tokens: 64,
      saved_tokens: 56,
      saved_pct: 46.7,
      compile_ms: 215,
      adopted_chunks: 2,
      fallback_chunks: 1,
      total_chunks: 3,
      validation: {
        status: 'passed',
        method: 'llm_compare',
        summary: 'Semantic constraints preserved',
        issues: [],
      },
      upstream_ran: true,
      orig_reply: 'All checks retained.',
      comp_reply: 'All checks retained.',
      orig_latency_ms: 680,
      comp_latency_ms: 540,
      orig_prompt_tokens: 132,
      comp_prompt_tokens: 74,
      overlap_score: 0.96,
      net_usd_delta: 0.00018,
    };

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(abResp), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            status: 'ok',
            redact_enabled: true,
            circuit: { state: 'CLOSED' },
            proxy_speed: {
              slim_tool_descriptions: true,
              adaptive_budget_tokens: 64000,
              bypass_prefix_cache_guard: true,
            },
            effective_policy: {
              slim_tool_descriptions: true,
              adaptive_budget_tokens: 64000,
              bypass_prefix_cache_guard: true,
            },
            policy_revision: 9,
          }),
          {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          },
        ),
      );

    const controller = new AbortController();
    const evalResult = await apiClient.compileABEval(
      {
        text: 'You must never skip checks.',
        domain: 'code',
        profile: 'main',
        question: 'Summarize forbidden rules.',
        upstream_protocol: 'anthropic',
        upstream_url: 'https://api.anthropic.com',
        upstream_model: 'claude-sonnet-4',
        upstream_api_key: 'sk-ant-ephemeral-secret',
        run_upstream: true,
      },
      controller.signal,
    );

    expect(evalResult).toEqual(abResp);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/compile/ab-eval');
    const evalInit = fetchMock.mock.calls[0]?.[1];
    expect(evalInit?.method).toBe('POST');
    expect(evalInit?.signal).toBe(controller.signal);
    expect((evalInit?.headers as Record<string, string>)['Content-Type']).toBe('application/json');
    expect((evalInit?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('tok-m1-auth');
    expect(JSON.parse(String(evalInit?.body))).toMatchObject({
      text: 'You must never skip checks.',
      domain: 'code',
      upstream_protocol: 'anthropic',
      upstream_api_key: 'sk-ant-ephemeral-secret',
      run_upstream: true,
    });

    // upstream_api_key must NEVER be persisted to browser storage
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.getItem(AUTH_TOKEN_STORAGE_KEY)).toBe('tok-m1-auth');
    expect(JSON.stringify(sessionStorage)).not.toContain('sk-ant-ephemeral-secret');

    const policyRes = await apiClient.postLogAction({
      action: 'update_policy',
      slim_tool_descriptions: true,
      adaptive_budget_tokens: 64000,
      bypass_prefix_cache_guard: true,
      expected_policy_revision: 8,
    });
    expect(policyRes.effective_policy?.slim_tool_descriptions).toBe(true);
    expect(policyRes.effective_policy?.adaptive_budget_tokens).toBe(64000);
    expect(policyRes.effective_policy?.bypass_prefix_cache_guard).toBe(true);
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/api/logs');
    expect(JSON.parse(String(fetchMock.mock.calls[1]?.[1]?.body))).toEqual({
      action: 'update_policy',
      slim_tool_descriptions: true,
      adaptive_budget_tokens: 64000,
      bypass_prefix_cache_guard: true,
      expected_policy_revision: 8,
    });
  });

  it('calls Milestone 2 GET /api/xray (with ETag/304 reuse) and POST /api/routes/test with auth headers', async () => {
    setBabelAuthToken('tok-m2-auth');

    const xrayPayload = {
      range: '24h',
      requests_analyzed: 14,
      total_tokens: 84000,
      saved_tokens: 21000,
      composition: {
        system_prompt: 12000,
        tool_schemas: 32000,
        file_reads: 18000,
        shell_logs: 10000,
        conversation: 12000,
      },
      mcp_servers: [],
      file_hotspots: [],
      recommendations: [],
      updated_at: '2026-12-25T10:00:00Z',
    };

    const routeTestPayload = {
      matched: true,
      route_id: 'claude-primary',
      route_name: 'Claude 主备线',
      candidates: [
        {
          url: 'https://api.anthropic.com',
          auth_mode: 'client_passthrough',
          role: 'primary',
        },
        {
          url: 'https://relay.example.com',
          model_rewrite: 'anthropic/claude-sonnet-4',
          auth_mode: 'route_env',
          role: 'fallback',
        },
      ],
    };

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(xrayPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"xray-24h-v1"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(null, {
          status: 304,
          headers: { ETag: 'W/"xray-24h-v1"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(routeTestPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );

    const xray1 = await apiClient.getXRay('24h');
    expect(xray1).toEqual(xrayPayload);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/xray?range=24h');
    expect((fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('tok-m2-auth');

    const xray2 = await apiClient.getXRay('24h');
    expect(xray2).toEqual(xrayPayload);
    expect((fetchMock.mock.calls[1]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBe('W/"xray-24h-v1"');

    const controller = new AbortController();
    const routeRes = await apiClient.testRoutes(
      {
        protocol: 'anthropic',
        model: 'claude-sonnet-4',
        profile: 'main',
        upstream_routes: [
          {
            id: 'claude-primary',
            name: 'Claude 主备线',
            protocol: 'anthropic',
            model_pattern: 'claude-*',
            primary: { url: 'https://api.anthropic.com' },
            fallbacks: [
              {
                url: 'https://relay.example.com',
                api_key: 'env:RELAY_KEY',
                model_rewrite: 'anthropic/claude-sonnet-4',
              },
            ],
            enabled: true,
          },
        ],
      },
      controller.signal,
    );

    expect(routeRes).toEqual(routeTestPayload);
    expect(fetchMock.mock.calls[2]?.[0]).toBe('/api/routes/test');
    const routeInit = fetchMock.mock.calls[2]?.[1];
    expect(routeInit?.method).toBe('POST');
    expect(routeInit?.signal).toBe(controller.signal);
    expect((routeInit?.headers as Record<string, string>)['Content-Type']).toBe('application/json');
    expect((routeInit?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('tok-m2-auth');
    expect(JSON.parse(String(routeInit?.body))).toMatchObject({
      protocol: 'anthropic',
      model: 'claude-sonnet-4',
      profile: 'main',
    });
  });

  it('posts POST /api/xray/mcp-policy for block_server, unblock_server, and set_policy and invalidates /api/xray ETag cache', async () => {
    setBabelAuthToken('tok-v31-mcp');

    const xrayPayload = {
      range: '24h',
      requests_analyzed: 5,
      total_tokens: 18000,
      saved_tokens: 4000,
      composition: {
        system_prompt: 2000,
        tool_schemas: 8000,
        file_reads: 4000,
        shell_logs: 2000,
        conversation: 2000,
      },
      mcp_servers: [],
      file_hotspots: [],
      recommendations: [],
      updated_at: '2026-12-25T12:00:00Z',
    };

    const blockedResp = {
      ok: true,
      mcp_tool_policy: {
        blocked_servers: ['mcp__playwright'],
        dynamic_mode: 'off',
      },
    };
    const unblockedResp = {
      ok: true,
      mcp_tool_policy: {
        blocked_servers: [],
        dynamic_mode: 'off',
      },
    };
    const setPolicyResp = {
      ok: true,
      mcp_tool_policy: {
        blocked_servers: ['mcp__linear'],
        allowed_servers: ['mcp__github'],
        dynamic_mode: 'monotonic',
        max_dynamic_tools: 32,
      },
    };

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(xrayPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"xray-before-policy"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(blockedResp), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(xrayPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json', ETag: 'W/"xray-after-policy"' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(unblockedResp), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(setPolicyResp), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );

    await apiClient.getXRay('24h');

    const controller = new AbortController();
    const resBlock = await apiClient.updateMCPPolicy(
      { action: 'block_server', server: 'mcp__playwright', profile: 'main' },
      controller.signal,
    );
    expect(resBlock).toEqual(blockedResp);
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/api/xray/mcp-policy');
    const blockInit = fetchMock.mock.calls[1]?.[1];
    expect(blockInit?.method).toBe('POST');
    expect(blockInit?.signal).toBe(controller.signal);
    expect((blockInit?.headers as Record<string, string>)['Content-Type']).toBe('application/json');
    expect((blockInit?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe('tok-v31-mcp');
    expect(JSON.parse(String(blockInit?.body))).toEqual({
      action: 'block_server',
      server: 'mcp__playwright',
      profile: 'main',
    });

    // Mutating POST /api/xray/mcp-policy must invalidate /api/xray ETag cache
    await apiClient.getXRay('24h');
    expect((fetchMock.mock.calls[2]?.[1]?.headers as Record<string, string>)['If-None-Match']).toBeUndefined();

    const resUnblock = await apiClient.updateMCPPolicy({
      action: 'unblock_server',
      server: 'mcp__playwright',
    });
    expect(resUnblock).toEqual(unblockedResp);
    expect(JSON.parse(String(fetchMock.mock.calls[3]?.[1]?.body))).toEqual({
      action: 'unblock_server',
      server: 'mcp__playwright',
    });

    const resSet = await apiClient.updateMCPPolicy({
      action: 'set_policy',
      policy: {
        blocked_servers: ['mcp__linear'],
        allowed_servers: ['mcp__github'],
        dynamic_mode: 'monotonic',
        max_dynamic_tools: 32,
      },
      profile: 'main',
    });
    expect(resSet).toEqual(setPolicyResp);
    expect(JSON.parse(String(fetchMock.mock.calls[4]?.[1]?.body))).toEqual({
      action: 'set_policy',
      policy: {
        blocked_servers: ['mcp__linear'],
        allowed_servers: ['mcp__github'],
        dynamic_mode: 'monotonic',
        max_dynamic_tools: 32,
      },
      profile: 'main',
    });
  });

  it('calls v4.0 GET/POST /api/guardrails and preserves target_protocol on POST /api/routes/test', async () => {
    setBabelAuthToken('tok-v40-guard');

    const guardrailStatus = {
      guardrails: {
        loop_detection_enabled: true,
        loop_threshold: 5,
        loop_window_seconds: 300,
        loop_hard_stop: false,
        hourly_budget_usd: 2.5,
        daily_budget_usd: 20,
        budget_hard_stop: false,
      },
      tier_routing: {
        enabled: false,
        fast_model: 'gpt-4o-mini',
        fast_upstream_url: '',
        max_prompt_tokens: 1200,
        skip_if_tools_used: true,
      },
      hourly_spend_usd: 0.42,
      daily_spend_usd: 3.15,
      alerts_total: 1,
      recent_alerts: [
        {
          id: 'alert-1',
          timestamp: '2026-12-25T13:00:00Z',
          kind: 'loop_detected',
          severity: 'warn',
          protocol: 'anthropic',
          model: 'claude-sonnet-4',
          detail: '检测到 5 次重复工具调用循环',
          repeat_count: 5,
        },
      ],
    };

    const updatedStatus = {
      ...guardrailStatus,
      guardrails: {
        ...guardrailStatus.guardrails,
        loop_hard_stop: true,
      },
      tier_routing: {
        ...guardrailStatus.tier_routing,
        enabled: true,
        fast_model: 'claude-haiku-4-5',
      },
    };

    const resetStatus = {
      ...updatedStatus,
      alerts_total: 0,
      recent_alerts: [],
    };

    const crossProtoRouteResp = {
      matched: true,
      route_id: 'claude-to-openai',
      route_name: 'Claude 转 OpenAI 跨协议线',
      candidates: [
        {
          url: 'https://api.openai.com/v1',
          target_protocol: 'openai' as const,
          model_rewrite: 'gpt-4.1',
          auth_mode: 'route_inline',
          role: 'primary',
        },
      ],
    };

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(guardrailStatus), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(updatedStatus), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(resetStatus), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(crossProtoRouteResp), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );

    const controller = new AbortController();
    const fetched = await apiClient.getGuardrails(controller.signal);
    expect(fetched).toEqual(guardrailStatus);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/guardrails');
    expect(fetchMock.mock.calls[0]?.[1]?.signal).toBe(controller.signal);
    expect((fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe(
      'tok-v40-guard',
    );

    const saved = await apiClient.updateGuardrails(
      {
        guardrails: updatedStatus.guardrails,
        tier_routing: updatedStatus.tier_routing,
      },
      controller.signal,
    );
    expect(saved).toEqual(updatedStatus);
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/api/guardrails');
    expect(fetchMock.mock.calls[1]?.[1]?.method).toBe('POST');
    expect((fetchMock.mock.calls[1]?.[1]?.headers as Record<string, string>)['Content-Type']).toBe(
      'application/json',
    );
    expect(JSON.parse(String(fetchMock.mock.calls[1]?.[1]?.body))).toEqual({
      guardrails: updatedStatus.guardrails,
      tier_routing: updatedStatus.tier_routing,
    });

    const cleared = await apiClient.updateGuardrails({ action: 'reset_alerts' });
    expect(cleared.recent_alerts).toEqual([]);
    expect(JSON.parse(String(fetchMock.mock.calls[2]?.[1]?.body))).toEqual({ action: 'reset_alerts' });

    const routeRes = await apiClient.testRoutes({
      protocol: 'anthropic',
      model: 'claude-sonnet-4',
      upstream_routes: [
        {
          id: 'claude-to-openai',
          name: 'Claude 转 OpenAI 跨协议线',
          protocol: 'anthropic',
          model_pattern: 'claude-*',
          primary: {
            url: 'https://api.openai.com/v1',
            target_protocol: 'openai',
            model_rewrite: 'gpt-4.1',
          },
          enabled: true,
        },
      ],
    });
    expect(routeRes.candidates[0]?.target_protocol).toBe('openai');
    expect(JSON.parse(String(fetchMock.mock.calls[3]?.[1]?.body)).upstream_routes[0].primary.target_protocol).toBe(
      'openai',
    );
  });

  it('calls v4.2 GET /api/sessions, GET /api/rules, and GET /api/report?format=md with auth headers and 401 handling', async () => {
    setBabelAuthToken('tok-v42-auth');

    const sessionsPayload = {
      range: '24h',
      sessions_total: 2,
      active_sessions: 1,
      watermark_alerts: 1,
      sessions: [
        {
          session_id: 'a1b2c3d4e5f6',
          client_name: 'Claude Code',
          protocol: 'anthropic',
          model: 'claude-sonnet-4',
          context_window_tokens: 200000,
          started_at: '2026-12-25T10:00:00Z',
          last_seen_at: '2026-12-25T10:12:00Z',
          turns: 8,
          latest_context_tokens: 152000,
          peak_context_tokens: 152000,
          window_utilization_pct: 76,
          avg_tokens_per_turn: 19000,
          estimated_turns_remaining: 3,
          watermark_level: 'warn',
          cache_hit_turns: 6,
          cache_hit_rate_pct: 75,
          fast_tier_turns: 2,
          fast_tier_rate_pct: 25,
          guard_alert_turns: 0,
          total_original_tokens: 210000,
          total_saved_tokens: 58000,
          savings_rate_pct: 27.6,
          net_saved_usd: 0.174,
          points: [
            {
              turn: 1,
              timestamp: '2026-12-25T10:00:00Z',
              orig_tokens: 24000,
              sent_tokens: 18000,
              saved_tokens: 6000,
              cached_tokens: 0,
              fast_tier: false,
              guard_alert: false,
              outcome: 'adopted',
            },
          ],
        },
      ],
      updated_at: '2026-12-25T10:12:00Z',
    };

    const rulesPayload = {
      workspace_dir: '/workspace/demo',
      rules_file: '.babelrules.json',
      rules_loaded: true,
      ignore_file: '.babelignore',
      ignore_loaded: true,
      preserve_paths: ['docs/legal/**'],
      ignore_patterns: ['*.lock'],
      rules: [
        {
          name: 'preserve-specs',
          match_path: 'specs/**',
          action: 'preserve',
        },
      ],
    };

    const mdPayload = '# Babel Savings Report (7d)\n\n- Net Saved: $4.20\n';

    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        new Response(JSON.stringify(sessionsPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify(rulesPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(mdPayload, {
          status: 200,
          headers: { 'Content-Type': 'text/markdown; charset=utf-8' },
        }),
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ detail: '管理令牌无效' }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        }),
      );

    const controller = new AbortController();
    const sessions = await apiClient.getSessions('24h', controller.signal);
    expect(sessions).toEqual(sessionsPayload);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/sessions?range=24h');
    expect(fetchMock.mock.calls[0]?.[1]?.signal).toBe(controller.signal);
    expect(fetchMock.mock.calls[0]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe(
      'tok-v42-auth',
    );

    const rules = await apiClient.getRules(controller.signal);
    expect(rules).toEqual(rulesPayload);
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/api/rules');
    expect(fetchMock.mock.calls[1]?.[1]?.signal).toBe(controller.signal);
    expect((fetchMock.mock.calls[1]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe(
      'tok-v42-auth',
    );

    const reportMd = await apiClient.getReportMarkdown('7d', controller.signal);
    expect(reportMd).toBe(mdPayload);
    expect(fetchMock.mock.calls[2]?.[0]).toBe('/api/report?range=7d&format=md');
    expect(fetchMock.mock.calls[2]?.[1]?.signal).toBe(controller.signal);
    expect(fetchMock.mock.calls[2]?.[1]?.cache).toBe('no-store');
    expect((fetchMock.mock.calls[2]?.[1]?.headers as Record<string, string>)['X-Babel-Auth-Token']).toBe(
      'tok-v42-auth',
    );

    const authEvents: Array<{ status: number; url: string }> = [];
    const unsubscribe = subscribeAuthRequired((ev) => authEvents.push({ status: ev.status, url: ev.url }));
    await expect(apiClient.getReportMarkdown('1h')).rejects.toMatchObject({
      name: 'BabelApiError',
      status: 401,
      authRequired: true,
      message: '管理令牌无效',
    });
    expect(authEvents).toEqual([{ status: 401, url: '/api/report?range=1h&format=md' }]);
    unsubscribe();
  });
});
