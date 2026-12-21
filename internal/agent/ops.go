//go:build unix

package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
)

// backupDir is where one backup lives on this host. A backup is a directory in mq-db's own
// layout (a base copy and the archived log), made and read only by mq-db.
func (a *Agent) backupDir(databaseID, backupID string) string {
	return filepath.Join(a.Dir, "backups", databaseID, backupID)
}

// doneFile says the backup in dir was finished, and how big it is. It sits next to the directory,
// not in it, so mq-db never sees it.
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

		a.opMu.Lock()
		busy := a.opBusy[key]
		a.opBusy[key] = true
		a.opMu.Unlock()

		if busy {
			continue
		}

		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			defer func() { a.opMu.Lock(); delete(a.opBusy, key); a.opMu.Unlock() }()

			select {
			case a.opSem <- struct{}{}:
				defer func() { <-a.opSem }()
			case <-ctx.Done():
				return
			}
			var rep agentapi.OpReport
			if err := a.Super.Call(ctx, "agent op", func() { rep = a.execute(ctx, op) }); err != nil {
				rep = agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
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
	failed := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf(format, args...)}
	}
	rejected := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: fmt.Sprintf(format, args...)}
	}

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

	bin, ok := a.Binaries[op.MqdbVersion]
	if !ok {
		return failed("mq-db %s is not installed on agent %s", op.MqdbVersion, a.ID)
	}

	timeout := a.OpTimeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if op.Kind == store.InstanceBackup && a.storeEpoch(op.DatabaseID) != a.epochOf(op.DatabaseID) {
		return failed("the database is still being rebuilt on agent %s", a.ID)
	}

	// A copy-on-write branch has pages in its base and no log: none of these can be done to it.
	if (op.Kind == store.InstanceBackup || op.Kind == store.InstanceCompact || op.Kind == store.InstanceMeasure) && a.cowBase(op.DatabaseID) != "" {
		return rejected("the database is a branch that shares pages with another; it cannot be %s", map[store.InstanceOpKind]string{store.InstanceBackup: "backed up", store.InstanceCompact: "compacted", store.InstanceMeasure: "measured"}[op.Kind])
	}

	switch op.Kind {
	case store.InstanceBranch:
		return a.branch(ctx, bin, op)
	case store.InstanceDetach:
		return a.detach(ctx, bin, op)
	case store.InstanceMerge:
		return a.merge(ctx, bin, op)
	case store.InstanceReset:
		return a.reset(ctx, bin, op, false)
	case store.InstanceResetFork:
		return a.reset(ctx, bin, op, true)
	case store.InstanceBackup:
		return a.backup(ctx, bin, op)
	case store.InstanceRestore:
		return a.restore(ctx, bin, op)
	case store.InstanceCompact:
		return a.compact(ctx, bin, op)
	case store.InstanceMeasure:
		return a.measure(ctx, bin, op)
	}

	return rejected("unknown op kind %q", op.Kind)
}

func (a *Agent) backup(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	dir := a.backupDir(op.DatabaseID, op.BackupID)
	if n, ok := readDone(dir); ok {
		a.syncSoon()
		return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: n}
	}

	storePath := filepath.Join(a.instDir(op.DatabaseID), "store.mq-db")
	if _, err := os.Stat(storePath); err != nil {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no store for the database"}
	}
	// A leftover from an interrupted try is not a backup.
	if err := os.RemoveAll(dir); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}

	if out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{filepath.Dir(dir)}}, bin, a.instDir(op.DatabaseID), "backup", "--db", storePath, "--to", dir); err != nil {
		_ = os.RemoveAll(dir)
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "mq-db backup: " + out}
	}

	n := dirSize(dir)
	if err := writeFileAtomic(doneFile(dir), []byte(strconv.FormatInt(n, 10))); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}
	a.syncSoon()

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: n}
}

