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
});
