package sqlstore

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// AddSearches writes the batch in one transaction, like AddInsights. Whether a database keeps its
// searches is read here, not only when they were made: turning the log off deletes it, and what a
// gateway still held must not come back.
func (s *Store) AddSearches(ctx context.Context, rows []store.SearchRow) error {
	// Every gateway takes the rows in the same order, so that two of them never wait for each other.
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b store.SearchRow) int {
		return cmp.Or(cmp.Compare(a.DatabaseID, b.DatabaseID), cmp.Compare(a.Day, b.Day), cmp.Compare(a.Words, b.Words))
	})

	return s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)
		keeps := map[ids.DatabaseID]bool{}

		for _, r := range rows {
			on, known := keeps[r.DatabaseID]
			if !known {
				d, err := t.GetDatabase(ctx, r.OrgID, r.DatabaseID)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return err
				}
				on = err == nil && d.Config.LogsSearches()
				keeps[r.DatabaseID] = on
			}

			if !on {
				continue
			}

			if err := t.addSearch(ctx, r); err != nil {
				return err
			}
		}

		return nil
	})
}

func (s *Store) addSearch(ctx context.Context, r store.SearchRow) error {
	res, err := s.exec(ctx, `UPDATE search_log SET searches = searches + ?, empty_searches = empty_searches + ?
		WHERE database_id = ? AND day = ? AND words = ?`, r.Searches, r.Empty, r.DatabaseID, r.Day, r.Words)
	if err != nil {
		return err
	}

	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}

	var kept int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM search_log WHERE database_id = ? AND day = ?`, r.DatabaseID, r.Day).Scan(&kept); err != nil {
		return err
	}

	if kept >= store.MaxSearchesPerDay {
		return nil
	}

	_, err = s.exec(ctx, `INSERT INTO search_log (org_id, database_id, day, words, searches, empty_searches) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (database_id, day, words) DO UPDATE SET searches = search_log.searches + excluded.searches,
		empty_searches = search_log.empty_searches + excluded.empty_searches`, r.OrgID, r.DatabaseID, r.Day, r.Words, r.Searches, r.Empty)

	return err
}

func (s *Store) ListSearches(ctx context.Context, orgID ids.OrgID, dbID ids.DatabaseID, fromDay, toDay string, emptyOnly bool, limit int) ([]store.SearchRow, error) {
	order := ` ORDER BY SUM(searches) DESC, words`
	if emptyOnly {
		order = ` HAVING SUM(empty_searches) > 0 ORDER BY SUM(empty_searches) DESC, words`
	}

	rows, err := s.query(ctx, `SELECT words, SUM(searches), SUM(empty_searches) FROM search_log
		WHERE org_id = ? AND database_id = ? AND day >= ? AND day <= ? GROUP BY words`+order+` LIMIT ?`, orgID, dbID, fromDay, toDay, limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.SearchRow, error) {
		x := store.SearchRow{OrgID: orgID, DatabaseID: dbID}
		err := r.Scan(&x.Words, &x.Searches, &x.Empty)

		return x, err
	})
}

func (s *Store) DeleteSearches(ctx context.Context, dbID ids.DatabaseID) error {
	_, err := s.exec(ctx, `DELETE FROM search_log WHERE database_id = ?`, dbID)

	return err
}

func (s *Store) DeleteSearchesBefore(ctx context.Context, day string) (int, error) {
	res, err := s.exec(ctx, `DELETE FROM search_log WHERE day < ?`, day)
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()

	return int(n), err
}
