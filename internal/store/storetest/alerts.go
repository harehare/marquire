package storetest

import (
	"slices"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func alertCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"an alert opens once, resolves once, and each mail is claimed by one": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "acme")
			d := newDatabase(t, s, o.ID, "docs", base)
			a := store.Alert{OrgID: o.ID, Kind: store.AlertBackupFailed, DatabaseID: d.ID, Detail: "x", OpenedAt: base}
			want := func(what string, want bool) func(bool, error) {
				return func(got bool, err error) {
					t.Helper()

					if err != nil || got != want {
						t.Fatalf("%s: %v %v", what, got, err)
					}
				}
			}
			resolve := func() (bool, error) { return s.ResolveAlert(ctx, o.ID, a.Kind, d.ID, base.Add(time.Minute)) }

			want("resolve nothing", false)(resolve())
			want("open", true)(s.OpenAlert(ctx, a))
			want("open again", false)(s.OpenAlert(ctx, a))
			want("mail", true)(s.MarkAlertMailed(ctx, a))
			want("mail again", false)(s.MarkAlertMailed(ctx, a))
			want("resolve", true)(resolve())
			want("resolve again", false)(resolve())

			if open, err := s.ListAlerts(ctx, o.ID); err != nil || len(open) != 0 {
				t.Fatalf("%+v %v", open, err)
			}
			all, err := s.ListAllAlerts(ctx)
			if err != nil || len(all) != 1 || !all[0].Mailed || all[0].ResolvedAt == nil || !all[0].OpenedAt.Equal(base) {
				t.Fatalf("%+v %v", all, err)
			}

			// It came back before anyone was told it was over: the reader's row is stale.
			want("reopen", true)(s.OpenAlert(ctx, a))
			want("delete a stale one", false)(s.DeleteAlert(ctx, all[0]))
			all, _ = s.ListAllAlerts(ctx)
			want("delete", true)(s.DeleteAlert(ctx, all[0]))
			want("delete again", false)(s.DeleteAlert(ctx, all[0]))
		},
		"owners and admins are told of what they have not muted": func(t *testing.T, s store.Store) {
			o, owner := newOrg(t, s, "acme")

			for i, m := range []struct {
				email string
				role  store.Role
			}{{"admin@example.com", store.RoleAdmin}, {"member@example.com", store.RoleMember}} {
				u := newUser(t, s, m.email)
				if err := s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: u.ID, Role: m.role, CreatedAt: base.Add(time.Duration(i+1) * time.Second)}); err != nil {
					t.Fatal(err)
				}
			}
			told := func(topic store.Topic, want ...string) {
				t.Helper()

				if got, err := s.ListNotified(ctx, o.ID, topic); err != nil || !slices.Equal(got, want) {
					t.Fatalf("%s: %v %v", topic, got, err)
				}
			}
			told(store.TopicBackups, owner.Email, "admin@example.com")

			for range 2 {
				if err := s.SetMutedTopics(ctx, owner.ID, []store.Topic{store.TopicBackups}); err != nil {
					t.Fatal(err)
				}
			}
			told(store.TopicBackups, "admin@example.com")
			told(store.TopicUsage, owner.Email, "admin@example.com")

			if got, err := s.ListMutedTopics(ctx, owner.ID); err != nil || !slices.Equal(got, []store.Topic{store.TopicBackups}) {
				t.Fatalf("%v %v", got, err)
			}
		},
	}
}
