package webhook_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
	"github.com/harehare/marquire/internal/webhook"
)

var (
	ctx   = context.Background()
	t0    = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	quiet = slog.New(slog.NewTextHandler(io.Discard, nil))
)

type rig struct {
	t   *testing.T
	st  store.Store
	org store.Org
	now atomic.Int64
}

func newRig(t *testing.T) *rig {
	t.Helper()

	st, err := store.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{t: t, st: st, org: store.Org{ID: ids.NewOrgID(), Name: "acme", Plan: "free", CreatedAt: t0}}
	r.now.Store(t0.UnixMicro())
	u := store.User{ID: ids.New(), Email: "a@example.com", PasswordHash: "x", CreatedAt: t0}
	must(t, st.CreateUser(ctx, u))
	must(t, st.CreateOrg(ctx, r.org))

	return r
}

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

func (r *rig) Now() time.Time          { return time.UnixMicro(r.now.Load()).UTC() }
func (r *rig) advance(d time.Duration) { r.now.Add(d.Microseconds()) }

func (r *rig) hook(url string, enabled bool, events ...string) store.Webhook {
	r.t.Helper()
	users, _ := r.st.GetUserByEmail(ctx, "a@example.com")
	w := store.Webhook{ID: ids.New(), OrgID: r.org.ID, URL: url, Events: events, Secret: "sealed:s3cret", Enabled: enabled, CreatedBy: users.ID, CreatedAt: t0}
	must(r.t, r.st.CreateWebhook(ctx, w))

	return w
}

func (r *rig) worker(allowPrivate bool) *webhook.Worker {
	return &webhook.Worker{Store: r.st, Unseal: func(s string) (string, error) { return strings.TrimPrefix(s, "sealed:"), nil },
		Client: webhook.NewClient(allowPrivate, 2*time.Second), Log: quiet, Now: r.Now,
		Backoff: []time.Duration{time.Minute, 2 * time.Minute}}
}

func (r *rig) deliveries(w store.Webhook) []store.Delivery {
	r.t.Helper()
	d, _, err := r.st.ListDeliveries(ctx, r.org.ID, w.ID, store.Page{Size: 50})
	must(r.t, err)

	return d
}

// receiver records what it is sent and answers with the given status.
type receiver struct {
	srv    *httptest.Server
	mu     sync.Mutex
	got    []*http.Request
	bodies []string
	status atomic.Int32
}

func newReceiver(t *testing.T) *receiver {
	rc := &receiver{}
	rc.status.Store(200)
	rc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		rc.mu.Lock()
		rc.got, rc.bodies = append(rc.got, q), append(rc.bodies, string(b))
		rc.mu.Unlock()
		w.WriteHeader(int(rc.status.Load()))
	}))
	t.Cleanup(rc.srv.Close)

	return rc
}

func (rc *receiver) count() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	return len(rc.got)
}

func TestEmitFansOutToSubscribedEnabledWebhooksOnly(t *testing.T) {
	r := newRig(t)
	all := r.hook("https://a.example.com", true, "*")
	failed := r.hook("https://b.example.com", true, webhook.OperationFailed)
	off := r.hook("https://c.example.com", false, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationSucceeded, map[string]string{"id": "op1"}, t0))
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, map[string]string{"id": "op2"}, t0))

	if n := len(r.deliveries(all)); n != 2 {
		t.Fatalf("wildcard hook got %d", n)
	}

	d := r.deliveries(failed)
	if len(d) != 1 || d[0].EventType != webhook.OperationFailed {
		t.Fatalf("filtered hook: %+v", d)
	}

	if n := len(r.deliveries(off)); n != 0 {
		t.Fatalf("disabled hook got %d", n)
	}
	var env webhook.Envelope
	must(t, json.Unmarshal([]byte(d[0].Payload), &env))

	if env.Type != webhook.OperationFailed || env.OrgID != r.org.ID || env.ID == "" || string(env.Data) != `{"id":"op2"}` {
		t.Fatalf("%+v", env)
	}
	// Another organization's events never reach this hook.
	must(t, webhook.Emit(ctx, r.st, "other-org", webhook.OperationFailed, nil, t0))

	if n := len(r.deliveries(failed)); n != 1 {
		t.Fatalf("cross-org leak: %d", n)
	}
}

