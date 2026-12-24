package handler_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/store"
)

type reviewed struct {
	e          *env
	src, br    store.Database
	owner, bob user
	// Sessions in the owner's organization, whose member is bob and admin is carol.
	ownerIn, bobIn, carolIn string
}

func reviewEnv(t *testing.T, opts ...func(*handler.Config)) reviewed {
	t.Helper()
	e := newEnv(t, opts...)
	v := reviewed{e: e, owner: e.verifiedUser("owner@example.com"), bob: e.verifiedUser("bob@example.com")}
	carol := e.verifiedUser("carol@example.com")
	e.join(v.owner, v.bob, "bob@example.com", "member")
	e.join(v.owner, carol, "carol@example.com", "admin")

	in := func(u user) string {
		r := e.do("POST", "/tokens", e.session(u), map[string]any{"name": "s", "kind": "session", "expires_in_days": 1, "org_id": string(v.owner.OrgID), "scopes": []string{"db:read", "db:write"}})
		if r.Status != 201 {
			t.Fatalf("session: %d %s", r.Status, r.Body)
		}
		var tok gen.TokenCreated
		r.decode(t, &tok)

		return tok.Secret
	}
	v.ownerIn, v.bobIn, v.carolIn = e.session(v.owner), in(v.bob), in(carol)
	v.src, v.br = cowPair(t, e, v.owner)
	v.require(t, false)

	return v
}

