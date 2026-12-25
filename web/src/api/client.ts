import type {
  ABEvalRequest,
  ABEvalResponse,
  AnalyzeRequest,
  AuditHistoryEntry,
  AuditHistoryResponse,
  ClearHistoryResponse,
  CompileReq,
  CompileResp,
  CompileStreamCallbacks,
  CompileStreamStageMeta,
  ConfigMutationResponse,
  ConfigResponse,
  ConfigSaveRequest,
  ConfigTestRequest,
  DialectsResponse,
  DomainMutationRequest,
  DomainsResponse,
  DryRunLabActionRequest,
  DryRunLabActionResponse,
  DryRunLabResponse,
  GuardrailStatusResponse,
  GuardrailUpdateRequest,
  HealthResponse,
  LedgerResponse,
  MCPPolicyMutationRequest,
  MCPPolicyMutationResponse,
  OpenAIChatCompletionRequest,
  OpenAIChatCompletionResponse,
  ProbeResult,
  ProjectRulesStatus,
  PromptAnalysis,
  ProxyLog,
  ProxyLogActionRequest,
  ProxyLogActionResponse,
  ProxyLogsResponse,
  RouteTestRequest,
  RouteTestResponse,
  SavingsRange,
  SavingsSeries,
  SessionReport,
  ShutdownResponse,
  TestProxyRequest,
  TestProxyResponse,
  TestUpstreamRequest,
  TestUpstreamResponse,
  ValidateRequest,
  ValidateResponse,
  ValidationResult,
  XRayReport,
} from './types';

export const AUTH_TOKEN_STORAGE_KEY = 'babel_auth_token';

export interface AuthEventPayload {
  status: number;
  url: string;
  hasStoredToken: boolean;
  detail: string;
}

type AuthListener = (event: AuthEventPayload) => void;

const authListeners = new Set<AuthListener>();

export function subscribeAuthRequired(listener: AuthListener): () => void {
  authListeners.add(listener);
  return () => {
    authListeners.delete(listener);
  };
}

function emitAuthRequired(payload: AuthEventPayload): void {
  for (const listener of authListeners) {
    try {
      listener(payload);
    } catch {
      // Listener errors must never disrupt API error propagation.
    }
  }
}

const MAX_ETAG_CACHE_ENTRIES = 64;
const ETAG_CACHEABLE_PATHS = new Set([
  '/api/logs',
  '/api/history',
  '/api/savings',
  '/api/ledger',
  '/api/xray',
  '/api/dry-run/lab',
]);

interface EtagCacheEntry {
  etag: string;
  authToken: string;
  data: unknown;
}

const etagCache = new Map<string, EtagCacheEntry>();
let etagCacheEpoch = 0;

function clearEtagCache(): void {
  etagCacheEpoch++;
  etagCache.clear();
}

function setEtagCacheEntry(key: string, entry: EtagCacheEntry): void {
  if (etagCache.has(key)) {
    etagCache.delete(key);
  } else if (etagCache.size >= MAX_ETAG_CACHE_ENTRIES) {
    const oldestKey = etagCache.keys().next().value;
    if (oldestKey !== undefined) {
      etagCache.delete(oldestKey);
    }
  }
  etagCache.set(key, entry);
}

function normalizeEtagCacheUrl(url: string): { key: string; pathname: string } {
  const hashIdx = url.indexOf('#');
  const cleanUrl = hashIdx >= 0 ? url.slice(0, hashIdx) : url;
  if (cleanUrl.startsWith('http://') || cleanUrl.startsWith('https://')) {
    try {
      const parsed = new URL(cleanUrl);
      return { key: `${parsed.pathname}${parsed.search}`, pathname: parsed.pathname };
    } catch {
      // Fall back to string slicing when URL parsing fails.
    }
  }
  const qIdx = cleanUrl.indexOf('?');
  const pathname = qIdx >= 0 ? cleanUrl.slice(0, qIdx) : cleanUrl;
  return { key: cleanUrl, pathname };
}