func TestDeliverySendsASignedBodyAndMarksItSucceeded(t *testing.T) {
	r := newRig(t)
	rc := newReceiver(t)
	h := r.hook(rc.srv.URL, true, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationSucceeded, map[string]string{"id": "op1"}, r.Now()))

	if n, _ := r.worker(true).RunOnce(ctx); n != 1 {
		t.Fatalf("handled %d", n)
	}

	if rc.count() != 1 {
		t.Fatalf("received %d", rc.count())
	}

	q, body := rc.got[0], rc.bodies[0]
	if q.Header.Get("Marquire-Event") != webhook.OperationSucceeded || q.Header.Get("Content-Type") != "application/json" || q.Header.Get("Marquire-Delivery") == "" {
		t.Fatalf("headers: %v", q.Header)
	}
	// A receiver can verify the signature with the secret alone.
	sig := q.Header.Get("Marquire-Signature")
	parts := strings.Split(sig, ",")
	ts := strings.TrimPrefix(parts[0], "t=")
	m := hmac.New(sha256.New, []byte("s3cret"))
	m.Write([]byte(ts + "." + body))

	if parts[1] != "v1="+hex.EncodeToString(m.Sum(nil)) {
		t.Fatalf("bad signature %q", sig)
	}

	if webhook.Sign("s3cret", r.Now(), []byte(body)) != sig {
		t.Fatal("Sign disagrees with the header sent")
	}

	d := r.deliveries(h)[0]
	if d.State != "succeeded" || d.Attempts != 1 || d.LastStatus != 200 || d.DeliveredAt == nil {
		t.Fatalf("%+v", d)
	}

	if n, _ := r.worker(true).RunOnce(ctx); n != 0 {
		t.Fatalf("delivered twice: %d", n)
	}
}

func TestFailuresRetryWithBackoffThenGiveUp(t *testing.T) {
	r := newRig(t)
	rc := newReceiver(t)
	rc.status.Store(500)
	h := r.hook(rc.srv.URL, true, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, nil, r.Now()))
	w := r.worker(true)

	w.RunOnce(ctx)

	d := r.deliveries(h)[0]
	if d.State != "pending" || d.Attempts != 1 || d.LastStatus != 500 || !strings.Contains(d.LastError, "500") || !d.NextAttemptAt.Equal(r.Now().Add(time.Minute)) {
		t.Fatalf("after 1st: %+v", d)
	}

	if n, _ := w.RunOnce(ctx); n != 0 {
		t.Fatal("retried before the backoff")
	}
	r.advance(time.Minute)
	w.RunOnce(ctx)

	d = r.deliveries(h)[0]
	if d.Attempts != 2 || !d.NextAttemptAt.Equal(r.Now().Add(2*time.Minute)) {
		t.Fatalf("after 2nd: %+v", d)
	}
	// The endpoint recovers: the next try succeeds with the same body as the first.
	rc.status.Store(200)
	r.advance(2 * time.Minute)
	w.RunOnce(ctx)

	d = r.deliveries(h)[0]
	if d.State != "succeeded" || d.Attempts != 3 {
		t.Fatalf("after recovery: %+v", d)
	}

	if rc.bodies[0] != rc.bodies[2] {
		t.Fatal("a retry must send the same bytes")
	}

	// Always failing: given up after MaxAttempts.
	rc.status.Store(503)
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, nil, r.Now()))

	for i := 0; i < webhook.MaxAttempts+2; i++ {
		w.RunOnce(ctx)
		r.advance(time.Hour)
	}
	var gaveUp store.Delivery

	for _, x := range r.deliveries(h) {
		if x.State != "succeeded" {
			gaveUp = x
		}
	}

	if gaveUp.State != "failed" || gaveUp.Attempts != webhook.MaxAttempts {
		t.Fatalf("%+v", gaveUp)
	}
}

