import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";

// A modal built on <dialog>, which gives focus trapping and Escape. Clicking the backdrop closes it.
export function Modal({ onClose, children, wide, label, labelledBy, initialFocus }: {
  onClose: () => void; children: ReactNode; wide?: boolean; label?: string; labelledBy?: string;
  initialFocus?: React.RefObject<HTMLElement | null>;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dlg = ref.current;
    // A dialog that is removed, not closed, drops the focus: give it back to what opened it.
    const from = document.activeElement as HTMLElement | null;

    if (dlg && !dlg.open) dlg.showModal();
    initialFocus?.current?.focus();
    return () => { dlg?.close?.(); from?.focus(); };
  }, [initialFocus]);
  return (
    <dialog ref={ref} className={"ask" + (wide ? " wide" : "")} aria-label={label} aria-labelledby={labelledBy}
      onCancel={(e) => { e.preventDefault(); onClose(); }}
      onClick={(e) => { if (e.target === ref.current) onClose(); }}>
      {children}
    </dialog>
  );
}

type Ask = (title: string, detail: string, action: string) => Promise<boolean>;
const ConfirmContext = createContext<Ask | null>(null);

interface Pending { title: string; detail: string; action: string; resolve: (v: boolean) => void }

// A confirmation in the page's own style. Cancel has focus first, so Enter never confirms a
// destructive action by accident.
export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [pending, setPending] = useState<Pending | null>(null);
  const cancel = useRef<HTMLButtonElement>(null);
  const ask = useCallback<Ask>((title, detail, action) => new Promise((resolve) => setPending({ title, detail, action, resolve })), []);
  const done = (v: boolean) => { pending?.resolve(v); setPending(null); };
  return (
    <ConfirmContext value={ask}>
      {children}
      {pending && (
        <Modal onClose={() => done(false)} labelledBy="ask-title" initialFocus={cancel}>
          <h3 id="ask-title">{pending.title}</h3>
          <p className="muted">{pending.detail}</p>
          <div className="toolbar end">
            <button ref={cancel} className="secondary" type="button" onClick={() => done(false)}>Cancel</button>
            <button className="danger solid" type="button" onClick={() => done(true)}>{pending.action}</button>
          </div>
        </Modal>
      )}
    </ConfirmContext>
  );
}

export function useConfirm(): Ask {
  const ctx = useContext(ConfirmContext);

  if (!ctx) throw new Error("useConfirm needs a ConfirmProvider");
  return ctx;
}
