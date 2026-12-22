// Package loadtest drives a running Marquire service with many concurrent users and reports
// throughput, latency percentiles and errors. It speaks only HTTP, so it measures what a real
// client would see: the proxy, the API, the gateway and the database behind them.
//
// With Rate set it is open loop: requests are scheduled at that rate whether or not earlier ones
// have finished, and latency counts from the time a request was due. A slow server therefore
// shows up as latency, instead of silently lowering the rate (coordinated omission).
package loadtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/ids"
)

// Scenarios.
const (
	// Query runs read-only SQL against one database.
	Query = "query"
	// Mixed is nine reads to one document write.
	Mixed = "mixed"
	// Login signs in and out: the sign-in path, which hashes a password on purpose and is the
	// most expensive thing the control plane does.
	Login = "login"
)

// Config describes one run.
type Config struct {
	BaseURL, Token string
	Scenario       string
	Duration       time.Duration
	Concurrency    int
	// Rate is requests per second across all workers. Zero means closed loop: every worker
	// sends its next request when the last one is answered.
	Rate float64
	// Docs is how many documents the test database is seeded with (query, mixed).
	Docs int
	// Query is the SQL the query scenarios run. Default: a lookup by path.
	Query string
	// Email and Password sign in for the login scenario.
	Email, Password string
	// Keep leaves the test database in place.
	Keep bool
	HTTP *http.Client
	// Log, if set, receives progress lines.
	Log func(string)
}

// Stat summarizes the requests of one kind.
type Stat struct {
	Count  int         `json:"count"`
	Errors int         `json:"errors"` // transport failures and statuses of 500 and above, and 429
	P50    float64     `json:"p50_ms"`
	P90    float64     `json:"p90_ms"`
	P99    float64     `json:"p99_ms"`
	Max    float64     `json:"max_ms"`
	Status map[int]int `json:"status"` // 0 is a transport failure
}

// ErrorRate is the share of requests that failed.
func (s Stat) ErrorRate() float64 {
	if s.Count == 0 {
		return 0
	}

	return float64(s.Errors) / float64(s.Count)
}

// Result is what a run found.
type Result struct {
	Scenario    string          `json:"scenario"`
	Concurrency int             `json:"concurrency"`
	TargetRate  float64         `json:"target_rps,omitempty"`
	Seconds     float64         `json:"seconds"`
	Requests    int             `json:"requests"`
	RPS         float64         `json:"rps"`
	ColdStarts  int             `json:"cold_starts"`
	Ops         map[string]Stat `json:"ops"`
}

// Primary is the stat the run is judged on: queries, or sign-ins.
func (r Result) Primary() Stat {
	if r.Scenario == Login {
		return r.Ops["login"]
	}

	return r.Ops["query"]
}

type sample struct {
	op     string
	status int
	d      time.Duration
	cold   bool
}

