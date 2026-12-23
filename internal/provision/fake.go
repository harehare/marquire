package provision

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

func init() {
	Register("fake", func(rest string, _ Deps) (Provisioner, error) {
		dir := strings.TrimPrefix(rest, "//")
		if dir == "" {
			return nil, fmt.Errorf("fake provisioner needs a directory: fake:<dir>")
		}

		return NewFake(dir), nil
	})
}

// Fake is a local stand-in for real infrastructure: a database is a directory holding its
// spec, a backup is a copy of that file. It lets the whole control loop run on a laptop. Faults
// can be injected per operation so tests exercise retries, crashes and compensation.
type Fake struct {
	root string

	mu     sync.Mutex
	faults map[string][]error
	calls  map[string]int
}

func NewFake(root string) *Fake {
	return &Fake{root: root, faults: map[string][]error{}, calls: map[string]int{}}
}

// Inject queues errors returned by the next calls of op ("Ensure", "Ready", "Destroy",
// "Backup", "DeleteBackup"); a nil entry lets that call succeed.
func (f *Fake) Inject(op string, errs ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults[op] = append(f.faults[op], errs...)
}

// Calls reports how many times op ran.
func (f *Fake) Calls(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.calls[op]
}

func (f *Fake) enter(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls[op]++
	if q := f.faults[op]; len(q) > 0 {
		f.faults[op] = q[1:]
		return q[0]
	}

	return nil
}

// Exists reports whether a database is provisioned.
func (f *Fake) Exists(id ids.DatabaseID) bool {
	_, err := os.Stat(filepath.Join(f.root, string(id), "spec.json"))
	return err == nil
}

// HasBackup reports whether a backup exists.
func (f *Fake) HasBackup(dbID ids.DatabaseID, backupID string) bool {
	_, err := os.Stat(filepath.Join(f.root, string(dbID), "backups", backupID+".json"))
	return err == nil
}

// Applied returns the generation last applied to a database, or 0.
func (f *Fake) Applied(id ids.DatabaseID) int64 {
	b, err := os.ReadFile(filepath.Join(f.root, string(id), "spec.json"))
	if err != nil {
		return 0
	}
	var s Spec
	_ = json.Unmarshal(b, &s)

	return s.Generation
}

