//go:build unix

package agent

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
)

// compact makes a database's store smaller. mq-db vacuum rewrites the file and, because every
// store here keeps a write-ahead log, starts a new log timeline: backups and the replica taken
// before it cannot be rolled forward to what is written after it. So the order matters.
//
//  1. Bring every copy up to date, so the old timeline holds everything written so far.
//  2. Vacuum, with the instance stopped (the control plane holds it stopped) and with
//     archiving paused, since both touch the log.
//  3. If the database is replicated, make its replica anew, for the same reason. Until that is
//     done the old replica still holds everything, because nothing is written meanwhile.
//
// The new base backup, which point-in-time restore uses from then on, is an ordinary backup op
// the control plane asks for next. A finished vacuum leaves a marker named after the op, so a
// retry does not vacuum again.
func (a *Agent) compact(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	failed := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf(format, args...)}
	}

	id := op.DatabaseID
	storePath := filepath.Join(a.instDir(id), "store.mq-db")
	marker := filepath.Join(a.instDir(id), "compacted-"+op.BackupID)

	if !exists(storePath) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no store for the database"}
	}

	if a.storeEpoch(id) != a.epochOf(id) {
		return failed("the database is still being rebuilt on agent %s", a.ID)
	}

	if a.holdsProcess(id) {
		return failed("mq-db is still running for the database; it has to stop first")
	}

	a.mu.Lock()
	replicated, version := a.replicated[id], a.versions[id]
	a.mu.Unlock()

	note, err := os.ReadFile(marker)
	if err != nil {
		if err := a.catchUp(ctx, bin, id, version, storePath, replicated); err != nil {
			return failed("%v", err)
		}

		before, err := a.vacuum(ctx, bin, id, storePath)
		if err != nil {
			return failed("%v", err)
		}
		note = []byte(fmt.Sprintf("store %d bytes before, %d after", before, fileSize(storePath)))

		if err := writeFileAtomic(marker, note); err != nil {
			return failed("%v", err)
		}
	}

	if replicated {
		if err := a.replicate(ctx, id, version, true); err != nil {
			return failed("the new replica: %v", err)
		}
	}

	a.Log.Info("compacted a database", "database", id, "note", string(note))

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: string(note)}
}

// catchUp copies what has been written so far into every backup and the replica.
func (a *Agent) catchUp(ctx context.Context, bin, id, version, storePath string, replicated bool) error {
	dones, _ := filepath.Glob(filepath.Join(a.Dir, "backups", id, "*.done"))
	for _, done := range dones {
		if d := strings.TrimSuffix(done, ".done"); !isReplica(filepath.Base(d)) {
			a.archive(ctx, bin, storePath, d)
		}
	}

	if replicated {
		if err := a.replicate(ctx, id, version, false); err != nil {
			return fmt.Errorf("the replica is not up to date, so compacting would lose what was written since the last copy: %w", err)
		}
	}

	return nil
}

// vacuum runs mq-db vacuum with archiving paused and returns the store's size before. A failed
// vacuum leaves the store as it was (mq-db replaces the file at the end).
func (a *Agent) vacuum(ctx context.Context, bin, id, storePath string) (before int64, err error) {
	a.mu.Lock()
	a.compacting[id] = true
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		delete(a.compacting, id)
		a.mu.Unlock()
	}()

	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	before = fileSize(storePath)

	// A branch still reads its pages from its base: that is what vacuum copies into the branch.
	var grant sandbox.Paths
	if base := a.cowBase(id); base != "" {
		grant.Read = []string{filepath.Join(a.instDir(base), "store.mq-db")}
	}

	if out, err := a.mqdb(ctx, grant, bin, a.instDir(id), "vacuum", "--db", storePath); err != nil {
		return before, fmt.Errorf("mq-db vacuum: %s", out)
	}

	return before, nil
}

// isCompacting says a compaction owns the database's log, so nothing else archives it now.
func (a *Agent) isCompacting(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.compacting[id]
}

// holdsProcess says whether an mq-db this agent started for the database may still be running.
func (a *Agent) holdsProcess(id string) bool {
	b, err := os.ReadFile(filepath.Join(a.instDir(id), "pid"))
	if err != nil {
		return false
	}

	fields := strings.Fields(string(b))
	if len(fields) != 2 {
		return false
	}

	pid, err := strconv.Atoi(fields[0])

	return err == nil && pid > 1 && syscall.Kill(pid, 0) == nil && sameProgram(pid, fields[1])
}

// measure says how much compacting the store would reclaim, by compacting a copy of it: the
// reclaimed bytes are the report's Bytes. mq-db has no figure for dead space, and this is the
// figure that matters, since it is what the compaction itself would do. The database itself is
// not touched. A database that is running is refused (a copy of a file being written may not
// open), as is one without room for the copy, so a measurement never fills the disk.
func (a *Agent) measure(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	id := op.DatabaseID
	storePath := filepath.Join(a.instDir(id), "store.mq-db")

	if !exists(storePath) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no store for the database"}
	}

	if a.holdsProcess(id) {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "the database is running"}
	}
	size := fileSize(storePath)

	var fs syscall.Statfs_t
	if err := syscall.Statfs(a.instDir(id), &fs); err == nil && uint64(fs.Bavail)*uint64(fs.Bsize) < 2*uint64(size) {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "not enough free disk to measure a copy"}
	}

	tmp := filepath.Join(a.instDir(id), "measure.mq-db")
	defer os.Remove(tmp)

	if err := copyFile(storePath, tmp); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "copy: " + err.Error()}
	}

	if out, err := a.mqdb(ctx, sandbox.Paths{}, bin, a.instDir(id), "vacuum", "--db", tmp); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "mq-db vacuum of the copy: " + out}
	}

	reclaimed := max(size-fileSize(tmp), 0)

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: reclaimed, Message: fmt.Sprintf("a compaction would reclaim %d of %d bytes", reclaimed, size)}
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}

	return out.Close()
}

// detach makes a copy-on-write branch standalone. mq-db vacuum rewrites it as a store with every
// page of its own and no base; the branch has no log, so one is started, and the control plane
// takes the base backup next. The base is only read, and may be running. The steps leave marks so
// a retry does not repeat them: the vacuum's marker first, then the log, then the branch mark goes.
func (a *Agent) detach(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	failed := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf(format, args...)}
	}

	id := op.DatabaseID
	dir := a.instDir(id)
	storePath := filepath.Join(dir, "store.mq-db")
	marker := filepath.Join(dir, "detached-"+op.BackupID)

	if !exists(storePath) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no store for the database"}
	}

	if a.cowBase(id) == "" && !exists(marker) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "the database is not a branch that shares pages"}
	}

	if a.holdsProcess(id) {
		return failed("mq-db is still running for the database; it has to stop first")
	}
	note, err := os.ReadFile(marker)

	if err != nil {
		before, err := a.vacuum(ctx, bin, id, storePath)
		if err != nil {
			return failed("%v", err)
		}
		note = []byte(fmt.Sprintf("store %d bytes before, %d after", before, fileSize(storePath)))

		if err := writeFileAtomic(marker, note); err != nil {
			return failed("%v", err)
		}
	}
	// Standalone now. A log is what point-in-time restore and backups need.
	if !exists(storePath + ".wal") {
		if err := a.enableWAL(ctx, bin, dir); err != nil {
			return failed("cannot start a log for the standalone store: %v", err)
		}
	}

	if err := os.Remove(filepath.Join(dir, cowBaseFile)); err != nil && !os.IsNotExist(err) {
		return failed("%v", err)
	}
	a.Log.Info("made a branch standalone", "database", id, "note", string(note))

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: string(note)}
}
