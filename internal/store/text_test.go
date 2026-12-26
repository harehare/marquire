package store_test

import (
	"testing"

	"github.com/harehare/marquire/internal/store"
)

func TestTextIsSafeToStore(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  string
	}{
		{"plain", 10, "plain"},
		{"日本語", 4, "日"}, // cut inside the second character
		{"a\x00b\xffc", 10, "abc"},
	} {
		if got := store.Text(c.in, c.limit); got != c.want {
			t.Errorf("Text(%q, %d) = %q, want %q", c.in, c.limit, got, c.want)
		}
	}
}
