import { useEffect, useState } from 'react';
import { redactDiagnosticText } from '../../api/client';
import type { ProxyLog, ResolvedTheme } from '../../api/types';
import type { StatusTone } from '../ui/StatusTag';

const VALID_THEMES: readonly ResolvedTheme[] = ['night', 'dark', 'light'];

function readDomTheme(): ResolvedTheme {
  if (typeof document === 'undefined') return 'night';
  const raw = document.documentElement.getAttribute('data-theme');
  return raw && (VALID_THEMES as readonly string[]).includes(raw) ? (raw as ResolvedTheme) : 'night';
}

export function useResolvedTheme(): ResolvedTheme {
  const [theme, setTheme] = useState<ResolvedTheme>(readDomTheme);

  useEffect(() => {
    if (typeof document === 'undefined' || typeof MutationObserver === 'undefined') return undefined;
    setTheme(readDomTheme());
    const observer = new MutationObserver(() => {
      setTheme(readDomTheme());
    });
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-theme'],
    });
    return () => observer.disconnect();
  }, []);

  return theme;
}

export function resolveProxyOrigin(): string {
  if (typeof window === 'undefined' || !window.location) {
    return 'http://127.0.0.1:8080';
  }
  const { protocol, host, origin } = window.location;
  if ((protocol === 'http:' || protocol === 'https:') && host) {
    return `${protocol}//${host}`;
  }
  if (origin && origin !== 'null' && /^https?:\/\//i.test(origin)) {
    return origin.replace(/\/+$/, '');
  }
  return 'http://127.0.0.1:8080';
}

export function resolveProxyHost(): string {
  if (typeof window === 'undefined' || !window.location) {
    return '127.0.0.1:8080';
  }
  return window.location.host || '127.0.0.1:8080';
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // Fallback to execCommand below when Clipboard API is restricted.
  }

  if (typeof document === 'undefined') return false;
  try {
    const textarea = document.createElement('textarea');
    textarea.value = text;
    textarea.setAttribute('readonly', '');
    textarea.style.position = 'fixed';
    textarea.style.opacity = '0';
    document.body.appendChild(textarea);
    textarea.select();
    const ok = document.execCommand('copy');
    document.body.removeChild(textarea);
    return ok;
  } catch {
    return false;
  }
}

export function decisionMeta(decision?: string): { label: string; tone: StatusTone } {
  switch (decision) {
    case 'adopted':
      return { label: '已采用', tone: 'ok' };
    case 'local_fast':
      return { label: '本地极速', tone: 'info' };
    case 'dry_run_would_adopt':
      return { label: 'Dry-Run 命中', tone: 'warn' };
    case 'kept_original':
      return { label: '原文透传', tone: 'neutral' };
    case 'budget_timeout':
      return { label: '预算回退', tone: 'warn' };
    case 'bypass':
      return { label: '旁路直通', tone: 'neutral' };
    case 'oversize':
      return { label: '超限直通', tone: 'neutral' };
    case 'upstream_error':
      return { label: '上游异常', tone: 'error' };
    case 'canceled':
      return { label: '请求取消', tone: 'warn' };
    case 'failed':
      return { label: '校验未过', tone: 'error' };
    default:
      return { label: decision || '已记录', tone: 'neutral' };
  }
}

export function buildRedactedDiagnosticJSON(log: ProxyLog): string {
  const payload = {
    id: log.id,
    timestamp: log.timestamp,
    protocol: log.protocol,
    role: log.role,
    decision: log.decision || '',
    strategy: log.strategy || '',
    validation_method: log.validation_method || '',
    dialect: log.dialect,
    domains: log.domains ?? [],
    ratio: log.ratio,
    cache_hit: log.cache_hit,
    elapsed_ms: log.elapsed_ms ?? null,
    upstream_status: log.upstream_status ?? null,
    real_prompt_tokens: log.real_prompt_tokens ?? null,
    upstream_cached_tokens: log.upstream_cached_tokens ?? null,
    real_billing_ratio: log.real_billing_ratio || '',
    reason: redactDiagnosticText(log.reason || ''),
    original: redactDiagnosticText(log.original || ''),
    compiled: redactDiagnosticText(log.compiled || ''),
  };
  return redactDiagnosticText(JSON.stringify(payload, null, 2));
}

export function triggerBlobDownload(filename: string, content: string, mimeType: string): void {
  if (typeof document === 'undefined' || typeof URL === 'undefined') return;
  const blob = new Blob([content], { type: mimeType });
  const href = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = href;
  anchor.download = filename;
  anchor.style.display = 'none';
  document.body.appendChild(anchor);
  anchor.click();
  document.body.removeChild(anchor);
  setTimeout(() => URL.revokeObjectURL(href), 1000);
}
