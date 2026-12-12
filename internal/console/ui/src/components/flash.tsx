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

// The message at the top of a screen ("Backup started.", an error). It stays until the person
// moves to another screen or something newer replaces it.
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
