//go:build unix

package agent

// A takeover gives a database to another agent and raises its epoch. The new owner
// rebuilds it from the replica; an owner of an earlier epoch sets its data aside.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
)

const setAsideDir = "set-aside"

func (a *Agent) epochOf(databaseID string) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.epochs[databaseID]
}

// storeEpoch is the epoch the store on this host belongs to; 0 before any takeover.
func (a *Agent) storeEpoch(databaseID string) int64 {
	b, _ := os.ReadFile(filepath.Join(a.instDir(databaseID), "epoch"))
	n, _ := strconv.ParseInt(string(b), 10, 64)

	return n
}

// setAside moves what this host has of a database out of the way. Nothing is deleted, here or at
// the backup destination: an operator may want what was not copied, and the new owner needs the
// copy.
func (a *Agent) setAside(databaseID string) error {
	paths, _ := filepath.Glob(filepath.Join(a.Dir, "backups", databaseID, "replica*"))
	if exists(a.instDir(databaseID)) {
		paths = append(paths, a.instDir(databaseID))
	}

	if len(paths) == 0 {
		return nil
	}
	dst := filepath.Join(a.Dir, setAsideDir, fmt.Sprintf("%s.%d", databaseID, time.Now().UnixNano()))

	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}

	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	for _, p := range paths {
		name := filepath.Base(p)
		if p == a.instDir(databaseID) {
			name = "instance"
		}

		if err := os.Rename(p, filepath.Join(dst, name)); err != nil {
			return err
		}
	}
	a.Log.Warn("set a database's data aside: this host no longer holds it", "database", databaseID, "to", dst)

	return nil
}

// forget deals with a database that is no longer listed for this agent. Only when the control
// plane says another agent has it is the data moved: one it merely does not know is left alone.
func (a *Agent) forget(ctx context.Context, databaseID string) {
	if !exists(a.instDir(databaseID)) {
		return
	}

	if err := a.Control.Claim(ctx, a.ID, databaseID); !errors.Is(err, agentapi.ErrConflict) {
		return
	}

	if err := a.setAside(databaseID); err != nil {
		a.Log.Error("cannot set data aside", "database", databaseID, "error", err)
		return
	}
	a.release(databaseID)
}

// rebuild makes sure this host's store is the one of the database's current epoch, making it
// from the replica if not. It never makes an empty one.
func (a *Agent) rebuild(ctx context.Context, bin string, in agentapi.Instance) error {
	dir := a.instDir(in.ID)
	storePath := filepath.Join(dir, "store.mq-db")

	if a.storeEpoch(in.ID) == in.Epoch && exists(storePath) {
		return nil
	}

	if exists(storePath) { // from an earlier time this agent held it, or a rebuild cut short
		if err := a.setAside(in.ID); err != nil {
			return err
		}
	}

	if a.Remote == nil {
		return errors.New("this agent has no backup destination (--backup-url) to rebuild from")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	name, err := a.findReplica(ctx, in.ID, in.ReplicaEpoch)
	if err != nil {
		return err
	}

	found, err := a.ensureLocal(ctx, in.ID, name)
	if err != nil {
		return err
	}

	if !found {
		return fmt.Errorf("the copy %s is gone from the backup destination", name)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	if out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{a.backupDir(in.ID, name)}}, bin, dir, "restore", "--from", a.backupDir(in.ID, name), "--output", storePath); err != nil {
		_ = os.Remove(storePath)
		return fmt.Errorf("mq-db restore: %s", out)
	}

	if err := a.enableWAL(ctx, bin, dir); err != nil {
		return fmt.Errorf("cannot start a log for the rebuilt store: %w", err)
	}
	// The rebuilt store has its own log, which cannot continue the fetched copy's: a new base is
	// needed, and this one goes once that is off the host.
	if err := os.Remove(doneFile(a.backupDir(in.ID, name))); err != nil {
		return err
	}
	a.Log.Info("rebuilt a database from its copy", "database", in.ID, "epoch", in.Epoch)

	// Written last: without it the store is taken for a leftover and made again.
	if err := writeFileAtomic(filepath.Join(dir, "epoch"), []byte(strconv.FormatInt(in.Epoch, 10))); err != nil {
		return err
	}

	if !replicated(in) { // it was only copied to be moved here
		a.dropReplica(in.ID)
	}

	return nil
}

// findReplica names the newest complete replica of one epoch at the backup destination.
func (a *Agent) findReplica(ctx context.Context, databaseID string, epoch int64) (string, error) {
	keys, err := a.Remote.List(ctx, databaseID+"/")
	if err != nil {
		return "", err
	}
	var best string

	for _, k := range keys {
		name, file, _ := strings.Cut(strings.TrimPrefix(k, databaseID+"/"), "/")
		if file == completeKey && strings.HasPrefix(name, fmt.Sprintf("%s%d-", replicaPrefix, epoch)) && name > best {
			best = name
		}
	}

	if best == "" {
		return "", errors.New("the backup destination has no complete copy of this database")
	}

	return best, nil
}

// handOff passes a database to the agent it is moving to. It copies once while still serving, so
// that a destination that does not work costs no downtime, then stops and copies what is left.
func (w *worker) handOff(ctx context.Context, in agentapi.Instance) error {
	if err := w.a.replicate(ctx, w.id, in.MqdbVersion, false); err != nil {
		return err
	}
	w.stop()
	w.report(ctx, in, store.PhaseStarting, "", "") // queries wait, as for a start

	started := time.Now()
	if err := w.a.replicate(ctx, w.id, in.MqdbVersion, true); err != nil {
		return err
	}

	err := w.a.Control.Report(ctx, w.id, agentapi.Report{Agent: w.a.ID, Epoch: in.Epoch, ObservedGeneration: in.Generation,
		Phase: store.PhaseStarting, Handoff: true, ReplicatedAt: &started})
	if errors.Is(err, agentapi.ErrConflict) {
		return nil // already someone else's, or the move was called off: the next list says which
	}

	return err
}
