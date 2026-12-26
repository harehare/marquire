package ratelimit

import (
	"strconv"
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

func TestManyKeysAreSweptOnceInAWhile(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(3, time.Hour, func() time.Time { return now })

	for i := range 20_000 {
		l.Fail(strconv.Itoa(i))
	}
	swept := l.swept
	now = now.Add(time.Minute)
	l.Fail("again")

	if l.swept != swept {
		t.Fatal("swept again a minute later")
	}
	now = now.Add(time.Hour)
	l.Fail("later")

	if len(l.m) != 1 {
		t.Fatalf("%d keys kept after the window", len(l.m))
	}
}
