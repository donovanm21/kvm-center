import { useLayoutEffect, useRef, type RefObject } from 'react';

// Only the topmost overlay handles Escape and Tab.
const overlays: symbol[] = [];

export function useFocusTrap(open: boolean, dialog: RefObject<HTMLElement | null>, onClose: () => void) {
  // In a ref, so that a new onClose does not move this overlay to the top.
  const close = useRef(onClose);
  useLayoutEffect(() => { close.current = onClose; }, [onClose]);
  useLayoutEffect(() => {
    if (!open) return;
    const panel = dialog.current!;
    // Recompute the boundaries after updates such as a task finishing.
    const controls = () => Array.from(panel.querySelectorAll<HTMLElement>(
      'a[href], button, input, select, textarea, [tabindex], [contenteditable="true"]',
    )).filter(el => el.tabIndex >= 0 && !el.matches(':disabled') &&
      !el.closest('[inert]') && el.getClientRects().length && getComputedStyle(el).visibility === 'visible');
    if (!panel.contains(document.activeElement)) (controls()[0] ?? panel).focus();

    const self = Symbol();
    overlays.push(self);
    const onKey = (e: KeyboardEvent) => {
      if (overlays[overlays.length - 1] !== self || e.defaultPrevented) return;
      if (e.key === 'Escape') close.current();
      if (e.key !== 'Tab' || e.altKey || e.ctrlKey || e.metaKey) return;
      const items = controls();
      const first = items[0] ?? panel;
      const last = items[items.length - 1] ?? panel;
      const active = document.activeElement;
      if (!panel.contains(active) || active === panel || active === (e.shiftKey ? first : last)) {
        e.preventDefault();
        (e.shiftKey ? last : first).focus();
      }
    };
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
      overlays.splice(overlays.indexOf(self), 1);
    };
  }, [open, dialog]);
}
