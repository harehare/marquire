package auditlog_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/auditlog"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/store/sqlstore"
)

var ctx = context.Background()

func setup(t *testing.T, n int) (*sqlstore.Store, string) {
	t.Helper()
	dir := t.TempDir()

	s, err := sqlstore.Open(ctx, "sqlite://"+filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	for i := 0; i < n; i++ {
		if _, err := s.AppendAudit(ctx, store.AuditEvent{At: time.Unix(int64(1000+i), 0), OrgID: "o", Actor: "u", Action: "x", Target: "t", Detail: "d"}); err != nil {
			t.Fatal(err)
		}
	}

	return s, filepath.Join(dir, "anchors")
}

func TestVerifyAndAnchor(t *testing.T) {
	s, anchors := setup(t, 1200) // more than one page

	res, err := auditlog.Verify(ctx, s, "")
	if err != nil || res.Entries != 1200 || res.HeadSeq != 1200 || res.HeadHash == "" {
		t.Fatalf("%+v %v", res, err)
	}

	if _, err := auditlog.Anchor(ctx, s, anchors, time.Now()); err != nil {
		t.Fatal(err)
	}

	if res, err = auditlog.Verify(ctx, s, anchors); err != nil || res.Anchors != 1 {
		t.Fatalf("with anchor: %+v %v", res, err)
	}
}

func TestAnchorsCatchWhatTheChainCannot(t *testing.T) {
	s, anchors := setup(t, 10)
	if _, err := auditlog.Anchor(ctx, s, anchors, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Cutting off the newest entries leaves a valid chain...
	if err := s.Exec(ctx, `DELETE FROM audit_log WHERE seq > 6`); err != nil {
		t.Fatal(err)
	}

	if res, err := auditlog.Verify(ctx, s, ""); err != nil || res.Entries != 6 {
		t.Fatalf("a truncated log still verifies on its own: %+v %v", res, err)
	}
	// ...but not against the anchor.
	if _, err := auditlog.Verify(ctx, s, anchors); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("truncation not caught: %v", err)
	}
}

func TestAnAnchoredEntryThatWasRewrittenIsCaught(t *testing.T) {
	s, anchors := setup(t, 5)
	if _, err := auditlog.Anchor(ctx, s, anchors, time.Now()); err != nil {
		t.Fatal(err)
	}
	// An administrator rewrites the log from entry 4 on, with valid hashes of their own.
	all, _ := s.ListAudit(ctx, 3, 10)

	prev := all[0].PrevHash
	for i := range all {
		e := all[i]
		if i == 0 {
			e.Detail = "forged"
		}
		e.PrevHash = prev
		e.Hash = store.AuditHash(e)

		prev = e.Hash
		if err := s.Exec(ctx, "UPDATE audit_log SET detail = '"+e.Detail+"', prev_hash = '"+e.PrevHash+"', hash = '"+e.Hash+"' WHERE seq = "+itoa(e.Seq)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := auditlog.Verify(ctx, s, ""); err != nil {
		t.Fatalf("a consistent rewrite verifies on its own: %v", err)
	}

	if _, err := auditlog.Verify(ctx, s, anchors); err == nil || !strings.Contains(err.Error(), "rewritten") {
		t.Fatalf("rewrite not caught: %v", err)
	}
}

func TestAnchorRefusesABrokenLogAndAnEmptyOne(t *testing.T) {
	s, anchors := setup(t, 0)
	if _, err := auditlog.Anchor(ctx, s, anchors, time.Now()); err == nil {
		t.Fatal("anchored an empty log")
	}
	s2, anchors2 := setup(t, 3)

	_ = s2.Exec(ctx, `UPDATE audit_log SET actor = 'x' WHERE seq = 2`)
	if _, err := auditlog.Anchor(ctx, s2, anchors2, time.Now()); err == nil {
		t.Fatal("anchored a broken log")
	}

	if _, err := os.Stat(anchors2); err == nil {
		t.Fatal("wrote an anchor for a broken log")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAPrunedLogVerifiesAndACutOneDoesNot(t *testing.T) {
	s, anchors := setup(t, 10)
	if _, err := auditlog.Anchor(ctx, s, anchors, time.Now()); err != nil {
		t.Fatal(err)
	}

	for i := range 10 {
		if _, err := s.AppendAudit(ctx, store.AuditEvent{At: time.Unix(int64(2000+i), 0), OrgID: "o", Actor: "u", Action: "x", Target: "t"}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := auditlog.Anchor(ctx, s, anchors, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Past the first anchor, twice: only the newest record says where the log starts.
	for _, before := range []int64{2003, 2005} {
		if _, err := s.PruneAudit(ctx, time.Unix(before, 0), time.Unix(3000, 0)); err != nil {
			t.Fatal(err)
		}
	}

	res, err := auditlog.Verify(ctx, s, anchors)
	if err != nil || res.Pruned != 15 || res.HeadSeq != 22 || res.Entries != 7 || res.Anchors != 1 {
		t.Fatalf("%+v %v", res, err)
	}

	// Someone cuts more off by hand, and moves the start along with it.
	all, _ := s.ListAudit(ctx, 15, 2)
	if err := s.Exec(ctx, `DELETE FROM audit_log WHERE seq <= 17`); err != nil {
		t.Fatal(err)
	}

	if _, err := auditlog.Verify(ctx, s, ""); err == nil {
		t.Fatal("a cut log verifies")
	}

	if err := s.Exec(ctx, "UPDATE audit_start SET seq = 17, hash = '"+all[1].Hash+"'"); err != nil {
		t.Fatal(err)
	}

	if _, err := auditlog.Verify(ctx, s, ""); err == nil || !strings.Contains(err.Error(), "no record of a prune") {
		t.Fatalf("a cut log with its start moved: %v", err)
	}
}
