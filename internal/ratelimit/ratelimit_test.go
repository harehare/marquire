package ratelimit

import (
	"testing"
	"time"
)

func TestBlocksAfterMaxFailuresAndRecovers(t *testing.T) {
	now := time.Unix(0, 0)

	l := New(3, time.Minute, func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("k"); !ok {
			t.Fatalf("blocked after %d failures", i)
		}
		l.Fail("k")
	}

	ok, wait := l.Allow("k")
	if ok || wait != time.Minute {
		t.Fatalf("ok=%v wait=%v", ok, wait)
	}

	if ok, _ := l.Allow("other"); !ok {
		t.Fatal("another key was blocked")
	}

	now = now.Add(30 * time.Second)
	if _, wait := l.Allow("k"); wait != 30*time.Second {
		t.Fatalf("wait = %v", wait)
	}
	now = now.Add(31 * time.Second)

	if ok, _ := l.Allow("k"); !ok {
		t.Fatal("still blocked after the window")
	}
}

func TestResetClears(t *testing.T) {
	l := New(1, time.Hour, nil)
	l.Fail("k")
	l.Reset("k")

	if ok, _ := l.Allow("k"); !ok {
		t.Fatal("blocked after reset")
	}
}
