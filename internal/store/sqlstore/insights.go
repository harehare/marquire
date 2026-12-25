package sqlstore

import (
	"cmp"
	"context"
	"slices"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// AddInsights writes the batch in one transaction, like AddUsage: a failed batch is sent again,
// so a part of it must never be kept.
func (s *Store) AddInsights(ctx context.Context, rows []store.InsightRow) error {
	// Every gateway takes the rows in the same order, so that two of them never wait for each other.
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b store.InsightRow) int {
		return cmp.Or(cmp.Compare(a.DatabaseID, b.DatabaseID), cmp.Compare(a.Day, b.Day), cmp.Compare(a.ShapeID, b.ShapeID))
	})

	return s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)
		for _, r := range rows {
			if err := t.addInsight(ctx, r); err != nil {
				return err
			}
		}

		return nil
	})
}

func (s *Store) addInsight(ctx context.Context, r store.InsightRow) error {
	if r.ShapeID != store.OtherShape {
		var there, kept int
		if err := s.queryRow(ctx, `SELECT COALESCE(SUM(CASE WHEN shape_id = ? THEN 1 ELSE 0 END), 0), COUNT(*)
			FROM query_insights WHERE database_id = ? AND day = ? AND shape_id <> ?`, r.ShapeID, r.DatabaseID, r.Day, store.OtherShape).Scan(&there, &kept); err != nil {
			return err
		}

		if there == 0 && kept >= store.MaxShapesPerDay {
			r.ShapeID, r.Shape = store.OtherShape, store.OtherShape
		}
	}

	_, err := s.exec(ctx, `INSERT INTO query_insights (org_id, database_id, day, shape_id, shape, queries, errors, total_ms, max_ms, bytes_out)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (database_id, day, shape_id) DO UPDATE SET queries = query_insights.queries + excluded.queries,
		errors = query_insights.errors + excluded.errors, total_ms = query_insights.total_ms + excluded.total_ms,
		max_ms = CASE WHEN excluded.max_ms > query_insights.max_ms THEN excluded.max_ms ELSE query_insights.max_ms END,
		bytes_out = query_insights.bytes_out + excluded.bytes_out`,
		r.OrgID, r.DatabaseID, r.Day, r.ShapeID, r.Shape, r.Queries, r.Errors, r.TotalMS, r.MaxMS, r.BytesOut)

	return err
}

func (s *Store) ListInsights(ctx context.Context, orgID ids.OrgID, dbID ids.DatabaseID, fromDay, toDay string, sort store.InsightSort, limit int) ([]store.InsightRow, error) {
	// The column is chosen from a fixed list, never from the caller's text.
	order := "SUM(total_ms)"

	switch sort {
	case store.InsightByCount:
		order = "SUM(queries)"
	case store.InsightByMaxTime:
		order = "MAX(max_ms)"
	case store.InsightByErrors:
		order = "SUM(errors)"
	case store.InsightByBytes:
		order = "SUM(bytes_out)"
	}

	rows, err := s.query(ctx, `SELECT shape_id, MIN(shape), SUM(queries), SUM(errors), SUM(total_ms), MAX(max_ms), SUM(bytes_out)
		FROM query_insights WHERE org_id = ? AND database_id = ? AND day >= ? AND day <= ?
		GROUP BY shape_id ORDER BY `+order+` DESC, shape_id LIMIT ?`, orgID, dbID, fromDay, toDay, limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.InsightRow, error) {
		in := store.InsightRow{OrgID: orgID, DatabaseID: dbID}
		err := r.Scan(&in.ShapeID, &in.Shape, &in.Queries, &in.Errors, &in.TotalMS, &in.MaxMS, &in.BytesOut)

		return in, err
	})
}

func (s *Store) DeleteInsightsBefore(ctx context.Context, day string) (int, error) {
	res, err := s.exec(ctx, `DELETE FROM query_insights WHERE day < ?`, day)
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()

	return int(n), err
}
