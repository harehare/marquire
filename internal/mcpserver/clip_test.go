package mcpserver

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAResultIsNotCutInsideACharacter(t *testing.T) {
	for pad := range 4 {
		got := clip(strings.Repeat("x", pad) + strings.Repeat("配", maxResult))
		if !utf8.ValidString(got) || !strings.HasSuffix(got, "配\n…[truncated]") || len(got) > maxResult+20 {
			t.Errorf("padded by %d: ends in %q", pad, got[len(got)-24:])
		}
	}

	if got := clip("配備"); got != "配備" {
		t.Errorf("a short result became %q", got)
	}
}
