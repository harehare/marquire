//go:build unix

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
)

// mergeConflictExit is what mq-db branch merge --json exits with when paths conflict, as against 1
// for any other failure.
const mergeConflictExit = 2

// maxJSON bounds what is read from mq-db's standard output: a merge of a great many documents
// lists every path.
const maxJSON = 8 << 20

// listed is how many paths of each kind a report names; the counts are always all of them.
const listed = 10

// mqdbJSON runs one mq-db command that prints a JSON object on its standard output. Unlike mqdb it
// keeps the two streams apart and does not cut the output, and it says how the program exited.
func (a *Agent) mqdbJSON(ctx context.Context, grant sandbox.Paths, bin, dir string, args ...string) (out []byte, stderr string, exit int, err error) {
	grant.Write = append(grant.Write, dir)

	cmd, group, err := a.command(ctx, grant, cgroup.Limits{}, bin, args...)
	if err != nil {
		return nil, err.Error(), -1, err
	}
	defer group.Release()

	var o, e bytes.Buffer

	cmd.Dir, cmd.Env = dir, minimalEnv(dir)
	cmd.Stdout, cmd.Stderr = &limitWriter{w: &o, left: maxJSON}, &limitWriter{w: &e, left: 4096}

	err = cmd.Run()

	var x *exec.ExitError
	if errors.As(err, &x) {
		return o.Bytes(), strings.TrimSpace(e.String()), x.ExitCode(), err
	}

	return o.Bytes(), strings.TrimSpace(e.String()), 0, err
}

// limitWriter keeps the first bytes written and drops the rest, without failing the writer.
type limitWriter struct {
	w    *bytes.Buffer
	left int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.left > 0 {
		n := min(len(p), l.left)
		l.w.Write(p[:n])
		l.left -= n
	}

	return len(p), nil
}

// noBranchCommand says mq-db's complaint means it has no such command or flag (it is older than
// the `branch merge --json` this needs).
func noBranchCommand(stderr string) bool {
	return strings.Contains(stderr, "unrecognized subcommand") || strings.Contains(stderr, "unexpected argument")
}

// ffMarker says a branch's newest merge published its pages as they were, which mq-db cannot
// undo. Without it, a revert after such a merge would undo the one before it.
const ffMarker = "merged-fast-forward"

// nudgeTable is made and dropped to give the base a commit of its own.
const nudgeTable = "_marquire_merge"

// hasOwnTables reports whether a store holds tables or views that somebody made with SQL.
func (a *Agent) hasOwnTables(ctx context.Context, grant sandbox.Paths, bin, dir, storePath string) (bool, error) {
	out, stderr, _, err := a.mqdbJSON(ctx, grant, bin, dir, "sql", "--db", storePath, "-F", "json", "SHOW TABLES")
	if err != nil {
		return false, fmt.Errorf("mq-db SHOW TABLES: %s", firstNonEmpty(stderr, err.Error()))
	}
	var tables []struct {
		Table string `json:"table"`
		Kind  string `json:"kind"`
	}
	if err := json.Unmarshal(out, &tables); err != nil {
		return false, fmt.Errorf("mq-db SHOW TABLES answered with something that is not JSON: %.200s", out)
	}

	return slices.ContainsFunc(tables, func(t struct {
		Table string `json:"table"`
		Kind  string `json:"kind"`
	}) bool {
		return t.Kind != "built-in" && t.Table != nudgeTable
	}), nil
}

// nudge commits to the base without changing it, so that mq-db merges by document path, which it
// can undo, and does not publish the branch's pages, which it cannot. Only documents are merged by
// path, so this is for a base and a branch that hold nothing else.
func (a *Agent) nudge(ctx context.Context, grant sandbox.Paths, bin, dir, basePath string) error {
	for _, q := range []string{"CREATE TABLE IF NOT EXISTS " + nudgeTable + " (n INTEGER)", "DROP TABLE IF EXISTS " + nudgeTable} {
		if out, err := a.mqdb(ctx, grant, bin, dir, "sql", "--db", basePath, q); err != nil {
			return fmt.Errorf("mq-db sql: %s", out)
		}
	}

	return nil
}

// prepareMerge makes the merge one that can be undone if nothing would be lost by it. Where that
// cannot be told or done, the merge goes ahead as it would have, and counts as one that cannot.
func (a *Agent) prepareMerge(ctx context.Context, grant sandbox.Paths, bin, branchDir, basePath string) (undoable bool) {
	for _, p := range []string{basePath, filepath.Join(branchDir, "store.mq-db")} {
		own, err := a.hasOwnTables(ctx, grant, bin, branchDir, p)
		if err != nil {
			a.Log.Warn("cannot tell whether a merge can be made undoable", "error", err)
		}

		if err != nil || own {
			return false
		}
	}

	if err := a.nudge(ctx, grant, bin, branchDir, basePath); err != nil {
		a.Log.Warn("cannot make a merge undoable", "error", err)
		return false
	}

	return true
}

