//go:build unix

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/store"
)

// cowBaseFile, in an instance's directory, names the database whose store this one reads shared
// pages from. Its presence is what makes the instance a copy-on-write branch here: it is written
// before the store appears, so no one sees the store without it.
const cowBaseFile = "cow-base"

// cowBase is the database the instance is a copy-on-write branch of, or "".
func (a *Agent) cowBase(id string) string {
	b, err := os.ReadFile(filepath.Join(a.instDir(id), cowBaseFile))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(b))
}

// branch makes the instance a copy-on-write branch of another instance whose store is on this
// host. It is made at once, whatever the size: the branch file holds only what it writes, and
// reads the rest from the base's file, which must therefore stay where it is and be left alone
// (the control plane keeps it from being compacted, upgraded or deleted meanwhile). The branch has
// no write-ahead log, so nothing here archives, replicates or backs it up.
func (a *Agent) branch(ctx context.Context, e engine, b brancher, op agentapi.Op) agentapi.OpReport {
	base := op.SourceDatabaseID
	basePath := a.storePath(e, base)

	if !exists(basePath) {
		return rejected("this host has no store for the database to branch from")
	}

	if a.cowBase(base) != "" {
		return rejected("a branch cannot be branched")
	}
	dir := a.instDir(op.DatabaseID)
	storePath := a.storePath(e, op.DatabaseID)
	marker := filepath.Join(dir, cowBaseFile)

	if exists(storePath) {
		if a.cowBase(op.DatabaseID) == string(base) {
			return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)} // done before; only the report was lost
		}

		return rejected("the new database already has a store")
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return failed("%v", err)
	}
	// Made beside the store and moved into place, so an interrupted try leaves no half store.
	tmp := storePath + ".branching"
	_ = os.Remove(tmp)

	if err := b.branch(ctx, basePath, tmp); err != nil {
		_ = os.Remove(tmp)
		return failure(err)
	}

	if err := writeFileAtomic(marker, []byte(base)); err != nil {
		_ = os.Remove(tmp)
		return failed("%v", err)
	}

	if err := os.Rename(tmp, storePath); err != nil {
		return failed("%v", err)
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)}
}