// restore builds the new database's store from a backup held on this host. The instance does not
// exist yet; once the store is there, starting the instance just opens it.
func (a *Agent) restore(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	src := a.backupDir(op.SourceDatabaseID, op.BackupID)
	if ok, err := a.ensureLocal(ctx, op.SourceDatabaseID, op.BackupID); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "fetch the backup: " + err.Error()}
	} else if !ok {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no such backup"}
	}
	dst := a.instDir(op.DatabaseID)
	storePath := filepath.Join(dst, "store.mq-db")
	marker := filepath.Join(dst, "restored-from")

	from := op.SourceDatabaseID + "/" + op.BackupID
	if _, err := os.Stat(storePath); err == nil {
		if b, _ := os.ReadFile(marker); strings.TrimSpace(string(b)) == from {
			return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)} // done before; only the report was lost
		}

		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "the new database already has a store"}
	}

	if err := os.MkdirAll(dst, 0o700); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}

	if err := writeFileAtomic(marker, []byte(from)); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}
	_ = os.Remove(storePath + ".restoring") // an interrupted try

	args := []string{"restore", "--from", src, "--output", storePath}
	if op.ToTime != "" {
		args = append(args, "--to-time", op.ToTime)
	}
	a.archiveMu.Lock() // the log must not grow while it is read
	out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{src}}, bin, dst, args...)
	a.archiveMu.Unlock()

	if err != nil {
		if strings.Contains(out, "no base backup was taken before that point") {
			return agentapi.OpReport{State: store.InstanceOpRejected, Message: "that time is before the backup was taken"}
		}

		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "mq-db restore: " + out}
	}

	if err := a.enableWAL(ctx, bin, dst); err != nil {
		a.Log.Warn("restored store has no write-ahead log", "database", op.DatabaseID, "error", err)
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)}
}

// enableWAL turns on the write-ahead log of a store nobody has open, so later backups can be
// restored to a point in time.
func (a *Agent) enableWAL(ctx context.Context, bin, dir string) error {
	out, err := a.mqdb(ctx, sandbox.Paths{}, bin, dir, "wal", "enable", "--db", filepath.Join(dir, "store.mq-db"))
	if err != nil {
		return fmt.Errorf("%s", out)
	}

	return nil
}

// mqdb runs one mq-db command in dir and returns its output, trimmed to the tail on failure.
// It runs in dir, which it may write, along with whatever grant names.
func (a *Agent) mqdb(ctx context.Context, grant sandbox.Paths, bin, dir string, args ...string) (string, error) {
	grant.Write = append(grant.Write, dir)
	cmd, group, err := a.command(ctx, grant, cgroup.Limits{}, bin, args...)
	if err != nil {
		return err.Error(), err
	}
	defer group.Release()
	cmd.Dir, cmd.Env = dir, minimalEnv(dir)
	out, err := cmd.CombinedOutput()

	s := strings.TrimSpace(string(out))
	if len(s) > 1500 {
		s = s[len(s)-1500:]
	}

	if err != nil {
		if s == "" {
			s = err.Error()
		}

		return s, err
	}

	return s, nil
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
	a.mu.Lock()

	versions := make(map[string]string, len(a.versions))
	for id, v := range a.versions {
		versions[id] = v
	}
	a.mu.Unlock()

	for id, version := range versions {
		bin, ok := a.Binaries[version]

		storePath := filepath.Join(a.instDir(id), "store.mq-db")
		if !ok || !exists(storePath) || a.isCompacting(id) {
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
			a.archive(ctx, bin, storePath, strings.TrimSuffix(done, ".done"))
		}
	}
}

func (a *Agent) archive(ctx context.Context, bin, storePath, dir string) {
	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	if _, ok := readDone(dir); !ok { // removed while waiting
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{dir}}, bin, filepath.Dir(storePath), "wal", "archive", "--db", storePath, "--to", dir)
	switch {
	case err == nil:
		delete(a.warned, dir)
	case a.warned[dir] != out:
		a.warned[dir] = out
		a.Log.Warn("cannot archive the write-ahead log", "backup", dir, "error", out)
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
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this agent cannot upload"}
	}

	dir := a.backupDir(op.DatabaseID, op.BackupID)
	if ok, err := a.ensureLocal(ctx, op.DatabaseID, op.BackupID); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "fetch the backup: " + err.Error()}
	} else if !ok {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no such backup"}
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
