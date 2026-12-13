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

interface DialogStackEntry {
  id: symbol;
  containerRef: RefObject<HTMLElement | null>;
}

const activeDialogStack: DialogStackEntry[] = [];

/**
 * Returns true when at least one modal/drawer using `useDialogA11y` is open.
 */
export function isAnyDialogOpen(): boolean {
  return activeDialogStack.length > 0;
}

function isElementFocusable(el: HTMLElement): boolean {
  if (el.hasAttribute('disabled') || (el as HTMLButtonElement).disabled === true) {
    return false;
  }
  if (el.hasAttribute('hidden')) {
    return false;
  }
  if (el.closest('[hidden], [aria-hidden="true"], [inert]')) {
    return false;
  }
  return true;
}

export function getFocusableElements(container: HTMLElement | null): HTMLElement[] {
  if (!container) return [];
  const candidates = Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR));
  return candidates.filter(isElementFocusable);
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
    activeDialogStack.push({ id: dialogId, containerRef });

    const previousActive =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;

    const container = containerRef.current;
    if (container) {
      const refCandidate =
        initialFocusRef?.current &&
        container.contains(initialFocusRef.current) &&
        isElementFocusable(initialFocusRef.current)
          ? initialFocusRef.current
          : null;
      const selectorCandidate =
        !refCandidate && initialFocusSelector
          ? container.querySelector<HTMLElement>(initialFocusSelector)
          : null;
      const preferred =
        refCandidate ||
        (selectorCandidate && isElementFocusable(selectorCandidate) ? selectorCandidate : null);
      const focusables = getFocusableElements(container);
      const target = preferred || focusables[0] || (container.hasAttribute('tabindex') ? container : null);
      target?.focus();
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if (activeDialogStack[activeDialogStack.length - 1]?.id !== dialogId) {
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
      const idx = activeDialogStack.findIndex((entry) => entry.id === dialogId);
      const wasTop = idx >= 0 && idx === activeDialogStack.length - 1;
      if (idx >= 0) {
        activeDialogStack.splice(idx, 1);
      }
      window.removeEventListener('keydown', onKeyDown, true);
      if (!wasTop) return;

      const remainingTop = activeDialogStack[activeDialogStack.length - 1]?.containerRef.current ?? null;
      if (
        previousActive &&
        previousActive.isConnected &&
        typeof previousActive.focus === 'function' &&
        (!remainingTop || remainingTop.contains(previousActive))
      ) {
        previousActive.focus();
      } else if (remainingTop) {
        const fallback =
          getFocusableElements(remainingTop)[0] ||
          (remainingTop.hasAttribute('tabindex') ? remainingTop : null);
        fallback?.focus();
      }
    };
  }, [open, containerRef, initialFocusRef, initialFocusSelector]);
}
