//go:build unix

package agent

// A replicated database has a copy off this host that is kept up to date: a base
// backup and the log since, from which it can be rebuilt anywhere. It is a backup the service
// makes for itself, held as <database>/replica-<epoch>-<n>; a takeover raises the epoch. Losing this host loses what was written after the last copy.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/sandbox"
)

const (
	replicaPrefix = "replica-"
	// A new base is taken when the log has grown this much past the store, so that the copy does
	// not grow for ever and a rebuild does not replay for ever.
	replicaSlack = 64 << 20
)

func isReplica(backupID string) bool { return strings.HasPrefix(backupID, replicaPrefix) }

func replicaID(epoch int64, n int) string { return fmt.Sprintf("%s%d-%06d", replicaPrefix, epoch, n) }

// removeFile marks that a database's replica is to be removed, so that it is, however long the
// destination is out of reach.
func (a *Agent) removeFile(databaseID string) string {
	return filepath.Join(a.Dir, "backups", databaseID, "replica.remove")
}

// replicas lists a database's replica directories, oldest first.
func (a *Agent) replicas(databaseID string) []string {
	all, _ := filepath.Glob(filepath.Join(a.Dir, "backups", databaseID, replicaPrefix+"*"))
	var out []string
	for _, p := range all {
		if info, err := os.Stat(p); err == nil && info.IsDir() && !strings.Contains(filepath.Base(p), ".") {
			out = append(out, p)
		}
	}
	slices.Sort(out)

	return out
}

// dropReplica asks for a database's replica to be removed.
func (a *Agent) dropReplica(databaseID string) {
	if len(a.replicas(databaseID)) == 0 {
		return
	}

	if err := writeFileAtomic(a.removeFile(databaseID), nil); err != nil {
		a.Log.Error("cannot mark a replica for removal", "database", databaseID, "error", err)
	}
}

// copiedAt is the time up to which a database's data is known to be off this host; zero if it
// is not.
func (a *Agent) copiedAt(databaseID string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.copied[databaseID]
}

func (a *Agent) replicaLoop(ctx context.Context) {
	every := a.ArchiveEvery
	if every <= 0 {
		every = time.Minute
	}

	t := time.NewTicker(every)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.replicateAll(ctx)
		}
	}
}

func (a *Agent) replicateAll(ctx context.Context) {
	a.mu.Lock()
	wanted := map[string]string{} // database -> mq-db version
	for id, on := range a.replicated {
		if on && !a.moving[id] { // the hand-over makes a moving database's copy
			wanted[id] = a.versions[id]
		}
	}
	a.mu.Unlock()

	marked, _ := filepath.Glob(filepath.Join(a.Dir, "backups", "*", "replica.remove"))
	for _, m := range marked {
		id := filepath.Base(filepath.Dir(m))
		a.mu.Lock()
		keep := a.replicated[id] || a.moving[id]
		a.mu.Unlock()

		if keep { // turned on again before it was removed, or needed for a move
			_ = os.Remove(m)
			continue
		}

		if err := a.removeReplicas(ctx, id, a.replicas(id)); err != nil {
			a.Log.Warn("cannot remove a replica; will retry", "database", id, "error", err)
			continue
		}
		_ = os.Remove(m)
	}

	for id, version := range wanted {
		if ctx.Err() != nil {
			return
		}

		err := a.replicate(ctx, id, version, false)

		a.mu.Lock()
		// Turned off means listed and not replicated. One that is no longer listed has gone to
		// another agent, which may be reading this very copy.
		on, listed := a.replicated[id]
		if w := a.workers[id]; w != nil && err == nil && on {
			select {
			case w.copied <- struct{}{}:
			default:
			}
		}
		switch {
		case err == nil:
			delete(a.replicaError, id)
		case ctx.Err() == nil && a.replicaError[id] != err.Error():
			a.replicaError[id] = err.Error()
			a.Log.Warn("cannot replicate a database; will retry", "database", id, "error", err)
		}
		a.mu.Unlock()

		if listed && !on && !a.isMoving(id) { // turned off while it was being copied
			a.dropReplica(id)
		}
	}
}

func (a *Agent) removeReplicas(ctx context.Context, databaseID string, dirs []string) error {
	for _, dir := range dirs {
		a.remoteMu.Lock()
		err := a.removeRemote(ctx, databaseID, filepath.Base(dir))
		if err == nil {
			a.archiveMu.Lock()
			err = os.Remove(doneFile(dir))
			if os.IsNotExist(err) {
				err = nil
			}
			_ = os.Remove(sentFile(dir))
			if err == nil {
				err = os.RemoveAll(dir)
			}
			a.archiveMu.Unlock()
		}
		a.remoteMu.Unlock()

		if err != nil {
			return err
		}
	}

	return nil
}

func (a *Agent) isMoving(databaseID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.moving[databaseID]
}

// replicate brings one database's copy up to date; fresh makes it anew from a new base.
func (a *Agent) replicate(ctx context.Context, databaseID, version string, fresh bool) error {
	a.replicaMu.Lock()
	defer a.replicaMu.Unlock()

	if !fresh && a.isCompacting(databaseID) {
		return nil // the compaction makes the copy anew when it is done
	}

	if a.Remote == nil {
		return fmt.Errorf("this agent has no backup destination (--backup-url), so nothing is copied")
	}

	bin, ok := a.Binaries[version]
	if !ok {
		return fmt.Errorf("mq-db %s is not installed", version)
	}

	storePath := filepath.Join(a.instDir(databaseID), "store.mq-db")
	if !exists(storePath) {
		return nil // not made yet
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	epoch := a.epochOf(databaseID)
	if a.storeEpoch(databaseID) != epoch {
		return nil // a leftover store, not to be copied as this one
	}

	started := time.Now()
	next := 1
	var current string

	// Those of an earlier epoch are removed once this one has its own.
	own := fmt.Sprintf("%s%d-", replicaPrefix, epoch)
	dirs := slices.DeleteFunc(a.replicas(databaseID), func(d string) bool { return !strings.HasPrefix(filepath.Base(d), own) })

	if len(dirs) > 0 {
		current = dirs[len(dirs)-1]
		n, _ := strconv.Atoi(current[strings.LastIndex(current, "-")+1:])
		next = n + 1

		if _, done := readDone(current); fresh || !done || dirSize(current) > 2*fileSize(storePath)+replicaSlack {
			current = ""
		}
	}

	if current == "" {
		dir := a.backupDir(databaseID, replicaID(epoch, next))
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return err
		}

		if out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{filepath.Dir(dir)}}, bin, a.instDir(databaseID), "backup", "--db", storePath, "--to", dir); err != nil {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("mq-db backup: %s", out)
		}

		if err := writeFileAtomic(doneFile(dir), []byte(strconv.FormatInt(dirSize(dir), 10))); err != nil {
			return err
		}
		current = dir
	} else {
		a.archiveMu.Lock()
		out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{current}}, bin, a.instDir(databaseID), "wal", "archive", "--db", storePath, "--to", current)
		a.archiveMu.Unlock()

		if err != nil {
			return fmt.Errorf("mq-db wal archive: %s", out)
		}
	}

	if err := a.syncBackup(ctx, databaseID, filepath.Base(current)); err != nil {
		return err
	}

	a.mu.Lock()
	if a.epochs[databaseID] == epoch {
		a.copied[databaseID] = started
	}
	a.mu.Unlock()

	// Older bases go only once the newer one is wholly off this host.
	old := slices.DeleteFunc(a.replicas(databaseID), func(d string) bool { return d == current })

	return a.removeReplicas(ctx, databaseID, old)
}
