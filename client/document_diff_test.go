package client

import (
	"strings"
	"testing"
)

func TestDiffLines(t *testing.T) {
	show := func(a, b string) string {
		var out []string
		for _, l := range diffLines(splitLines(a), splitLines(b)) {
			out = append(out, l.Op+l.Text)
		}

		return strings.Join(out, "|")
	}

	for _, c := range []struct{ a, b, want string }{
		{"a\nb\nc\n", "a\nB\nc\n", " a|-b|+B| c"},
		{"a\nb\n", "a\nb\n", " a| b"},
		{"", "x\n", "+x"},
		{"x\n", "", "-x"},
		{"1\n2\n3\n", "2\n3\n1\n", "-1| 2| 3|+1"},
		{"a\na\n", "a\n", " a|-a"},
	} {
		if got := show(c.a, c.b); got != c.want {
			t.Errorf("diff(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}

// Past the bound the middle is not aligned, and nothing is lost from either side.
func TestDiffLinesOfVeryDifferentLongDocuments(t *testing.T) {
	a, b := make([]string, 2100), make([]string, 2100)
	for i := range a {
		a[i], b[i] = "a", "b"
	}

	if got := diffLines(a, b); len(got) != 4200 || got[0].Op != "-" || got[4199].Op != "+" {
		t.Fatalf("%d lines", len(got))
	}
}
