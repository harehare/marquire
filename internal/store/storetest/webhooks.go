package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func usageAlertCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"queries are summed per organization over a range of days": func(t *testing.T, s store.Store) {
			o1, _ := newOrg(t, s, "one")
			o2, _ := newOrg(t, s, "two")

			d1, d2, d3 := newDatabase(t, s, o1.ID, "d1", base), newDatabase(t, s, o1.ID, "d2", base), newDatabase(t, s, o2.ID, "d3", base)
			if err := s.AddUsage(ctx, []store.UsageRow{
				{OrgID: o1.ID, DatabaseID: d1.ID, Day: "2026-03-01", Queries: 5},
				{OrgID: o1.ID, DatabaseID: d2.ID, Day: "2026-03-02", Queries: 7},
				{OrgID: o1.ID, DatabaseID: d1.ID, Day: "2026-02-28", Queries: 100},
				{OrgID: o2.ID, DatabaseID: d3.ID, Day: "2026-03-02", Queries: 0, Errors: 1},
			}); err != nil {
				t.Fatal(err)
			}

			got, err := s.QueriesByOrg(ctx, "2026-03-01", "2026-03-31")
			if err != nil || len(got) != 1 || got[0].OrgID != o1.ID || got[0].Queries != 12 || got[0].Plan != o1.Plan {
				t.Fatalf("%+v %v", got, err)
			}
		},
		"a usage alert is claimed once per organization, month and threshold": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "acme")

			first, err := s.ClaimUsageAlert(ctx, o.ID, "2026-03", 80, base)
			if err != nil || !first {
				t.Fatalf("%v %v", first, err)
			}

			if again, _ := s.ClaimUsageAlert(ctx, o.ID, "2026-03", 80, base); again {
				t.Fatal("claimed twice")
			}

			for _, c := range []struct {
				m  string
				th int
			}{{"2026-03", 100}, {"2026-04", 80}} {
				if ok, _ := s.ClaimUsageAlert(ctx, o.ID, c.m, c.th, base); !ok {
					t.Fatalf("%v should be a new claim", c)
				}
			}
		},
	}
}

