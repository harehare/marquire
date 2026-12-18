package client

import "testing"

func TestDiffDocsSaysWhatABranchChanged(t *testing.T) {
	before := map[string][]string{"keep.md": {"a", "b"}, "edit.md": {"a", "b", "c"}, "gone.md": {"x"}, "move.md": {"p", "q"}}
	after := map[string][]string{"keep.md": {"a", "b"}, "edit.md": {"a", "B", "c", "d"}, "new.md": {"n1", "n2"}, "move.md": {"q", "p"}}
	d := diffDocs(before, after)

	if d.Unchanged != 2 { // keep, and move (reordered only)
		t.Fatalf("unchanged: %d", d.Unchanged)
	}

	if len(d.Added) != 1 || d.Added[0].Path != "new.md" || d.Added[0].BlocksAfter != 2 {
		t.Fatalf("added: %+v", d.Added)
	}

	if len(d.Removed) != 1 || d.Removed[0].Path != "gone.md" {
		t.Fatalf("removed: %+v", d.Removed)
	}
	// b is gone, B and d are new: three blocks differ.
	if len(d.Changed) != 3-2 || d.Changed[0].Path != "edit.md" || d.Changed[0].BlocksChanged != 3 {
		t.Fatalf("changed: %+v", d.Changed)
	}

	if d.Empty() || !diffDocs(before, before).Empty() {
		t.Fatal("Empty is wrong")
	}
}