function setHeaderIfMissing(headers: HeadersInit | undefined, name: string, value: string): HeadersInit {
  const lower = name.toLowerCase();
  if (typeof Headers !== 'undefined' && headers instanceof Headers) {
    const merged = new Headers(headers);
    if (!merged.has(name)) {
      merged.set(name, value);
    }
    return merged;
  }

  if (Array.isArray(headers)) {
    const hasHeader = headers.some(([k]) => k.toLowerCase() === lower);
    return hasHeader ? headers : [...headers, [name, value]];
  }

  const record = (headers ?? {}) as Record<string, string>;
  const hasKey = Object.keys(record).some((k) => k.toLowerCase() === lower);
  if (hasKey) {
    return headers ?? record;
  }
  return { ...record, [name]: value };
}

export function getBabelAuthToken(): string {
  try {
    if (typeof sessionStorage !== 'undefined' && typeof sessionStorage.getItem === 'function') {
      return String(sessionStorage.getItem(AUTH_TOKEN_STORAGE_KEY) || '').trim();
    }
  } catch {
    // Ignore storage access errors in restricted contexts.
  }
  return '';
}

export function setBabelAuthToken(token: string): string {
  clearEtagCache();
  const clean = String(token || '').trim();
  try {
    if (typeof sessionStorage !== 'undefined') {
      if (clean && typeof sessionStorage.setItem === 'function') {
        sessionStorage.setItem(AUTH_TOKEN_STORAGE_KEY, clean);
      } else if (!clean && typeof sessionStorage.removeItem === 'function') {
        sessionStorage.removeItem(AUTH_TOKEN_STORAGE_KEY);
      }
    }
  } catch {
    // Ignore storage access errors in restricted contexts.
  }
  return clean;
}

export function clearBabelAuthToken(): void {
  setBabelAuthToken('');
}

export function withBabelAuthHeaders(headers?: HeadersInit): HeadersInit | undefined {
  const token = getBabelAuthToken();
  if (!token) return headers;
  return setHeaderIfMissing(headers, 'X-Babel-Auth-Token', token);
}

export class BabelApiError extends Error {
  status: number;
  authRequired: boolean;
  validation?: ValidationResult;
  data?: unknown;

  constructor(
    message: string,
    options: {
      status: number;
      authRequired?: boolean;
      validation?: ValidationResult;
      data?: unknown;
    },
  ) {
    super(message);
    this.name = 'BabelApiError';
    this.status = options.status;
    this.authRequired = Boolean(options.authRequired);
    this.validation = options.validation;
    this.data = options.data;
  }
}

function isAPIAuthFailure(status: number, data: unknown, url = ''): boolean {
  if (status !== 401) return false;
  const path = String(url || '');
  if (path && !path.startsWith('/api/') && !path.includes('/api/')) {
    return (data as { error?: string } | null)?.error === 'auth_required';
  }
  return true;
}

async function parseErrorResponse(res: Response, url: string): Promise<BabelApiError> {
  if (res.status === 401) {
    clearEtagCache();
  }
  const rawText = await res.text();
  let parsed: Record<string, unknown> | null = null;
  try {
    parsed = JSON.parse(rawText) as Record<string, unknown>;
  } catch {
    parsed = null;
  }

  const authRequired = isAPIAuthFailure(res.status, parsed, url);
  let message: string;
  if (parsed && typeof parsed.detail === 'string' && parsed.detail.trim()) {
    message = parsed.detail;
  } else if (parsed && typeof parsed.error === 'string' && parsed.error.trim()) {
    message = parsed.error;
  } else if (rawText.trim() && !parsed) {
    const preview = rawText.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 140);
    message = `HTTP ${res.status}：${preview}`;
  } else {
    message = `请求失败 (HTTP ${res.status})`;
  }

  if (authRequired) {
    emitAuthRequired({
      status: res.status,
      url,
      hasStoredToken: Boolean(getBabelAuthToken()),
      detail: message,
    });
  }

  return new BabelApiError(message, {
    status: res.status,
    authRequired,
    validation: parsed?.validation as ValidationResult | undefined,
    data: parsed ?? undefined,
  });
}

