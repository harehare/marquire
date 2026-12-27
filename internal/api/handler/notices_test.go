package handler_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/store"
)

// accessMail waits for n notices that who gets into an organization was changed.
func (e *env) accessMail(t *testing.T, n int) []mail.Message {
	t.Helper()

	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got := slices.DeleteFunc(e.mail.Messages(), func(m mail.Message) bool { return !strings.HasPrefix(m.Subject, "Access to the organization") })
		if len(got) >= n || time.Now().After(end) {
			if len(got) != n {
				t.Fatalf("%d notices, want %d: %+v", len(got), n, got)
			}

			return got
		}
	}
}

func TestOwnersAreMailedWhenWhoGetsInIsChanged(t *testing.T) {
	o := newOrgSSO(t)
	second := o.member(t, "second@example.com", store.RoleOwner)
	admin := o.member(t, "admin@example.com", store.RoleAdmin)
	o.member(t, "member@example.com", store.RoleMember)
	tok, url := o.session(t, admin, o.org), "/orgs/"+string(o.org)

	n := 0
	change := func(method, path string, body any, want ...string) {
		t.Helper()

		if r := o.do(method, url+path, tok, body); r.Status >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, r.Status, r.Body)
		}
		n += 2
		to := map[string]bool{}

		for _, m := range o.accessMail(t, n)[n-2:] {
			to[m.To] = true

			for _, w := range append(want, "admin@example.com", "192.0.2.1") {
				if !strings.Contains(m.Body, w) {
					t.Errorf("%s %s: no %q in %q", method, path, w, m.Body)
				}
			}

			if strings.Contains(m.Body, "the-secret") {
				t.Errorf("the client secret was mailed: %q", m.Body)
			}
		}

		if !to[o.owner.Email] || !to[second.Email] {
			t.Errorf("%s %s: mailed %v", method, path, to)
		}
	}
	same := func(method, path string, body any) {
		t.Helper()

		if r := o.do(method, url+path, tok, body); r.Status >= 300 {
			t.Fatalf("%s %s again: %d %s", method, path, r.Status, r.Body)
		}
	}

	change("PUT", "/sso", map[string]any{"issuer": o.idp.URL, "client_id": "marquire", "client_secret": "the-secret"}, o.idp.URL)
	same("PUT", "/sso", map[string]any{"issuer": o.idp.URL, "client_id": "marquire"})
	same("PUT", "/sso/requirement", map[string]any{"required": false})
	change("PUT", "/sso", map[string]any{"issuer": o.idp.URL, "client_id": "other"}, `"other"`)

	if err := o.store.SetOrgRequireSSO(t.Context(), o.org, true); err != nil {
		t.Fatal(err)
	}
	tok = o.owner.Token // an API token made by signing up; owners are not held to the requirement

	if r := o.do("PUT", url+"/sso/requirement", tok, map[string]any{"required": false}); r.Status != 200 {
		t.Fatalf("requirement: %d %s", r.Status, r.Body)
	}
	n += 2

	if m := o.accessMail(t, n)[n-1]; !strings.Contains(m.Body, "Single sign-on is now not required") || !strings.Contains(m.Body, "owner@example.com (with an API token)") {
		t.Errorf("requirement: %q", m.Body)
	}

	tok = o.session(t, admin, o.org)
	change("DELETE", "/sso", nil, "removed")
	change("PUT", "/ip-allowlist", map[string]any{"cidrs": []string{"192.0.2.0/24"}}, "Before: any address", "192.0.2.0/24")
	same("PUT", "/ip-allowlist", map[string]any{"cidrs": []string{"192.0.2.0/24"}})
	same("PUT", "/mfa-requirement", map[string]any{"required": false})

	// Whoever requires a second factor has one.
	var setup gen.TotpSetup
	o.do("POST", "/mfa/totp/setup", tok, nil).decode(t, &setup)

	if r := o.do("POST", "/mfa/totp/confirm", tok, map[string]string{"code": o.totp(setup.Secret)}); r.Status != 200 {
		t.Fatalf("mfa on: %d %s", r.Status, r.Body)
	}
	change("PUT", "/mfa-requirement", map[string]any{"required": true}, "authentication is now required")
	change("PUT", "/mfa-requirement", map[string]any{"required": false}, "authentication is now not required")

	// Nothing that changed nothing was mailed late.
	time.Sleep(50 * time.Millisecond)
	o.accessMail(t, n)
}

func TestTheMemberIsMailedAboutTheirRole(t *testing.T) {
	o := newOrgSSO(t)
	second := o.member(t, "second@example.com", store.RoleOwner)
	role := func(to string) {
		t.Helper()

		if r := o.do("PATCH", "/orgs/"+string(o.org)+"/members/"+second.ID, o.owner.Token, map[string]string{"role": to}); r.Status != 200 {
			t.Fatalf("role: %d %s", r.Status, r.Body)
		}
	}

	// Someone who is no owner any more must still learn of it.
	role("member")
	got := o.accessMail(t, 2)

	if !slices.ContainsFunc(got, func(m mail.Message) bool {
		return m.To == second.Email && strings.Contains(m.Body, "second@example.com was changed from owner to member")
	}) {
		t.Fatalf("not told: %+v", got)
	}
	role("member")
	time.Sleep(50 * time.Millisecond)
	o.accessMail(t, 2)
}

func TestSomeoneRemovedIsMailedAndSoAreTheOwners(t *testing.T) {
	o := newOrgSSO(t)
	second := o.member(t, "second@example.com", store.RoleOwner)
	leaver := o.member(t, "leaver@example.com", store.RoleMember)
	remove := func(tok, id string) {
		t.Helper()

		if r := o.do("DELETE", "/orgs/"+string(o.org)+"/members/"+id, tok, nil); r.Status != 204 {
			t.Fatalf("remove: %d %s", r.Status, r.Body)
		}
	}

	remove(o.owner.Token, second.ID)
	to := map[string]bool{}

	for _, m := range o.accessMail(t, 2) {
		to[m.To] = true

		if !strings.Contains(m.Body, "second@example.com (owner) was removed") || !strings.Contains(m.Body, "owner@example.com") {
			t.Errorf("body: %q", m.Body)
		}
	}

	if !to[second.Email] || !to[o.owner.Email] {
		t.Errorf("mailed %v", to)
	}

	remove(o.session(t, leaver, o.org), leaver.ID)
	time.Sleep(50 * time.Millisecond)
	o.accessMail(t, 2)
}

func TestAnUnconfirmedAddressIsNotMailedAboutAccess(t *testing.T) {
	o := newOrgSSO(t)
	stranger := o.signup("stranger@example.com")

	if err := o.store.CreateMembership(t.Context(), store.Membership{OrgID: o.org, UserID: stranger.ID, Role: store.RoleOwner, CreatedAt: o.now()}); err != nil {
		t.Fatal(err)
	}

	if r := o.do("PUT", "/orgs/"+string(o.org)+"/ip-allowlist", o.owner.Token, map[string]any{"cidrs": []string{"192.0.2.0/24"}}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	o.accessMail(t, 1)
	time.Sleep(50 * time.Millisecond)

	if m := o.accessMail(t, 1)[0]; m.To != o.owner.Email {
		t.Errorf("mailed %s", m.To)
	}
}
