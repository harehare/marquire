// Package webhook delivers events to the HTTP endpoints an organization registers. Events are
// written to a queue in the same transaction as the change that caused them; a worker sends them
// signed, retries with backoff, and gives up after a few days' worth of attempts.
//
// Endpoints are chosen by users, so the worker must not be a way into the network the service
// runs in: it refuses to connect to loopback, private, link-local (cloud metadata) and other
// non-public addresses, checked on the address actually dialed, so DNS tricks do not help.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/supervise"
)

// Event types.
const (
	OperationSucceeded = "operation.succeeded"
	OperationFailed    = "operation.failed"
	MemberJoined       = "member.joined"
	ReviewRequested    = "review.requested"
	ReviewApproved     = "review.approved"
	AlertOpened        = "alert.opened"
	AlertResolved      = "alert.resolved"
	Test               = "webhook.test"
)

// Types are the events a webhook can subscribe to ("*" means all of them).
var Types = []string{OperationSucceeded, OperationFailed, MemberJoined, ReviewRequested, ReviewApproved, AlertOpened, AlertResolved, Test}

// ValidEvents checks a subscription list and returns it without duplicates.
func ValidEvents(events []string) ([]string, error) {
	if len(events) == 0 {
		return nil, errors.New("at least one event is required")
	}
	seen := map[string]bool{}
	var out []string

	for _, e := range events {
		ok := e == "*"
		for _, t := range Types {
			ok = ok || e == t
		}

		if !ok {
			return nil, fmt.Errorf("unknown event %q (known: *, %s)", e, strings.Join(Types, ", "))
		}

		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}

	return out, nil
}

func wants(events []string, eventType string) bool {
	for _, e := range events {
		if e == "*" || e == eventType {
			return true
		}
	}

	return false
}

// Envelope is the JSON body of every delivery.
type Envelope struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Created time.Time       `json:"created"`
	OrgID   ids.OrgID       `json:"org_id"`
	Data    json.RawMessage `json:"data"`
}

// Emit queues an event for every enabled webhook of the org that subscribed to it. Call it with
// the transaction's store, so the event exists if and only if the change committed.
func Emit(ctx context.Context, st store.Store, orgID ids.OrgID, eventType string, data any, now time.Time) error {
	hooks, err := st.ListEnabledWebhooks(ctx, orgID)
	if err != nil || len(hooks) == 0 {
		return err
	}

	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	env := Envelope{ID: ids.New(), Type: eventType, Created: now.UTC(), OrgID: orgID, Data: raw}

	body, err := json.Marshal(env)
	if err != nil {
		return err
	}

	for _, h := range hooks {
		if !wants(h.Events, eventType) {
			continue
		}

		if err := st.CreateDelivery(ctx, store.Delivery{ID: ids.New(), WebhookID: h.ID, OrgID: orgID, EventID: env.ID, EventType: eventType,
			Payload: string(body), State: store.DeliveryPending, NextAttemptAt: now, CreatedAt: now}); err != nil {
			return err
		}
	}

	return nil
}

// Enqueue queues one event for one webhook, whatever it subscribed to (the test event).
func Enqueue(ctx context.Context, st store.Store, h store.Webhook, eventType string, data any, now time.Time) (store.Delivery, error) {
	raw, _ := json.Marshal(data)
	env := Envelope{ID: ids.New(), Type: eventType, Created: now.UTC(), OrgID: h.OrgID, Data: raw}
	body, _ := json.Marshal(env)
	d := store.Delivery{ID: ids.New(), WebhookID: h.ID, OrgID: h.OrgID, EventID: env.ID, EventType: eventType, Payload: string(body), State: store.DeliveryPending, NextAttemptAt: now, CreatedAt: now}

	return d, st.CreateDelivery(ctx, d)
}

