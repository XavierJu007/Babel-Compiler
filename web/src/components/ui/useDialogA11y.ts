import { useEffect, useRef, type RefObject } from 'react';

const FOCUSABLE_SELECTOR = [
  'a[href]',
  'button:not([disabled])',
  'input:not([disabled]):not([type="hidden"])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
  '[contenteditable="true"]',
].join(', ');

const activeDialogStack: symbol[] = [];

/**
 * Returns true when at least one modal/drawer using `useDialogA11y` is open.
 */
export function isAnyDialogOpen(): boolean {
  return activeDialogStack.length > 0;
}

export function getFocusableElements(container: HTMLElement | null): HTMLElement[] {
  if (!container) return [];
  const candidates = Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR));
  return candidates.filter(
    (el) =>
      !el.hasAttribute('disabled') &&
      !el.hasAttribute('hidden') &&
      !el.closest('[hidden], [aria-hidden="true"]'),
  );
}

export interface UseDialogA11yOptions {
  open: boolean;
  containerRef: RefObject<HTMLElement | null>;
  onClose: () => void;
  initialFocusRef?: RefObject<HTMLElement | null>;
  initialFocusSelector?: string;
}

/**
 * Shared accessibility hook for modal dialogs and drawers:
 * - Captures and restores `document.activeElement` on open/close
 * - Moves focus to the initial control on open
 * - Wraps Tab / Shift+Tab within focusable descendants
 * - Isolates Escape (`stopImmediatePropagation`) to the topmost open dialog
 */
export function useDialogA11y({
  open,
  containerRef,
  onClose,
  initialFocusRef,
  initialFocusSelector,
}: UseDialogA11yOptions): void {
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    if (!open || typeof window === 'undefined' || typeof document === 'undefined') {
      return undefined;
    }

    const dialogId = Symbol('dialog');
    activeDialogStack.push(dialogId);

    const previousActive =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;

    const container = containerRef.current;
    if (container) {
      const preferred =
        (initialFocusRef?.current && container.contains(initialFocusRef.current)
          ? initialFocusRef.current
          : null) ||
        (initialFocusSelector
          ? container.querySelector<HTMLElement>(initialFocusSelector)
          : null);
      const focusables = getFocusableElements(container);
      const target = preferred || focusables[0] || (container.hasAttribute('tabindex') ? container : null);
      target?.focus();
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if (activeDialogStack[activeDialogStack.length - 1] !== dialogId) {
        return;
      }

      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopImmediatePropagation();
        onCloseRef.current();
        return;
      }

      if (event.key === 'Tab') {
        const currentContainer = containerRef.current;
        if (!currentContainer) return;

        const focusables = getFocusableElements(currentContainer);
        if (focusables.length === 0) {
          event.preventDefault();
          if (currentContainer.hasAttribute('tabindex')) {
            currentContainer.focus();
          }
          return;
        }

        const first = focusables[0];
        const last = focusables[focusables.length - 1];
        const active = document.activeElement instanceof HTMLElement ? document.activeElement : null;
        const inside = active ? currentContainer.contains(active) : false;

        if (event.shiftKey) {
          if (!inside || active === first) {
            event.preventDefault();
            last.focus();
          }
        } else if (!inside || active === last) {
          event.preventDefault();
          first.focus();
        }
      }
    };

    window.addEventListener('keydown', onKeyDown, true);

    return () => {
      const idx = activeDialogStack.lastIndexOf(dialogId);
      if (idx >= 0) {
        activeDialogStack.splice(idx, 1);
      }
      window.removeEventListener('keydown', onKeyDown, true);
      if (previousActive && previousActive.isConnected && typeof previousActive.focus === 'function') {
        previousActive.focus();
      }
    };
  }, [open, containerRef, initialFocusRef, initialFocusSelector]);
}
