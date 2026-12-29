// Package checks asks databases questions whose answer should be empty, on a schedule or when someone
// wants to know: documents with broken links, for one, or whatever a saved query looks for. What a
// check finds is kept with it, and is a problem the organization hears about (package alert).
package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/alert"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// The checks that come with the service.
const (
	BrokenLinks = "broken-links"
	Unlinked    = "unlinked"
	NoHeading   = "no-heading"
	NoTags      = "no-tags"
)

var names = map[string]string{
	BrokenLinks: "Broken links",
	Unlinked:    "Documents nothing links to",
	NoHeading:   "Documents without a heading",
	NoTags:      "Documents without tags",
}

// Builtin says whether the check comes with the service.
func Builtin(id string) bool { return names[id] != "" }

// Name is what people call the check.
func Name(c store.Check) string {
	if n := names[c.ID]; n != "" {
		return n
	}

	return c.QueryName
}

const (
	maxRows     = 100      // kept of what a check found
	maxRowBytes = 64 << 10 // of all of them
	maxCell     = 500      // characters of a text
	perRound    = 200      // checks looked at in a round
	atOnce      = 4        // databases
	within      = 2 * time.Minute
	retryAfter  = time.Hour // of a scheduled run that the database was not there for
)

// SQLError is the database's own no to a query, which it will repeat.
type SQLError struct{ Detail string }

func (e *SQLError) Error() string { return e.Detail }

// Unavailable is why a statement did not reach its database: what a caller would have been told.
type Unavailable struct {
	Status int
	Code   problem.Code
	Detail string
}

func (e *Unavailable) Error() string { return fmt.Sprintf("%d: %s", e.Status, e.Detail) }

// Reader runs a statement on a database with a key that can change nothing, starting the database if
// need be, and counts it as a query of the organization. It returns the rows as JSON. An error that is
// no *SQLError says nothing about the statement.
type Reader func(ctx context.Context, org ids.OrgID, id ids.DatabaseID, sql string) ([]byte, error)

// Runner runs checks. Several processes may run the due ones: each run is claimed in the store first.
type Runner struct {
	Store store.Store
	Read  Reader
	Log   *slog.Logger
	Now   func() time.Time
}

// Loop runs the due checks every interval until ctx ends.
func (r *Runner) Loop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		if err := r.RunDue(ctx); err != nil && ctx.Err() == nil {
			r.Log.ErrorContext(ctx, "checks", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunDue runs what is due, those of a database together, so that it is started once for all.
func (r *Runner) RunDue(ctx context.Context) error {
	now := r.Now()

	due, err := r.Store.ListDueChecks(ctx, now, perRound)
	if err != nil {
		return err
	}
	of := map[ids.DatabaseID][]store.Check{}
	var errs []error

	for _, c := range due {
		next := c.NextRunAt.Add(c.Every.Period())
		if !next.After(now) { // the service was down, or the check is new
			next = now.Add(c.Every.Period())
		}

		mine, err := r.Store.ClaimCheck(ctx, c, next)
		if err != nil {
			errs = append(errs, err)
		}

		if mine {
			c.NextRunAt = next
			of[c.DatabaseID] = append(of[c.DatabaseID], c)
		}
	}

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		slots = make(chan struct{}, atOnce)
	)

	for id, list := range of {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()

			err := r.scheduled(ctx, id, list)

			mu.Lock()
			defer mu.Unlock()

			errs = append(errs, err)
		})
	}
	wg.Wait()

	return errors.Join(errs...)
}

