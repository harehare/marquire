package gateway

import "testing"

func TestIsReadIsSureOrSaysNo(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT 1": true, " select\n1 ;": true, "SHOW TABLES": true, "EXPLAIN SELECT 1": true, "select\t1": true,
		"": false, "DELETE FROM documents": false, "SELECT 1; DELETE FROM documents": false,
		"WITH x AS (SELECT 1) SELECT 1": false, "/* SELECT */ DROP TABLE t": false, "SELECTED": false,
	} {
		if got := isRead(sql); got != want {
			t.Errorf("isRead(%q) = %v", sql, got)
		}
	}
}
