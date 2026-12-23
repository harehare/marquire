package main

import "testing"

func TestIsDocPrefix(t *testing.T) {
	for p, want := range map[string]bool{
		"kb/": true, "kb/v1/": true,
		"kb": false, "/kb/": false, "./kb/": false, "kb//v1/": false, "../kb/": false, "../": false, "./": false, `kb\v1/`: false, "/": false,
	} {
		if got := isDocPrefix(p); got != want {
			t.Errorf("isDocPrefix(%q) = %v, want %v", p, got, want)
		}
	}
}

// What upload never sends is never pruned.
func TestPrunable(t *testing.T) {
	for p, want := range map[string]bool{
		"a.md": true, "kb/b.markdown": true, "C.MD": true,
		"a.txt": false, "notes": false, ".hidden.md": false, ".github/x.md": false, "__MACOSX/a.md": false,
	} {
		if got := prunable(p); got != want {
			t.Errorf("prunable(%q) = %v, want %v", p, got, want)
		}
	}
}