function withDefaultJSONContentType(headers?: HeadersInit): HeadersInit {
  return setHeaderIfMissing(headers, 'Content-Type', 'application/json');
}

async function fetchJSONInternal<T>(
  url: string,
  init: RequestInit = {},
  allow304Retry = true,
): Promise<T> {
  const method = (init.method || 'GET').toUpperCase();
  const isMutating = method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS';
  if (isMutating) {
    clearEtagCache();
  }

  const requestToken = getBabelAuthToken();
  const { key: cacheKey, pathname } = normalizeEtagCacheUrl(url);
  const isCacheableGet = method === 'GET' && ETAG_CACHEABLE_PATHS.has(pathname);

  let conditionalEntry: EtagCacheEntry | undefined;
  let baseHeaders = isMutating ? withDefaultJSONContentType(init.headers) : init.headers;
  const startEpoch = etagCacheEpoch;

  if (isCacheableGet && allow304Retry) {
    const cached = etagCache.get(cacheKey);
    if (cached) {
      if (cached.authToken !== requestToken) {
        clearEtagCache();
      } else {
        conditionalEntry = cached;
        baseHeaders = setHeaderIfMissing(baseHeaders, 'If-None-Match', cached.etag);
      }
    }
  }

  const headers = withBabelAuthHeaders(baseHeaders);
  try {
    const res = await fetch(url, { ...init, cache: 'no-store', headers });

    if (res.status === 304) {
      const canReuseCached =
        Boolean(conditionalEntry) &&
        startEpoch === etagCacheEpoch &&
        getBabelAuthToken() === requestToken &&
        etagCache.get(cacheKey) === conditionalEntry;

      if (canReuseCached && conditionalEntry) {
        const updatedEtag = res.headers?.get?.('ETag')?.trim();
        if (updatedEtag) {
          conditionalEntry.etag = updatedEtag;
        }
        setEtagCacheEntry(cacheKey, conditionalEntry);
        return conditionalEntry.data as T;
      }

      clearEtagCache();
      if (allow304Retry) {
        return fetchJSONInternal<T>(url, init, false);
      }
      throw new BabelApiError('HTTP 304：缓存未命中且服务端未返回响应体', { status: 304 });
    }

    if (!res.ok) {
      // Expected 401 challenges are surfaced via auth event bus + thrown BabelApiError without noisy console.error.
      throw await parseErrorResponse(res, url);
    }

    const rawText = await res.text();
    if (!rawText.trim()) {
      return {} as T;
    }

    let parsed: T;
    try {
      parsed = JSON.parse(rawText) as T;
    } catch {
      const preview = rawText.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 120);
      throw new BabelApiError(`HTTP ${res.status}：响应不是有效 JSON。\n响应摘要: ${preview}`, {
        status: res.status,
      });
    }

    if (isCacheableGet && res.status === 200) {
      const etag = res.headers?.get?.('ETag')?.trim() || '';
      if (etag && startEpoch === etagCacheEpoch && getBabelAuthToken() === requestToken) {
        setEtagCacheEntry(cacheKey, {
          etag,
          authToken: requestToken,
          data: parsed,
        });
      }
    }

    return parsed;
  } finally {
    if (isMutating) {
      clearEtagCache();
    }
  }
}

export async function fetchJSON<T>(url: string, init: RequestInit = {}): Promise<T> {
  return fetchJSONInternal<T>(url, init, true);
}

export async function fetchText(url: string, init: RequestInit = {}): Promise<string> {
  const headers = withBabelAuthHeaders(init.headers);
  const res = await fetch(url, { ...init, cache: 'no-store', headers });
  if (!res.ok) {
    throw await parseErrorResponse(res, url);
  }
  return res.text();
}

