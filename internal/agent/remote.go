//go:build unix

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// With Config.Remote set, every finished backup is also copied off this host, as
// <database>/<backup>/<file>. The local copy stays the one that is used; the remote one is for
// when this host's disk is gone. A backup's files are written once (the base) or only appended
// to (the log), so a file whose size has not changed has already been copied.

// completeKey marks a remote copy that has every file, and holds the backup's size.
const completeKey = "_complete"

func remotePrefix(databaseID, backupID string) string { return databaseID + "/" + backupID + "/" }

// sentFile records the size of each file as it was last copied. Like doneFile, it sits next to
// the backup directory.
func sentFile(dir string) string { return dir + ".sent" }

// syncLoop copies what is new, every ArchiveEvery and soon after a backup is made. Failures are
// retried at the next round; the backup itself is not affected.
func (a *Agent) syncLoop(ctx context.Context) {
	every := a.ArchiveEvery
	if every <= 0 {
		every = time.Minute
	}

	t := time.NewTicker(every)
	defer t.Stop()

	for {
		a.syncAll(ctx)

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.syncNow:
		}
	}
}

func (a *Agent) syncSoon() {
	select {
	case a.syncNow <- struct{}{}:
	default:
	}
}

func (a *Agent) syncAll(ctx context.Context) {
	done, _ := filepath.Glob(filepath.Join(a.Dir, "backups", "*", "*.done"))
	for _, f := range done {
		if ctx.Err() != nil {
			return
		}
		dir := strings.TrimSuffix(f, ".done")
		if isReplica(filepath.Base(dir)) {
			continue
		}
		err := a.syncBackup(ctx, filepath.Base(filepath.Dir(dir)), filepath.Base(dir))
		a.remoteMu.Lock()
		switch {
		case err == nil:
			delete(a.unsent, dir)
		case ctx.Err() == nil && a.unsent[dir] != err.Error():
			a.unsent[dir] = err.Error()
			a.Log.Warn("cannot copy a backup off this host; will retry", "backup", dir, "error", err)
		}
		a.remoteMu.Unlock()
	}
}

func (a *Agent) syncBackup(ctx context.Context, databaseID, backupID string) error {
	a.remoteMu.Lock() // not while the backup is being deleted
	defer a.remoteMu.Unlock()
	dir := a.backupDir(databaseID, backupID)

	// The sizes are read while nothing is appending, then only that much of each file is sent.
	a.archiveMu.Lock()
	size, ok := readDone(dir)
	files, err := backupFiles(dir)
	a.archiveMu.Unlock()

	if !ok || err != nil {
		return err
	}

	sent := map[string]int64{}
	if b, err := os.ReadFile(sentFile(dir)); err == nil {
		_ = json.Unmarshal(b, &sent) // unreadable means everything is sent again
	}
	changed := false

	for rel, n := range files {
		if have, ok := sent[rel]; ok && have == n {
			continue
		}

		if err := a.put(ctx, remotePrefix(databaseID, backupID)+rel, filepath.Join(dir, filepath.FromSlash(rel)), n); err != nil {
			return err
		}
		sent[rel], changed = n, true
	}

	if !changed {
		return nil
	}

	marker := strconv.FormatInt(size, 10)
	if err := a.Remote.Put(ctx, remotePrefix(databaseID, backupID)+completeKey, strings.NewReader(marker), int64(len(marker))); err != nil {
		return err
	}

	b, err := json.Marshal(sent)
	if err != nil {
		return err
	}

	return writeFileAtomic(sentFile(dir), b)
}

func (a *Agent) put(ctx context.Context, key, file string, size int64) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()

	return a.Remote.Put(ctx, key, f, size)
}

// backupFiles lists a backup's files and their sizes, without mq-db's lock files.
func backupFiles(dir string) (map[string]int64, error) {
	out := map[string]int64{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = info.Size()

		return err
	})

	return out, err
}

// ensureLocal makes a backup present on this host, fetching the remote copy if the local one is
// gone. false means there is no such backup anywhere.
func (a *Agent) ensureLocal(ctx context.Context, databaseID, backupID string) (bool, error) {
	dir := a.backupDir(databaseID, backupID)
	if _, ok := readDone(dir); ok {
		return true, nil
	}

	if a.Remote == nil {
		return false, nil
	}
	a.remoteMu.Lock()
	defer a.remoteMu.Unlock()

	if _, ok := readDone(dir); ok { // another request fetched it
		return true, nil
	}
	prefix := remotePrefix(databaseID, backupID)

	keys, err := a.Remote.List(ctx, prefix)
	if err != nil {
		return false, err
	}
	complete := false
	var rels []string

	for _, k := range keys {
		rel := strings.TrimPrefix(k, prefix)
		switch {
		case rel == completeKey:
			complete = true
		case !filepath.IsLocal(filepath.FromSlash(rel)) || path.Clean(rel) != rel:
			return false, fmt.Errorf("the remote copy has an unsafe file name %q", rel)
		default:
			rels = append(rels, rel)
		}
	}

	if !complete {
		return false, nil
	}

	tmp := dir + ".fetching"
	if err := errors.Join(os.RemoveAll(tmp), os.RemoveAll(dir), os.MkdirAll(tmp, 0o700)); err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp) // nothing left after the rename
	sent := map[string]int64{}

	for _, rel := range rels {
		n, err := a.fetch(ctx, prefix+rel, filepath.Join(tmp, filepath.FromSlash(rel)))
		if err != nil {
			return false, err
		}
		sent[rel] = n
	}

	if err := os.Rename(tmp, dir); err != nil {
		return false, err
	}

	b, _ := json.Marshal(sent) // a map of numbers always marshals
	if err := writeFileAtomic(sentFile(dir), b); err != nil {
		return false, err
	}

	if err := writeFileAtomic(doneFile(dir), []byte(strconv.FormatInt(dirSize(dir), 10))); err != nil {
		return false, err
	}
	a.Log.Info("fetched a backup from the remote copy", "database", databaseID, "backup", backupID)

	return true, nil
}

func (a *Agent) fetch(ctx context.Context, key, dst string) (int64, error) {
	r, err := a.Remote.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	defer r.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return 0, err
	}

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)

	return n, errors.Join(err, f.Close())
}

// removeRemote deletes the remote copy. The completion mark goes first, so a half-removed copy
// is never fetched. The caller holds remoteMu.
func (a *Agent) removeRemote(ctx context.Context, databaseID, backupID string) error {
	if a.Remote == nil {
		return nil
	}

	prefix := remotePrefix(databaseID, backupID)
	if err := a.Remote.Delete(ctx, prefix+completeKey); err != nil {
		return err
	}

	keys, err := a.Remote.List(ctx, prefix)
	if err != nil {
		return err
	}

	for _, k := range keys {
		if err := a.Remote.Delete(ctx, k); err != nil {
			return err
		}
	}

	return nil
}
