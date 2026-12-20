package main

import (
	"testing"
	"time"
)

func TestParseAt(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

	for _, c := range []struct {
		in   string
		want time.Time
		bad  bool
	}{
		{in: ""},
		{in: "90m", want: now.Add(-90 * time.Minute)},
		{in: "36h", want: now.Add(-36 * time.Hour)},
		{in: "2026-01-02T03:04:05Z", want: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{in: "-5m", bad: true},
		{in: "yesterday", bad: true},
	} {
		got, err := parseAt(c.in, now)
		if (err != nil) != c.bad || !got.Equal(c.want) {
			t.Errorf("parseAt(%q) = %v, %v; want %v (bad=%v)", c.in, got, err, c.want, c.bad)
		}
	}
}