// Run sets up what the scenario needs, applies the load, tears down, and reports.
func Run(ctx context.Context, cfg Config) (Result, error) {
	if cfg.Duration <= 0 {
		cfg.Duration = 30 * time.Second
	}

	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 16
	}

	if cfg.Docs <= 0 {
		cfg.Docs = 100
	}

	if cfg.Query == "" {
		cfg.Query = "SELECT path FROM documents WHERE path = 'doc-0.md'"
	}

	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{
			Timeout:   60 * time.Second,
			Transport: &http.Transport{MaxIdleConns: cfg.Concurrency * 2, MaxIdleConnsPerHost: cfg.Concurrency * 2, IdleConnTimeout: 30 * time.Second},
		}
	}
	logf := func(f string, a ...any) {
		if cfg.Log != nil {
			cfg.Log(fmt.Sprintf(f, a...))
		}
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")

	var work func(ctx context.Context, rng *rand.Rand) []sample

	switch cfg.Scenario {
	case Query, Mixed:
		cl := client.New(cfg.BaseURL, cfg.Token)
		cl.UserAgent = "marquire-loadtest"

		db, err := cl.CreateDatabase(ctx, "loadtest-"+ids.Random(5))
		if err != nil {
			return Result{}, fmt.Errorf("create the test database: %w", err)
		}
		logf("created database %s", db.ID)

		if !cfg.Keep {
			defer func() {
				dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
				defer cancel()

				if err := cl.DeleteDatabaseNow(dctx, db.ID); err != nil {
					logf("could not delete the test database %s: %v", db.ID, err)
				}
			}()
		}

		var files []client.File
		for i := 0; i < cfg.Docs; i++ {
			files = append(files, client.File{Path: fmt.Sprintf("doc-%d.md", i), Content: []byte(fmt.Sprintf("# Document %d\n\nSome text about topic %d.\n", i, i%10))})
		}

		if _, err := cl.ImportFilesBatched(ctx, db.ID, sliceFiles(files), nil); err != nil {
			return Result{}, fmt.Errorf("seed the test database: %w", err)
		}
		// Wake the database before the clock starts: a cold start is measured on its own.
		if _, err := cl.SQL(ctx, db.ID, "SELECT 1"); err != nil {
			return Result{}, fmt.Errorf("first query: %w", err)
		}
		logf("seeded %d documents", cfg.Docs)
		sqlURL := cfg.BaseURL + "/v1/databases/" + db.ID + "/sql"
		docURL := cfg.BaseURL + "/v1/databases/" + db.ID + "/documents"
		work = func(ctx context.Context, rng *rand.Rand) []sample {
			if cfg.Scenario == Mixed && rng.IntN(10) == 0 {
				n := rng.IntN(cfg.Docs * 2)
				body := fmt.Sprintf(`{"path":"doc-%d.md","content":"# Document %d\n\nrewritten at %d"}`, n, n, time.Now().UnixNano())

				return []sample{do(ctx, cfg, "write", "PUT", docURL, cfg.Token, body)}
			}

			return []sample{do(ctx, cfg, "query", "POST", sqlURL, cfg.Token, mustJSON(map[string]string{"query": cfg.Query}))}
		}
	case Login:
		if cfg.Email == "" || cfg.Password == "" {
			return Result{}, errors.New("the login scenario needs an email and password")
		}
		work = func(ctx context.Context, _ *rand.Rand) []sample {
			login, loginBody := doBody(ctx, cfg, "login", "POST", cfg.BaseURL+"/v1/login", "", mustJSON(map[string]string{"email": cfg.Email, "password": cfg.Password}))

			out := []sample{login}
			if login.status != http.StatusOK {
				return out
			}
			// Sign out again, so a run does not leave thousands of sessions behind.
			var res struct {
				Token struct {
					Secret string
					Token  struct{ ID string }
				}
			}
			if json.Unmarshal(loginBody, &res) == nil && res.Token.Token.ID != "" {
				out = append(out, do(ctx, cfg, "logout", "DELETE", cfg.BaseURL+"/v1/sessions/"+res.Token.Token.ID, res.Token.Secret, ""))
			}

			return out
		}
	default:
		return Result{}, fmt.Errorf("unknown scenario %q (query, mixed or login)", cfg.Scenario)
	}

	logf("%s: %d workers for %s%s", cfg.Scenario, cfg.Concurrency, cfg.Duration, map[bool]string{true: fmt.Sprintf(" at %.0f requests a second", cfg.Rate)}[cfg.Rate > 0])

	runCtx, cancel := context.WithTimeout(ctx, cfg.Duration)
	defer cancel()
	start := time.Now()

	var due chan time.Time
	if cfg.Rate > 0 {
		due = make(chan time.Time, 4096)
		go func() {
			defer close(due)
			interval := time.Duration(float64(time.Second) / cfg.Rate)
			next := start

			for {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(time.Until(next)):
				}

				select {
				case due <- next:
				default: // the queue is full: the server is far behind, and the backlog already says so
				}
				next = next.Add(interval)
			}
		}()
	}

	var mu sync.Mutex
	var all []sample

	var wg sync.WaitGroup
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(w)))
			var mine []sample

			for runCtx.Err() == nil {
				t0 := time.Now()

				if due != nil {
					select {
					case t, ok := <-due:
						if !ok {
							goto done
						}
						t0 = t
					case <-runCtx.Done():
						goto done
					}
				}

				for _, s := range work(ctx, rng) {
					if due != nil && s.op != "logout" {
						s.d = time.Since(t0) // from when it was due, not when a worker got to it
					}
					mine = append(mine, s)
				}
			}
		done:
			mu.Lock()
			all = append(all, mine...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)

	return summarize(cfg, all, elapsed), nil
}

func sliceFiles(files []client.File) func() (client.File, bool, error) {
	i := 0

	return func() (client.File, bool, error) {
		if i >= len(files) {
			return client.File{}, false, nil
		}
		i++

		return files[i-1], true, nil
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// do sends one request and times it.
func do(ctx context.Context, cfg Config, op, method, url, token, body string) sample {
	s, _ := doBody(ctx, cfg, op, method, url, token, body)
	return s
}

// doBody is do that also returns the answer's body (up to 1 MiB).
func doBody(ctx context.Context, cfg Config, op, method, url, token, body string) (sample, []byte) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return sample{op: op}, nil
	}

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("User-Agent", "marquire-loadtest")
	t0 := time.Now()

	res, err := cfg.HTTP.Do(req)
	if err != nil {
		return sample{op: op, d: time.Since(t0)}, nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))

	return sample{op: op, status: res.StatusCode, d: time.Since(t0), cold: res.Header.Get("X-Marquire-Cold-Start") == "true"}, b
}

