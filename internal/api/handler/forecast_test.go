package handler

import (
	"testing"
	"time"
)

func TestForecastFollowsThePaceSoFar(t *testing.T) {
	day := func(d int, h int) time.Time { return time.Date(2026, 3, d, h, 0, 0, 0, time.UTC) }
	month := day(1, 0)

	// 10 days in (the 11th at 00:00), 1000 queries: 100 a day, 3100 in March; a limit of 2000 is
	// reached 20 days in, on the 21st.
	f := forecastQueries(1000, 2000, day(11, 0), month)
	if f == nil || f.ProjectedQueries != 3100 || f.ReachesLimitOn == nil || *f.ReachesLimitOn != "2026-03-21" {
		t.Fatalf("%+v", f)
	}

	// Under the limit at this pace: no date.
	if f := forecastQueries(1000, 5000, day(11, 0), month); f == nil || f.ReachesLimitOn != nil {
		t.Fatalf("under: %+v", f)
	}

	// Already past it: no date to give.
	if f := forecastQueries(3000, 2000, day(11, 0), month); f == nil || f.ReachesLimitOn != nil {
		t.Fatalf("past: %+v", f)
	}

	// Too early, nothing yet, or another month: nothing to say.
	if forecastQueries(10, 2000, day(1, 12), month) != nil || forecastQueries(0, 2000, day(11, 0), month) != nil ||
		forecastQueries(1000, 2000, day(11, 0), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) != nil {
		t.Fatal("a forecast where there should be none")
	}
}