// Sign returns the Marquire-Signature header value for a body: "t=<unix>,v1=<hex hmac-sha256 of
// "<unix>.<body>">". A receiver recomputes it with the secret and rejects old timestamps.
func Sign(secret string, at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(t + "." + string(body)))

	return "t=" + t + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// ValidateURL checks an endpoint's URL when it is registered. It must be https (http only when
// allowPrivate, for development) and name a host that is not obviously internal. The real
// protection is the dialer, which checks the address at connect time.
func ValidateURL(raw string, allowPrivate bool) error {
	if len(raw) > 500 {
		return errors.New("the URL is too long")
	}

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("not a valid URL")
	}

	if u.User != nil {
		return errors.New("the URL must not contain a user name or password")
	}

	if u.Scheme != "https" && !(allowPrivate && u.Scheme == "http") {
		return errors.New("the URL must start with https://")
	}

	if allowPrivate {
		return nil
	}

	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".local") {
		return errors.New("the URL must name a public host")
	}

	if ip, err := netip.ParseAddr(host); err == nil && !publicAddr(ip) {
		return errors.New("the URL must name a public address")
	}

	return nil
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")
var benchmark = netip.MustParsePrefix("198.18.0.0/15")
var zeroNet = netip.MustParsePrefix("0.0.0.0/8")
var protocolNet = netip.MustParsePrefix("192.0.0.0/24")
var reserved = netip.MustParsePrefix("240.0.0.0/4") // and broadcast

// IPv6 addresses that lead to an IPv4 one: a translator or relay on the way unpacks it.
var (
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour  = netip.MustParsePrefix("2002::/16")
	teredo     = netip.MustParsePrefix("2001::/32")
	siteLocal  = netip.MustParsePrefix("fec0::/10")
)

// publicAddr reports whether ip is a globally routable unicast address.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	switch {
	case !ip.IsValid(), ip.IsLoopback(), ip.IsPrivate(), ip.IsUnspecified(), ip.IsMulticast(),
		ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return false
	case ip.Is4() && (carrierNAT.Contains(ip) || benchmark.Contains(ip) || zeroNet.Contains(ip) || protocolNet.Contains(ip) || reserved.Contains(ip)):
		return false
	case nat64Local.Contains(ip), teredo.Contains(ip), siteLocal.Contains(ip):
		return false
	case nat64.Contains(ip): // how an IPv6-only host reaches any IPv4 endpoint, so not refused outright
		b := ip.As16()
		return publicAddr(netip.AddrFrom4([4]byte(b[12:16])))
	case sixToFour.Contains(ip):
		b := ip.As16()
		return publicAddr(netip.AddrFrom4([4]byte(b[2:6])))
	}

	return true
}

// NewClient returns an HTTP client for deliveries. Unless allowPrivate, it refuses to connect to
// a non-public address, whatever the name resolved to. It follows no redirects and uses no proxy.
func NewClient(allowPrivate bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	if !allowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !publicAddr(ap.Addr()) {
				return errors.New("refusing to connect to a non-public address")
			}

			return nil
		}
	}

	return &http.Client{
		Timeout:       timeout,
		Transport:     &http.Transport{Proxy: nil, DialContext: d.DialContext, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// backoff is the wait before attempt n+1 after attempt n failed. After the last one the delivery is given up.
var backoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}

// MaxAttempts is the number of tries before a delivery is given up.
var MaxAttempts = len(backoff) + 1

// Worker sends queued deliveries.
type Worker struct {
	Store  store.Store
	Unseal func(string) (string, error)
	Client *http.Client
	Log    *slog.Logger
	Now    func() time.Time
	// Backoff overrides the retry schedule (tests).
	Backoff []time.Duration
	// Keep is how long finished deliveries are kept (default 14 days).
	Keep time.Duration
	// Super recovers from panics; the zero value is ready to use.
	Super supervise.Supervisor
}

// Run sends deliveries until ctx ends.
func (w *Worker) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	lastClean := time.Time{}

	for {
		for {
			n, _ := w.RunOnce(ctx)
			if n == 0 || ctx.Err() != nil {
				break
			}
		}

		if now := w.now(); now.Sub(lastClean) > time.Hour {
			keep := w.Keep
			if keep == 0 {
				keep = 14 * 24 * time.Hour
			}

			if _, err := w.Store.DeleteOldDeliveries(ctx, now.Add(-keep)); err != nil && ctx.Err() == nil {
				w.Log.Warn("webhook: clean old deliveries", "error", err)
			}
			lastClean = now
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}

	return time.Now()
}

// RunOnce sends what is due and reports how many deliveries it handled.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	due, err := w.Store.ClaimDeliveries(ctx, w.now(), 2*time.Minute, 20)
	if err != nil {
		if ctx.Err() == nil {
			w.Log.Warn("webhook: claim", "error", err)
		}

		return 0, err
	}

	done := make(chan struct{}, len(due))
	for _, d := range due {
		go func() {
			// The delivery stays claimed if recording it panics, and is taken up again later.
			_ = w.Super.Call(ctx, "webhook delivery", func() { w.send(ctx, d) })
			done <- struct{}{}
		}()
	}

	for range due {
		<-done
	}

	return len(due), nil
}

