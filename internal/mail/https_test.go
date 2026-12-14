package mail_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/mail"
)

func fakeMailAPI(t *testing.T, h http.HandlerFunc) mail.HTTPSMailer {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)

	return mail.HTTPSMailer{Endpoint: srv.URL + "/emails", From: "from@example.com", Token: "secret", Client: srv.Client()}
}

func TestHTTPSSend(t *testing.T) {
	var (
		request string
		header  http.Header
		sent    map[string]any
	)
	m := fakeMailAPI(t, func(w http.ResponseWriter, r *http.Request) {
		request, header = r.Method+" "+r.URL.Path, r.Header
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"id":"1"}`)
	})
	// A request that has ended does not stop its notice.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := m.Send(ctx, mail.Message{To: "to@example.com", Subject: "Hello", Body: "the body"}); err != nil {
		t.Fatal(err)
	}

	if request != "POST /emails" || header.Get("Authorization") != "Bearer secret" || header.Get("User-Agent") != "marquire" {
		t.Errorf("%s %v", request, header)
	}
	want := map[string]any{"from": "from@example.com", "to": []any{"to@example.com"}, "subject": "Hello", "text": "the body"}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %v", sent)
	}
}

func TestHTTPSSendRefused(t *testing.T) {
	m := fakeMailAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"the sender is not allowed"}`, http.StatusForbidden)
	})

	err := m.Send(context.Background(), mail.Message{To: "to@example.com"})
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), m.Token) {
		t.Fatal(err)
	}
}

// A followed redirect becomes a GET without the message, whose 2xx would pass for delivery.
func TestHTTPSSendRedirected(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		m := fakeMailAPI(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/sign-in" {
				http.Redirect(w, r, "/sign-in", status)
			}
		})

		err := m.Send(context.Background(), mail.Message{To: "to@example.com"})
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) {
			t.Errorf("%d: %v", status, err)
		}
		if m.Client.CheckRedirect != nil {
			t.Errorf("%d: the caller's client was changed", status)
		}
	}
}

func TestHTTPSSendTimesOut(t *testing.T) {
	release := make(chan struct{})
	m := fakeMailAPI(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) }) // before the server closes, which waits for its handlers
	m.Timeout = 200 * time.Millisecond

	start := time.Now()
	err := m.Send(context.Background(), mail.Message{To: "to@example.com"})

	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestOpenHTTPS(t *testing.T) {
	m, err := mail.Open("https://secret@mail.example.com/v1/send?from=no-reply@example.com&region=eu")
	if err != nil {
		t.Fatal(err)
	}
	want := mail.HTTPSMailer{Endpoint: "https://mail.example.com/v1/send?region=eu", From: "no-reply@example.com", Token: "secret"}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("%#v", m)
	}

	for _, bad := range []string{
		"https://mail.example.com/send?from=a@example.com",       // no token
		"https://secret@mail.example.com/send",                   // no sender
		"https://user:secret@mail.example.com/send?from=a@b.com", // the token in the password's place
		"https:?from=a@example.com",                              // no host
	} {
		if _, err := mail.Open(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
