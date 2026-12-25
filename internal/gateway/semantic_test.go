package gateway

import (
	"testing"
	"time"
)

func TestFusePutsWhatBothFindFirst(t *testing.T) {
	hit := func(path string) SearchHit { return SearchHit{Path: path, Score: 9} }

	got := fuse(3, []SearchHit{hit("word"), hit("both")}, []SearchHit{hit("both"), hit("near"), hit("far")})
	if len(got) != 3 || got[0].Path != "both" || got[1].Path != "word" || got[2].Path != "near" || got[0].Score <= got[1].Score {
		t.Fatalf("%+v", got)
	}

	if got := fuse(5); got == nil || len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestOneSyncRunsAtATimeAndAChangeRunsItAgain(t *testing.T) {
	s, now := newSyncs(), time.Now()

	if !s.begin("d", false, now) || s.begin("d", false, now) {
		t.Fatal("two at once")
	}

	if s.next("d", now, false) {
		t.Fatal("again without a change")
	}

	if s.begin("d", false, now.Add(time.Second)) || !s.begin("d", true, now.Add(time.Second)) {
		t.Fatal("a search waits for the next check, a change does not")
	}
	s.begin("d", true, now)

	if !s.next("d", now, false) || s.next("d", now, false) {
		t.Fatal("a change while it ran is one more round")
	}

	s.begin("d", true, now)
	s.begin("d", true, now)

	if s.next("d", now, true) {
		t.Fatal("a failure is not retried at once")
	}
}

func TestVectorTextIsShort(t *testing.T) {
	if got := vectorText([]float32{0.123456, -1, 0}); got != "[0.1235,-1,0]" {
		t.Fatal(got)
	}

	if got := vectorText(nil); got != "[]" {
		t.Fatal(got)
	}
}
