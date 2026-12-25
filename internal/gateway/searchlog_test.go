package gateway_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/store"
)

func (r *rig) logSearches(on bool) {
	r.t.Helper()

	d, err := r.st.GetDatabase(ctx, r.org, r.db.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	d.Config.SearchLog = &on
	d.Version++

	if err := r.st.UpdateDatabase(ctx, d); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) search(words string) {
	r.t.Helper()

	if code, body, _ := r.post(r.path("search"), r.tok(gen.DbRead), fmt.Sprintf(`{"query":%q}`, words)); code != 200 {
		r.t.Fatalf("search: %d %s", code, body)
	}
}

func (r *rig) logged() []store.SearchRow {
	r.t.Helper()

	if err := r.gw.Flush(ctx); err != nil {
		r.t.Fatal(err)
	}

	rows, err := r.st.ListSearches(ctx, r.org, r.db.ID, "2026-01-01", "2026-12-31", false, 1000)
	if err != nil {
		r.t.Fatal(err)
	}

	return rows
}

func TestSearchesAreKeptOnlyWhereAsked(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.Now = newClock().Now
	r.answers(200, `[]`)

	r.search("before")

	if got := r.logged(); len(got) != 0 {
		t.Fatalf("kept without being asked: %+v", got)
	}

	r.logSearches(true)
	r.search("Roll  back")
	r.answers(200, oneHit)
	r.search("roll back")
	r.search(strings.Repeat("長", 300))

	got := r.logged()
	if len(got) != 2 || got[0].Words != "roll back" || got[0].Searches != 2 || got[0].Empty != 1 || got[1].Words != strings.Repeat("長", 200) {
		t.Fatalf("%+v", got)
	}

	// A search the database refused is no search that found nothing.
	r.answers(400, `{}`)
	r.post(r.path("search"), r.tok(gen.DbRead), `{"query":"refused"}`)

	if got := r.logged(); len(got) != 2 {
		t.Fatalf("a failed search was kept: %+v", got)
	}

	// What a gateway still holds when the log is turned off is not written.
	r.answers(200, `[]`)
	r.search("held")
	r.logSearches(false)

	for _, x := range r.logged() {
		if x.Words == "held" {
			t.Fatal("a search was written after the log was turned off")
		}
	}
}
