//go:build unix

package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/store"
)

// backupDir is where one backup lives on this host. A backup is a directory in the
// engine's own layout (for mq-db a base copy and the archived log), made and read only by it.
func (a *Agent) backupDir(databaseID, backupID string) string {
	return filepath.Join(a.Dir, "backups", databaseID, backupID)
}

// doneFile says the backup in dir was finished, and how big it is. It sits next to the directory,
// not in it, so the engine never sees it.
func doneFile(dir string) string { return dir + ".done" }

func readDone(dir string) (int64, bool) {
	b, err := os.ReadFile(doneFile(dir))
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)

	return n, err == nil
}

// runOps starts every pending op that is not already running here.
func (a *Agent) runOps(ctx context.Context, ops []agentapi.Op) {
	for _, op := range ops {
		// One asked for again is new work, even while the last try is still being wound up.
		key := op.ID + "@" + strconv.FormatInt(op.Asked, 10)

		if !a.ops.start(key) {
			continue
		}

		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			defer a.ops.done(key)

			select {
			case a.ops.slots <- struct{}{}:
				defer func() { <-a.ops.slots }()
			case <-ctx.Done():
				return
			}
			var rep agentapi.OpReport
			if err := a.Super.Call(ctx, "agent op", func() { rep = a.execute(ctx, op) }); err != nil {
				rep = failed("%v", err)
			}

			rep.Agent = a.ID
			if rep.State == store.InstanceOpFailed {
				a.Log.Warn("op failed", "op", op.ID, "kind", op.Kind, "message", rep.Message)
			}
			// The result must reach the control plane, or the op would run again.
			for n := 1; ctx.Err() == nil; n++ {
				err := a.Control.ReportOp(ctx, op.ID, rep)
				if err == nil || err == agentapi.ErrGone || err == agentapi.ErrConflict {
					return
				}
				sleep(ctx, a.ControlWait(n))
			}
		}()
	}
}

func (a *Agent) execute(ctx context.Context, op agentapi.Op) agentapi.OpReport {
	if op.Kind == store.InstanceDeleteBackup {
		dir := a.backupDir(op.DatabaseID, op.BackupID)
		a.remoteMu.Lock()
		defer a.remoteMu.Unlock()
		a.archiveMu.Lock()
		_ = os.Remove(doneFile(dir)) // first: a half-removed backup must not look finished
		_ = os.Remove(sentFile(dir))
		err := os.RemoveAll(dir)
		a.archiveMu.Unlock()

		if err != nil {
			return failed("cannot remove the backup: %v", err)
		}

		if err := a.removeRemote(ctx, op.DatabaseID, op.BackupID); err != nil {
			return failed("cannot remove the remote copy: %v", err)
		}

		return agentapi.OpReport{State: store.InstanceOpSucceeded}
	}

	if op.Kind == store.InstanceExport {
		return a.export(ctx, op)
	}

	e, ok := a.engine(op.MqdbVersion)
	if !ok {
		return failed("mq-db %s is not installed on agent %s", op.MqdbVersion, a.ID)
	}

	timeout := a.OpTimeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if op.Kind == store.InstanceBackup && a.storeEpoch(op.DatabaseID) != a.dbs.get(op.DatabaseID).epoch {
		return failed("the database is still being rebuilt on agent %s", a.ID)
	}

	// A copy-on-write branch has pages in its base and no log: none of these can be done to it.
	if (op.Kind == store.InstanceBackup || op.Kind == store.InstanceCompact || op.Kind == store.InstanceMeasure) && a.cowBase(op.DatabaseID) != "" {
		return rejected("the database is a branch that shares pages with another; it cannot be %s", map[store.InstanceOpKind]string{store.InstanceBackup: "backed up", store.InstanceCompact: "compacted", store.InstanceMeasure: "measured"}[op.Kind])
	}

	switch op.Kind {
	case store.InstanceBranch, store.InstanceMerge, store.InstanceRevert, store.InstanceReset, store.InstanceResetFork:
		return a.branchOp(ctx, e, op)
	case store.InstanceDetach:
		return a.detach(ctx, e, op)
	case store.InstanceBackup:
		return a.backup(ctx, e, op)
	case store.InstanceRestore:
		return a.restore(ctx, e, op)
	case store.InstanceCompact:
		return a.compact(ctx, e, op)
	case store.InstanceMeasure:
		return a.measure(ctx, e, op)
	}

	return rejected("unknown op kind %q", op.Kind)
}

func (a *Agent) backup(ctx context.Context, e engine, op agentapi.Op) agentapi.OpReport {
	dir := a.backupDir(op.DatabaseID, op.BackupID)
	if n, ok := readDone(dir); ok {
		a.syncSoon()
		return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: n}
	}

	storePath := a.storePath(e, op.DatabaseID)
	if _, err := os.Stat(storePath); err != nil {
		return rejected("this host has no store for the database")
	}
	// A leftover from an interrupted try is not a backup.
	if err := os.RemoveAll(dir); err != nil {
		return failed("%v", err)
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return failed("%v", err)
	}

	if err := e.backup(ctx, storePath, dir); err != nil {
		_ = os.RemoveAll(dir)
		return failure(err)
	}

	n := dirSize(dir)
	if err := writeFileAtomic(doneFile(dir), []byte(strconv.FormatInt(n, 10))); err != nil {
		return failed("%v", err)
	}
	a.syncSoon()

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: n}
}

