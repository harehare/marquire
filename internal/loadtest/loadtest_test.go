package loadtest_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/loadtest"
	"os"
)

// service is the real control plane with a fake database host. The fake has no data plane, so
// requests for a database's data are answered by data, which the test controls.
func service(t *testing.T, data http.HandlerFunc) (url, token string, c *client.Client) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")

	a, err := app.Open(context.Background(), app.Settings{DataDir: dir, ProvisionerURL: "fake:" + filepath.Join(dir, "plane")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); a.Close() })

	go a.RunJobs(ctx)
	dataPath := regexp.MustCompile(`^/v1/databases/[^/]+/(sql|documents|import)$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dataPath.MatchString(r.URL.Path) {
			data(w, r)
			return
		}
		a.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c = client.New(srv.URL, "")
	c.PollInterval = 20 * time.Millisecond

	res, err := c.Signup(ctx, "load@example.com", "a long enough pass", "")
	if err != nil {
		t.Fatal(err)
	}
	c.Token = res.Secret()
	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	text, _ := os.ReadFile(files[0])

	tok := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(text)
	if err := c.VerifyEmail(ctx, string(tok[1])); err != nil {
		t.Fatal(err)
	}

	return srv.URL, res.Secret(), c
}

func ok(delay time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/import") {
			_, _ = w.Write([]byte(`{"imported":100,"skipped":[],"failed":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"columns":["path"],"rows":[]}`))
	}
}

func run(t *testing.T, cfg loadtest.Config, data http.HandlerFunc) (loadtest.Result, *client.Client) {
	t.Helper()
	url, token, c := service(t, data)
	cfg.BaseURL, cfg.Token = url, token

	res, err := loadtest.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	return res, c
}

func TestPercentileIsNearestRank(t *testing.T) {
	var ds []time.Duration
	for i := 1; i <= 100; i++ {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}

	for p, want := range map[float64]time.Duration{50: 50 * time.Millisecond, 90: 90 * time.Millisecond, 99: 99 * time.Millisecond, 100: 100 * time.Millisecond, 1: time.Millisecond} {
		if got := loadtest.Percentile(ds, p); got != want {
			t.Errorf("p%v = %v, want %v", p, got, want)
		}
	}

	if loadtest.Percentile(nil, 99) != 0 {
		t.Error("empty")
	}

	if got := loadtest.Percentile([]time.Duration{7 * time.Millisecond}, 99); got != 7*time.Millisecond {
		t.Errorf("one sample: %v", got)
	}
}

func TestClosedLoopQueriesAreCountedAndTheTestDatabaseIsRemoved(t *testing.T) {
	res, c := run(t, loadtest.Config{Scenario: loadtest.Query, Duration: time.Second, Concurrency: 4, Docs: 10}, ok(5*time.Millisecond))
	q := res.Ops["query"]
	// Four workers at 5 ms each is at most ~800 in a second, and well over 100 on any machine.
	if q.Count < 100 || q.Count > 900 || q.Errors != 0 || q.Status[200] != q.Count {
		t.Fatalf("%+v", q)
	}

	if q.P50 < 5 || q.P50 > 100 || q.P99 < q.P50 || q.Max < q.P99 {
		t.Fatalf("latencies %+v", q)
	}

	if res.Requests != q.Count || res.RPS < 100 || res.Seconds < 1 || res.Seconds > 3 {
		t.Fatalf("%+v", res)
	}

	if dbs, err := c.ListDatabases(context.Background()); err != nil || len(dbs) != 0 {
		t.Fatalf("the test database was left behind: %+v %v", dbs, err)
	}

	if err := res.Verdict(0.01, time.Second); err != nil {
		t.Fatalf("verdict: %v", err)
	}

	for _, want := range []string{"query", "p99 ms", "200×"} {
		if !strings.Contains(res.Report(), want) {
			t.Errorf("report lacks %q:\n%s", want, res.Report())
		}
	}
}

func TestKeepLeavesTheDatabase(t *testing.T) {
	_, c := run(t, loadtest.Config{Scenario: loadtest.Query, Duration: 200 * time.Millisecond, Concurrency: 1, Docs: 5, Keep: true}, ok(0))
	if dbs, _ := c.ListDatabases(context.Background()); len(dbs) != 1 || !strings.HasPrefix(dbs[0].Name, "loadtest-") {
		t.Fatalf("%+v", dbs)
	}
}

func TestOpenLoopHoldsTheRate(t *testing.T) {
	res, _ := run(t, loadtest.Config{Scenario: loadtest.Query, Duration: time.Second, Concurrency: 8, Rate: 100, Docs: 5}, ok(time.Millisecond))
	if n := res.Requests; n < 70 || n > 130 {
		t.Fatalf("asked for 100 a second for one second, got %d", n)
	}
}

// A server that cannot keep up must show as latency. A closed loop would just slow down and
// report a pleasant number; the open loop counts from when each request was due.
func TestOpenLoopCountsTimeSpentWaitingForAWorker(t *testing.T) {
	res, _ := run(t, loadtest.Config{Scenario: loadtest.Query, Duration: time.Second, Concurrency: 1, Rate: 50, Docs: 5}, ok(100*time.Millisecond))

	q := res.Ops["query"]
	if q.Count > 20 { // one worker, 100 ms each: ten, give or take
		t.Fatalf("a single slow worker did %d", q.Count)
	}

	if q.P99 < 400 {
		t.Fatalf("p99 %.0f ms hides the backlog: requests were due every 20 ms and served every 100", q.P99)
	}
}

func TestFailuresAreCountedAndFailTheVerdict(t *testing.T) {
	var n atomic.Int64
	data := func(w http.ResponseWriter, r *http.Request) {
		switch n.Add(1) % 5 {
		case 0:
			w.WriteHeader(http.StatusTooManyRequests)
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.WriteHeader(http.StatusBadRequest) // the caller's mistake, not the service's
		default:
			ok(0)(w, r)
		}
	}
	// The seeding import and the wake-up query come first and must work.
	var first atomic.Bool
	wrapped := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/import") || !first.Swap(true) {
			ok(0)(w, r)
			return
		}
		data(w, r)
	}
	res, _ := run(t, loadtest.Config{Scenario: loadtest.Query, Duration: 500 * time.Millisecond, Concurrency: 2, Docs: 5}, wrapped)

	q := res.Ops["query"]
	if q.Status[429] == 0 || q.Status[503] == 0 || q.Status[400] == 0 {
		t.Fatalf("%+v", q.Status)
	}

	if q.Errors != q.Status[429]+q.Status[503] {
		t.Fatalf("429 and 5xx are errors and a 400 is not: %+v", q)
	}

	if err := res.Verdict(0.05, 0); err == nil || !strings.Contains(err.Error(), "error rate") {
		t.Fatalf("verdict: %v", err)
	}

	if err := res.Verdict(0, 0); err != nil {
		t.Fatalf("no limits, no failure: %v", err)
	}

	if err := res.Verdict(0, time.Nanosecond); err == nil || !strings.Contains(err.Error(), "p99") {
		t.Fatalf("p99 limit: %v", err)
	}
}

func TestColdStartsAreCounted(t *testing.T) {
	var n atomic.Int64
	data := func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/import") && n.Add(1)%10 == 0 {
			w.Header().Set("X-Marquire-Cold-Start", "true")
		}
		ok(0)(w, r)
	}

	res, _ := run(t, loadtest.Config{Scenario: loadtest.Query, Duration: 500 * time.Millisecond, Concurrency: 2, Docs: 5}, data)
	if res.ColdStarts == 0 || !strings.Contains(res.Report(), "cold starts") {
		t.Fatalf("%d", res.ColdStarts)
	}
}

func TestMixedWritesDocuments(t *testing.T) {
	var puts atomic.Int64
	data := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			puts.Add(1)
		}
		ok(0)(w, r)
	}
	res, _ := run(t, loadtest.Config{Scenario: loadtest.Mixed, Duration: 700 * time.Millisecond, Concurrency: 2, Docs: 5}, data)

	w, q := res.Ops["write"], res.Ops["query"]
	if w.Count == 0 || q.Count < w.Count*3 || int64(w.Count) != puts.Load() {
		t.Fatalf("writes %d, queries %d, puts seen %d", w.Count, q.Count, puts.Load())
	}
}

func TestLoginScenarioSignsOutAgain(t *testing.T) {
	url, token, c := service(t, ok(0))

	res, err := loadtest.Run(context.Background(), loadtest.Config{BaseURL: url, Token: token, Scenario: loadtest.Login, Duration: time.Second, Concurrency: 2, Email: "load@example.com", Password: "a long enough pass"})
	if err != nil {
		t.Fatal(err)
	}

	in, out := res.Ops["login"], res.Ops["logout"]
	if in.Count == 0 || in.Status[200] != in.Count || out.Count != in.Count || out.Status[204] != out.Count {
		t.Fatalf("login %+v logout %+v", in, out)
	}
	// Only the signup token remains, which is an API token. No session was left over.
	ses, err := c.ListSessions(context.Background())
	if err != nil || len(ses) != 0 {
		t.Fatalf("sessions left behind: %+v %v", ses, err)
	}

	if res.Primary().Count != in.Count {
		t.Fatal("the login scenario is judged on logins")
	}
}

func TestBadConfiguration(t *testing.T) {
	if _, err := loadtest.Run(context.Background(), loadtest.Config{BaseURL: "http://127.0.0.1:1", Scenario: "nope"}); err == nil || !strings.Contains(err.Error(), "unknown scenario") {
		t.Fatalf("%v", err)
	}

	if _, err := loadtest.Run(context.Background(), loadtest.Config{BaseURL: "http://127.0.0.1:1", Scenario: loadtest.Login}); err == nil {
		t.Fatal("login without credentials")
	}

	if _, err := loadtest.Run(context.Background(), loadtest.Config{BaseURL: "http://127.0.0.1:1", Token: "x", Scenario: loadtest.Query, Duration: time.Second}); err == nil {
		t.Fatal("an unreachable service")
	}
}