export async function fetchCompileStream(
  req: CompileReq,
  callbacks: CompileStreamCallbacks = {},
  signal?: AbortSignal,
): Promise<CompileResp> {
  clearEtagCache();
  const url = '/api/compile/stream';
  const headers = withBabelAuthHeaders({ 'Content-Type': 'application/json' });
  try {
    const res = await fetch(url, {
      method: 'POST',
      cache: 'no-store',
      headers,
      body: JSON.stringify(req),
      signal,
    });

    const contentType = res.headers?.get?.('content-type') || '';
    const canStream =
      res.ok &&
      Boolean(res.body) &&
      typeof res.body?.getReader === 'function' &&
      contentType.includes('text/event-stream');

    if (!canStream) {
      if (!res.ok) {
        throw await parseErrorResponse(res, url);
      }
      return (await res.json()) as CompileResp;
    }

    const reader = res.body!.getReader();
    const decoder = new TextDecoder('utf-8');
    let buffer = '';
    let finalResult: CompileResp | null = null;
    let streamErr: BabelApiError | null = null;

    const dispatchBlock = (block: string) => {
      if (!block.trim()) return;
      let eventName = 'message';
      const dataLines: string[] = [];

      for (const rawLine of block.split(/\r?\n/)) {
        if (rawLine.startsWith('event:')) {
          eventName = rawLine.slice(6).trim();
        } else if (rawLine.startsWith('data:')) {
          dataLines.push(rawLine.slice(5).trimStart());
        }
      }
      if (!dataLines.length) return;

      let payload: Record<string, unknown>;
      try {
        payload = JSON.parse(dataLines.join('\n')) as Record<string, unknown>;
      } catch {
        return;
      }

      if (eventName === 'stage') {
        const stageMeta: CompileStreamStageMeta = {
          stage: String(payload.stage || ''),
          chunk_done: typeof payload.chunk_done === 'number' ? payload.chunk_done : undefined,
          chunk_total: typeof payload.chunk_total === 'number' ? payload.chunk_total : undefined,
        };
        callbacks.onStage?.(stageMeta.stage, stageMeta);
      } else if (eventName === 'delta') {
        const chunk = typeof payload.chunk === 'string' ? payload.chunk : '';
        const reset = Boolean(payload.reset);
        callbacks.onDelta?.(chunk, reset);
      } else if (eventName === 'result') {
        finalResult = payload as unknown as CompileResp;
      } else if (eventName === 'error') {
        const validation = payload.validation as ValidationResult | undefined;
        const status = validation?.status === 'failed' ? 422 : 502;
        const compiledCandidate = (payload.compiled ?? payload.candidate) as string | undefined;
        const errData = compiledCandidate
          ? {
              compiled: compiledCandidate,
              dialect: payload.dialect,
              cache_hit: payload.cache_hit,
              strategy: payload.strategy,
              elapsed_ms: payload.elapsed_ms,
              adopted_chunks: payload.adopted_chunks,
              fallback_chunks: payload.fallback_chunks,
              total_chunks: payload.total_chunks,
              stats: payload.stats,
              validation,
            }
          : undefined;
        streamErr = new BabelApiError(String(payload.error || '编译流失败'), {
          status,
          validation,
          data: errData,
        });
      }
    };

    while (true) {
      const { value, done } = await reader.read();
      if (value) {
        buffer += decoder.decode(value, { stream: !done });
        const parts = buffer.split(/\r?\n\r?\n/);
        buffer = parts.pop() || '';
        for (const part of parts) {
          dispatchBlock(part);
        }
      }
      if (done) break;
    }

    buffer += decoder.decode();
    if (buffer.trim()) {
      for (const part of buffer.split(/\r?\n\r?\n/)) {
        dispatchBlock(part);
      }
    }

    if (streamErr) throw streamErr;
    if (!finalResult) {
      throw new BabelApiError('编译流意外中断，未收到完整结果。', { status: 502 });
    }
    return finalResult;
  } finally {
    clearEtagCache();
  }
}

export interface PaginatedFetchOptions<TPage, TItem> {
  pageSize?: number;
  maxRecords?: number;
  signal?: AbortSignal;
  fetchPage: (page: number, pageSize: number, signal?: AbortSignal) => Promise<TPage>;
  extractItems: (pageData: TPage) => TItem[];
  extractTotalPages: (pageData: TPage) => number;
  getId: (item: TItem) => string | undefined;
  onProgress?: (collected: number) => void;
}

function createAbortError(): DOMException {
  return new DOMException('Aborted', 'AbortError');
}