func (r *Runner) scheduled(ctx context.Context, id ids.DatabaseID, list []store.Check) (err error) {
	// These run outside the supervised goroutine.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("checks of %s: panic: %v", id, p)
		}
	}()

	runCtx, cancel := context.WithTimeout(ctx, within)
	defer cancel()

	done, err := r.Run(runCtx, id, list)
	if saveErr := r.save(ctx, done); saveErr != nil {
		return saveErr
	}

	if err == nil {
		return nil
	}
	// The database could not be asked: the last result stands, and the rest is tried again soon.
	r.Log.WarnContext(ctx, "checks: not run", "database_id", id, "error", err)
	var errs []error

	for _, c := range list[len(done):] {
		if again := r.Now().Add(retryAfter); again.Before(c.NextRunAt) {
			_, err := r.Store.ClaimCheck(ctx, c, again)
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// RunAndSave runs the checks of a database now, and keeps what they find.
func (r *Runner) RunAndSave(ctx context.Context, id ids.DatabaseID, list []store.Check) ([]store.Check, error) {
	done, err := r.Run(ctx, id, list)

	return done, errors.Join(err, r.save(ctx, done))
}

// Run asks the database id, which may be a branch of the one the checks are of. It returns the
// checks with their results; those before the first that could not be asked, if there is an error.
func (r *Runner) Run(ctx context.Context, id ids.DatabaseID, list []store.Check) ([]store.Check, error) {
	var done []store.Check
	facts := map[string][]map[string]any{} // what several checks ask for

	for _, c := range list {
		read := func(sql string) ([]map[string]any, error) {
			if rows, ok := facts[sql]; ok {
				return rows, nil
			}

			raw, err := r.Read(ctx, c.OrgID, id, sql)
			if err != nil {
				return nil, err
			}
			var rows []map[string]any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()

			if err := dec.Decode(&rows); err != nil {
				return nil, &SQLError{"the statement returns no rows: write a SELECT that finds what should not be there"}
			}
			facts[sql] = rows

			return rows, nil
		}
		rows, err := find(c, read)
		var refused *SQLError

		switch {
		case errors.As(err, &refused):
			c.CheckResult = store.CheckResult{State: store.CheckFailed, Rows: "[]", Detail: clip(refused.Detail)}
		case err != nil:
			return done, err
		default:
			c.CheckResult = result(rows)
		}
		c.RunAt = r.Now()
		done = append(done, c)
	}

	return done, nil
}

const (
	pathsSQL     = "SELECT path FROM documents ORDER BY path"
	linksSQL     = "SELECT d.path AS path, l.url AS url, l.text AS text FROM links l JOIN documents d ON d.id = l.document_id WHERE l.kind = 'link'"
	noHeadingSQL = "SELECT path FROM documents WHERE id NOT IN (SELECT document_id FROM blocks WHERE block_type = 'heading') ORDER BY path"
	noTagsSQL    = "SELECT path FROM documents WHERE tags IS NULL OR tags = '' OR tags = '[]' ORDER BY path"
)

func find(c store.Check, read func(string) ([]map[string]any, error)) ([]map[string]any, error) {
	switch c.ID {
	case NoHeading:
		return read(noHeadingSQL)
	case NoTags:
		return read(noTagsSQL)
	case BrokenLinks, Unlinked:
	default:
		if c.Query == "" {
			return nil, &SQLError{"the saved query is gone"}
		}

		return read(c.Query)
	}

	documents, err := read(pathsSQL)
	if err != nil {
		return nil, err
	}

	links, err := read(linksSQL)
	if err != nil {
		return nil, err
	}
	known, linked := map[string]bool{}, map[string]bool{}

	for _, d := range documents {
		known[text(d["path"])] = true
	}
	var broken, alone []map[string]any

	for _, l := range links {
		from := text(l["path"])

		switch to, ok := resolve(text(l["url"]), from, known); {
		case !ok:
		case to == "":
			broken = append(broken, l)
		case to != from:
			linked[to] = true
		}
	}

	if c.ID == BrokenLinks {
		slices.SortStableFunc(broken, func(a, b map[string]any) int { return strings.Compare(text(a["path"]), text(b["path"])) })
		return broken, nil
	}

	for _, d := range documents {
		// An index or a README is where people come in.
		if p := text(d["path"]); !linked[p] && !entryRe.MatchString(p) {
			alone = append(alone, d)
		}
	}

	return alone, nil
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxCell {
		return s
	}

	return string([]rune(s)[:maxCell]) + "…"
}

func result(rows []map[string]any) store.CheckResult {
	if len(rows) == 0 {
		return store.CheckResult{State: store.CheckPassed, Rows: "[]"}
	}
	var kept []json.RawMessage
	size := 0

	for _, row := range rows[:min(len(rows), maxRows)] {
		short := make(map[string]any, len(row)) // rows are shared between checks

		for k, v := range row {
			if s, ok := v.(string); ok {
				v = clip(s)
			}
			short[k] = v
		}

		b, err := json.Marshal(short)
		if size += len(b); err != nil || size > maxRowBytes {
			break
		}
		kept = append(kept, b)
	}

	b, err := json.Marshal(kept)
	if err != nil || kept == nil {
		b = []byte("[]")
	}

	return store.CheckResult{State: store.CheckFound, Found: len(rows), Rows: string(b)}
}

// save keeps the results, and opens or resolves the problem of each check with it.
func (r *Runner) save(ctx context.Context, done []store.Check) error {
	var errs []error

	for _, c := range done {
		errs = append(errs, r.Store.Tx(ctx, func(tx store.Store) error {
			if err := tx.LockOrg(ctx, c.OrgID); err != nil {
				return err
			}

			err := tx.SetCheckResult(ctx, c.DatabaseID, c.ID, c.CheckResult)
			if errors.Is(err, store.ErrNotFound) {
				return nil // turned off meanwhile
			} else if err != nil {
				return err
			}
			kind := store.CheckAlert(c.ID)

			if c.State == store.CheckPassed {
				return alert.Clear(ctx, tx, c.OrgID, kind, c.DatabaseID, c.RunAt)
			}
			detail := fmt.Sprintf("%s: %d found when this began.", Name(c), c.Found)

			if c.State == store.CheckFailed {
				detail = fmt.Sprintf("%s: the check could not run: %s.", Name(c), strings.TrimSuffix(c.Detail, "."))
			}

			return alert.Raise(ctx, tx, store.Alert{OrgID: c.OrgID, Kind: kind, DatabaseID: c.DatabaseID, Detail: detail}, c.RunAt)
		}))
	}

	return errors.Join(errs...)
}
