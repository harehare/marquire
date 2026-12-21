package sqlstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func (s *Store) ListMetrics(ctx context.Context, dbID ids.DatabaseID, from, to time.Time) ([]store.MetricSample, error) {
	rows, err := s.query(ctx, `SELECT sampled_at, store_bytes, documents, memory_bytes, cpu_micros FROM db_metrics
		WHERE database_id = ? AND sampled_at >= ? AND sampled_at < ? ORDER BY sampled_at`, dbID, micros(from), micros(to))
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.MetricSample, error) {
		var at int64

		var mem, cpu sql.NullInt64

		var m store.MetricSample
		if err := r.Scan(&at, &m.StoreBytes, &m.Documents, &mem, &cpu); err != nil {
			return m, err
		}
		m.Time, m.MemoryBytes, m.CPUMicros = fromMicros(at), ptrInt(mem), ptrInt(cpu)

		return m, nil
	})
}

func (s *Store) DeleteMetricsBefore(ctx context.Context, t time.Time) (int, error) {
	res, err := s.exec(ctx, `DELETE FROM db_metrics WHERE sampled_at < ?`, micros(t))
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()

	return int(n), err
}
