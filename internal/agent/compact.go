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
func (a *Agent) compact(ctx context.Context, e engine, op agentapi.Op) agentapi.OpReport {
	c, ok := e.(compactor)
	if !ok {
		return rejected("%s stores cannot be compacted", e.name())
	}
	id := op.DatabaseID
	storePath := a.storePath(e, id)
	marker := filepath.Join(a.instDir(id), "compacted-"+op.BackupID)

	if !exists(storePath) {
		return rejected("this host has no store for the database")
	}

	if a.storeEpoch(id) != a.dbs.get(id).epoch {
		return failed("the database is still being rebuilt on agent %s", a.ID)
	}

	if a.holdsProcess(id) {
		return failed("%s is still running for the database; it has to stop first", e.name())
	}

	db := a.dbs.get(id)
	replicated, version := db.replicated, db.version

	note, err := os.ReadFile(marker)
	if err != nil {
		if err := a.catchUp(ctx, e, id, version, storePath, replicated); err != nil {
			return failed("%v", err)
		}

		before, err := a.vacuum(ctx, e, c, id, storePath)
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
func (a *Agent) catchUp(ctx context.Context, e engine, id, version, storePath string, replicated bool) error {
	if p, ok := e.(pointInTime); ok {
		dones, _ := filepath.Glob(filepath.Join(a.Dir, "backups", id, "*.done"))
		for _, done := range dones {
			if d := strings.TrimSuffix(done, ".done"); !isReplica(filepath.Base(d)) {
				a.archive(ctx, p, storePath, d)
			}
		}
	}

	if replicated {
		if err := a.replicate(ctx, id, version, false); err != nil {
			return fmt.Errorf("the replica is not up to date, so compacting would lose what was written since the last copy: %w", err)
		}
	}

	return nil
}

// vacuum compacts the store with archiving paused and returns its size before.
func (a *Agent) vacuum(ctx context.Context, e engine, c compactor, id, storePath string) (before int64, err error) {
	a.dbs.setCompacting(id, true)
	defer a.dbs.setCompacting(id, false)

	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	before = fileSize(storePath)

	// A branch still reads its pages from its base: that is what compacting copies into the branch.
	return before, c.compact(ctx, storePath, a.basePath(e, id))
}

// holdsProcess says whether a server this agent started for the database may still be running.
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
func (a *Agent) measure(ctx context.Context, e engine, op agentapi.Op) agentapi.OpReport {
	c, ok := e.(compactor)
	if !ok {
		return rejected("%s stores cannot be compacted", e.name())
	}
	id := op.DatabaseID
	storePath := a.storePath(e, id)

	if !exists(storePath) {
		return rejected("this host has no store for the database")
	}

	if a.holdsProcess(id) {
		return failed("the database is running")
	}
	size := fileSize(storePath)

	var fs syscall.Statfs_t
	if err := syscall.Statfs(a.instDir(id), &fs); err == nil && uint64(fs.Bavail)*uint64(fs.Bsize) < 2*uint64(size) {
		return failed("not enough free disk to measure a copy")
	}

	tmp := filepath.Join(a.instDir(id), "measure-"+e.storeFile())
	defer os.Remove(tmp)

	if err := copyFile(storePath, tmp); err != nil {
		return failed("copy: %v", err)
	}

	if err := c.compact(ctx, tmp, ""); err != nil {
		return failed("measuring a copy: %v", err)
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
func (a *Agent) detach(ctx context.Context, e engine, op agentapi.Op) agentapi.OpReport {
	c, ok := e.(compactor)
	if !ok {
		return rejected("%s has no branches", e.name())
	}
	id := op.DatabaseID
	dir := a.instDir(id)
	storePath := a.storePath(e, id)
	marker := filepath.Join(dir, "detached-"+op.BackupID)

	if !exists(storePath) {
		return rejected("this host has no store for the database")
	}

	if a.cowBase(id) == "" && !exists(marker) {
		return rejected("the database is not a branch that shares pages")
	}

	if a.holdsProcess(id) {
		return failed("%s is still running for the database; it has to stop first", e.name())
	}
	note, err := os.ReadFile(marker)

	if err != nil {
		before, err := a.vacuum(ctx, e, c, id, storePath)
		if err != nil {
			return failed("%v", err)
		}
		note = []byte(fmt.Sprintf("store %d bytes before, %d after", before, fileSize(storePath)))

		if err := writeFileAtomic(marker, note); err != nil {
			return failed("%v", err)
		}
	}
	// Standalone now. A log is what point-in-time restore and backups need.
	if p, ok := e.(pointInTime); ok && !p.hasLog(storePath) {
		if err := p.startLog(ctx, storePath); err != nil {
			return failed("cannot start a log for the standalone store: %v", err)
		}
	}

	if err := os.Remove(filepath.Join(dir, cowBaseFile)); err != nil && !os.IsNotExist(err) {
		return failed("%v", err)
	}
	a.Log.Info("made a branch standalone", "database", id, "note", string(note))

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: string(note)}
}