func webhookCases() map[string]func(*testing.T, store.Store) {
	hook := func(org store.Org, user store.User, url string, events ...string) store.Webhook {
		return store.Webhook{ID: ids.New(), OrgID: org.ID, URL: url, Events: events, Secret: "sealed", Enabled: true, CreatedBy: user.ID, CreatedAt: base}
	}
	delivery := func(w store.Webhook, at time.Time) store.Delivery {
		return store.Delivery{ID: ids.New(), WebhookID: w.ID, OrgID: w.OrgID, EventID: ids.New(), EventType: "operation.succeeded", Payload: `{"x":1}`, State: "pending", NextAttemptAt: at, CreatedAt: at}
	}

	return map[string]func(*testing.T, store.Store){
		"webhooks are created, read, updated and listed within their organization": func(t *testing.T, s store.Store) {
			o1, u1 := newOrg(t, s, "one")
			o2, u2 := newOrg(t, s, "two")

			w := hook(o1, u1, "https://example.com/a", "operation.failed", "member.joined")
			if err := s.CreateWebhook(ctx, w); err != nil {
				t.Fatal(err)
			}

			if err := s.CreateWebhook(ctx, hook(o2, u2, "https://example.com/b", "*")); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetWebhook(ctx, o1.ID, w.ID)
			if err != nil || got.URL != w.URL || len(got.Events) != 2 || got.Events[1] != "member.joined" || !got.Enabled || got.Secret != "sealed" {
				t.Fatalf("%+v %v", got, err)
			}
			_, err = s.GetWebhook(ctx, o2.ID, w.ID)
			is(t, err, store.ErrNotFound)

			w.URL, w.Enabled, w.Events, w.Description = "https://example.com/new", false, []string{"*"}, "ci"
			if err := s.UpdateWebhook(ctx, w); err != nil {
				t.Fatal(err)
			}

			got, _ = s.GetWebhook(ctx, o1.ID, w.ID)
			if got.URL != "https://example.com/new" || got.Enabled || got.Description != "ci" || got.Events[0] != "*" {
				t.Fatalf("%+v", got)
			}
			w.OrgID = o2.ID
			is(t, s.UpdateWebhook(ctx, w), store.ErrNotFound)

			if n, _ := s.CountWebhooks(ctx, o1.ID); n != 1 {
				t.Fatalf("count = %d", n)
			}

			list, _, err := s.ListWebhooks(ctx, o1.ID, store.Page{Size: 10})
			if err != nil || len(list) != 1 {
				t.Fatalf("%+v %v", list, err)
			}

			if en, _ := s.ListEnabledWebhooks(ctx, o1.ID); len(en) != 0 {
				t.Fatalf("a disabled webhook is listed as enabled: %+v", en)
			}
		},
		"deleting a webhook removes its deliveries": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			w := hook(o, u, "https://example.com/a", "*")
			_ = s.CreateWebhook(ctx, w)
			_ = s.CreateDelivery(ctx, delivery(w, base))
			is(t, s.DeleteWebhook(ctx, "other-org", w.ID), store.ErrNotFound)

			if err := s.DeleteWebhook(ctx, o.ID, w.ID); err != nil {
				t.Fatal(err)
			}

			due, err := s.ClaimDeliveries(ctx, base.Add(time.Hour), time.Minute, 10)
			if err != nil || len(due) != 0 {
				t.Fatalf("%+v %v", due, err)
			}
		},
		"a claimed delivery is not claimed again until its lease ends, and a finished one never is": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			w := hook(o, u, "https://example.com/a", "*")
			_ = s.CreateWebhook(ctx, w)
			d := delivery(w, base)
			_ = s.CreateDelivery(ctx, d)
			future := delivery(w, base.Add(time.Hour))
			_ = s.CreateDelivery(ctx, future)

			got, err := s.ClaimDeliveries(ctx, base, time.Minute, 10)
			if err != nil || len(got) != 1 || got[0].ID != d.ID || got[0].Payload != `{"x":1}` {
				t.Fatalf("%+v %v", got, err)
			}

			if again, _ := s.ClaimDeliveries(ctx, base.Add(30*time.Second), time.Minute, 10); len(again) != 0 {
				t.Fatalf("claimed twice: %+v", again)
			}

			if again, _ := s.ClaimDeliveries(ctx, base.Add(2*time.Minute), time.Minute, 10); len(again) != 1 {
				t.Fatalf("a lapsed lease should be claimable: %+v", again)
			}
			done := base.Add(3 * time.Minute)

			d.State, d.Attempts, d.LastStatus, d.DeliveredAt, d.NextAttemptAt = "succeeded", 1, 200, &done, done
			if err := s.FinishDelivery(ctx, d); err != nil {
				t.Fatal(err)
			}

			if again, _ := s.ClaimDeliveries(ctx, base.Add(24*time.Hour), time.Minute, 10); len(again) != 1 || again[0].ID != future.ID {
				t.Fatalf("a finished delivery was claimed: %+v", again)
			}
		},
		"deliveries list newest first and finished old ones are removed": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			w := hook(o, u, "https://example.com/a", "*")
			_ = s.CreateWebhook(ctx, w)
			var ids []string

			for i := 0; i < 3; i++ {
				d := delivery(w, base.Add(time.Duration(i)*time.Second))
				if err := s.CreateDelivery(ctx, d); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, d.ID)
				time.Sleep(2 * time.Millisecond) // UUIDv7 ids order by time
			}

			p1, next, err := s.ListDeliveries(ctx, o.ID, w.ID, store.Page{Size: 2})
			if err != nil || len(p1) != 2 || next == nil || p1[0].ID != ids[2] || p1[1].ID != ids[1] {
				t.Fatalf("%+v %v %v", p1, next, err)
			}

			p2, next, err := s.ListDeliveries(ctx, o.ID, w.ID, store.Page{Size: 2, After: next})
			if err != nil || len(p2) != 1 || next != nil || p2[0].ID != ids[0] {
				t.Fatalf("%+v %v %v", p2, next, err)
			}
			old, _ := s.ClaimDeliveries(ctx, base.Add(time.Hour), time.Minute, 1)

			old[0].State = "failed"
			if err := s.FinishDelivery(ctx, old[0]); err != nil {
				t.Fatal(err)
			}

			n, err := s.DeleteOldDeliveries(ctx, base.Add(time.Hour))
			if err != nil || n != 1 {
				t.Fatalf("%d %v", n, err)
			}

			if rest, _, _ := s.ListDeliveries(ctx, o.ID, w.ID, store.Page{Size: 10}); len(rest) != 2 {
				t.Fatalf("pending deliveries must stay: %+v", rest)
			}
		},
	}
}
