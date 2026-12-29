package jobs_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/checks"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
)

// alerts returns a function that runs the job twice and returns the subjects mailed since the last call.
func (e *env) alerts() func() string {
	u := store.User{ID: ids.New(), Email: "owner@example.com", PasswordHash: "h", CreatedAt: e.clk.Now()}
	must(e.t, e.st.CreateUser(ctx, u))
	must(e.t, e.st.CreateMembership(ctx, store.Membership{OrgID: e.org.ID, UserID: u.ID, Role: store.RoleOwner, CreatedAt: e.clk.Now()}))
	rec := &mail.Recorder{}
	a := &jobs.Alerts{Store: e.st, Mailer: rec, Log: e.log, Now: e.clk.Now}
	usage := &jobs.UsageAlerter{Store: e.st, Mailer: rec, Log: e.log, Now: e.clk.Now}
	seen := 0

	return func() string {
		e.t.Helper()

		for range 2 {
			must(e.t, usage.RunOnce(ctx))
			must(e.t, a.RunOnce(ctx))
		}
		var out []string

		for _, m := range rec.Messages()[seen:] {
			out = append(out, strings.TrimPrefix(m.Subject, "Marquire: "))
		}
		seen = len(rec.Messages())

		return strings.Join(out, "; ")
	}
}

func wantMail(t *testing.T, got, want string) {
	t.Helper()

	if got != want {
		t.Fatalf("mailed %q, want %q", got, want)
	}
}

func TestAFailingBackupIsMailedOnceAndOnceWhenItWorksAgain(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 3)
	mailed, s, w := e.alerts(), e.scheduler(), e.worker("w")

	for i := range 3 {
		e.prov.Inject("Backup", provision.ErrPermanent)
		must(t, s.RunOnce(ctx))
		e.drain(w)
		wantMail(t, mailed(), map[bool]string{true: "The last backup of docs failed"}[i == 0])
		e.clk.Add(time.Hour)
	}
	must(t, s.RunOnce(ctx))
	e.drain(w)
	wantMail(t, mailed(), "docs is backed up again")
}

func TestWhatAChecksFindsIsMailedOnceForEach(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	mailed := e.alerts()
	answer, away := map[string]string{}, false
	r := &checks.Runner{Store: e.st, Log: e.log, Now: e.clk.Now, Read: func(_ context.Context, _ ids.OrgID, _ ids.DatabaseID, sql string) ([]byte, error) {
		if away {
			return nil, &checks.Unavailable{Status: 503}
		}

		for word, a := range answer {
			if strings.Contains(sql, word) {
				return []byte(a), nil
			}
		}

		return []byte("[]"), nil
	}}

	for _, id := range []string{checks.NoTags, checks.NoHeading} {
		must(t, e.st.PutCheck(ctx, store.Check{OrgID: e.org.ID, DatabaseID: d.ID, ID: id, Every: store.CheckDaily, NextRunAt: e.clk.Now(), CreatedAt: e.clk.Now()}))
	}
	day := func(want string) {
		t.Helper()
		must(t, r.RunDue(ctx))
		wantMail(t, mailed(), want)
		e.clk.Add(24 * time.Hour)
	}
	const began, over = "A check of docs found something", "A check of docs finds nothing any more"

	day("")

	answer["tags"] = `[{"path":"a.md"}]`

	day(began)
	day("")

	answer["heading"] = `[{"path":"a.md"}]` // another one is news

	day(began)
	delete(answer, "tags")

	// A database that is away changes nothing, and is asked again within the hour.
	away = true
	must(t, r.RunDue(ctx))
	wantMail(t, mailed(), "")
	away = false
	e.clk.Add(time.Hour)
	day(over)

	// Removed, it is no problem any more, and nobody needs to hear of it.
	must(t, e.st.DeleteCheck(ctx, d.ID, checks.NoHeading))
	wantMail(t, mailed(), "")

	if open, err := e.st.ListAlerts(ctx, e.org.ID); err != nil || len(open) != 0 {
		t.Fatalf("%+v %v", open, err)
	}
}

func TestASkippedBackupIsMailed(t *testing.T) {
	e := newEnv(t) // free plan: 5 backups per database
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 1)

	for range 5 {
		must(t, e.st.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: "available", CreatedAt: e.clk.Now()}))
	}
	mailed, s := e.alerts(), e.scheduler()
	must(t, s.RunOnce(ctx))
	must(t, s.RunOnce(ctx))
	wantMail(t, mailed(), "docs is no longer backed up on its schedule")

	must(t, e.st.DeleteBackup(ctx, e.org.ID, e.backups(d)[0].ID))
	must(t, s.RunOnce(ctx))
	wantMail(t, mailed(), "docs is backed up on its schedule again")

	// Turning the schedule off ends it without a word.
	must(t, e.st.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: "available", CreatedAt: e.clk.Now()}))
	e.drain(e.worker("w"))
	e.clk.Add(time.Hour)
	e.policy(d, time.Hour, 3)
	must(t, s.RunOnce(ctx))
	wantMail(t, mailed(), "docs is no longer backed up on its schedule")
	must(t, e.st.SetBackupPolicy(ctx, store.BackupPolicy{DatabaseID: d.ID, OrgID: e.org.ID, IntervalSeconds: 3600, Retain: 3, UpdatedAt: e.clk.Now()}))
	wantMail(t, mailed(), "")

	if all, _ := e.st.ListAllAlerts(ctx); len(all) != 0 {
		t.Fatalf("%+v", all)
	}
}

