//go:build unix

package agent

import (
	"bytes"
	"strings"
	"testing"
)

func TestAnnouncement(t *testing.T) {
	match := func(line string) (string, bool) { return strings.CutPrefix(line, "listening on ") }
	found := make(chan string, 1)

	var rest bytes.Buffer
	w := &announcement{match: match, found: found, rest: &rest}
	// A warning first, then the line in pieces, then another that must not replace it.
	all := []string{"warning: x\nlisten", "ing on 127.0.0.1", ":6380\nlistening on 127.0.0.1:1\n"}

	for _, part := range all {
		if n, err := w.Write([]byte(part)); n != len(part) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}

	if got := <-found; got != "127.0.0.1:6380" {
		t.Errorf("address = %q", got)
	}

	if rest.String() != strings.Join(all, "") {
		t.Errorf("passed on %q", rest.String())
	}
}
