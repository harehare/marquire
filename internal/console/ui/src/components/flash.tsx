import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useLocation } from "react-router";
import { describeError } from "../api/client";

export interface FlashMessage { kind: "ok" | "error"; text: string }

interface FlashApi {
  flash: FlashMessage | null;
  say: (kind: FlashMessage["kind"], text: string) => void;
  fail: (e: unknown) => void;
  clear: () => void;
}

const FlashContext = createContext<FlashApi | null>(null);

// What an action led to ("Backup started.", an error). An error stays until it is dismissed, the
// person moves to another screen, or something newer replaces it.
export function FlashProvider({ children }: { children: ReactNode }) {
  const [flash, setFlash] = useState<FlashMessage | null>(null);
  const { pathname } = useLocation();
  useEffect(() => setFlash(null), [pathname]);
  const say = useCallback((kind: FlashMessage["kind"], text: string) => setFlash({ kind, text }), []);
  const fail = useCallback((e: unknown) => setFlash({ kind: "error", text: describeError(e) }), []);
  const clear = useCallback(() => setFlash(null), []);
  const value = useMemo(() => ({ flash, say, fail, clear }), [flash, say, fail, clear]);
  return <FlashContext value={value}>{children}</FlashContext>;
}

export function useFlash(): FlashApi {
  const ctx = useContext(FlashContext);

  if (!ctx) throw new Error("useFlash needs a FlashProvider");
  return ctx;
}

export function Flash() {
  const { flash } = useFlash();

  if (!flash) return null;
  return <div className={"notice " + flash.kind} role={flash.kind === "error" ? "alert" : "status"}>{flash.text}</div>;
}

const TOAST_MS = 8000;

// The same message over the foot of the screen, where it is seen however far down the button was.
export function Toast() {
  const { flash, clear } = useFlash();
  useEffect(() => {
    if (flash?.kind !== "ok") return;
    const t = setTimeout(clear, TOAST_MS);
    return () => clearTimeout(t);
  }, [flash, clear]);

  if (!flash) return null;
  return (
    <div className={"notice toast " + flash.kind}>
      <div role={flash.kind === "error" ? "alert" : "status"}>{flash.text}</div>
      <button className="link x" type="button" aria-label="Dismiss" onClick={clear}>×</button>
    </div>
  );
}
