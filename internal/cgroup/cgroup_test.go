package cgroup

import "testing"

func TestParseBytes(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "1024": 1024, "512MiB": 512 << 20, "2GiB": 2 << 30, "1G": 1 << 30, " 64 K ": 64 << 10, "7B": 7} {
		if got, err := ParseBytes(in); err != nil || got != want {
			t.Errorf("%q: %d, %v; want %d", in, got, err, want)
		}
	}

	for _, in := range []string{"", "-1", "MiB", "1.5GiB", "12XB", "99999999999TiB"} {
		if got, err := ParseBytes(in); err == nil {
			t.Errorf("%q: %d, want an error", in, got)
		}
	}
}

func TestNoGroupHasNoStats(t *testing.T) {
	var g *Group // what Attach gives where nothing is limited

	if _, ok := g.Stats(); ok {
		t.Fatal("a nil group has no figures")
	}
}
