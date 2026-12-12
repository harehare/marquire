package maint_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/maint"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}

	return t
}

// 2026-01-05 is a Monday.
func TestOpenInsideAndOutside(t *testing.T) {
	mon := maint.Window{Days: 1 << time.Monday, StartMinute: 2 * 60, DurationMinutes: 60}
	for _, c := range []struct {
		now  string
		open bool
	}{
		{"2026-01-05T01:59:59Z", false},
		{"2026-01-05T02:00:00Z", true},
		{"2026-01-05T02:59:59Z", true},
		{"2026-01-05T03:00:00Z", false},     // the end is exclusive
		{"2026-01-06T02:30:00Z", false},     // Tuesday
		{"2026-01-12T02:30:00Z", true},      // next Monday
		{"2026-01-05T11:30:00+09:00", true}, // 02:30 UTC, written in another zone
	} {
		if got := mon.Open(at(c.now)); got != c.open {
			t.Errorf("Open(%s) = %v, want %v", c.now, got, c.open)
		}
	}
}

func TestAWindowThatRunsPastMidnight(t *testing.T) {
	sat := maint.Window{Days: 1 << time.Saturday, StartMinute: 23 * 60, DurationMinutes: 120} // Sat 23:00 - Sun 01:00
	for _, c := range []struct {
		now  string
		open bool
	}{
		{"2026-01-03T22:59:00Z", false},
		{"2026-01-03T23:30:00Z", true},
		{"2026-01-04T00:30:00Z", true}, // Sunday, still the Saturday slot
		{"2026-01-04T01:00:00Z", false},
		{"2026-01-04T23:30:00Z", false}, // Sunday is not a window day
	} {
		if got := sat.Open(at(c.now)); got != c.open {
			t.Errorf("Open(%s) = %v, want %v", c.now, got, c.open)
		}
	}
}

func TestNextOpen(t *testing.T) {
	w := maint.Window{Days: 1<<time.Monday | 1<<time.Thursday, StartMinute: 90, DurationMinutes: 30}
	for _, c := range []struct{ now, want string }{
		{"2026-01-05T01:30:00Z", "2026-01-05T01:30:00Z"}, // already open
		{"2026-01-05T03:00:00Z", "2026-01-08T01:30:00Z"}, // Thursday
		{"2026-01-08T03:00:00Z", "2026-01-12T01:30:00Z"}, // the Monday after
	} {
		if got := w.NextOpen(at(c.now)); !got.Equal(at(c.want)) {
			t.Errorf("NextOpen(%s) = %s, want %s", c.now, got.Format(time.RFC3339), c.want)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := maint.Window{Days: 1, StartMinute: 0, DurationMinutes: 15}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}

	for name, w := range map[string]maint.Window{
		"no days":     {Days: 0, StartMinute: 0, DurationMinutes: 60},
		"day bit 7":   {Days: 1 << 7, StartMinute: 0, DurationMinutes: 60},
		"start 24:00": {Days: 1, StartMinute: 1440, DurationMinutes: 60},
		"negative":    {Days: 1, StartMinute: -1, DurationMinutes: 60},
		"too short":   {Days: 1, StartMinute: 0, DurationMinutes: 14},
		"over a day":  {Days: 1, StartMinute: 0, DurationMinutes: 1441},
	} {
		if w.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
