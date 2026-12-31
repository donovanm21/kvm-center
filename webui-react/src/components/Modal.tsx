import { useInsertionEffect, useLayoutEffect, useId, useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';

interface ModalProps {
  open: boolean;
  onClose: () => void;
  title?: ReactNode;
  width?: number;
  children: ReactNode;
  footer?: ReactNode;
}

// The open dialogs, the topmost last: Escape closes only that one.
const openDialogs: symbol[] = [];

/**
 * Body-portalled modal with backdrop click-to-dismiss + Escape key.
 * Portal ensures the modal DOM lives outside any scrollable parent and
 * can't be wiped by a parent re-render (the v3 lesson we keep learning).
 */
export function Modal({ open, onClose, title, width = 520, children, footer }: ModalProps) {
  const titleID = useId();
  const dialog = useRef<HTMLDivElement>(null);
  // Capture the opener before React runs autoFocus on a child button or input.
  useInsertionEffect(() => {
    if (!open) return;
    const opener = document.activeElement;
    return () => {
      // Wait until the portal is gone. A replacement dialog or destination
      // page may already have taken focus during the same commit.
      queueMicrotask(() => {
        if (document.activeElement === document.body && opener instanceof HTMLElement && opener.isConnected) {
          opener.focus({ preventScroll: true });
        }
      });
    };
  }, [open]);

  // In a ref, so that a new onClose does not move this dialog to the top.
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
    openDialogs.push(self);
    const onKey = (e: KeyboardEvent) => {
      if (openDialogs[openDialogs.length - 1] !== self || e.defaultPrevented) return;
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
      openDialogs.splice(openDialogs.indexOf(self), 1);
    };
  }, [open]);

  if (!open) return null;
  return createPortal(
    <div style={backdrop} onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div ref={dialog} tabIndex={-1} role="dialog" aria-modal="true" aria-labelledby={title ? titleID : undefined} style={{ ...card, width }}>
        {title && <h3 id={titleID} style={titleStyle}>{title}</h3>}
        <div>{children}</div>
        {footer && <div style={footerStyle}>{footer}</div>}
      </div>
    </div>,
    document.body,
  );
}

const backdrop: React.CSSProperties = {
  position: 'fixed',
  inset: 0,
  background: 'rgba(0,0,0,0.55)',
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'center',
  zIndex: 1000,
};
const card: React.CSSProperties = {
  maxWidth: 'calc(100vw - 32px)',
  maxHeight: '90vh',
  overflowY: 'auto',
  background: 'var(--surface)',
  border: '1px solid var(--border)',
  borderRadius: 8,
  padding: '22px 24px',
  boxShadow: '0 20px 48px rgba(0,0,0,0.55)',
};
const titleStyle: React.CSSProperties = {
  margin: '0 0 12px 0',
  fontSize: 15,
  fontWeight: 600,
  color: 'var(--text-strong)',
};
const footerStyle: React.CSSProperties = {
  marginTop: 16,
  display: 'flex',
  justifyContent: 'flex-end',
  gap: 8,
};