func (f *Fake) Ensure(ctx context.Context, s Spec) error {
	if err := f.enter("Ensure"); err != nil {
		return err
	}

	dir := filepath.Join(f.root, string(s.ID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(s)

	return writeAtomic(filepath.Join(dir, "spec.json"), b)
}

func (f *Fake) Ready(ctx context.Context, id ids.DatabaseID, generation int64) (int64, error) {
	if err := f.enter("Ready"); err != nil {
		return 0, err
	}

	if !f.Exists(id) {
		return 0, fmt.Errorf("database %s is not provisioned", id)
	}

	return f.Applied(id), nil
}

func (f *Fake) Destroy(ctx context.Context, id ids.DatabaseID) error {
	if err := f.enter("Destroy"); err != nil {
		return err
	}

	return os.RemoveAll(filepath.Join(f.root, string(id)))
}

func (f *Fake) Backup(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, error) {
	if err := f.enter("Backup"); err != nil {
		return 0, err
	}

	spec, err := os.ReadFile(filepath.Join(f.root, string(dbID), "spec.json"))
	if err != nil {
		return 0, fmt.Errorf("database %s is not provisioned: %w", dbID, err)
	}

	dir := filepath.Join(f.root, string(dbID), "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}

	return int64(len(spec)), writeAtomic(filepath.Join(dir, backupID+".json"), spec)
}

// Compact stands for a compaction: it takes a backup, as the real one ends by doing.
func (f *Fake) Compact(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, string, error) {
	if err := f.enter("Compact"); err != nil {
		return 0, "", err
	}

	spec, err := os.ReadFile(filepath.Join(f.root, string(dbID), "spec.json"))
	if err != nil {
		return 0, "", fmt.Errorf("database %s is not provisioned: %w", dbID, err)
	}

	dir := filepath.Join(f.root, string(dbID), "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, "", err
	}

	return int64(len(spec)), "fake compaction", writeAtomic(filepath.Join(dir, backupID+".json"), spec)
}

func (f *Fake) Release(ctx context.Context, dbID ids.DatabaseID) error { return f.enter("Release") }

// Restore creates database s from a backup of srcDB: the backup file is copied into the new
// database, so the source is untouched.
func (f *Fake) Restore(ctx context.Context, s Spec, srcDB ids.DatabaseID, backupID, toTime string) error {
	if err := f.enter("Restore"); err != nil {
		return err
	}

	body, err := os.ReadFile(filepath.Join(f.root, string(srcDB), "backups", backupID+".json"))
	if err != nil {
		return fmt.Errorf("backup %s of %s is not available: %w", backupID, srcDB, ErrPermanent)
	}

	dir := filepath.Join(f.root, string(s.ID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	if err := writeAtomic(filepath.Join(dir, "restored.json"), body); err != nil {
		return err
	}

	if toTime != "" {
		if err := writeAtomic(filepath.Join(dir, "restored-to"), []byte(toTime)); err != nil {
			return err
		}
	}
	b, _ := json.Marshal(s)

	return writeAtomic(filepath.Join(dir, "spec.json"), b)
}

// Branch makes the database s a branch of srcDB: it holds what srcDB's spec said, and is marked.
func (f *Fake) Branch(ctx context.Context, s Spec, srcDB ids.DatabaseID) error {
	if err := f.enter("Branch"); err != nil {
		return err
	}

	if _, err := os.ReadFile(filepath.Join(f.root, string(srcDB), "spec.json")); err != nil {
		return fmt.Errorf("database %s is not provisioned: %w", srcDB, ErrPermanent)
	}

	dir := filepath.Join(f.root, string(s.ID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	if err := writeAtomic(filepath.Join(dir, "branched-from"), []byte(srcDB)); err != nil {
		return err
	}
	b, _ := json.Marshal(s)

	return writeAtomic(filepath.Join(dir, "spec.json"), b)
}

// Detach stands for making a branch standalone: the mark goes, and a backup is taken.
func (f *Fake) Detach(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, string, error) {
	if err := f.enter("Detach"); err != nil {
		return 0, "", err
	}

	if err := os.Remove(filepath.Join(f.root, string(dbID), "branched-from")); err != nil {
		return 0, "", fmt.Errorf("database %s is not a branch: %w", dbID, ErrPermanent)
	}
	n, err := f.Backup(ctx, dbID, backupID)

	return n, "fake detach", err
}

// MergeBranch stands for publishing a branch on its source: the source notes it, and a file
// named "merge-conflict" in the branch's directory makes it conflict.
func (f *Fake) MergeBranch(ctx context.Context, branchID ids.DatabaseID, key string) (string, error) {
	if err := f.enter("MergeBranch"); err != nil {
		return "", err
	}

	base := f.BranchedFrom(branchID)
	if base == "" {
		return "", fmt.Errorf("database %s is not a branch: %w", branchID, ErrPermanent)
	}

	if _, err := os.Stat(filepath.Join(f.root, string(branchID), "merge-conflict")); err == nil {
		return "", fmt.Errorf("merge conflict, nothing was merged:\n  a.md: changed differently on both sides: %w", ErrPermanent)
	}

	m, err := os.OpenFile(filepath.Join(f.root, string(base), "merged"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer m.Close()

	_, err = fmt.Fprintln(m, branchID, key)

	return "fake merge", err
}

// RevertMerge stands for undoing a merge: it notes it on the source.
func (f *Fake) RevertMerge(ctx context.Context, branchID ids.DatabaseID, key string) (string, error) {
	if err := f.enter("RevertMerge"); err != nil {
		return "", err
	}
	base := f.BranchedFrom(branchID)

	merged, err := os.ReadFile(filepath.Join(f.root, string(base), "merged"))
	if base == "" || err != nil || !strings.Contains(string(merged), string(branchID)) {
		return "", fmt.Errorf("no merge of this branch can be undone: %w", ErrPermanent)
	}

	return "fake revert", writeAtomic(filepath.Join(f.root, string(base), "reverted"), []byte(string(branchID)+" "+key))
}

// ResetBranch stands for resetting a branch: it notes to what.
func (f *Fake) ResetBranch(ctx context.Context, branchID ids.DatabaseID, key string, toFork bool) error {
	if err := f.enter("ResetBranch"); err != nil {
		return err
	}

	if f.BranchedFrom(branchID) == "" {
		return fmt.Errorf("database %s is not a branch: %w", branchID, ErrPermanent)
	}
	to := "base"
	if toFork {
		to = "fork"
	}

	return writeAtomic(filepath.Join(f.root, string(branchID), "reset"), []byte(to))
}

// ConflictOnMerge makes merging the branch conflict from now on.
func (f *Fake) ConflictOnMerge(branchID ids.DatabaseID) error {
	return writeAtomic(filepath.Join(f.root, string(branchID), "merge-conflict"), nil)
}

// Merged lists what has been merged into a database, one "branch key" a line.
func (f *Fake) Merged(base ids.DatabaseID) []string {
	b, _ := os.ReadFile(filepath.Join(f.root, string(base), "merged"))

	return strings.Fields(strings.ReplaceAll(string(b), "\n", " "))
}

// ResetTo says to what a branch was last reset: "base", "fork", or "" if never.
func (f *Fake) ResetTo(id ids.DatabaseID) string {
	b, _ := os.ReadFile(filepath.Join(f.root, string(id), "reset"))

	return string(b)
}

// BranchedFrom returns the database a copy-on-write branch was made from, or "".
func (f *Fake) BranchedFrom(id ids.DatabaseID) ids.DatabaseID {
	b, _ := os.ReadFile(filepath.Join(f.root, string(id), "branched-from"))

	return ids.DatabaseID(b)
}

// RestoredTo returns the point in time a database was restored to, or "" for the latest.
func (f *Fake) RestoredTo(id ids.DatabaseID) string {
	b, err := os.ReadFile(filepath.Join(f.root, string(id), "restored-to"))
	if err != nil {
		return ""
	}

	return string(b)
}

// RestoredFrom returns the backup content a database was restored from, or nil.
func (f *Fake) RestoredFrom(id ids.DatabaseID) []byte {
	b, err := os.ReadFile(filepath.Join(f.root, string(id), "restored.json"))
	if err != nil {
		return nil
	}

	return b
}

func (f *Fake) DeleteBackup(ctx context.Context, dbID ids.DatabaseID, backupID string) error {
	if err := f.enter("DeleteBackup"); err != nil {
		return err
	}

	err := os.Remove(filepath.Join(f.root, string(dbID), "backups", backupID+".json"))
	if os.IsNotExist(err) {
		return nil
	}

	return err
}

// writeAtomic writes via a temp file and rename so a crash never leaves a half-written file.
func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}