// merge publishes the branch on its base. mq-db opens the base for writing (it takes its lock) and
// the branch as a file of its own, so the control plane holds both stopped. The commit goes to the
// base's write-ahead log as any write does, so its backups and replica stay valid and are caught
// up by archiving as usual; archiving is paused only while mq-db writes.
func (a *Agent) merge(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	failed := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf(format, args...)}
	}
	rejected := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: fmt.Sprintf(format, args...)}
	}

	branch, base := op.DatabaseID, op.SourceDatabaseID
	branchPath := filepath.Join(a.instDir(branch), "store.mq-db")
	basePath := filepath.Join(a.instDir(base), "store.mq-db")

	if !exists(branchPath) || !exists(basePath) {
		return rejected("this host has not got the stores of both the branch and its base")
	}

	if a.cowBase(branch) != base {
		return rejected("the database is not a branch of that base")
	}

	if a.holdsProcess(branch) || a.holdsProcess(base) {
		return failed("mq-db is still running for the branch or its base; both have to stop first")
	}

	a.dbs.setCompacting(base, true) // nothing archives the base's log while it is written
	defer a.dbs.setCompacting(base, false)

	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	grant := sandbox.Paths{Write: []string{a.instDir(base)}}
	undoable := a.prepareMerge(ctx, grant, bin, a.instDir(branch), basePath)
	// Written first: were the agent to stop between the merge and the note of it, a revert has to
	// refuse rather than undo an earlier one.
	marker := filepath.Join(a.instDir(branch), ffMarker)
	wasForward := exists(marker)

	if !undoable {
		if err := writeFileAtomic(marker, nil); err != nil {
			return failed("%v", err)
		}
	}

	out, stderr, exit, err := a.mqdbJSON(ctx, grant, bin, a.instDir(branch), "branch", "merge", branchPath, "--json")

	var res struct {
		Strategy       string   `json:"strategy"`
		PagesMerged    int64    `json:"pages_merged"`
		Added          []string `json:"added"`
		Changed        []string `json:"changed"`
		Deleted        []string `json:"deleted"`
		AlreadyApplied int      `json:"already_applied"`
		Conflicts      []struct {
			Path   string `json:"path"`
			Reason string `json:"reason"`
		} `json:"conflicts"`
	}

	merged := err == nil && json.Unmarshal(out, &res) == nil

	switch {
	case merged && res.Strategy == "fast-forward":
		// The marker stays.
	case merged && len(res.Added)+len(res.Changed)+len(res.Deleted) > 0:
		_ = os.Remove(marker)
	case !undoable && !wasForward:
		_ = os.Remove(marker) // nothing was merged
	}

	switch {
	case noBranchCommand(stderr):
		return rejected("this mq-db has no branch merge --json: %s", stderr)
	case exit == mergeConflictExit && json.Unmarshal(out, &res) == nil && len(res.Conflicts) > 0:
		var b strings.Builder

		b.WriteString("merge conflict, nothing was merged:")

		for i, c := range res.Conflicts {
			if i == 3*listed {
				fmt.Fprintf(&b, "\n  ... and %d more", len(res.Conflicts)-i)
				break
			}
			fmt.Fprintf(&b, "\n  %s: %s", c.Path, c.Reason)
		}
		// Asking again gives the same answer until a side changes: it is not worth a retry.
		return rejected("%s", b.String())
	case err != nil:
		return failed("mq-db branch merge: %s", firstNonEmpty(stderr, err.Error()))
	case json.Unmarshal(out, &res) != nil:
		return failed("mq-db branch merge answered with something that is not JSON: %.200s", out)
	}

	var note string
	if res.Strategy == "fast-forward" {
		note = fmt.Sprintf("fast-forward: %d pages published", res.PagesMerged)
	} else {
		note = fmt.Sprintf("by document path: %d added, %d changed, %d deleted, %d already there",
			len(res.Added), len(res.Changed), len(res.Deleted), res.AlreadyApplied)

		for _, kind := range []struct {
			name  string
			paths []string
		}{{"added", res.Added}, {"changed", res.Changed}, {"deleted", res.Deleted}} {
			if len(kind.paths) > 0 {
				note += fmt.Sprintf("\n  %s: %s", kind.name, summarize(kind.paths))
			}
		}
	}
	a.Log.Info("merged a branch", "database", branch, "base", base, "note", note)

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: note}
}

