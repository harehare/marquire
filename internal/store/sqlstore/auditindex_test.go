package sqlstore

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnOrganizationsAuditLogIsReadByIndex(t *testing.T) {
	s, err := Open(context.Background(), "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var id, parent, unused int

	var plan string
	if err := s.db.QueryRow(`EXPLAIN QUERY PLAN SELECT * FROM audit_log WHERE org_id = 'o' AND seq < 9 ORDER BY seq DESC LIMIT 5`).Scan(&id, &parent, &unused, &plan); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(plan, "audit_log_org") {
		t.Fatal(plan)
	}
}