// restore builds the new database's store from a backup held on this host. The instance does not
// exist yet; once the store is there, starting the instance just opens it.
func (a *Agent) restore(ctx context.Context, e engine, op agentapi.Op) agentapi.OpReport {
	p, hasPointInTime := e.(pointInTime)
	if op.ToTime != "" && !hasPointInTime {
		return rejected("%s cannot restore to a point in time", e.name())
	}
	src := a.backupDir(op.SourceDatabaseID, op.BackupID)
	if ok, err := a.ensureLocal(ctx, op.SourceDatabaseID, op.BackupID); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "fetch the backup: " + err.Error()}
	} else if !ok {
		return rejected("this host has no such backup")
	}
	dst := a.instDir(op.DatabaseID)
	storePath := a.storePath(e, op.DatabaseID)
	marker := filepath.Join(dst, "restored-from")

	from := op.SourceDatabaseID + "/" + op.BackupID
	if _, err := os.Stat(storePath); err == nil {
		if b, _ := os.ReadFile(marker); strings.TrimSpace(string(b)) == from {
			return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)} // done before; only the report was lost
		}

		return rejected("the new database already has a store")
	}

	if err := os.MkdirAll(dst, 0o700); err != nil {
		return failed("%v", err)
	}

	if err := writeFileAtomic(marker, []byte(from)); err != nil {
		return failed("%v", err)
	}

	a.archiveMu.Lock() // the log must not grow while it is read
	err := e.restore(ctx, src, storePath, op.ToTime)
	a.archiveMu.Unlock()

	if err != nil {
		return failure(err)
	}

	if hasPointInTime {
		if err := p.startLog(ctx, storePath); err != nil {
			a.Log.Warn("restored store has no write-ahead log", "database", op.DatabaseID, "error", err)
		}
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)}
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}

		return nil
	})

	return n
}

func fileSize(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}

	return 0
}

func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}

// archiveLoop copies each database's new log commits into every backup of it, so a restore of
// that backup can reach the time of the last copy and not just the time of the backup.
func (a *Agent) archiveLoop(ctx context.Context) {
	every := a.ArchiveEvery
	if every == 0 {
		every = time.Minute
	}

	t := time.NewTicker(every)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.archiveAll(ctx)
		}
	}
}

func (a *Agent) archiveAll(ctx context.Context) {
	versions := a.dbs.versions()

	for id, version := range versions {
		e, ok := a.engine(version)
		if !ok || a.dbs.get(id).compacting {
			continue
		}

		p, ok := e.(pointInTime)
		if !ok {
			continue
		}

		storePath := a.storePath(e, id)
		if !exists(storePath) {
			continue
		}

		dirs, _ := filepath.Glob(filepath.Join(a.Dir, "backups", id, "*.done"))
		for _, done := range dirs {
			if ctx.Err() != nil {
				return
			}

			if isReplica(filepath.Base(strings.TrimSuffix(done, ".done"))) {
				continue // replicate keeps these
			}
			a.archive(ctx, p, storePath, strings.TrimSuffix(done, ".done"))
		}
	}
}

func (a *Agent) archive(ctx context.Context, p pointInTime, storePath, dir string) {
	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	if _, ok := readDone(dir); !ok { // removed while waiting
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	err := p.archive(ctx, storePath, dir)
	switch {
	case err == nil:
		a.archiveFailures.clear(dir)
	case a.archiveFailures.news(dir, err.Error()):
		a.Log.Warn("cannot archive the write-ahead log", "backup", dir, "error", err)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// Uploader is implemented by a Control that can send an export's file (*agentapi.Client).
type Uploader interface {
	Upload(ctx context.Context, agent, opID string, body io.Reader) error
}

// export streams a finished backup, as a gzipped tar of its directory, to the control plane. The
// backup stays where it is; this only makes a copy a person can download.
func (a *Agent) export(ctx context.Context, op agentapi.Op) agentapi.OpReport {
	up, ok := a.Control.(Uploader)
	if !ok {
		return rejected("this agent cannot upload")
	}

	dir := a.backupDir(op.DatabaseID, op.BackupID)
	if ok, err := a.ensureLocal(ctx, op.DatabaseID, op.BackupID); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "fetch the backup: " + err.Error()}
	} else if !ok {
		return rejected("this host has no such backup")
	}
	// A backup being deleted or archived into must not change under the reader.
	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(tarGzDir(pw, dir)) }()
	cw := &countWriter{r: pr}
	err := up.Upload(ctx, a.ID, op.ID, cw)
	pr.CloseWithError(errors.New("upload ended"))

	if err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "upload: " + err.Error()}
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: cw.n}
}

type countWriter struct {
	r io.Reader
	n int64
}

func (c *countWriter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err
}

// tarGzDir writes dir's regular files and directories, with paths relative to dir.
func tarGzDir(w io.Writer, dir string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)

	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		if !info.Mode().IsRegular() && !info.IsDir() {
			return nil // never follow or ship links and devices
		}

		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}

		h.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			h.Name += "/"
		}

		if err := tw.WriteHeader(h); err != nil || info.IsDir() {
			return err
		}

		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)

		return err
	})
	if err != nil {
		return err
	}

	if err := tw.Close(); err != nil {
		return err
	}

	return gz.Close()
}
