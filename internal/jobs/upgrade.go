package jobs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/maint"
	"github.com/harehare/marquire/internal/store"
)

// Limits of one upgrade pass.
const (
	upgradeBatch = 200 // databases looked at
	// upgradeRunning is how many databases that are serving are restarted on a new version in one
	// pass. A stopped database is not counted: it is not serving, so changing it costs nobody anything.
	upgradeRunning = 3
)

// Upgrade moves databases to the mq-db version the service runs new databases on, a few at a time
// and where it does least harm:
//
//   - a database that is scaled to zero is changed at once: it starts on the new version the next
//     time something queries it, and nobody notices;
//   - a database that is running is restarted (a moment in which queries fail and retry) only inside
//     its organization's maintenance window, at most upgradeRunning at a time. An organization with
//     no window is never restarted for this: its busy databases move once they have scaled to zero.
//
// It only moves forward, and never changes a branch (which is gone soon) or a database that is
// being changed. It returns how many it started on a new version.
func (s *Scheduler) Upgrade(ctx context.Context) (int, error) {
	if s.UpgradeTo == "" {
		return 0, nil
	}

	cands, err := s.Store.ListDatabasesNotAtVersion(ctx, s.UpgradeTo, upgradeBatch)
	if err != nil {
		return 0, err
	}
	n, restarted := 0, 0

	var first error

	for _, d := range cands {
		if !versionLess(d.MqdbVersion, s.UpgradeTo) {
			continue // newer than the target, or not a version we can compare: leave it
		}

		serving, err := s.serving(ctx, d)
		if err != nil {
			s.Log.ErrorContext(ctx, "scheduler: upgrade", "database_id", d.ID, "error", err)

			if first == nil {
				first = err
			}

			continue
		}

		if serving && restarted >= upgradeRunning {
			continue
		}

		ok, err := s.upgrade(ctx, d, serving)
		if err != nil {
			s.Log.ErrorContext(ctx, "scheduler: upgrade", "database_id", d.ID, "tenant", d.OrgID, "error", err)

			if first == nil {
				first = err
			}

			continue
		}

		if ok {
			n++

			if serving {
				restarted++
			}
		}
	}

	return n, first
}

// serving says whether the database's instance is running (or about to be).
func (s *Scheduler) serving(ctx context.Context, d store.Database) (bool, error) {
	in, err := s.Store.GetInstance(ctx, d.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return in.Run == store.RunRunning || in.Phase == store.PhaseRunning || in.Phase == store.PhaseStarting, nil
}

func (s *Scheduler) upgrade(ctx context.Context, d store.Database, serving bool) (bool, error) {
	done := false
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		now := s.Now()

		cur, err := tx.GetDatabase(ctx, d.OrgID, d.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}

		if err != nil {
			return err
		}

		if cur.State != store.DatabaseActive || cur.MqdbVersion != d.MqdbVersion || cur.Version != d.Version {
			return nil // changed since we looked
		}

		if err := tx.LockOrg(ctx, cur.OrgID); err != nil {
			return err
		}

		if busy, err := tx.HasActiveOperation(ctx, cur.ID.Resource()); err != nil || busy {
			return err
		}
		// A new mq-db may rewrite a store when it opens it (a format migration), which breaks a
		// branch that shares its pages. Such a database and its branches stay on their version
		// until the branches are gone.
		if sharing, err := sharesPages(ctx, tx, cur.ID); err != nil || sharing {
			return err
		}

		if serving {
			w, err := tx.GetMaintenanceWindow(ctx, cur.OrgID)
			if errors.Is(err, store.ErrNotFound) {
				return nil // no window: its busy databases are not restarted for this
			}

			if err != nil {
				return err
			}

			if !(maint.Window{Days: w.Days, StartMinute: w.StartMinute, DurationMinutes: w.DurationMinutes}).Open(now) {
				return nil
			}
		}
		from := cur.MqdbVersion
		cur.MqdbVersion = s.UpgradeTo
		cur.Version++
		cur.Generation++
		cur.UpdatedAt = now

		if err := tx.UpdateDatabase(ctx, cur); err != nil {
			return err
		}

		if err := tx.CreateOperation(ctx, s.operation(ctx, cur.OrgID, store.OpUpdateDatabase, cur.ID.Resource(), cur.ID.Resource(), now)); err != nil {
			return err
		}
		done = true
		how := "while it was scaled to zero"

		if serving {
			how = "in the maintenance window"
		}

		return s.audit(ctx, tx, cur.OrgID, store.AuditDatabaseUpgrade, cur.ID.Resource(), fmt.Sprintf("mq-db %s to %s, %s", from, s.UpgradeTo, how), now)
	})
	if errors.Is(err, store.ErrConflict) {
		return false, nil // someone changed it meanwhile; the next pass looks again
	}

	return done && err == nil, err
}

// sharesPages says whether the database is a copy-on-write branch, or has some.
func sharesPages(ctx context.Context, tx store.Store, id ids.DatabaseID) (bool, error) {
	in, err := tx.GetInstance(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}

	if in.CowOf != "" {
		return true, nil
	}

	n, err := tx.CountCowBranches(ctx, id)

	return n > 0, err
}

// versionLess compares two versions of the form 1.2.3. One that is not of that form is never less.
func versionLess(a, b string) bool {
	pa, ok1 := versionParts(a)
	pb, ok2 := versionParts(b)

	if !ok1 || !ok2 {
		return false
	}

	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}

	return false
}

func versionParts(v string) (out [3]int, ok bool) {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}

	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}

	return out, true
}