// revert undoes the newest merge of the branch. Running it twice would undo two, and an op runs
// again if its result did not arrive, so what the base was at is noted first: if the base has
// moved by the time the same op runs again, it was this that moved it, as both are held stopped.
func (a *Agent) revert(ctx context.Context, bin string, op agentapi.Op) agentapi.OpReport {
	failed := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf(format, args...)}
	}
	rejected := func(format string, args ...any) agentapi.OpReport {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: fmt.Sprintf(format, args...)}
	}

	branch, base := op.DatabaseID, op.SourceDatabaseID
	branchPath := filepath.Join(a.instDir(branch), "store.mq-db")
	basePath := filepath.Join(a.instDir(base), "store.mq-db")

	if !exists(branchPath) || !exists(basePath) {
		return rejected("this host has not got the stores of both the branch and its base")
	}

	if a.cowBase(branch) != base {
		return rejected("the database is not a branch of that base")
	}

	if a.holdsProcess(branch) || a.holdsProcess(base) {
		return failed("mq-db is still running for the branch or its base; both have to stop first")
	}

	if exists(filepath.Join(a.instDir(branch), ffMarker)) {
		return rejected("the newest merge of this branch published its pages as they were (the database or the branch has SQL tables of its own), which cannot be undone")
	}

	a.dbs.setCompacting(base, true)
	defer a.dbs.setCompacting(base, false)

	a.archiveMu.Lock()
	defer a.archiveMu.Unlock()

	grant := sandbox.Paths{Write: []string{a.instDir(base)}}

	out, stderr, _, err := a.mqdbJSON(ctx, grant, bin, a.instDir(branch), "wal", "status", "--db", basePath)

	var status struct {
		Generation int64 `json:"generation"`
	}
	if err != nil || json.Unmarshal(out, &status) != nil {
		return failed("mq-db wal status: %s", firstNonEmpty(stderr, string(out)))
	}

	type attempt struct {
		Key        string `json:"key"`
		Generation int64  `json:"generation"`
	}
	notePath := filepath.Join(a.instDir(branch), "reverting.json")

	var last attempt
	if b, err := os.ReadFile(notePath); err == nil && json.Unmarshal(b, &last) == nil && last.Key == op.BackupID && last.Generation != status.Generation {
		return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: "the merge was already undone"}
	}

	note, err := json.Marshal(attempt{op.BackupID, status.Generation})
	if err != nil {
		return failed("%v", err)
	}

	if err := writeFileAtomic(notePath, note); err != nil {
		return failed("%v", err)
	}

	out, stderr, _, err = a.mqdbJSON(ctx, grant, bin, a.instDir(branch), "branch", "revert", branchPath, "--json")

	switch {
	case strings.Contains(stderr, "no merge of"):
		return rejected("there is no merge of this branch to undo (one that published its pages as they were cannot be)")
	case strings.Contains(stderr, "Revert conflict"):
		return rejected("%s", stderr[strings.Index(stderr, "Revert conflict"):])
	case noBranchCommand(stderr):
		return rejected("this mq-db has no branch revert: %s", stderr)
	case err != nil:
		return failed("mq-db branch revert: %s", firstNonEmpty(stderr, err.Error()))
	}
	a.Log.Info("undid a merge", "database", branch, "base", base)

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: strings.Join(strings.Fields(string(out)), " ")}
}

// reset discards the branch's commits. mq-db reads the base for it, which may be running.
func (a *Agent) reset(ctx context.Context, bin string, op agentapi.Op, toFork bool) agentapi.OpReport {
	branch := op.DatabaseID
	branchPath := filepath.Join(a.instDir(branch), "store.mq-db")

	if !exists(branchPath) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this host has no store for the branch"}
	}

	if a.cowBase(branch) == "" {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "the database is not a branch that shares pages"}
	}

	if a.holdsProcess(branch) {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "mq-db is still running for the branch; it has to stop first"}
	}

	args := []string{"branch", "reset", branchPath, "--json"}
	if toFork {
		args = append(args, "--to-fork")
	}

	var grant sandbox.Paths
	if base := a.cowBase(branch); exists(filepath.Join(a.instDir(base), "store.mq-db")) {
		if toFork {
			grant.Read = []string{filepath.Join(a.instDir(base), "store.mq-db")}
		} else {
			// Cut anew from the base, which mq-db notes beside the base's store: see branch.
			grant.Write = []string{a.instDir(base)}
		}
	}

	out, stderr, _, err := a.mqdbJSON(ctx, grant, bin, a.instDir(branch), args...)
	if noBranchCommand(stderr) {
		return agentapi.OpReport{State: store.InstanceOpRejected, Message: "this mq-db has no branch reset --json: " + stderr}
	}

	if err != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: "mq-db branch reset: " + firstNonEmpty(stderr, err.Error())}
	}

	var res struct {
		Generation int64 `json:"generation"`
	}
	if json.Unmarshal(out, &res) != nil {
		return agentapi.OpReport{State: store.InstanceOpFailed, Message: fmt.Sprintf("mq-db branch reset answered with something that is not JSON: %.200s", out)}
	}

	to := "its base's newest commit"
	if toFork {
		to = "the commit it was cut from"
	}

	return agentapi.OpReport{State: store.InstanceOpSucceeded, Message: "reset to " + to}
}

// summarize names the first few paths and counts the rest.
func summarize(paths []string) string {
	if len(paths) <= listed {
		return strings.Join(paths, ", ")
	}

	return fmt.Sprintf("%s, and %d more", strings.Join(paths[:listed], ", "), len(paths)-listed)
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}

	return ""
}
