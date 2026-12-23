package client

import "testing"

func TestDiffDocsSaysWhatABranchChanged(t *testing.T) {
	before := map[string][]string{"keep.md": {"a", "b"}, "edit.md": {"a", "b", "c"}, "gone.md": {"x"}, "move.md": {"p", "q"}}
	after := map[string][]string{"keep.md": {"a", "b"}, "edit.md": {"a", "B", "c", "d"}, "new.md": {"n1", "n2"}, "move.md": {"q", "p"}}
	d := diffDocs(before, after)

	if d.Unchanged != 1 { // keep
		t.Fatalf("unchanged: %d", d.Unchanged)
	}

	if len(d.Added) != 1 || d.Added[0].Path != "new.md" || d.Added[0].BlocksAfter != 2 {
		t.Fatalf("added: %+v", d.Added)
	}

	if len(d.Removed) != 1 || d.Removed[0].Path != "gone.md" {
		t.Fatalf("removed: %+v", d.Removed)
	}
	// b became B and d is new: two blocks differ.
	if len(d.Changed) != 2 || d.Changed[0].Path != "edit.md" || d.Changed[0].BlocksChanged != 2 || d.Changed[1].Path != "move.md" || d.Changed[1].BlocksChanged != 1 {
		t.Fatalf("changed: %+v", d.Changed)
	}

	if d.Empty() || !diffDocs(before, before).Empty() {
		t.Fatal("Empty is wrong")
	}
}

// The count of blocks that differ is never more than the document has, before or after.
func TestARewrittenBlockCountsOnce(t *testing.T) {
	for _, c := range []struct {
		before, after []string
		want          int
	}{
		{[]string{"a"}, []string{"b"}, 1},
		{[]string{"a", "b"}, []string{"c"}, 2},
		{[]string{"a"}, []string{"a", "a"}, 1},
		{[]string{"a", "b"}, []string{"b", "a"}, 0},
	} {
		if got := differing(c.before, c.after); got != c.want {
			t.Errorf("differing(%v, %v) = %d, want %d", c.before, c.after, got, c.want)
		}
	}
}
