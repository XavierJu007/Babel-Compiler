import type {
  AnalyzeRequest,
  AuditHistoryEntry,
  AuditHistoryResponse,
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
  HealthResponse,
  OpenAIChatCompletionRequest,
  OpenAIChatCompletionResponse,
  ProbeResult,
  PromptAnalysis,
  ProxyLog,
  ProxyLogActionRequest,
  ProxyLogActionResponse,
  ProxyLogsResponse,
  SavingsRange,
  SavingsSeries,
  ShutdownResponse,
  ValidateRequest,
  ValidateResponse,
  ValidationResult,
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

  if (typeof Headers !== 'undefined' && headers instanceof Headers) {
    const merged = new Headers(headers);
    if (!merged.has('X-Babel-Auth-Token')) {
      merged.set('X-Babel-Auth-Token', token);
    }
    return merged;
  }

  if (Array.isArray(headers)) {
    const hasToken = headers.some(([k]) => k.toLowerCase() === 'x-babel-auth-token');
    return hasToken ? headers : [...headers, ['X-Babel-Auth-Token', token]];
  }

  const record = (headers ?? {}) as Record<string, string>;
  if (record['X-Babel-Auth-Token'] || record['x-babel-auth-token']) {
    return headers;
  }
  return { ...record, 'X-Babel-Auth-Token': token };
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
  if (typeof Headers !== 'undefined' && headers instanceof Headers) {
    const merged = new Headers(headers);
    if (!merged.has('Content-Type')) {
      merged.set('Content-Type', 'application/json');
    }
    return merged;
  }

  if (Array.isArray(headers)) {
    const hasCT = headers.some(([k]) => k.toLowerCase() === 'content-type');
    return hasCT ? headers : [...headers, ['Content-Type', 'application/json']];
  }

  const record = (headers ?? {}) as Record<string, string>;
  if (record['Content-Type'] || record['content-type']) {
    return headers ?? record;
  }
  return { ...record, 'Content-Type': 'application/json' };
}

export async function fetchJSON<T>(url: string, init: RequestInit = {}): Promise<T> {
  const method = (init.method || 'GET').toUpperCase();
  const baseHeaders =
    method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS'
      ? withDefaultJSONContentType(init.headers)
      : init.headers;
  const headers = withBabelAuthHeaders(baseHeaders);
  const res = await fetch(url, { ...init, headers });

  if (!res.ok) {
    // Expected 401 challenges are surfaced via auth event bus + thrown BabelApiError without noisy console.error.
    throw await parseErrorResponse(res, url);
  }

  const rawText = await res.text();
  if (!rawText.trim()) {
    return {} as T;
  }

  try {
    return JSON.parse(rawText) as T;
  } catch {
    const preview = rawText.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 120);
    throw new BabelApiError(`HTTP ${res.status}：响应不是有效 JSON。\n响应摘要: ${preview}`, {
      status: res.status,
    });
  }
}

export async function fetchCompileStream(
  req: CompileReq,
  callbacks: CompileStreamCallbacks = {},
  signal?: AbortSignal,
): Promise<CompileResp> {
  const url = '/api/compile/stream';
  const headers = withBabelAuthHeaders({ 'Content-Type': 'application/json' });
  const res = await fetch(url, {
    method: 'POST',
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
}

export interface PaginatedFetchOptions<TPage, TItem> {
  pageSize?: number;
  maxRecords?: number;
  fetchPage: (page: number, pageSize: number) => Promise<TPage>;
  extractItems: (pageData: TPage) => TItem[];
  extractTotalPages: (pageData: TPage) => number;
  getId: (item: TItem) => string | undefined;
  onProgress?: (collected: number) => void;
}

const yieldMainThread = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

export async function fetchPaginatedDeduplicated<TPage, TItem>(
  options: PaginatedFetchOptions<TPage, TItem>,
): Promise<TItem[]> {
  const pageSize = Math.max(1, options.pageSize ?? 50);
  const maxRecords = Math.max(1, options.maxRecords ?? 2000);
  const seenIds = new Set<string>();
  const collected: TItem[] = [];

  const firstPage = await options.fetchPage(1, pageSize);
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
    await yieldMainThread();
    const pageData = await options.fetchPage(page, pageSize);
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
    .replace(/\bsk-(?:ant-|proj-)?[a-zA-Z0-9_-]{16,}\b/g, 'sk-***[REDACTED]')
    .replace(/\bAKIA[0-9A-Z]{16}\b/g, 'AKIA***[REDACTED]')
    .replace(/\bgh[pousr]_[a-zA-Z0-9]{20,}\b/g, 'gh*_***[REDACTED]')
    .replace(/\beyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\b/g, 'eyJ***[JWT_REDACTED]')
    .replace(/\bAIza[0-9A-Za-z_-]{20,}\b/g, 'AIza***[REDACTED]')
    .replace(/([?&]key=)[^&\s"']+/gi, '$1***[REDACTED]')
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
      q?: string;
      view?: 'summary' | 'full';
    } = {},
    signal?: AbortSignal,
  ): Promise<ProxyLogsResponse> {
    const search = new URLSearchParams();
    if (params.page !== undefined) search.set('page', String(params.page));
    if (params.page_size !== undefined) search.set('page_size', String(params.page_size));
    if (params.filter) search.set('filter', params.filter);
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

  clearHistory(): Promise<{ status: string }> {
    return fetchJSON<{ status: string }>('/api/history', { method: 'DELETE' });
  },

  getSavings(range: SavingsRange = '24h', signal?: AbortSignal): Promise<SavingsSeries> {
    return fetchJSON<SavingsSeries>(`/api/savings?range=${encodeURIComponent(range)}`, { signal });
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
