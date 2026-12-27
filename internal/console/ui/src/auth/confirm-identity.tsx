import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { api, describeError, onConfirmationRequired } from "../api/client";
import type { Me } from "../api/types";
import { Modal } from "../components/dialog";
import { Note } from "../components/ui";
import { meQuery } from "./session";

// Asks for the password, or a code, when the service wants to know that it is still the person who
// signed in. The request that needed it is then sent again.
export function ConfirmIdentity() {
  const qc = useQueryClient();
  const [answer, setAnswer] = useState<((ok: boolean) => void) | null>(null);
  const [value, setValue] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    onConfirmationRequired(() => new Promise((resolve) => { setValue(""); setError(null); setAnswer(() => resolve); }));
    return () => onConfirmationRequired(async () => false);
  }, []);

  if (!answer) return null;
  const mfa = !!qc.getQueryData<Me>(meQuery.queryKey)?.mfa_enabled;
  const done = (ok: boolean) => { answer(ok); setAnswer(null); setValue(""); };
  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true); setError(null);
    try { await api("POST", "/sessions/confirm", mfa ? { code: value.trim() } : { password: value }); done(true); }
    catch (e) { setError(describeError(e)); }
    setBusy(false);
  };
  return (
    <Modal onClose={() => done(false)} labelledBy="confirm-identity" initialFocus={input}>
      <form onSubmit={(ev) => void submit(ev)}>
        <h3 id="confirm-identity">Confirm that it is you</h3>
        <p className="muted">What you are making keeps working after you log out. You are not asked again for 10 minutes.</p>
        <label>{mfa ? "Authentication code" : "Password"}
          <input ref={input} required type={mfa ? "text" : "password"} autoComplete={mfa ? "one-time-code" : "current-password"} value={value} onChange={(e) => setValue(e.target.value)} />
        </label>
        {error && <Note kind="error">{error}</Note>}
        <div className="toolbar end">
          <button className="secondary" type="button" onClick={() => done(false)}>Cancel</button>
          <button className="primary" type="submit" disabled={busy || !value.trim()}>Confirm</button>
        </div>
      </form>
    </Modal>
  );
}
