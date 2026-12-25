export interface Folder<T> { name: string; path: string; folders: Folder<T>[]; files: { name: string; doc: T }[]; count: number }

const byName = new Intl.Collator(undefined, { numeric: true });

// Folders of folders, by name. One that holds only another is joined to it ("docs/guides").
export function folderTree<T extends { path: string }>(docs: T[]): Folder<T> {
  const root: Folder<T> = { name: "", path: "", folders: [], files: [], count: 0 };
  const all = new Map([["", root]]);

  const folder = (path: string): Folder<T> => {
    const known = all.get(path);

    if (known) return known;
    const cut = path.lastIndexOf("/");
    const made: Folder<T> = { name: path.slice(cut + 1), path, folders: [], files: [], count: 0 };
    all.set(path, made);
    folder(cut < 0 ? "" : path.slice(0, cut)).folders.push(made);
    return made;
  };

  for (const doc of docs) {
    const cut = doc.path.lastIndexOf("/");
    folder(cut < 0 ? "" : doc.path.slice(0, cut)).files.push({ name: doc.path.slice(cut + 1), doc });
  }

  const settle = (f: Folder<T>): Folder<T> => {
    f.folders = f.folders.map(settle).sort((a, b) => byName.compare(a.name, b.name));
    f.files.sort((a, b) => byName.compare(a.name, b.name));
    f.count = f.files.length + f.folders.reduce((n, x) => n + x.count, 0);
    const [only] = f.folders;
    return f !== root && !f.files.length && f.folders.length === 1 ? { ...only, name: `${f.name}/${only.name}` } : f;
  };
  return settle(root);
}