func TestADeletedOrDisabledWebhookIsNotCalled(t *testing.T) {
	r := newRig(t)
	rc := newReceiver(t)
	h := r.hook(rc.srv.URL, true, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, nil, r.Now()))
	h.Enabled = false
	must(t, r.st.UpdateWebhook(ctx, h))
	r.worker(true).RunOnce(ctx)

	if rc.count() != 0 {
		t.Fatal("a disabled webhook was called")
	}

	if d := r.deliveries(h)[0]; d.State != "failed" {
		t.Fatalf("%+v", d)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	r := newRig(t)
	target := newReceiver(t)
	redir := httptest.NewServer(http.RedirectHandler(target.srv.URL, 302))
	t.Cleanup(redir.Close)
	h := r.hook(redir.URL, true, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, nil, r.Now()))
	r.worker(true).RunOnce(ctx)

	if target.count() != 0 {
		t.Fatal("followed a redirect")
	}

	if d := r.deliveries(h)[0]; d.State != "pending" || d.LastStatus != 302 {
		t.Fatalf("%+v", d)
	}
}

// The default client must not connect to a local address, even though the URL is well formed.
func TestTheDialerRefusesNonPublicAddresses(t *testing.T) {
	r := newRig(t)
	rc := newReceiver(t) // listens on 127.0.0.1
	h := r.hook(rc.srv.URL, true, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, nil, r.Now()))
	r.worker(false).RunOnce(ctx)

	if rc.count() != 0 {
		t.Fatal("connected to 127.0.0.1")
	}

	d := r.deliveries(h)[0]
	if d.Attempts != 1 || !strings.Contains(d.LastError, "non-public") || strings.Contains(d.LastError, rc.srv.URL+"/") {
		t.Fatalf("%+v", d)
	}
}

func TestValidateURL(t *testing.T) {
	good := []string{"https://example.com/hook", "https://hooks.example.com:8443/x?y=1", "https://8.8.8.8/x"}
	bad := []string{"", "example.com/hook", "http://example.com", "ftp://example.com", "https://", "https://user:pw@example.com",
		"https://localhost/x", "https://app.localhost/x", "https://db.internal/x", "https://127.0.0.1/x", "https://10.0.0.5/x",
		"https://192.168.1.1/x", "https://169.254.169.254/latest/meta-data", "https://[::1]/x", "https://[fe80::1]/x", "https://[::ffff:10.0.0.1]/x",
		"https://100.64.0.1/x", "https://0.0.0.0/x", "https://" + strings.Repeat("a", 600) + ".com"}

	for _, u := range good {
		if err := webhook.ValidateURL(u, false); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}

	for _, u := range bad {
		if err := webhook.ValidateURL(u, false); err == nil {
			t.Errorf("%q should be refused", u)
		}
	}
	// Development: plain http and local hosts are allowed.
	for _, u := range []string{"http://127.0.0.1:8080/x", "http://localhost/x", "https://localhost/x"} {
		if err := webhook.ValidateURL(u, true); err != nil {
			t.Errorf("%s (dev): %v", u, err)
		}
	}

	for _, a := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if err := webhook.ValidateURL("https://["+a+"]/x", false); a[0] == '2' && err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
}

func TestValidEvents(t *testing.T) {
	got, err := webhook.ValidEvents([]string{"operation.failed", "operation.failed", "*"})
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}

	for _, bad := range [][]string{nil, {}, {"nope"}, {"operation.failed", "database.exploded"}} {
		if _, err := webhook.ValidEvents(bad); err == nil {
			t.Errorf("%v should be refused", bad)
		}
	}
}
