import { useMemo, useState } from "react";
import type { Doc } from "../../api/docs";
import { folderTree, type Folder } from "../../lib/tree";

const OPEN_ALL = 40; // documents up to which every folder starts open

export function DocumentTree({ docs, filtering, current, onOpen }: { docs: Doc[]; filtering: boolean; current: string | null; onOpen: (path: string) => void }) {
  const tree = useMemo(() => folderTree(docs), [docs]);
  const [turned, setTurned] = useState<Record<string, boolean>>({});
  // A filter shows all it found, and the open document is never hidden unless its folder was closed.
  const isOpen = (f: Folder<Doc>) => filtering || (turned[f.path] ?? (docs.length <= OPEN_ALL || !!current?.startsWith(f.path + "/")));

  const level = (f: Folder<Doc>) => (
    <ul>
      {f.folders.map((x) => {
        const open = isOpen(x);
        return (
          <li key={x.path}>
            <button className="tree-folder" type="button" aria-expanded={open} aria-label={`${x.name}, ${x.count}`} disabled={filtering} onClick={() => setTurned({ ...turned, [x.path]: !open })}>
              <span className="tree-mark" aria-hidden="true">{open ? "▾" : "▸"}</span><span className="name">{x.name}</span><span className="tree-n">{x.count}</span>
            </button>
            {open && level(x)}
          </li>
        );
      })}
      {f.files.map(({ name, doc }) => (
        <li key={doc.path}>
          <button className="tree-file" type="button" title={doc.title ? `${doc.path}\n${doc.title}` : doc.path} aria-label={doc.path} aria-current={doc.path === current ? "true" : undefined} onClick={() => onOpen(doc.path)}>
            <span className="name">{name}</span>{doc.title && <span className="tree-title">{doc.title}</span>}
          </button>
        </li>
      ))}
    </ul>
  );
  return <nav className="tree" aria-label="Documents">{level(tree)}</nav>;
}
