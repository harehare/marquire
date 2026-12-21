package handler

import (
	"context"
	"errors"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

const (
	maxMetricPoints = 200
	// maxMetricGap is the longest time between two readings that CPU is still worked out across:
	// past it the database was most likely stopped, and the average would smear one burst over it.
	maxMetricGap = 3 * time.Minute
)

// GetMetrics reports what a database used, from the readings the agents send. It reads figures
// already kept; it does not wake the database.
func (s *Server) GetMetrics(ctx context.Context, req gen.GetMetricsRequestObject) (gen.GetMetricsResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	id := ids.DatabaseID(req.Id)
	if !p.mayUse(id) {
		return nil, errNotFound("database")
	}

	if _, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, id); errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("database")
	} else if err != nil {
		return nil, err
	}

	rng, span := gen.MetricsReportRangeN24h, 24*time.Hour
	if req.Params.Range != nil {
		switch *req.Params.Range {
		case gen.GetMetricsParamsRangeN1h:
			rng, span = gen.MetricsReportRangeN1h, time.Hour
		case gen.GetMetricsParamsRangeN24h:
		case gen.GetMetricsParamsRangeN7d:
			rng, span = gen.MetricsReportRangeN7d, 7*24*time.Hour
		default:
			return nil, errInvalid("range", "range must be 1h, 24h or 7d")
		}
	}

	now := s.cfg.Now().UTC()
	// Whole minutes: the readings are made on them.
	to := now.Truncate(time.Minute).Add(time.Minute)
	from := to.Add(-span)

	samples, err := s.cfg.Store.ListMetrics(ctx, id, from.Add(-maxMetricGap), to)
	if err != nil {
		return nil, err
	}

	step := metricStep(span)
	out := gen.MetricsReport{Range: rng, StepSeconds: int(step / time.Second), Points: []gen.MetricPoint{}}

	for _, b := range bucketMetrics(samples, from, to, step) {
		out.Points = append(out.Points, gen.MetricPoint{Time: b.Time, MemoryBytes: b.MemoryBytes, CpuCores: b.CPUCores, StoreBytes: b.StoreBytes, Documents: b.Documents})
	}

	if org, err := s.cfg.Store.GetOrg(ctx, p.OrgID); err == nil {
		l := plan.For(org.Plan, org.LimitOverrides)

		if l.DBMemoryBytes > 0 {
			out.MemoryLimitBytes = &l.DBMemoryBytes
		}

		if l.DBCPUs > 0 {
			out.CpuLimit = &l.DBCPUs
		}
	}

	return gen.GetMetrics200JSONResponse(out), nil
}

// metricStep is the span of one point: whole minutes, so that at most maxMetricPoints cover span.
func metricStep(span time.Duration) time.Duration {
	n := (int(span/time.Minute) + maxMetricPoints - 1) / maxMetricPoints

	return time.Duration(max(n, 1)) * time.Minute
}

type metricBucket struct {
	Time        time.Time
	MemoryBytes *int64
	CPUCores    *float64
	StoreBytes  int64
	Documents   int64
}

// bucketMetrics folds readings (oldest first, and starting up to maxMetricGap before from, so the
// first point can work out CPU) into points of step each. A point with no reading is left out:
// the database was not running. Memory is the highest reading in the span, CPU the cores used on
// average across the intervals that end in it, store size and documents the last reading.
func bucketMetrics(samples []store.MetricSample, from, to time.Time, step time.Duration) []metricBucket {
	type acc struct {
		b          metricBucket
		cpu, secs  float64
		hasCPUSpan bool
	}

	var (
		out  []*acc
		cur  *acc
		prev *store.MetricSample
	)

	for i := range samples {
		m := samples[i]

		if m.Time.Before(from) || !m.Time.Before(to) {
			prev = &samples[i]
			continue
		}
		start := from.Add(m.Time.Sub(from) / step * step)

		if cur == nil || !cur.b.Time.Equal(start) {
			cur = &acc{b: metricBucket{Time: start}}
			out = append(out, cur)
		}

		if m.MemoryBytes != nil && (cur.b.MemoryBytes == nil || *m.MemoryBytes > *cur.b.MemoryBytes) {
			v := *m.MemoryBytes
			cur.b.MemoryBytes = &v
		}
		cur.b.StoreBytes, cur.b.Documents = m.StoreBytes, m.Documents

		// CPU only grows while the process lives; a lower value means a new process.
		if prev != nil && prev.CPUMicros != nil && m.CPUMicros != nil {
			dt := m.Time.Sub(prev.Time)
			if d := *m.CPUMicros - *prev.CPUMicros; d >= 0 && dt > 0 && dt <= maxMetricGap {
				cur.cpu += float64(d) / 1e6
				cur.secs += dt.Seconds()
				cur.hasCPUSpan = true
			}
		}
		prev = &samples[i]
	}

	res := make([]metricBucket, 0, len(out))

	for _, a := range out {
		if a.hasCPUSpan && a.secs > 0 {
			v := a.cpu / a.secs
			a.b.CPUCores = &v
		}
		res = append(res, a.b)
	}

	return res
}
