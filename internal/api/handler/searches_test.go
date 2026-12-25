package handler_test

import (
	"context"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func TestSemanticSearchNeedsAnAPIAndAnAdministrator(t *testing.T) {
	for _, none := range []bool{true, false} {
		e := newEnv(t, func(c *handler.Config) { c.NoSemanticSearch = none })
		u := e.verifiedUser("a@example.com")
		id, _ := e.createDB(u.Token, "docs")
		w := e.do("POST", "/tokens", u.Token, map[string]any{"name": "ci", "scopes": []string{"db:read", "db:write"}})
		var tok struct {
			Secret string `json:"secret"`
		}
		w.decode(t, &tok)

		set := func(token string) resp {
			_, etag := e.getDB(u.Token, id)
			return e.do("PATCH", "/databases/"+id, token, map[string]any{"config": map[string]any{"semantic_search": true}}, "If-Match", etag, "Idempotency-Key", key())
		}

		if none {
			problem(t, set(u.Token), 422, "invalid-request")
			continue
		}
		problem(t, set(tok.Secret), 403, "forbidden")

		for _, k := range []string{"semantic_search", "search_log"} {
			body := map[string]any{"name": "new", "config": map[string]any{k: true}}
			problem(t, e.do("POST", "/databases", tok.Secret, body, "Idempotency-Key", key()), 403, "forbidden")
		}

		if r := set(u.Token); r.Status != 202 {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	}
}

func TestTheSearchLogIsForAdministratorsToTurnOnAndForgetsWhenOff(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	other := e.verifiedUser("b@example.com")
	id, _ := e.createDB(u.Token, "docs")
	get := func(token, query string) resp { return e.do("GET", "/databases/"+id+"/searches"+query, token, nil) }
	set := func(token string, on bool) resp {
		_, etag := e.getDB(u.Token, id)
		return e.do("PATCH", "/databases/"+id, token, map[string]any{"config": map[string]any{"search_log": on}}, "If-Match", etag, "Idempotency-Key", key())
	}
	add := func() {
		day := e.now().Format("2006-01-02")
		row := func(words string, n, empty int64) store.SearchRow {
			return store.SearchRow{OrgID: u.OrgID, DatabaseID: ids.DatabaseID(id), Day: day, Words: words, Searches: n, Empty: empty}
		}

		if err := e.store.AddSearches(context.Background(), []store.SearchRow{row("deploy", 9, 0), row("vpn", 3, 3)}); err != nil {
			t.Fatal(err)
		}
	}

	w := e.do("POST", "/tokens", u.Token, map[string]any{"name": "ci", "scopes": []string{"db:read", "db:write"}})
	var tok struct {
		Secret string `json:"secret"`
	}
	w.decode(t, &tok)
	problem(t, set(tok.Secret, true), 403, "forbidden")

	var rep gen.SearchReport

	add()
	get(u.Token, "").decode(t, &rep)

	if rep.Enabled || len(rep.Items) != 0 {
		t.Fatalf("off by default: %+v", rep)
	}

	if r := set(u.Token, true); r.Status != 202 {
		t.Fatalf("on: %d %s", r.Status, r.Body)
	}

	add()
	get(tok.Secret, "").decode(t, &rep)

	if !rep.Enabled || len(rep.Items) != 2 || rep.Items[0].Query != "deploy" || rep.Items[0].Searches != 9 {
		t.Fatalf("%+v", rep)
	}

	get(u.Token, "?empty=true").decode(t, &rep)

	if len(rep.Items) != 1 || rep.Items[0].Query != "vpn" || rep.Items[0].Empty != 3 {
		t.Fatalf("found nothing: %+v", rep)
	}

	problem(t, get(other.Token, ""), 404, "not-found")
	problem(t, get(u.Token, "?from=2026-02-02&to=2026-02-01"), 422, "invalid-request")

	// Turning it off deletes what was kept: turning it on again starts from nothing.
	for _, on := range []bool{false, true} {
		if r := set(u.Token, on); r.Status != 202 {
			t.Fatalf("%v: %d %s", on, r.Status, r.Body)
		}
	}

	get(u.Token, "").decode(t, &rep)

	if len(rep.Items) != 0 {
		t.Fatalf("kept after it was turned off: %+v", rep)
	}
}
