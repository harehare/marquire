package handler_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
)

func TestWebhookLifecycle(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("owner@example.com")
	base := "/orgs/" + string(u.OrgID) + "/webhooks"

	r := e.do("POST", string(base), u.Token, map[string]any{"url": "https://hooks.example.com/marquire?key=topsecret", "events": []string{"operation.failed", "operation.failed", "member.joined"}, "description": "ops"})
	if r.Status != 201 {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var created gen.WebhookCreated
	r.decode(t, &created)

	if !strings.HasPrefix(created.Secret, "whsec_") || created.Webhook.Url != "https://hooks.example.com/marquire?key=topsecret" || len(created.Webhook.Events) != 2 || !created.Webhook.Enabled {
		t.Fatalf("%+v", created)
	}
	id := created.Webhook.Id

	// The secret is shown once: no read returns it.
	for _, p := range []string{string(base), base + "/" + id} {
		if r := e.do("GET", p, u.Token, nil); r.Status != 200 || strings.Contains(string(r.Body), created.Secret) || strings.Contains(string(r.Body), `"secret"`) {
			t.Fatalf("%s leaks the secret: %s", p, r.Body)
		}
	}
	// The audit log names the host, never the URL's path or query, which may hold a secret.
	log := e.do("GET", "/orgs/"+string(u.OrgID)+"/audit-log?action=webhook.", u.Token, nil)
	if !strings.Contains(string(log.Body), "hooks.example.com") || strings.Contains(string(log.Body), "topsecret") {
		t.Fatalf("audit: %s", log.Body)
	}

	var upd gen.Webhook
	e.do("PATCH", base+"/"+id, u.Token, map[string]any{"enabled": false, "events": []string{"*"}, "description": "paused"}).decode(t, &upd)

	if upd.Enabled || upd.Description != "paused" || len(upd.Events) != 1 || upd.Events[0] != "*" || upd.Url != created.Webhook.Url {
		t.Fatalf("%+v", upd)
	}

	// A test event is queued whatever the subscription is, and shows up in the deliveries.
	r = e.do("POST", base+"/"+id+"/test", u.Token, nil)
	if r.Status != 202 {
		t.Fatalf("test: %d %s", r.Status, r.Body)
	}
	var d gen.WebhookDelivery
	r.decode(t, &d)

	if d.EventType != "webhook.test" || d.State != "pending" || d.NextAttemptTime == nil {
		t.Fatalf("%+v", d)
	}
	var list gen.WebhookDeliveryList
	e.do("GET", base+"/"+id+"/deliveries", u.Token, nil).decode(t, &list)

	if len(list.Items) != 1 || list.Items[0].Id != d.Id {
		t.Fatalf("%+v", list)
	}

	if r := e.do("DELETE", base+"/"+id, u.Token, nil); r.Status != 204 {
		t.Fatalf("delete: %d", r.Status)
	}
	problem(t, e.do("GET", base+"/"+id, u.Token, nil), 404, "not-found")
	problem(t, e.do("GET", base+"/"+id+"/deliveries", u.Token, nil), 404, "not-found")
	problem(t, e.do("DELETE", base+"/"+id, u.Token, nil), 404, "not-found")
}

func TestWebhookValidation(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("owner@example.com")

	base := "/orgs/" + string(u.OrgID) + "/webhooks"
	for _, url := range []string{"http://hooks.example.com", "https://localhost/x", "https://127.0.0.1/x", "https://169.254.169.254/latest", "https://10.1.2.3/x", "https://user:pw@hooks.example.com", "ftp://x.example.com", "not a url"} {
		p := problem(t, e.do("POST", string(base), u.Token, map[string]any{"url": url, "events": []string{"*"}}), 422, "invalid-request")
		if p.Errors == nil || (*p.Errors)[0].Field != "url" {
			t.Errorf("%s: %+v", url, p.Errors)
		}
	}

	if r := e.do("POST", string(base), u.Token, map[string]any{"url": "https://hooks.example.com", "events": []string{"*"}}); r.Status != 201 {
		t.Fatalf("a public https URL should be accepted: %d %s", r.Status, r.Body)
	}
}

func TestWebhookEventsAreChecked(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("owner@example.com")
	base := "/orgs/" + string(u.OrgID) + "/webhooks"
	problem(t, e.do("POST", string(base), u.Token, map[string]any{"url": "https://hooks.example.com", "events": []string{"database.exploded"}}), 400, "bad-request")
	problem(t, e.do("POST", string(base), u.Token, map[string]any{"url": "https://hooks.example.com", "events": []string{}}), 400, "bad-request")
	problem(t, e.do("POST", string(base), u.Token, map[string]any{"url": "https://hooks.example.com"}), 400, "bad-request")
}

func TestWebhookPermissionsIsolationAndQuota(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	member := e.verifiedUser("member@example.com")
	rival := e.verifiedUser("rival@example.com")
	e.join(owner, member, "member@example.com", "member")
	var mres gen.AuthResult
	e.do("POST", "/login", "", map[string]any{"email": member.Email, "password": testPassword, "org_id": owner.OrgID}).decode(t, &mres)
	base := "/orgs/" + string(owner.OrgID) + "/webhooks"
	body := map[string]any{"url": "https://hooks.example.com", "events": []string{"*"}}

	problem(t, e.do("POST", string(base), mres.Token.Secret, body), 403, "forbidden")
	problem(t, e.do("GET", string(base), mres.Token.Secret, nil), 403, "forbidden")
	problem(t, e.do("GET", string(base), rival.Token, nil), 404, "not-found")
	problem(t, e.do("POST", string(base), rival.Token, body), 404, "not-found")

	var made gen.WebhookCreated
	e.do("POST", string(base), owner.Token, body).decode(t, &made)
	// Another organization's admin addresses it through their own org id and still finds nothing.
	rbase := "/orgs/" + string(rival.OrgID) + "/webhooks/" + made.Webhook.Id
	problem(t, e.do("GET", rbase, rival.Token, nil), 404, "not-found")
	problem(t, e.do("DELETE", rbase, rival.Token, nil), 404, "not-found")
	problem(t, e.do("POST", rbase+"/test", rival.Token, nil), 404, "not-found")

	for i := 1; i < 10; i++ {
		if r := e.do("POST", string(base), owner.Token, map[string]any{"url": fmt.Sprintf("https://h%d.example.com", i), "events": []string{"*"}}); r.Status != 201 {
			t.Fatalf("hook %d: %d %s", i, r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", string(base), owner.Token, body), 403, "quota-exceeded")
}

// A member joining is queued as an event for the organization's subscribers.
func TestMemberJoinedIsQueuedForSubscribers(t *testing.T) {
	e := newEnv(t)
	owner := e.verifiedUser("owner@example.com")
	guest := e.verifiedUser("guest@example.com")
	base := "/orgs/" + string(owner.OrgID) + "/webhooks"
	var made gen.WebhookCreated
	e.do("POST", string(base), owner.Token, map[string]any{"url": "https://hooks.example.com", "events": []string{"member.joined"}}).decode(t, &made)
	e.join(owner, guest, "guest@example.com", "admin")
	var list gen.WebhookDeliveryList
	e.do("GET", base+"/"+made.Webhook.Id+"/deliveries", owner.Token, nil).decode(t, &list)

	if len(list.Items) != 1 || list.Items[0].EventType != "member.joined" {
		t.Fatalf("%+v", list)
	}
}
