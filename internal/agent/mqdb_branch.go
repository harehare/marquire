//go:build unix

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/harehare/marquire/internal/sandbox"
)

// mergeConflictExit is what mq-db branch merge --json exits with when paths conflict, as against 1
// for any other failure.
const mergeConflictExit = 2

// listed is how many paths of each kind a report names; the counts are always all of them.
const listed = 10

// ffMarker, beside a branch's store, says its newest merge published its pages as they were, which
// mq-db cannot undo. Without it, a revert after such a merge would undo the one before it.
const ffMarker = "merged-fast-forward"

// nudgeTable is made and dropped to give the base a commit of its own.
const nudgeTable = "_marquire_merge"

// noBranchCommand says mq-db's complaint means it has no such command or flag (it is older than
// the `branch merge --json` this needs).
func noBranchCommand(stderr string) bool {
	return strings.Contains(stderr, "unrecognized subcommand") || strings.Contains(stderr, "unexpected argument")
}

func (m mqdb) branch(ctx context.Context, base, to string) error {
	// The base's store is only read, but mq-db locks and writes the list of its branches beside it.
	// The grant is the directory, not those files: the base's own mq-db may write there, and could
	// put a link to another database in place of a file that is granted by name.
	out, err := m.run(ctx, sandbox.Paths{Write: []string{filepath.Dir(base)}}, filepath.Dir(to), "branch", "--db", base, "--to", to)
	switch {
	case err == nil:
		return nil
	case noBranchCommand(out):
		return rejectf("this mq-db has no branch command: %s", out)
	}

	return fmt.Errorf("mq-db branch: %s", out)
}

// hasOwnTables reports whether a store holds tables or views that somebody made with SQL.
func (m mqdb) hasOwnTables(ctx context.Context, grant sandbox.Paths, dir, store string) (bool, error) {
	out, stderr, _, err := m.output(ctx, grant, dir, "sql", "--db", store, "-F", "json", "SHOW TABLES")
	if err != nil {
		return false, fmt.Errorf("mq-db SHOW TABLES: %s", firstNonEmpty(stderr, err.Error()))
	}

	type table struct {
		Table string `json:"table"`
		Kind  string `json:"kind"`
	}
	var tables []table
	if err := json.Unmarshal(out, &tables); err != nil {
		return false, fmt.Errorf("mq-db SHOW TABLES answered with something that is not JSON: %.200s", out)
	}

	return slices.ContainsFunc(tables, func(t table) bool { return t.Kind != "built-in" && t.Table != nudgeTable }), nil
}

// nudge commits to the base without changing it, so that mq-db merges by document path, which it
// can undo, and does not publish the branch's pages, which it cannot. Only documents are merged by
// path, so this is for a base and a branch that hold nothing else.
func (m mqdb) nudge(ctx context.Context, grant sandbox.Paths, dir, base string) error {
	for _, q := range []string{"CREATE TABLE IF NOT EXISTS " + nudgeTable + " (n INTEGER)", "DROP TABLE IF EXISTS " + nudgeTable} {
		if out, err := m.run(ctx, grant, dir, "sql", "--db", base, q); err != nil {
			return fmt.Errorf("mq-db sql: %s", out)
		}
	}

	return nil
}

// prepareMerge makes the merge one that can be undone if nothing would be lost by it. Where that
// cannot be told or done, the merge goes ahead as it would have, and counts as one that cannot.
func (m mqdb) prepareMerge(ctx context.Context, grant sandbox.Paths, branch, base string) (undoable bool) {
	dir := filepath.Dir(branch)

	for _, p := range []string{base, branch} {
		own, err := m.hasOwnTables(ctx, grant, dir, p)
		if err != nil {
			m.a.Log.Warn("cannot tell whether a merge can be made undoable", "error", err)
		}

		if err != nil || own {
			return false
		}
	}

	if err := m.nudge(ctx, grant, dir, base); err != nil {
		m.a.Log.Warn("cannot make a merge undoable", "error", err)
		return false
	}

	return true
}

