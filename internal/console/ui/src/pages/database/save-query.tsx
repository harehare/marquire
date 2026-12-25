import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { api, describeError } from "../../api/client";
import type { SavedQuery, Visibility } from "../../api/types";
import { useMe } from "../../auth/session";
import { Modal } from "../../components/dialog";
import { useFlash } from "../../components/flash";
import { Note } from "../../components/ui";

// Names a query and says who sees it: a new one made of text, or one of the person's own.
export function SaveQueryDialog({ id, saved, text, onClose, onSaved }: { id: string; saved?: SavedQuery; text: string; onClose: () => void; onSaved: (q: SavedQuery) => void }) {
  const me = useMe();
  const qc = useQueryClient();
  const { say } = useFlash();
  const input = useRef<HTMLInputElement>(null);
  const [name, setName] = useState(saved?.name ?? "");
  const [visibility, setVisibility] = useState<Visibility>(saved?.visibility ?? "private");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const save = async () => {
    setBusy(true); setError(null);

    try {
      const path = `/databases/${id}/queries`;
      const q = saved ? await api<SavedQuery>("PATCH", `${path}/${saved.id}`, { name, visibility }) : await api<SavedQuery>("POST", path, { name, query: text, visibility });
      await qc.invalidateQueries({ queryKey: ["saved", id] });
      say("ok", saved ? `Changed ${q.name}.` : `Saved ${q.name}.`);
      onSaved(q); onClose();
    } catch (e) { setError(describeError(e)); setBusy(false); }
  };

  const choice = (v: Visibility, title: string, detail: string) => (
    <label className="choice">
      <input type="radio" name="visibility" checked={visibility === v} onChange={() => setVisibility(v)} />
      <span>{title}<span className="muted">{detail}</span></span>
    </label>
  );
  return (
    <Modal labelledBy="save-title" onClose={onClose} initialFocus={input}>
      <form className="stack" onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <h3 id="save-title">{saved ? "Change saved query" : "Save query"}</h3>
        <label>Name<input ref={input} required maxLength={100} autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} /></label>
        <fieldset className="choices">
          <legend>Who can see it</legend>
          {choice("private", "Only me", "Not listed for anyone else, administrators included.")}
          {choice("organization", me.org.name, "Members who can read this database see and run it, with the values written in it. Only you can change it.")}
        </fieldset>
        {error && <Note kind="error">{error}</Note>}
        <div className="toolbar end">
          <button className="secondary" type="button" onClick={onClose}>Cancel</button>
          <button className="primary" type="submit" disabled={busy || !name.trim()}>Save</button>
        </div>
      </form>
    </Modal>
  );
}