// require makes the source require review, as the job that applies a change of config leaves it.
func (v reviewed) require(t *testing.T, byAdmins bool) {
	t.Helper()

	d, err := v.e.store.GetDatabase(context.Background(), v.owner.OrgID, v.src.ID)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	d.Config.RequireReview, d.Config.ReviewByAdmins = &yes, &byAdmins
	d.Version++

	if err := v.e.store.UpdateDatabase(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

// refused wants a merge refused for want of an approval, and for nothing else.
func (v reviewed) refused(t *testing.T) {
	t.Helper()

	if p := problem(t, v.do("POST", "/merge", v.ownerIn, nil), 409, "conflict"); p.Detail == nil || !strings.Contains(*p.Detail, "requires review") {
		t.Fatalf("refused for another reason: %+v", p)
	}
}

func (v reviewed) do(method, path, token string, body any) resp {
	return v.e.do(method, "/databases/"+string(v.br.ID)+path, token, body, "Idempotency-Key", key())
}

func (v reviewed) get(t *testing.T) gen.Review {
	t.Helper()
	r := v.do("GET", "/review", v.ownerIn, nil)
	if r.Status != 200 {
		t.Fatalf("review: %d %s", r.Status, r.Body)
	}
	var out gen.Review
	r.decode(t, &out)

	return out
}

func (v reviewed) ask(t *testing.T, token string) {
	t.Helper()

	if r := v.do("POST", "/review", token, map[string]any{"title": "a title"}); r.Status != 201 {
		t.Fatalf("request: %d %s", r.Status, r.Body)
	}
}

func (v reviewed) approve(t *testing.T, token string) resp {
	t.Helper()
	return v.do("POST", "/review/approve", token, map[string]any{"revision": v.get(t).Revision})
}

func TestReviewByAdminsOnly(t *testing.T) {
	v := reviewEnv(t)
	v.ask(t, v.ownerIn)

	// A member may, until only admins may: what the member approved no longer counts.
	if r := v.approve(t, v.bobIn); r.Status != 200 || !v.get(t).Approved {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	v.require(t, true)

	if got := v.get(t); got.Approved || got.ApprovedBy != nil {
		t.Fatalf("still approved by a member: %+v", got)
	}
	v.refused(t)
	problem(t, v.approve(t, v.bobIn), 403, "forbidden")

	if r := v.approve(t, v.carolIn); r.Status != 200 {
		t.Fatalf("an admin: %d %s", r.Status, r.Body)
	}

	if r := v.do("POST", "/merge", v.bobIn, nil); r.Status != 202 {
		t.Fatalf("merge: %d %s", r.Status, r.Body)
	}
}

func TestAnApprovalEndsWithTheApproversPlace(t *testing.T) {
	for name, leave := range map[string]func(reviewed) error{
		"removed": func(v reviewed) error {
			return v.e.store.DeleteMembership(context.Background(), v.owner.OrgID, v.bob.ID)
		},
		"suspended": func(v reviewed) error {
			return v.e.store.SetUserSuspended(context.Background(), v.bob.ID, true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := reviewEnv(t)
			v.ask(t, v.ownerIn)

			if r := v.approve(t, v.bobIn); r.Status != 200 || !v.get(t).Approved {
				t.Fatalf("approve: %d %s", r.Status, r.Body)
			}

			if err := leave(v); err != nil {
				t.Fatal(err)
			}

			if v.get(t).Approved {
				t.Error("still approved")
			}
			v.refused(t)

			// Someone else can approve it in their place.
			if r := v.approve(t, v.carolIn); r.Status != 200 {
				t.Fatalf("again: %d %s", r.Status, r.Body)
			}

			if r := v.do("POST", "/merge", v.ownerIn, nil); r.Status != 202 {
				t.Fatalf("merge: %d %s", r.Status, r.Body)
			}
		})
	}
}

func TestClosingAReview(t *testing.T) {
	v := reviewEnv(t)
	problem(t, v.do("DELETE", "/review", v.ownerIn, nil), 404, "not-found")
	v.ask(t, v.ownerIn)
	problem(t, v.do("DELETE", "/review", v.bobIn, nil), 403, "forbidden") // neither asked nor runs the organization

	if r := v.do("DELETE", "/review", v.carolIn, nil); r.Status != 204 {
		t.Fatalf("an admin: %d %s", r.Status, r.Body)
	}
	v.ask(t, v.bobIn)

	if r := v.do("DELETE", "/review", v.bobIn, nil); r.Status != 204 {
		t.Fatalf("whoever asked: %d %s", r.Status, r.Body)
	}

	// Another organization's member learns nothing of it.
	v.ask(t, v.ownerIn)
	stranger := v.e.session(v.e.verifiedUser("stranger@example.com"))
	problem(t, v.do("GET", "/review", stranger, nil), 404, "not-found")
	problem(t, v.do("DELETE", "/review", stranger, nil), 404, "not-found")

	var list gen.ReviewList
	v.e.do("GET", "/reviews", stranger, nil).decode(t, &list)

	if len(list.Items) != 0 {
		t.Fatalf("a stranger sees %+v", list.Items)
	}
}

func TestReviewsAreAnnounced(t *testing.T) {
	v := reviewEnv(t)
	ctx := context.Background()
	hook := store.Webhook{ID: ids.New(), OrgID: v.owner.OrgID, URL: "https://hooks.example.com", Events: []string{"review.requested", "review.approved"}, Enabled: true, CreatedAt: v.e.now()}

	if err := v.e.store.CreateWebhook(ctx, hook); err != nil {
		t.Fatal(err)
	}
	v.require(t, true)
	v.ask(t, v.ownerIn)

	if r := v.approve(t, v.carolIn); r.Status != 200 {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}

	sent, _, err := v.e.store.ListDeliveries(ctx, v.owner.OrgID, hook.ID, store.Page{Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	var types []string

	for _, d := range sent {
		types = append(types, d.EventType)

		if !strings.Contains(d.Payload, `"branch":"pr-1"`) {
			t.Errorf("payload: %s", d.Payload)
		}
	}
	slices.Sort(types)

	if !slices.Equal(types, []string{"review.approved", "review.requested"}) {
		t.Fatalf("events: %v", types)
	}

	// Mail goes to those who could approve it: here an admin, not a member, nor whoever asked.
	about := func(to, subject string) bool {
		return slices.ContainsFunc(v.e.mail.Messages(), func(m mail.Message) bool { return m.To == to && strings.HasPrefix(m.Subject, subject) })
	}
	for end := time.Now().Add(5 * time.Second); !about("carol@example.com", "Review requested") || !about("owner@example.com", "Approved"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("mail: %+v", v.e.mail.Messages())
		}
	}

	if about("bob@example.com", "Review requested") || about("owner@example.com", "Review requested") {
		t.Fatal("mailed someone who cannot approve it")
	}
}

// What a workflow does is not the doing of the member who set its trust up.
func TestAWorkflowsChangesAreNobodys(t *testing.T) {
	e, g := ciEnv(t)
	u := e.verifiedUser("a@example.com")
	src, _ := cowPair(t, e, u)

	var trust gen.CiTrust
	e.do("POST", "/ci-trusts", u.Token, map[string]any{"repository": "octo/docs", "scopes": []string{"db:read", "db:write"}, "database_ids": []string{string(src.ID)}}).decode(t, &trust)

	var ci struct{ Secret string }
	e.do("POST", "/auth/github-actions", "", map[string]any{"trust_id": trust.Id, "id_token": g.token(t, e, nil)}).decode(t, &ci)

	for name, c := range map[string]struct{ token, want string }{"a workflow": {ci.Secret, ""}, "an API token": {u.Token, u.ID}} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Authorization", "Bearer "+c.token)

		who, ok := e.authn.Authenticate(httptest.NewRecorder(), r)
		if !ok || who.Author() != c.want {
			t.Errorf("%s: %v %q, want %q", name, ok, who.Author(), c.want)
		}
	}
}