func (w *Worker) send(ctx context.Context, d store.Delivery) {
	var status int
	var errText string
	if err := w.Super.Call(ctx, "webhook delivery", func() { status, errText = w.post(ctx, d) }); err != nil {
		errText = "internal error" // an attempt like any other, so it is given up in the end
	}
	now := w.now()
	d.Attempts++

	d.LastStatus, d.LastError, d.NextAttemptAt = status, errText, now
	switch {
	case status >= 200 && status < 300:
		d.State, d.LastError, d.DeliveredAt = store.DeliverySucceeded, "", &now
	case d.Attempts >= MaxAttempts || errText == "webhook was deleted or disabled":
		d.State = store.DeliveryFailed
		w.Log.Warn("webhook: giving up", "delivery", d.ID, "webhook", d.WebhookID, "status", status, "error", errText)
	default:
		sched := w.Backoff
		if sched == nil {
			sched = backoff
		}
		d.NextAttemptAt = now.Add(sched[min(d.Attempts-1, len(sched)-1)])
	}

	if err := w.Store.FinishDelivery(context.WithoutCancel(ctx), d); err != nil {
		w.Log.Error("webhook: record delivery", "delivery", d.ID, "error", err)
	}
}

// post makes one attempt. It returns the HTTP status (0 if none) and a short error text.
func (w *Worker) post(ctx context.Context, d store.Delivery) (int, string) {
	h, err := w.Store.GetWebhook(ctx, d.OrgID, d.WebhookID)
	if err != nil || !h.Enabled {
		return 0, "webhook was deleted or disabled"
	}

	secret, err := w.Unseal(h.Secret)
	if err != nil {
		return 0, "cannot read the signing secret"
	}
	body := []byte(d.Payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, strings.NewReader(d.Payload))
	if err != nil {
		return 0, "invalid URL"
	}
	now := w.now()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Marquire-Webhooks/1")
	req.Header.Set("Marquire-Event", d.EventType)
	req.Header.Set("Marquire-Delivery", d.ID)
	req.Header.Set("Marquire-Signature", Sign(secret, now, body))

	res, err := w.Client.Do(req)
	if err != nil {
		return 0, store.Text(scrub(err.Error(), h.URL), maxError)
	}
	defer res.Body.Close()

	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode >= 300 {
		return res.StatusCode, store.Text("the endpoint answered "+res.Status, maxError) // the endpoint words its status
	}

	return res.StatusCode, ""
}

// scrub removes the URL (which may carry a secret in its path or query) from an error text.
func scrub(msg, rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		msg = strings.ReplaceAll(msg, rawURL, u.Scheme+"://"+u.Host)
	}

	return msg
}

const maxError = 200
