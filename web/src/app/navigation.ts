export type WorkspaceTabId = 'proxy' | 'insights' | 'history' | 'compiler' | 'domains' | 'settings';

export const VALID_TABS: readonly WorkspaceTabId[] = [
  'proxy',
  'insights',
  'history',
  'compiler',
  'domains',
  'settings',
];

export function parseTabId(raw: unknown): WorkspaceTabId | null {
  if (typeof raw !== 'string') return null;
  const cleaned = raw.replace(/^#\/?/, '').trim().toLowerCase();
  return (VALID_TABS as readonly string[]).includes(cleaned) ? (cleaned as WorkspaceTabId) : null;
}

export function isEditableEventTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
  return target.isContentEditable;
}
