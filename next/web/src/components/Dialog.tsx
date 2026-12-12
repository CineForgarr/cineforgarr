import { useEffect, useId, useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';

const FOCUSABLE = 'a[href],button:not([disabled]),input:not([disabled]),select,textarea,[tabindex]:not([tabindex="-1"])';

/** Accessible modal: focus trap, Escape to close, focus restore, scroll lock. Becomes a bottom sheet on mobile. */
export function Dialog({ open, onClose, title, children, wide = false }: { open: boolean; onClose: () => void; title: ReactNode; children: ReactNode; wide?: boolean }) {
  const ref = useRef<HTMLDivElement>(null);
  const restore = useRef<HTMLElement | null>(null);
  const close = useRef(onClose);
  close.current = onClose;
  const labelId = useId();

  useEffect(() => {
    if (!open) return;
    restore.current = document.activeElement as HTMLElement;
    const root = document.getElementById('root');
    const wasInert = root?.inert ?? false;
    if (root) root.inert = true;
    const prev = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    const t = window.setTimeout(() => {
      const first = ref.current?.querySelector<HTMLElement>('[data-autofocus]:not([disabled])') ?? ref.current?.querySelector<HTMLElement>(FOCUSABLE);
      (first ?? ref.current)?.focus();
    }, 30);
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        close.current();
      }
      if (e.key === 'Tab' && ref.current) {
        const f = Array.from(ref.current.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((el) => el.offsetParent !== null);
        if (!f.length) return;
        const first = f[0];
        const last = f[f.length - 1];
        if (e.shiftKey && (document.activeElement === first || !f.includes(document.activeElement as HTMLElement))) {
          e.preventDefault();
          last.focus();
        } else if (!e.shiftKey && document.activeElement === last) {
          e.preventDefault();
          first.focus();
        }
      }
    };
    ref.current?.addEventListener('keydown', onKey);
    const box = ref.current;
    return () => {
      window.clearTimeout(t);
      box?.removeEventListener('keydown', onKey);
      document.body.style.overflow = prev;
      if (root) root.inert = wasInert;
      if (restore.current?.isConnected) restore.current.focus();
      else document.getElementById('main')?.focus();
    };
  }, [open]);

  if (!open) return null;
  return createPortal(
    <div className="cf-dialog" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div ref={ref} tabIndex={-1} className={`cf-dialog__box${wide ? ' cf-dialog__box--wide' : ''}`} role="dialog" aria-modal="true" aria-labelledby={labelId}>
        <span className="cf-dialog__grip" aria-hidden="true" />
        <header className="cf-dialog__head"><h2 id={labelId} className="cf-dialog__title">{title}</h2></header>
        <button type="button" className="cf-dialog__close" onClick={onClose} aria-label="Close dialog">
          <X size={18} />
        </button>
        {children}
      </div>
    </div>,
    document.body,
  );
}
