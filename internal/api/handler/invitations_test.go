package handler_test

import (
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
)

func TestInvitationFlow(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	invites := "/orgs/" + string(owner.OrgID) + "/invitations"

	// Inviting an address with no account works and reveals nothing about accounts.
	r := e.do("POST", string(invites), owner.Token, map[string]any{"email": "New@Example.com", "role": "member"})
	if r.Status != 201 {
		t.Fatalf("invite: %d %s", r.Status, r.Body)
	}
	var inv gen.Invitation
	r.decode(t, &inv)

	if inv.Email != "new@example.com" || inv.Role != "member" || inv.OrgId != string(owner.OrgID) {
		t.Fatalf("%+v", inv)
	}

	if strings.Contains(string(r.Body), e.mailToken("new@example.com")) {
		t.Fatal("the secret is in the API response")
	}

	m, _ := e.mail.Last("new@example.com")
	if !strings.Contains(m.Body, "owner@example.com") || !strings.Contains(m.Subject, "invited") {
		t.Fatalf("mail: %+v", m)
	}

	var list gen.InvitationList
	e.do("GET", string(invites), owner.Token, nil).decode(t, &list)

	if len(list.Items) != 1 || list.Items[0].Id != inv.Id {
		t.Fatalf("list: %+v", list)
	}

	// The invitee signs up, verifies and accepts.
	invitee := e.signup("new@example.com")
	invMail := inviteToken(e, "new@example.com")
	// Unverified: refused, and the invitation stays pending.
	problem(t, e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": invMail}), 403, "email-not-verified")
	e.verify(invitee)

	r = e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": invMail})
	if r.Status != 200 {
		t.Fatalf("accept: %d %s", r.Status, r.Body)
	}
	var org gen.Org
	r.decode(t, &org)

	if org.Id != string(owner.OrgID) || org.Role == nil || *org.Role != "member" {
		t.Fatalf("org = %+v", org)
	}
	// Single use, and no longer listed.
	problem(t, e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": invMail}), 400, "invalid-token")
	e.do("GET", string(invites), owner.Token, nil).decode(t, &list)

	if len(list.Items) != 0 {
		t.Fatalf("accepted invitation still listed: %+v", list)
	}
	var members gen.MemberList
	e.do("GET", "/orgs/"+string(owner.OrgID)+"/members", owner.Token, nil).decode(t, &members)

	if len(members.Items) != 2 {
		t.Fatalf("members: %+v", members)
	}

	if a := e.auditActions(); !strings.Contains(a, "invitation.create") || !strings.Contains(a, "invitation.accept") {
		t.Fatalf("audit: %s", a)
	}
}

func inviteToken(e *env, to string) string {
	var tok string

	for _, mm := range e.mail.Messages() {
		if mm.To == to && strings.Contains(mm.Subject, "invited") {
			tok = verifyToken.FindStringSubmatch(mm.Body)[1]
		}
	}

	return tok
}

func TestInvitationIsBoundToTheAddress(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	other := e.verifiedUser("other@example.com")
	e.do("POST", "/orgs/"+string(owner.OrgID)+"/invitations", owner.Token, map[string]any{"email": "intended@example.com", "role": "admin"})
	tok := inviteToken(e, "intended@example.com")

	// Someone else who got hold of the token cannot use it, and it is not used up.
	problem(t, e.do("POST", "/invitations/accept", other.Token, map[string]string{"token": tok}), 403, "forbidden")

	intended := e.verifiedUser("intended@example.com")
	if r := e.do("POST", "/invitations/accept", intended.Token, map[string]string{"token": tok}); r.Status != 200 {
		t.Fatalf("intended accept: %d %s", r.Status, r.Body)
	}
}

func TestInvitationRevokeReplaceAndExpire(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	invitee := e.verifiedUser("a@example.com")
	invites := "/orgs/" + string(owner.OrgID) + "/invitations"

	var inv gen.Invitation
	e.do("POST", string(invites), owner.Token, map[string]any{"email": "a@example.com", "role": "member"}).decode(t, &inv)

	first := inviteToken(e, "a@example.com")
	if r := e.do("DELETE", invites+"/"+inv.Id, owner.Token, nil); r.Status != 204 {
		t.Fatalf("revoke: %d", r.Status)
	}
	problem(t, e.do("DELETE", invites+"/"+inv.Id, owner.Token, nil), 404, "not-found")
	problem(t, e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": first}), 400, "invalid-token")

	// Inviting again replaces a pending invitation: only the newest token works.
	e.do("POST", string(invites), owner.Token, map[string]any{"email": "a@example.com", "role": "member"})
	old := inviteToken(e, "a@example.com")
	e.advance(time.Second)
	e.do("POST", string(invites), owner.Token, map[string]any{"email": "a@example.com", "role": "admin"})
	var list gen.InvitationList
	e.do("GET", string(invites), owner.Token, nil).decode(t, &list)

	if len(list.Items) != 1 || list.Items[0].Role != "admin" {
		t.Fatalf("list: %+v", list)
	}
	var newest string

	for _, mm := range e.mail.Messages() {
		if mm.To == "a@example.com" && strings.Contains(mm.Subject, "invited") {
			newest = verifyToken.FindStringSubmatch(mm.Body)[1]
		}
	}

	if newest == old {
		t.Fatal("expected a new token")
	}
	problem(t, e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": old}), 400, "invalid-token")

	// An expired invitation cannot be accepted.
	e.advance(8 * 24 * time.Hour)
	problem(t, e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": newest}), 400, "invalid-token")
}

func TestInvitationPermissionsAndIsolation(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	member := e.verifiedUser("member@example.com")
	e.join(owner, member, "member@example.com", "member")
	var mres gen.AuthResult
	e.do("POST", "/login", "", map[string]any{"email": member.Email, "password": testPassword, "org_id": owner.OrgID}).decode(t, &mres)
	mt := mres.Token.Secret
	invites := "/orgs/" + string(owner.OrgID) + "/invitations"

	problem(t, e.do("GET", string(invites), mt, nil), 403, "forbidden")
	problem(t, e.do("POST", string(invites), mt, map[string]any{"email": "x@example.com", "role": "member"}), 403, "forbidden")
	problem(t, e.do("POST", string(invites), owner.Token, map[string]any{"email": "bad", "role": "member"}), 400, "bad-request")

	// Another organization's admin cannot see or revoke these invitations.
	rival := e.verifiedUser("rival@example.com")
	var inv gen.Invitation
	e.do("POST", string(invites), owner.Token, map[string]any{"email": "x@example.com", "role": "member"}).decode(t, &inv)
	problem(t, e.do("GET", string(invites), rival.Token, nil), 404, "not-found")
	problem(t, e.do("DELETE", "/orgs/"+string(rival.OrgID)+"/invitations/"+inv.Id, rival.Token, nil), 404, "not-found")
}

func TestInvitationQuota(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	invites := "/orgs/" + string(owner.OrgID) + "/invitations"
	a := e.verifiedUser("a@example.com")
	b := e.verifiedUser("b@example.com")
	e.join(owner, a, "a@example.com", "member")
	e.join(owner, b, "b@example.com", "member")
	// The free plan holds three members: another invitation is refused up front.
	problem(t, e.do("POST", string(invites), owner.Token, map[string]any{"email": "c@example.com", "role": "member"}), 403, "quota-exceeded")
}

func TestInvitationsAreRateLimitedPerOrganization(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")

	invites := "/orgs/" + string(owner.OrgID) + "/invitations"
	for i := 0; i < 20; i++ {
		// The same address each time: each call replaces the last, and each one sends mail.
		if r := e.do("POST", string(invites), owner.Token, map[string]any{"email": "x@example.com", "role": "member"}); r.Status != 201 {
			t.Fatalf("invite %d: %d %s", i, r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", string(invites), owner.Token, map[string]any{"email": "x@example.com", "role": "member"}), 429, "too-many-requests")
}

func TestAuditLogIsForTheOrganizationsAdmins(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	member := e.verifiedUser("member@example.com")
	rival := e.verifiedUser("rival@example.com")
	e.join(owner, member, "member@example.com", "member")
	e.do("POST", "/tokens", owner.Token, map[string]any{"name": "ci", "scopes": []string{"db:read"}})
	base := "/orgs/" + string(owner.OrgID) + "/audit-log"

	var all gen.AuditEventList
	e.do("GET", string(base), owner.Token, nil).decode(t, &all)

	if len(all.Items) < 3 {
		t.Fatalf("events: %+v", all.Items)
	}
	// Newest first, and every event is this organization's own.
	for i := 1; i < len(all.Items); i++ {
		if all.Items[i].Seq >= all.Items[i-1].Seq {
			t.Fatalf("not newest first: %+v", all.Items)
		}
	}

	if all.Items[0].Action != "token.create" {
		t.Fatalf("newest = %+v", all.Items[0])
	}

	for _, ev := range all.Items {
		if strings.Contains(ev.Target, string(rival.OrgID)) || ev.Actor == rival.ID {
			t.Fatalf("another organization's event: %+v", ev)
		}
	}

	// Filter by action prefix. The underscore is not a wildcard.
	var inv gen.AuditEventList
	e.do("GET", string(base+"?action=invitation."), owner.Token, nil).decode(t, &inv)

	if len(inv.Items) != 2 || inv.Items[0].Action != "invitation.accept" || inv.Items[1].Action != "invitation.create" {
		t.Fatalf("invitation events: %+v", inv.Items)
	}
	var none gen.AuditEventList
	e.do("GET", string(base+"?action=invitation_"), owner.Token, nil).decode(t, &none)

	if len(none.Items) != 0 {
		t.Fatalf("underscore matched: %+v", none.Items)
	}
	problem(t, e.do("GET", string(base+"?action=DROP%20TABLE"), owner.Token, nil), 400, "bad-request")

	// Paging walks the whole log once.
	var seen []int64
	token := ""

	for {
		var page gen.AuditEventList

		url := base + "?page_size=2"
		if token != "" {
			url += "&page_token=" + token
		}
		e.do("GET", string(url), owner.Token, nil).decode(t, &page)

		for _, ev := range page.Items {
			seen = append(seen, ev.Seq)
		}

		if page.NextPageToken == nil {
			break
		}
		token = *page.NextPageToken
	}

	if len(seen) != len(all.Items) {
		t.Fatalf("paged %d events, want %d", len(seen), len(all.Items))
	}
	problem(t, e.do("GET", string(base+"?page_token=!!"), owner.Token, nil), 422, "invalid-request")

	// Members and other organizations' admins are refused.
	var mres gen.AuthResult
	e.do("POST", "/login", "", map[string]any{"email": member.Email, "password": testPassword, "org_id": owner.OrgID}).decode(t, &mres)
	problem(t, e.do("GET", string(base), mres.Token.Secret, nil), 403, "forbidden")
	problem(t, e.do("GET", string(base), rival.Token, nil), 404, "not-found")
}

func TestTheInvitationMailLinksToTheConsole(t *testing.T) {
	e := newEnv(t, func(c *handler.Config) { c.PublicURL = "https://marquire.example.com/" })
	owner := e.verifiedUser("owner@example.com")
	e.do("POST", "/orgs/"+string(owner.OrgID)+"/invitations", owner.Token, map[string]any{"email": "new@example.com", "role": "admin"})

	token := inviteToken(e, "new@example.com")
	if m, _ := e.mail.Last("new@example.com"); !strings.Contains(m.Body, "https://marquire.example.com/invite#"+token+"\n") {
		t.Fatalf("mail: %s", m.Body)
	}

	// Anyone holding the token sees what it is for, and looking does not use it.
	for range 2 {
		var p gen.InvitationPreview
		e.do("POST", "/invitations/preview", "", map[string]string{"token": token}).decode(t, &p)

		if p.Email != "new@example.com" || p.Role != "admin" || p.OrgName == "" || p.InvitedBy == nil || *p.InvitedBy != "owner@example.com" {
			t.Fatalf("%+v", p)
		}
	}
	problem(t, e.do("POST", "/invitations/preview", "", map[string]string{"token": "nope"}), 400, "invalid-token")

	invitee := e.verifiedUser("new@example.com")
	if r := e.do("POST", "/invitations/accept", invitee.Token, map[string]string{"token": token}); r.Status != 200 {
		t.Fatalf("accept: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("POST", "/invitations/preview", "", map[string]string{"token": token}), 400, "invalid-token")
}