const yieldMainThread = (signal?: AbortSignal) =>
  new Promise<void>((resolve, reject) => {
    if (signal?.aborted) {
      reject(createAbortError());
      return;
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, 0);
    const onAbort = () => {
      clearTimeout(timer);
      reject(createAbortError());
    };
    signal?.addEventListener('abort', onAbort, { once: true });
  });

export async function fetchPaginatedDeduplicated<TPage, TItem>(
  options: PaginatedFetchOptions<TPage, TItem>,
): Promise<TItem[]> {
  const { signal } = options;
  if (signal?.aborted) {
    throw createAbortError();
  }
  const pageSize = Math.max(1, options.pageSize ?? 50);
  const maxRecords = Math.max(1, options.maxRecords ?? 2000);
  const seenIds = new Set<string>();
  const collected: TItem[] = [];

  const firstPage = await options.fetchPage(1, pageSize, signal);
  if (signal?.aborted) {
    throw createAbortError();
  }
  const totalPages = Math.max(1, options.extractTotalPages(firstPage) || 1);

  const appendUnique = (items: TItem[]) => {
    for (const item of items) {
      if (collected.length >= maxRecords) break;
      const id = options.getId(item);
      if (id) {
        if (seenIds.has(id)) continue;
        seenIds.add(id);
      }
      collected.push(item);
    }
    options.onProgress?.(collected.length);
  };

  appendUnique(options.extractItems(firstPage));

  for (let page = 2; page <= totalPages && collected.length < maxRecords; page++) {
    await yieldMainThread(signal);
    const pageData = await options.fetchPage(page, pageSize, signal);
    if (signal?.aborted) {
      throw createAbortError();
    }
    const items = options.extractItems(pageData);
    if (!items.length) break;
    appendUnique(items);
  }

  return collected;
}

