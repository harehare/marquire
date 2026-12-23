// Package provision is the infrastructure layer the job executor drives: whatever actually
// creates a database's compute and storage. The control plane knows only this interface.
package provision

import (
	"context"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"log/slog"
	"strings"
	"sync"

	"github.com/harehare/marquire/internal/store"
)

// MinMqdbVersion is the oldest mq-db release Marquire is written for (not enforced), and the version a new database gets when
// the control plane has no mq-db of its own to ask. 0.5 is the first release whose `serve` takes
// --writable and --keys-file (how the data keys reach a database without appearing on a command
// line) and that has the backup and restore commands.
const MinMqdbVersion = "0.5.0"

// ErrPermanent marks an error that retrying cannot fix (bad spec, quota at the provider).
// Wrap it with %w; the executor then stops retrying and compensates.
var ErrPermanent = errors.New("permanent failure")

// Spec is the desired state of one database as the provisioner needs it.
type Spec struct {
	ID          ids.DatabaseID
	OrgID       ids.OrgID
	MqdbVersion string
	Config      store.DatabaseConfig
	Generation  int64
}

// Provisioner creates and removes the data plane. Every method must be idempotent: the
// executor re-runs a step after a crash, a lost lease or a retry.
type Provisioner interface {
	// Ensure makes the database exist and match the spec (create or converge).
	Ensure(ctx context.Context, s Spec) error
	// Ready waits (briefly) until the database has accepted a spec at least as new as generation
	// and is serving or intentionally stopped, then returns the generation it reports as applied
	// (what an agent reports as observedGeneration). It returns an error if that does not happen.
	Ready(ctx context.Context, id ids.DatabaseID, generation int64) (int64, error)
	// Destroy removes the database and its data. Destroying a missing database succeeds.
	Destroy(ctx context.Context, id ids.DatabaseID) error
	// Backup takes a backup and returns its size in bytes.
	Backup(ctx context.Context, dbID ids.DatabaseID, backupID string) (int64, error)
	// Restore makes the database s exist with the contents of a backup of srcDB. It never
	// changes srcDB. A missing backup is a permanent error. A non-empty toTime (RFC 3339) is the
	// point in time to restore to; otherwise the latest the backup's log reaches.
	Restore(ctx context.Context, s Spec, srcDB ids.DatabaseID, backupID, toTime string) error
	// Branch makes the database s exist as a copy-on-write branch of srcDB, on the host that holds
	// srcDB's store: at once whatever its size, holding only its own writes. It never changes
	// srcDB. Until it is made standalone it reads srcDB's pages, so srcDB must not be compacted,
	// upgraded or deleted, and the branch has no write-ahead log and cannot be backed up.
	Branch(ctx context.Context, s Spec, srcDB ids.DatabaseID) error
	// DeleteBackup removes a backup; a missing backup succeeds.
	DeleteBackup(ctx context.Context, dbID ids.DatabaseID, backupID string) error
	// Compact stops the database, keeps it stopped, compacts its store and takes a base backup
	// of the result as backupID (returning its size, and a note on what it did). Queries meanwhile are refused, not
	// queued. Call Release when done, whatever the outcome.
	Compact(ctx context.Context, dbID ids.DatabaseID, backupID string) (bytes int64, note string, err error)
	// Detach makes the copy-on-write branch dbID standalone, as Compact does a store: stopped and
	// held, its store rewritten to own every page and given a log, then a base backup of it as
	// backupID. Call Release when done, whatever the outcome.
	Detach(ctx context.Context, dbID ids.DatabaseID, backupID string) (bytes int64, note string, err error)
	// MergeBranch publishes the copy-on-write branch branchID on the database it was cut from, by
	// document path: both are stopped and held while it runs, and what the branch changed is
	// applied to the source in one commit. A path changed differently on both sides is a conflict:
	// nothing is merged and the error is permanent, its text listing the paths. key names the
	// attempt, so a retry is the same one. The branch stays and keeps its changes. Call Release for
	// branchID and its source when done, whatever the outcome. It returns what was merged.
	MergeBranch(ctx context.Context, branchID ids.DatabaseID, key string) (note string, err error)
	// RevertMerge undoes the newest merge of the branch on its source, with both stopped and held
	// as for MergeBranch. It refuses, permanently, when there is none that can be undone, or a
	// document it changed has changed since. key names the attempt: a retry does not undo another.
	RevertMerge(ctx context.Context, branchID ids.DatabaseID, key string) (note string, err error)
	// ResetBranch discards the copy-on-write branch's own commits: back to its source's newest
	// commit, or with toFork to the commit it was cut from. The branch is stopped and held while
	// it runs (its source is not touched, and may keep running). Call Release when done.
	ResetBranch(ctx context.Context, branchID ids.DatabaseID, key string, toFork bool) error
	// Release lets a database stopped by Compact be woken again. It stays stopped until the
	// next query. Releasing one that is not held succeeds.
	Release(ctx context.Context, dbID ids.DatabaseID) error
}

// Deps are what a provisioner may need from the control plane. Local ones ignore them.
type Deps struct {
	Store store.Store
	// Seal and Unseal protect secrets (instance keys) at rest.
	Seal, Unseal func(string) (string, error)
	Log          *slog.Logger
}

// Opener builds a Provisioner from the part of the URL after the scheme.
type Opener func(rest string, d Deps) (Provisioner, error)

var (
	mu      sync.RWMutex
	openers = map[string]Opener{}
)

// Register makes a provisioner selectable by URL scheme. Call it from init.
func Register(scheme string, o Opener) {
	mu.Lock()
	defer mu.Unlock()
	openers[scheme] = o
}

// Open builds the provisioner named by a URL such as fake:/var/lib/marquire/plane.
func Open(url string, d Deps) (Provisioner, error) {
	scheme, rest, ok := strings.Cut(url, ":")
	if !ok {
		return nil, fmt.Errorf("provisioner url %q has no scheme", url)
	}
	mu.RLock()
	o := openers[scheme]
	mu.RUnlock()

	if o == nil {
		return nil, fmt.Errorf("unknown provisioner scheme %q", scheme)
	}

	return o(rest, d)
}