func summarize(cfg Config, all []sample, elapsed time.Duration) Result {
	r := Result{Scenario: cfg.Scenario, Concurrency: cfg.Concurrency, TargetRate: cfg.Rate, Seconds: elapsed.Seconds(), Ops: map[string]Stat{}}

	by := map[string][]sample{}
	for _, s := range all {
		by[s.op] = append(by[s.op], s)
		if s.cold {
			r.ColdStarts++
		}
	}

	for op, ss := range by {
		r.Ops[op] = stat(ss)
		r.Requests += len(ss)
	}
	r.RPS = float64(r.Requests) / elapsed.Seconds()

	return r
}

func stat(ss []sample) Stat {
	st := Stat{Count: len(ss), Status: map[int]int{}}

	ds := make([]time.Duration, 0, len(ss))
	for _, s := range ss {
		st.Status[s.status]++
		if s.status == 0 || s.status >= 500 || s.status == http.StatusTooManyRequests {
			st.Errors++
		}
		ds = append(ds, s.d)
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })

	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	if n := len(ds); n > 0 {
		st.P50, st.P90, st.P99, st.Max = ms(Percentile(ds, 50)), ms(Percentile(ds, 90)), ms(Percentile(ds, 99)), ms(ds[n-1])
	}

	return st
}

// Percentile is the nearest-rank percentile of sorted durations.
func Percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(p/100*float64(len(sorted)) + 0.999999999)
	rank = max(1, min(rank, len(sorted)))

	return sorted[rank-1]
}

// Report is a table for people.
func (r Result) Report() string {
	var b bytes.Buffer

	mode := "closed loop"
	if r.TargetRate > 0 {
		mode = fmt.Sprintf("open loop at %.0f/s", r.TargetRate)
	}
	fmt.Fprintf(&b, "%s, %d workers, %s: %d requests in %.1fs = %.0f/s", r.Scenario, r.Concurrency, mode, r.Requests, r.Seconds, r.RPS)

	if r.ColdStarts > 0 {
		fmt.Fprintf(&b, ", %d cold starts", r.ColdStarts)
	}
	fmt.Fprintf(&b, "\n%-8s %8s %7s %9s %9s %9s %9s  %s\n", "op", "count", "errors", "p50 ms", "p90 ms", "p99 ms", "max ms", "status")

	ops := make([]string, 0, len(r.Ops))
	for op := range r.Ops {
		ops = append(ops, op)
	}
	sort.Strings(ops)

	for _, op := range ops {
		s := r.Ops[op]

		codes := make([]int, 0, len(s.Status))
		for c := range s.Status {
			codes = append(codes, c)
		}
		sort.Ints(codes)
		var parts []string

		for _, c := range codes {
			name := fmt.Sprint(c)
			if c == 0 {
				name = "transport"
			}
			parts = append(parts, fmt.Sprintf("%s×%d", name, s.Status[c]))
		}
		fmt.Fprintf(&b, "%-8s %8d %7d %9.1f %9.1f %9.1f %9.1f  %s\n", op, s.Count, s.Errors, s.P50, s.P90, s.P99, s.Max, strings.Join(parts, " "))
	}

	return b.String()
}

// Verdict checks a result against limits and says what is wrong; nil means it passed. A zero
// limit is not checked.
func (r Result) Verdict(maxErrorRate float64, maxP99 time.Duration) error {
	p := r.Primary()

	var problems []string
	if p.Count == 0 {
		problems = append(problems, "no requests completed")
	}

	if maxErrorRate > 0 && p.ErrorRate() > maxErrorRate {
		problems = append(problems, fmt.Sprintf("error rate %.2f%% is over %.2f%%", p.ErrorRate()*100, maxErrorRate*100))
	}

	if maxP99 > 0 && p.Count > 0 && time.Duration(p.P99*float64(time.Millisecond)) > maxP99 {
		problems = append(problems, fmt.Sprintf("p99 %.1f ms is over %s", p.P99, maxP99))
	}

	if len(problems) == 0 {
		return nil
	}

	return errors.New(strings.Join(problems, "; "))
}
