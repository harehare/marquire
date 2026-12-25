import { useState } from "react";
import { Modal } from "../../components/dialog";
import { DocumentView, type Place } from "./document-view";
import { useOpenDocument } from "./open-document";

// A document over the screen it was asked for from, so that a list of matches stays where it is.
export function PreviewDialog({ id, path, at, onClose }: { id: string; path: string; at?: Place; onClose: () => void }) {
  const [shown, setShown] = useState({ path, at });
  const { open } = useOpenDocument();
  return (
    <Modal wide label={shown.path} onClose={onClose}>
      <div className="doc-scroll"><DocumentView key={shown.path} id={id} path={shown.path} at={shown.at} onOpen={(p, a) => setShown({ path: p, at: a })} /></div>
      <div className="toolbar end">
        <button className="secondary" type="button" onClick={() => { onClose(); open(shown.path, shown.at); }}>Open in Documents</button>
        <button className="primary" type="button" onClick={onClose}>Close</button>
      </div>
    </Modal>
  );
}