export function redactDiagnosticText(text: string): string {
  const str = String(text || '');
  if (!str) return '';
  return str
    .replace(
      /-----BEGIN (?:[A-Z0-9-]+ )*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END (?:[A-Z0-9-]+ )*PRIVATE KEY(?: BLOCK)?-----/g,
      '***[REDACTED]',
    )
    .replace(/(\b[a-zA-Z][a-zA-Z0-9+.-]*:\/\/)[^\s/?#@"'<>\\]+@/g, '$1[REDACTED]@')
    .replace(/\bsk-(?:ant-|proj-)?[a-zA-Z0-9_-]{16,}\b/g, 'sk-***[REDACTED]')
    .replace(/\bAKIA[0-9A-Z]{16}\b/g, 'AKIA***[REDACTED]')
    .replace(/\bgh[pousr]_[a-zA-Z0-9]{20,}\b/g, 'gh*_***[REDACTED]')
    .replace(/\beyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\b/g, 'eyJ***[JWT_REDACTED]')
    .replace(/\bAIza[0-9A-Za-z_-]{20,}\b/g, 'AIza***[REDACTED]')
    .replace(
      /([?&](?:api[_-]?key|key|access[_-]?token|auth[_-]?token|token|auth|sig|signature)=)[^&#\s"']+/gi,
      '$1***[REDACTED]',
    )
    .replace(/(\bBearer\s+)[a-zA-Z0-9._\-+/=]{12,}/gi, '$1***[REDACTED]')
    .replace(
      /((?:api[_-]?key|secret[_-]?key|password|passwd|pwd|access[_-]?token|auth[_-]?token)\s*[:=]\s*["']?)[a-zA-Z0-9._\-+/=!@#$%^&*]{6,}(["']?)/gi,
      '$1***[REDACTED]$2',
    );
}

export function countCodePoints(text: string): number {
  let count = 0;
  for (const _ of String(text || '')) {
    count++;
  }
  return count;
}

export const apiClient = {
  healthz(signal?: AbortSignal): Promise<HealthResponse> {
    return fetchJSON<HealthResponse>('/healthz', { signal });
  },

  getConfig(signal?: AbortSignal): Promise<ConfigResponse> {
    return fetchJSON<ConfigResponse>('/api/config', { signal });
  },

  saveConfig(payload: ConfigSaveRequest): Promise<ConfigMutationResponse> {
    return fetchJSON<ConfigMutationResponse>('/api/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
  },

  testConfig(payload: ConfigTestRequest, signal?: AbortSignal): Promise<ProbeResult> {
    return fetchJSON<ProbeResult>('/api/config/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  testCompiler(payload: ConfigTestRequest, signal?: AbortSignal): Promise<ProbeResult> {
    return fetchJSON<ProbeResult>('/api/test/compiler', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  testUpstream(payload: TestUpstreamRequest, signal?: AbortSignal): Promise<TestUpstreamResponse> {
    return fetchJSON<TestUpstreamResponse>('/api/test/upstream', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  testProxy(payload: TestProxyRequest, signal?: AbortSignal): Promise<TestProxyResponse> {
    return fetchJSON<TestProxyResponse>('/api/test/proxy', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  analyze(payload: AnalyzeRequest, signal?: AbortSignal): Promise<PromptAnalysis> {
    return fetchJSON<PromptAnalysis>('/api/analyze', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  compile(payload: CompileReq, signal?: AbortSignal): Promise<CompileResp> {
    return fetchJSON<CompileResp>('/api/compile', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  compileStream(
    payload: CompileReq,
    callbacks?: CompileStreamCallbacks,
    signal?: AbortSignal,
  ): Promise<CompileResp> {
    return fetchCompileStream(payload, callbacks, signal);
  },

  compileABEval(payload: ABEvalRequest, signal?: AbortSignal): Promise<ABEvalResponse> {
    return fetchJSON<ABEvalResponse>('/api/compile/ab-eval', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  validateCandidate(payload: ValidateRequest, signal?: AbortSignal): Promise<ValidateResponse> {
    return fetchJSON<ValidateResponse>('/api/validate', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  getDialects(signal?: AbortSignal): Promise<DialectsResponse> {
    return fetchJSON<DialectsResponse>('/api/dialects', { signal });
  },

  getDomains(signal?: AbortSignal): Promise<DomainsResponse> {
    return fetchJSON<DomainsResponse>('/api/domains', { signal });
  },

  mutateDomain(payload: DomainMutationRequest): Promise<DomainsResponse> {
    return fetchJSON<DomainsResponse>('/api/domains', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
  },

  getLogs(
    params: {
      page?: number;
      page_size?: number;
      filter?: string;
      protocol?: string;
      q?: string;
      view?: 'summary' | 'full';
    } = {},
    signal?: AbortSignal,
  ): Promise<ProxyLogsResponse> {
    const search = new URLSearchParams();
    if (params.page !== undefined) search.set('page', String(params.page));
    if (params.page_size !== undefined) search.set('page_size', String(params.page_size));
    if (params.filter) search.set('filter', params.filter);
    if (params.protocol && params.protocol !== 'all') search.set('protocol', params.protocol);
    if (params.q) search.set('q', params.q);
    if (params.view) search.set('view', params.view);
    const qs = search.toString();
    return fetchJSON<ProxyLogsResponse>(`/api/logs${qs ? `?${qs}` : ''}`, { signal });
  },

  getLogDetail(id: string, signal?: AbortSignal): Promise<{ log: ProxyLog }> {
    return fetchJSON<{ log: ProxyLog }>(`/api/logs?id=${encodeURIComponent(id)}`, { signal });
  },

  postLogAction(payload: ProxyLogActionRequest): Promise<ProxyLogActionResponse> {
    return fetchJSON<ProxyLogActionResponse>('/api/logs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
  },

  clearLogs(): Promise<{ status: string }> {
    return fetchJSON<{ status: string }>('/api/logs', { method: 'DELETE' });
  },

  getHistory(
    params: {
      page?: number;
      page_size?: number;
      source?: string;
      decision?: string;
      protocol?: string;
      range?: string;
      q?: string;
      view?: 'summary' | 'full';
    } = {},
    signal?: AbortSignal,
  ): Promise<AuditHistoryResponse> {
    const search = new URLSearchParams();
    if (params.page !== undefined) search.set('page', String(params.page));
    if (params.page_size !== undefined) search.set('page_size', String(params.page_size));
    if (params.source) search.set('source', params.source);
    if (params.decision) search.set('decision', params.decision);
    if (params.protocol) search.set('protocol', params.protocol);
    if (params.range) search.set('range', params.range);
    if (params.q) search.set('q', params.q);
    if (params.view) search.set('view', params.view);
    const qs = search.toString();
    return fetchJSON<AuditHistoryResponse>(`/api/history${qs ? `?${qs}` : ''}`, { signal });
  },

  getHistoryDetail(id: string, signal?: AbortSignal): Promise<{ entry: AuditHistoryEntry }> {
    return fetchJSON<{ entry: AuditHistoryEntry }>(`/api/history?id=${encodeURIComponent(id)}`, { signal });
  },

  clearHistory(): Promise<ClearHistoryResponse> {
    return fetchJSON<ClearHistoryResponse>('/api/history', { method: 'DELETE' });
  },

  getSavings(range: SavingsRange = '24h', signal?: AbortSignal): Promise<SavingsSeries> {
    return fetchJSON<SavingsSeries>(`/api/savings?range=${encodeURIComponent(range)}`, { signal });
  },

  getLedger(range: SavingsRange = '24h', signal?: AbortSignal): Promise<LedgerResponse> {
    return fetchJSON<LedgerResponse>(`/api/ledger?range=${encodeURIComponent(range)}`, { signal });
  },

  getXRay(range: SavingsRange = '24h', signal?: AbortSignal): Promise<XRayReport> {
    return fetchJSON<XRayReport>(`/api/xray?range=${encodeURIComponent(range)}`, { signal });
  },

  getSessions(range: SavingsRange = '24h', signal?: AbortSignal): Promise<SessionReport> {
    return fetchJSON<SessionReport>(`/api/sessions?range=${encodeURIComponent(range)}`, { signal });
  },

  getRules(signal?: AbortSignal): Promise<ProjectRulesStatus> {
    return fetchJSON<ProjectRulesStatus>('/api/rules', { signal });
  },

  getReportMarkdown(range: SavingsRange = '7d', signal?: AbortSignal): Promise<string> {
    return fetchText(`/api/report?range=${encodeURIComponent(range)}&format=md`, { signal });
  },

  updateMCPPolicy(
    payload: MCPPolicyMutationRequest,
    signal?: AbortSignal,
  ): Promise<MCPPolicyMutationResponse> {
    return fetchJSON<MCPPolicyMutationResponse>('/api/xray/mcp-policy', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  testRoutes(payload: RouteTestRequest, signal?: AbortSignal): Promise<RouteTestResponse> {
    return fetchJSON<RouteTestResponse>('/api/routes/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  getGuardrails(signal?: AbortSignal): Promise<GuardrailStatusResponse> {
    return fetchJSON<GuardrailStatusResponse>('/api/guardrails', { signal });
  },

  updateGuardrails(
    payload: GuardrailUpdateRequest,
    signal?: AbortSignal,
  ): Promise<GuardrailStatusResponse> {
    return fetchJSON<GuardrailStatusResponse>('/api/guardrails', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  getDryRunLab(signal?: AbortSignal): Promise<DryRunLabResponse> {
    return fetchJSON<DryRunLabResponse>('/api/dry-run/lab', { signal });
  },

  mutateDryRunLab(payload: DryRunLabActionRequest, signal?: AbortSignal): Promise<DryRunLabActionResponse> {
    return fetchJSON<DryRunLabActionResponse>('/api/dry-run/lab', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
  },

  shutdown(): Promise<ShutdownResponse> {
    return fetchJSON<ShutdownResponse>('/api/shutdown', { method: 'POST' });
  },

  chatCompletions(
    payload: OpenAIChatCompletionRequest,
    headers?: Record<string, string>,
    signal?: AbortSignal,
  ): Promise<OpenAIChatCompletionResponse> {
    return fetchJSON<OpenAIChatCompletionResponse>('/v1/chat/completions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...(headers ?? {}) },
      body: JSON.stringify(payload),
      signal,
    });
  },
};