// merge opens the base for writing (mq-db takes its lock) and the branch as a file of its own. The
// commit goes to the base's write-ahead log as any write does.
func (m mqdb) merge(ctx context.Context, branch, base string) (string, error) {
	dir := filepath.Dir(branch)
	grant := sandbox.Paths{Write: []string{filepath.Dir(base)}}
	undoable := m.prepareMerge(ctx, grant, branch, base)
	// Written first: were the agent to stop between the merge and the note of it, a revert has to
	// refuse rather than undo an earlier one.
	marker := filepath.Join(dir, ffMarker)
	wasForward := exists(marker)

	if !undoable {
		if err := writeFileAtomic(marker, nil); err != nil {
			return "", err
		}
	}

	out, stderr, exit, err := m.output(ctx, grant, dir, "branch", "merge", branch, "--json")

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
		return "", rejectf("this mq-db has no branch merge --json: %s", stderr)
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
		return "", rejection(b.String())
	case err != nil:
		return "", fmt.Errorf("mq-db branch merge: %s", firstNonEmpty(stderr, err.Error()))
	case json.Unmarshal(out, &res) != nil:
		return "", fmt.Errorf("mq-db branch merge answered with something that is not JSON: %.200s", out)
	}

	if res.Strategy == "fast-forward" {
		return fmt.Sprintf("fast-forward: %d pages published", res.PagesMerged), nil
	}

	note := fmt.Sprintf("by document path: %d added, %d changed, %d deleted, %d already there",
		len(res.Added), len(res.Changed), len(res.Deleted), res.AlreadyApplied)

	for _, kind := range []struct {
		name  string
		paths []string
	}{{"added", res.Added}, {"changed", res.Changed}, {"deleted", res.Deleted}} {
		if len(kind.paths) > 0 {
			note += fmt.Sprintf("\n  %s: %s", kind.name, summarize(kind.paths))
		}
	}

	return note, nil
}

// revert would undo two merges if it ran twice, and an op runs again if its result did not arrive.
// So what the base was at is noted first: if the base has moved by the time the same attempt runs
// again, it was this that moved it, as both are held stopped.
func (m mqdb) revert(ctx context.Context, branch, base, key string) (string, error) {
	dir := filepath.Dir(branch)

	if exists(filepath.Join(dir, ffMarker)) {
		return "", rejectf("the newest merge of this branch published its pages as they were (the database or the branch has SQL tables of its own), which cannot be undone")
	}

	grant := sandbox.Paths{Write: []string{filepath.Dir(base)}}

	out, stderr, _, err := m.output(ctx, grant, dir, "wal", "status", "--db", base)

	var status struct {
		Generation int64 `json:"generation"`
	}
	if err != nil || json.Unmarshal(out, &status) != nil {
		return "", fmt.Errorf("mq-db wal status: %s", firstNonEmpty(stderr, string(out)))
	}

	type attempt struct {
		Key        string `json:"key"`
		Generation int64  `json:"generation"`
	}
	notePath := filepath.Join(dir, "reverting.json")

	var last attempt
	if b, err := os.ReadFile(notePath); err == nil && json.Unmarshal(b, &last) == nil && last.Key == key && last.Generation != status.Generation {
		return "the merge was already undone", nil
	}

	note, err := json.Marshal(attempt{key, status.Generation})
	if err != nil {
		return "", err
	}

	if err := writeFileAtomic(notePath, note); err != nil {
		return "", err
	}

	out, stderr, _, err = m.output(ctx, grant, dir, "branch", "revert", branch, "--json")

	switch {
	case strings.Contains(stderr, "no merge of"):
		return "", rejectf("there is no merge of this branch to undo (one that published its pages as they were cannot be)")
	case strings.Contains(stderr, "Revert conflict"):
		return "", rejection(stderr[strings.Index(stderr, "Revert conflict"):])
	case noBranchCommand(stderr):
		return "", rejectf("this mq-db has no branch revert: %s", stderr)
	case err != nil:
		return "", fmt.Errorf("mq-db branch revert: %s", firstNonEmpty(stderr, err.Error()))
	}

	return strings.Join(strings.Fields(string(out)), " "), nil
}

func (m mqdb) reset(ctx context.Context, branch, base string, toFork bool) error {
	args := []string{"branch", "reset", branch, "--json"}
	if toFork {
		args = append(args, "--to-fork")
	}

	var grant sandbox.Paths

	switch {
	case base == "":
	case toFork:
		grant.Read = []string{base}
	default:
		// Cut anew from the base, which mq-db notes beside the base's store: see branch.
		grant.Write = []string{filepath.Dir(base)}
	}

	out, stderr, _, err := m.output(ctx, grant, filepath.Dir(branch), args...)
	if noBranchCommand(stderr) {
		return rejectf("this mq-db has no branch reset --json: %s", stderr)
	}

	if err != nil {
		return errors.New("mq-db branch reset: " + firstNonEmpty(stderr, err.Error()))
	}

	var res struct {
		Generation int64 `json:"generation"`
	}
	if json.Unmarshal(out, &res) != nil {
		return fmt.Errorf("mq-db branch reset answered with something that is not JSON: %.200s", out)
	}

	return nil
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