func TestADatabaseThatCannotStartIsMailed(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	must(t, e.st.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: e.org.ID, MqdbVersion: "0.5.0", Generation: 1, DataKey: "k", Run: "running", CreatedAt: e.clk.Now(), UpdatedAt: e.clk.Now()}))
	must(t, e.st.ClaimInstance(ctx, d.ID, "a1"))
	mailed := e.alerts()
	phase := func(p store.InstancePhase) string {
		t.Helper()
		must(t, e.st.ReportInstance(ctx, d.ID, "a1", store.InstanceReport{Phase: p, ObservedGeneration: 1}, e.clk.Now()))

		return mailed()
	}
	wantMail(t, phase(store.PhaseRunning), "")
	wantMail(t, phase(store.PhaseFailed), "docs cannot start")
	wantMail(t, phase(store.PhaseStarting), "") // trying again is not running
	wantMail(t, phase(store.PhaseFailed), "")
	wantMail(t, phase(store.PhaseRunning), "docs is running again")
}

// A database still being made may fail to start for a while: its operation reports that.
func TestADatabaseNotYetActiveRaisesNoAlert(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	must(t, e.st.SetDatabaseStatus(ctx, d.ID, store.DatabaseCreating, nil, nil, e.clk.Now()))
	must(t, e.st.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: e.org.ID, MqdbVersion: "0.5.0", Generation: 1, DataKey: "k", Run: "running", CreatedAt: e.clk.Now(), UpdatedAt: e.clk.Now()}))
	must(t, e.st.ClaimInstance(ctx, d.ID, "a1"))
	must(t, e.st.ReportInstance(ctx, d.ID, "a1", store.InstanceReport{Phase: store.PhaseFailed, ObservedGeneration: 1}, e.clk.Now()))
	must(t, e.st.CreateWebhook(ctx, store.Webhook{ID: ids.New(), OrgID: e.org.ID, URL: "https://example.com/h", Events: []string{"*"}, Secret: "s", Enabled: true, CreatedAt: e.clk.Now()}))
	mailed := e.alerts()

	wantMail(t, mailed(), "")

	if due, err := e.st.ClaimDeliveries(ctx, e.clk.Now(), time.Minute, 10); err != nil || len(due) != 0 {
		t.Fatalf("%+v %v", due, err)
	}
}

func TestStorageRunningOutIsMailedWithoutRepeats(t *testing.T) {
	e := newEnv(t) // free plan: 100 MB
	d := e.activeDB("docs")
	mailed := e.alerts()
	var last string
	use := func(mb int64) string {
		t.Helper()

		if last != "" {
			must(t, e.st.DeleteBackup(ctx, e.org.ID, last))
		}
		b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: store.BackupPending, CreatedAt: e.clk.Now()}
		must(t, e.st.CreateBackup(ctx, b))
		must(t, e.st.SetBackupStatus(ctx, e.org.ID, b.ID, store.BackupAvailable, mb*1_000_000))
		last = b.ID

		return mailed()
	}

	for _, step := range []struct {
		mb   int64
		want string
	}{
		{70, ""}, {85, "acme has used over 80% of its storage"}, {79, ""}, {85, ""}, {100, "acme is out of storage"}, {97, ""}, {100, ""},
		{90, "acme has room for more again"}, {60, ""}, {81, "acme has used over 80% of its storage"}, {60, ""}, {120, "acme is out of storage"}, {90, "acme has room for more again"},
	} {
		if got := use(step.mb); got != step.want {
			t.Fatalf("at %d MB: mailed %q, want %q", step.mb, got, step.want)
		}
	}
}

func TestAnExpiringTokenIsMailedOnceToItsOwner(t *testing.T) {
	e := newEnv(t)
	mailed := e.alerts()
	members, err := e.st.ListNotified(ctx, e.org.ID, store.TopicDatabases)
	must(t, err)
	owner, err := e.st.GetUserByEmail(ctx, members[0])
	must(t, err)
	now := e.clk.Now()
	exp := now.Add(30 * 24 * time.Hour)
	must(t, e.st.CreateToken(ctx, store.Token{ID: ids.New(), UserID: owner.ID, OrgID: e.org.ID, Name: "ci", Prefix: "abcd1234", Hash: "h", Scopes: []string{"db:read"}, CreatedAt: now, ExpiresAt: &exp}))

	wantMail(t, mailed(), "")
	e.clk.Add(24 * 24 * time.Hour)
	wantMail(t, mailed(), "your token ci expires soon")
	e.clk.Add(24 * time.Hour)
	wantMail(t, mailed(), "")
}
