package handler

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func i64(v int64) *int64 { return &v }

func TestMetricStepKeepsPointsUnderTheCap(t *testing.T) {
	for _, span := range []time.Duration{time.Hour, 24 * time.Hour, 7 * 24 * time.Hour} {
		if n := int(span / metricStep(span)); n > maxMetricPoints {
			t.Errorf("%v: %d points", span, n)
		}
	}

	if metricStep(time.Hour) != time.Minute {
		t.Errorf("an hour is one point a minute, got %v", metricStep(time.Hour))
	}
}

func TestBucketMetricsWorksOutCPUAndSkipsGaps(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	s := func(m int, mem, cpu int64) store.MetricSample {
		return store.MetricSample{Time: at(m), StoreBytes: int64(m), Documents: 1, MemoryBytes: i64(mem), CPUMicros: i64(cpu)}
	}
	// 0..2: half a core. Then it was stopped for 30 minutes, and started again: CPU starts at zero.
	samples := []store.MetricSample{s(-1, 100, 0), s(0, 100, 30e6), s(1, 300, 60e6), s(2, 200, 90e6), s(32, 50, 10e6), s(33, 60, 40e6)}
	got := bucketMetrics(samples, t0, at(40), time.Minute)

	if len(got) != 5 {
		t.Fatalf("points = %d, want 5 (the readings inside the range): %+v", len(got), got)
	}

	if c := got[0].CPUCores; c == nil || *c < 0.49 || *c > 0.51 {
		t.Errorf("cpu at 0 = %v, want 0.5", c)
	}

	if m := got[1].MemoryBytes; m == nil || *m != 300 {
		t.Errorf("memory at 1 = %v", m)
	}

	// The first reading after the stop has nothing before it to work CPU out from.
	if got[3].CPUCores != nil {
		t.Errorf("cpu across a gap = %v, want none", *got[3].CPUCores)
	}

	if c := got[4].CPUCores; c == nil || *c < 0.49 || *c > 0.51 {
		t.Errorf("cpu at 33 = %v, want 0.5", c)
	}
}

func TestBucketMetricsAveragesWithinAPoint(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	mk := func(m int, mem, cpu int64) store.MetricSample {
		return store.MetricSample{Time: t0.Add(time.Duration(m) * time.Minute), MemoryBytes: i64(mem), CPUMicros: i64(cpu)}
	}
	got := bucketMetrics([]store.MetricSample{mk(0, 10, 0), mk(1, 50, 60e6), mk(2, 20, 60e6)}, t0, t0.Add(10*time.Minute), 5*time.Minute)

	if len(got) != 1 || *got[0].MemoryBytes != 50 {
		t.Fatalf("got %+v", got)
	}

	if c := *got[0].CPUCores; c < 0.49 || c > 0.51 { // 60 CPU-seconds in 120 seconds
		t.Errorf("cpu = %v, want 0.5", c)
	}
}
