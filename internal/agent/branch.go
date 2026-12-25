package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/sandbox"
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
// host. mq-db makes it at once, whatever the size: the branch file holds only what it writes, and
// reads the rest from the base's file, which must therefore stay where it is and be left alone
// (the control plane keeps it from being compacted, upgraded or deleted meanwhile). The branch has
// no write-ahead log, so nothing here archives, replicates or backs it up.
func (a *Agent) branch(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	base := op.SourceDatabaseID
	basePath := filepath.Join(a.instDir(base), "store.mq-db")

	if !exists(basePath) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no store for the database to branch from"}
	}

	if a.cowBase(base) != "" {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "a branch cannot be branched"}
	}
	dir := a.instDir(op.DatabaseID)
	storePath := filepath.Join(dir, "store.mq-db")
	marker := filepath.Join(dir, cowBaseFile)

	if exists(storePath) {
		if a.cowBase(op.DatabaseID) == string(base) {
			return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)} // done before; only the report was lost
		}

		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "the new database already has a store"}
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}
	// Made beside the store and moved into place, so an interrupted try leaves no half store.
	tmp := storePath + ".branching"
	_ = os.Remove(tmp)

	// The base's store is only read, but mq-db locks and writes the list of its branches beside it.
	// The grant is the directory, not those files: the base's own mq-db may write there, and could
	// put a link to another database in place of a file that is granted by name.
	if out, err := a.mqdb(ctx, sandbox.Paths{Write: []string{a.instDir(base)}}, bin, dir, "branch", "--db", basePath, "--to", tmp); err != nil {
		_ = os.Remove(tmp)

		if strings.Contains(out, "unrecognized subcommand") || strings.Contains(out, "unexpected argument") {
			return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this mq-db has no branch command: " + out}
		}

		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "mq-db branch: " + out}
	}

	if err := writeFileAtomic(marker, []byte(base)); err != nil {
		_ = os.Remove(tmp)
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}

	if err := os.Rename(tmp, storePath); err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: err.Error()}
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Bytes: fileSize(storePath)}
}
