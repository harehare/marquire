package probe_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/probe"
)

// fakeService is the smallest thing that looks like Marquire to the probe.
type fakeService struct {
	mu          sync.Mutex
	created     int
	deleted     int
	queryStatus int
	opStates    []string
}

func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer tok-123" {
		http.Error(w, "no", 401)
		return
	}

	switch {
	case r.Method == "POST" && r.URL.Path == "/v1/databases":
		f.created++
		w.WriteHeader(202)
		_, _ = w.Write([]byte(`{"id":"op1","resource":"databases/db1"}`))
	case r.Method == "GET" && r.URL.Path == "/v1/operations/op1":
		st := "succeeded"
		if len(f.opStates) > 0 {
			st, f.opStates = f.opStates[0], f.opStates[1:]
		}
		_, _ = w.Write([]byte(`{"state":"` + st + `","error":{"detail":"mq-db would not start"}}`))
	case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/sql"):
		w.WriteHeader(f.queryStatus)
		_, _ = w.Write([]byte(`[{"probe":1}]`))
	case r.Method == "GET" && r.URL.Path == "/v1/databases/db1":
		w.Header().Set("ETag", `"1"`)

		if f.deleted > 0 {
			w.WriteHeader(404)
		}
	case r.Method == "DELETE":
		if r.Header.Get("If-Match") != `"1"` {
			w.WriteHeader(412)
			return
		}
		f.deleted++
		w.WriteHeader(202)
		_, _ = w.Write([]byte(`{"id":"op1"}`))
	}
}

func run(t *testing.T, f *fakeService) probe.Result {
	t.Helper()

	srv := httptest.NewServer(f)
	defer srv.Close()
	p := &probe.Prober{BaseURL: srv.URL, Token: "tok-123", Poll: time.Millisecond, Timeout: 500 * time.Millisecond}

	return p.Run(context.Background())
}

func TestAHealthyServicePasses(t *testing.T) {
	f := &fakeService{queryStatus: 200, opStates: []string{"pending", "running"}}

	r := run(t, f)
	if !r.OK || r.Database != "db1" || r.CreateSeconds <= 0 || r.QuerySeconds <= 0 || r.DeleteSeconds <= 0 || f.deleted != 1 {
		t.Fatalf("%+v deleted=%d", r, f.deleted)
	}
}

func TestAFailedStepIsNamedAndTheDatabaseIsStillRemoved(t *testing.T) {
	f := &fakeService{queryStatus: 500}

	r := run(t, f)
	if r.OK || r.Failed != "query" || !strings.Contains(r.Error, "500") {
		t.Fatalf("%+v", r)
	}

	if f.deleted != 1 {
		t.Fatalf("the probe left its database behind (deleted=%d)", f.deleted)
	}
}

func TestACreateThatFailsReportsTheReason(t *testing.T) {
	f := &fakeService{queryStatus: 200, opStates: []string{"failed"}}

	r := run(t, f)
	if r.OK || r.Failed != "create" || !strings.Contains(r.Error, "mq-db would not start") {
		t.Fatalf("%+v", r)
	}
}

func TestTheTokenNeverAppearsInTheResult(t *testing.T) {
	p := &probe.Prober{BaseURL: "http://127.0.0.1:1", Token: "tok-123", Timeout: 100 * time.Millisecond}

	r := p.Run(context.Background())
	if r.OK || strings.Contains(r.Error, "tok-123") {
		t.Fatalf("%+v", r)
	}
	bad := &probe.Prober{BaseURL: "http://x", Token: "tok-123"}
	_ = bad
}

func TestAWrongTokenFails(t *testing.T) {
	srv := httptest.NewServer(&fakeService{queryStatus: 200})
	defer srv.Close()

	r := (&probe.Prober{BaseURL: srv.URL, Token: "wrong", Timeout: time.Second}).Run(context.Background())
	if r.OK || r.Failed != "create" || !strings.Contains(r.Error, "401") {
		t.Fatalf("%+v", r)
	}
}
