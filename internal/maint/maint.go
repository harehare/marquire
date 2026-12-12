// Package maint decides whether scheduled work may run now. A maintenance window is a weekly
// slot in UTC; an organization without one allows scheduled work at any time.
package maint

import (
	"fmt"
	"time"
)

// Window is a weekly slot: on each day in Days (bit 0 = Sunday ... bit 6 = Saturday), from
// StartMinute (minutes after 00:00 UTC) for DurationMinutes. A slot may run past midnight into
// the next day.
type Window struct {
	Days            int
	StartMinute     int
	DurationMinutes int
}

const (
	allDays    = 1<<7 - 1
	minuteDay  = 24 * 60
	minDur     = 15
	maxDur     = 24 * 60
	maxMinutes = minuteDay - 1
)

// Validate rejects a window that can never open or is not a real slot.
func (w Window) Validate() error {
	switch {
	case w.Days <= 0 || w.Days > allDays:
		return fmt.Errorf("days must name at least one weekday")
	case w.StartMinute < 0 || w.StartMinute > maxMinutes:
		return fmt.Errorf("start must be between 00:00 and 23:59")
	case w.DurationMinutes < minDur || w.DurationMinutes > maxDur:
		return fmt.Errorf("duration must be between %d minutes and 24 hours", minDur)
	}

	return nil
}

// Open reports whether now (any zone) falls inside the window.
func (w Window) Open(now time.Time) bool {
	_, ok := w.openUntil(now)
	return ok
}

// NextOpen returns the first instant at or after now at which the window is open.
func (w Window) NextOpen(now time.Time) time.Time {
	if w.Open(now) {
		return now
	}
	t := now.UTC().Truncate(time.Minute).Add(time.Minute)
	// A window opens on a minute boundary, so scanning minutes finds it; one week is enough.
	for i := 0; i < 7*minuteDay+1; i++ {
		if w.Open(t) {
			return t
		}
		t = t.Add(time.Minute)
	}

	return now // unreachable for a valid window
}

func (w Window) openUntil(now time.Time) (time.Time, bool) {
	u := now.UTC()
	// The slot that started today, or yesterday if it runs past midnight.
	for back := 0; back <= 1; back++ {
		day := u.AddDate(0, 0, -back)
		if w.Days&(1<<uint(day.Weekday())) == 0 {
			continue
		}
		start := time.Date(day.Year(), day.Month(), day.Day(), 0, w.StartMinute, 0, 0, time.UTC)

		end := start.Add(time.Duration(w.DurationMinutes) * time.Minute)
		if !u.Before(start) && u.Before(end) {
			return end, true
		}
	}

	return time.Time{}, false
}
