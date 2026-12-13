package gateway_test

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/store"
)

const freeStorage = 100_000_000

func (r *rig) measured(bytes int64, at time.Time) {
	r.t.Helper()

	err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: r.up.Listener.Addr().String(),
		ObservedGeneration: 1, Measure: &store.Measure{StoreBytes: bytes, Documents: 1}}, at)
	if err != nil {
		r.t.Fatal(err)
	}
}

func TestAtTheStorageLimitNothingIsAddedButDeletingAndReadingWork(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.measured(freeStorage, time.Now())
	docs := r.path("documents")

	code, body, _ := r.do("PUT", docs, r.tok(gen.DbWrite), `{"path":"a.md","content":"x"}`)
	if code != 403 || problemCode(t, body) != "quota-exceeded" {
		t.Fatalf("put: %d %s", code, body)
	}

	if code, body, _ := r.post(r.path("import"), r.tok(gen.DbWrite), "PK"); code != 403 {
		t.Fatalf("import: %d %s", code, body)
	}

	if h, _ := r.seenCopy(); len(h) != 0 {
		t.Fatalf("a refused write reached the database")
	}

	if code, body, _ := r.do("DELETE", docs+"?path=a.md", r.tok(gen.DbWrite), ""); code != 200 {
		t.Fatalf("delete: %d %s", code, body)
	}

	for _, scope := range []gen.Scope{gen.DbWrite, gen.DbAdmin} {
		code, _, hdr := r.post(r.path("sql"), r.tok(gen.DbRead, scope), `{}`)
		if code != 200 || hdr.Get("X-Marquire-Storage-Full") != "true" {
			t.Fatalf("sql as %s: %d %v", scope, code, hdr)
		}
		h, _ := r.seenCopy()

		if got := h[len(h)-1].Get("Authorization"); got != "Bearer "+datakey.Derive("instance-key", datakey.Reader) {
			t.Fatalf("sql as %s was not read-only", scope)
		}
	}
}

func TestWritesBetweenMeasurementsCountAgainstTheStorageLimit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now
	r.measured(freeStorage-100, clk.Now())
	put := func() int {
		code, _, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbWrite), strings.Repeat("x", 60))
		return code
	}

	if c := put(); c != 200 {
		t.Fatalf("first: %d", c)
	}

	if c := put(); c != 403 {
		t.Fatalf("second should not fit: %d", c)
	}
	// A measurement taken after the write replaces the estimate.
	clk.Add(time.Minute)
	r.measured(1000, clk.Now())

	if c := put(); c != 200 {
		t.Fatalf("after a measurement: %d", c)
	}
}

func TestAnImportStopsAtTheStorageLimit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.measured(freeStorage-100, time.Now())

	var b bytes.Buffer
	z := zip.NewWriter(&b)

	for _, name := range []string{"a.md", "b.md", "c.md"} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(strings.Repeat("x", 40)))
	}

	if err := z.Close(); err != nil {
		t.Fatal(err)
	}

	code, body, _ := r.post(r.path("import"), r.tok(gen.DbWrite), b.String())
	if code != 200 || !strings.Contains(body, `"imported":2`) || !strings.Contains(body, `"truncated":true`) || !strings.Contains(body, "storage limit") {
		t.Fatalf("%d %s", code, body)
	}
}
