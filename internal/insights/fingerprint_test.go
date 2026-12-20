package insights

import "testing"

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"SELECT path FROM documents WHERE path = 'a.md'", "select path from documents where path = ?"},
		{"select  path\n from documents   where path='it''s'", "select path from documents where path=?"},
		{"SELECT * FROM t WHERE id IN (1, 2, 3)", "select * from t where id in (?)"},
		{"SELECT * FROM t WHERE x = 1.5e-3 AND y = 0x1F LIMIT 10;", "select * from t where x = ? and y = ? limit ?"},
		{"SELECT a /* why */ FROM t -- tail\n", "select a from t"},
		{`SELECT "Title" FROM docs2 WHERE n2 = 7`, `select "title" from docs2 where n2 = ?`},
		{"SELECT x'ABCD'", "select ?"},
	} {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizeKeepsNoLiteral(t *testing.T) {
	got := Normalize("SELECT * FROM documents WHERE content = 'secret-value' AND id = 4242")
	for _, leak := range []string{"secret", "4242"} {
		if contains(got, leak) {
			t.Errorf("%q leaked %q", got, leak)
		}
	}
}

func TestNormalizeBounded(t *testing.T) {
	long := "SELECT " + string(make([]byte, 0))
	for range 5000 {
		long += "col, "
	}

	if got := Normalize(long + "x FROM t"); len(got) > MaxShape+4 {
		t.Errorf("shape is %d bytes", len(got))
	}
}

func TestIDStable(t *testing.T) {
	if ID(Normalize("SELECT 1")) != ID(Normalize("select   2")) {
		t.Error("the same shape got two ids")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}

	return false
}
