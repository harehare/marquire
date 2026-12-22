//go:build unix

package agent_test

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

var (
	stubOnce sync.Once
	stubPath string
)

func stub(t *testing.T) string {
	t.Helper()
	stubOnce.Do(func() {
		dir, _ := os.MkdirTemp("", "stubdb")

		stubPath = filepath.Join(dir, "mq-db")
		if out, err := exec.Command("go", "build", "-o", stubPath, "./internal/stubdb").CombinedOutput(); err != nil {
			panic(string(out))
		}
	})

	return stubPath
}

type rig struct {
	t     *testing.T
	st    store.Store
	srv   *httptest.Server
	dir   string
	ctx   context.Context
	stop  context.CancelFunc
	done  chan struct{}
	agent *agent.Agent
	// down makes the control plane answer 503, as if it were failing.
	down atomic.Bool
	// loseReports makes that many of the next reports fail; reports counts those that arrive, by path.
	loseReports atomic.Int32
	reports     sync.Map
	// max is the agent's MaxDatabases.
	max int
	// measureEvery is the agent's MeasureEvery; zero is 50ms.
	measureEvery time.Duration
	// data is how the agent offers its databases; zero is loopback without TLS.
	data agent.DataPath
}

const token = "agent-secret"

func newRig(t *testing.T, id string, bins map[string]string) *rig {
	t.Helper()

	st, err := store.Open(context.Background(), "sqlite:"+filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	api := &agentapi.Server{Store: st, Unseal: func(s string) (string, error) { return s, nil }, Token: token, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Poll: 10 * time.Millisecond}
	r := &rig{t: t, st: st, dir: t.TempDir()}
	h := api.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if r.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		if strings.HasSuffix(q.URL.Path, "/report") {
			if r.loseReports.Add(-1) >= 0 {
				http.Error(w, "lost", http.StatusInternalServerError)
				return
			}
			n, _ := r.reports.LoadOrStore(q.URL.Path, new(atomic.Int32))
			n.(*atomic.Int32).Add(1)
		}
		h.ServeHTTP(w, q)
	}))
	t.Cleanup(srv.Close)
	r.srv = srv
	r.start(id, bins)

	return r
}

func (r *rig) start(id string, bins map[string]string) {
	r.ctx, r.stop = context.WithCancel(context.Background())
	sandboxed, err := sandbox.Enabled(false, slog.New(slog.DiscardHandler))
	if err != nil {
		r.t.Fatal(err)
	}
	r.agent = agent.New(agent.Config{Sandbox: sandboxed, ID: id, Dir: r.dir, Control: &agentapi.Client{Base: r.srv.URL, Token: token},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Binaries: bins, MaxDatabases: r.max, Data: r.data,
		Wait: 200 * time.Millisecond, StartTimeout: 5 * time.Second, StopTimeout: 3 * time.Second, ArchiveEvery: 50 * time.Millisecond, MeasureEvery: cmp.Or(r.measureEvery, 50*time.Millisecond), RestartBackoff: 50 * time.Millisecond, ControlBackoff: 20 * time.Millisecond, ControlBackoffMax: 100 * time.Millisecond})

	r.done = make(chan struct{})
	go func() { _ = r.agent.Run(r.ctx); close(r.done) }()
	r.t.Cleanup(r.shutdown)
}

func (r *rig) shutdown() {
	r.stop()

	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		r.t.Error("agent did not stop")
	}
}

func (r *rig) put(run string, gen int64, cfg store.DatabaseConfig) store.Instance {
	r.t.Helper()
	now := time.Now()

	in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Config: cfg, Generation: gen, DataKey: "key-" + ids.Random(8), Run: store.RunState(run), CreatedAt: now, UpdatedAt: now}
	if err := r.st.PutInstance(context.Background(), in); err != nil {
		r.t.Fatal(err)
	}

	return in
}

func (r *rig) get(id string) store.Instance {
	in, err := r.st.GetInstance(context.Background(), ids.DatabaseID(id))
	if err != nil {
		r.t.Fatal(err)
	}

	return in
}

func (r *rig) until(id, what string, ok func(store.Instance) bool) store.Instance {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)

	var in store.Instance
	for time.Now().Before(deadline) {
		if in, _ = r.st.GetInstance(context.Background(), ids.DatabaseID(id)); ok(in) {
			return in
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("timed out waiting for %s; instance is %+v", what, in)

	return in
}

func phase(p store.InstancePhase) func(store.Instance) bool {
	return func(in store.Instance) bool { return in.Phase == p }
}

func call(t *testing.T, addr, path, key string) int {
	t.Helper()

	req, _ := http.NewRequest("POST", "http://"+addr+path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	res.Body.Close()

	return res.StatusCode
}

func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()

	return true
}

func bins(t *testing.T) map[string]string { return map[string]string{"0.4.2": stub(t)} }

func TestStartsReportsAndServesWithItsKey(t *testing.T) {
	t.Setenv("MARQUIRE_AGENT_TOKEN", "must-not-reach-children")
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})

	got := r.until(string(in.DatabaseID), "running", phase("running"))
	if got.AgentID != "a1" || got.ObservedGeneration != 1 || got.Addr == "" {
		t.Fatalf("report: %+v", got)
	}

	if c := call(t, got.Addr, "/sql", in.DataKey); c != 200 {
		t.Fatalf("with key: %d", c)
	}

	if c := call(t, got.Addr, "/sql", ""); c != 401 {
		t.Fatalf("without key: %d", c)
	}
	dir := filepath.Join(r.dir, string(in.DatabaseID))
	argv, _ := os.ReadFile(filepath.Join(dir, "argv.txt"))
	// mq-db picks the port and says which; the instance is writable by its owner.
	for _, want := range []string{"--port 0", "--writable", "--shutdown-timeout"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("mq-db was started without %q: %s", want, argv)
		}
	}

	if strings.Contains(string(argv), in.DataKey) {
		t.Fatalf("the key is on the command line: %s", argv)
	}

	env, _ := os.ReadFile(filepath.Join(dir, "env.txt"))
	if strings.Contains(string(env), "MQ_DB_") || strings.Contains(string(env), "MARQUIRE_AGENT_TOKEN") {
		t.Fatalf("child environment: %s", env)
	}
	// Every key is in a keys file as a hash: the instance's own key (all scopes) and the keys
	// derived from it. No secret is written to the file, argv or the environment.
	kf, _ := os.ReadFile(filepath.Join(dir, "keys.json"))

	var parsed struct {
		Keys []struct {
			ID     string   `json:"id"`
			SHA256 string   `json:"sha256"`
			Scopes []string `json:"scopes"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(kf, &parsed); err != nil || len(parsed.Keys) != 4 || !strings.Contains(string(argv), "--keys-file "+filepath.Join(dir, "keys.json")) {
		t.Fatalf("keys file %q (%v), argv %s", kf, err, argv)
	}

	for _, k := range parsed.Keys {
		tier := datakey.Tier(k.ID)
		if k.SHA256 != datakey.Hash(datakey.Derive(in.DataKey, tier)) || strings.Join(k.Scopes, ",") != strings.Join(tier.Scopes(), ",") {
			t.Fatalf("key %+v", k)
		}

		if strings.Contains(string(kf), datakey.Derive(in.DataKey, tier)) || strings.Contains(string(kf), in.DataKey) {
			t.Fatal("a secret is in the keys file")
		}
	}
	// It runs in an empty directory, so a document path chosen by a tenant reaches no host file.
	if cwd, _ := os.ReadFile(filepath.Join(dir, "cwd.txt")); !strings.HasSuffix(string(cwd), string(filepath.Separator)+"files") {
		t.Fatalf("working directory %q", cwd)
	}

	if left, _ := os.ReadDir(filepath.Join(dir, "files")); len(left) != 0 {
		t.Fatalf("the working directory is not empty: %v", left)
	}

	if _, err := os.Stat(filepath.Join(dir, "store.mq-db")); err != nil {
		t.Fatalf("store was not created: %v", err)
	}
}

func TestScaleToZeroKeepsTheDataAndComesBack(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	up := r.until(string(in.DatabaseID), "running", phase("running"))
	storePath := filepath.Join(r.dir, string(in.DatabaseID), "store.mq-db")
	before, _ := os.Stat(storePath)

	if err := r.st.SetInstanceRun(context.Background(), in.DatabaseID, "stopped", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.until(string(in.DatabaseID), "stopped", phase("stopped"))

	if listening(up.Addr) {
		t.Fatal("the process is still listening")
	}

	if err := r.st.SetInstanceRun(context.Background(), in.DatabaseID, "running", time.Now()); err != nil {
		t.Fatal(err)
	}
	again := r.until(string(in.DatabaseID), "running again", phase("running"))

	after, _ := os.Stat(storePath)
	if !before.ModTime().Equal(after.ModTime()) || call(t, again.Addr, "/sql", in.DataKey) != 200 {
		t.Fatal("data changed or the instance does not serve")
	}
}

func TestConfigChangeRestartsButAGenerationBumpAloneDoesNot(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))
	pid := func() string {
		b, _ := os.ReadFile(filepath.Join(r.dir, string(in.DatabaseID), "pid"))
		return string(b)
	}
	p1 := pid()

	in.Generation, in.UpdatedAt = 2, time.Now() // a rename: new generation, same spec
	if err := r.st.PutInstance(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	r.until(string(in.DatabaseID), "generation 2 observed", func(x store.Instance) bool { return x.ObservedGeneration == 2 && x.Phase == "running" })

	if pid() != p1 {
		t.Fatal("restarted for a change that does not affect mq-db")
	}

	five := 5

	in.Generation, in.Config = 3, store.DatabaseConfig{TimeoutS: &five}
	if err := r.st.PutInstance(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	r.until(string(in.DatabaseID), "generation 3 observed", func(x store.Instance) bool { return x.ObservedGeneration == 3 && x.Phase == "running" })

	argv, _ := os.ReadFile(filepath.Join(r.dir, string(in.DatabaseID), "argv.txt"))
	if !strings.Contains(string(argv), "--timeout 5") || pid() == p1 {
		t.Fatalf("not restarted with the new config: %s", argv)
	}
}

func TestACrashIsReportedAndTheProcessComesBack(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	up := r.until(string(in.DatabaseID), "running", phase("running"))
	call(t, up.Addr, "/die", in.DataKey) // the stub exits with status 7

	failed := r.until(string(in.DatabaseID), "failed", phase("failed"))
	if !strings.Contains(failed.Message, "exit status 7") {
		t.Fatalf("message = %q", failed.Message)
	}

	again := r.until(string(in.DatabaseID), "restarted", phase("running"))
	if call(t, again.Addr, "/sql", in.DataKey) != 200 {
		t.Fatal("restarted instance does not serve")
	}
}

func TestStartFailureIsReportedWithoutLeakingTheKeyAndRecovers(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	now := time.Now()
	in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Generation: 1, DataKey: "key-secret-value", Run: "running", CreatedAt: now, UpdatedAt: now}

	dir := filepath.Join(r.dir, string(in.DatabaseID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	trap := filepath.Join(dir, "crash-on-start")
	if err := os.WriteFile(trap, []byte("key-secret-value and "+in.DataKey), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := r.st.PutInstance(context.Background(), in); err != nil {
		t.Fatal(err)
	}

	failed := r.until(string(in.DatabaseID), "failed", phase("failed"))
	if !strings.Contains(failed.Message, "simulated failure") || !strings.Contains(failed.Message, "[redacted]") || strings.Contains(failed.Message, "key-secret-value") {
		t.Fatalf("message = %q", failed.Message)
	}
	os.Remove(trap) // the cause is fixed; the agent retries on its own
	r.until(string(in.DatabaseID), "recovered", phase("running"))
}

func TestAVersionThisAgentLacksIsReportedFailed(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	in.MqdbVersion, in.Generation = "9.9.9", 2
	// A different instance asking for a version no binary provides.
	other := r.put("running", 1, store.DatabaseConfig{})

	other.MqdbVersion = "9.9.9"
	if err := r.st.PutInstance(context.Background(), other); err != nil {
		t.Fatal(err)
	}

	got := r.until(string(other.DatabaseID), "failed", phase("failed"))
	if !strings.Contains(got.Message, "9.9.9 is not installed") {
		t.Fatalf("message = %q", got.Message)
	}
	r.until(string(in.DatabaseID), "the other instance is unaffected", phase("running"))
}

func TestAbsentRemovesProcessAndData(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})

	up := r.until(string(in.DatabaseID), "running", phase("running"))
	if err := r.st.SetInstanceRun(context.Background(), in.DatabaseID, "absent", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.until(string(in.DatabaseID), "absent", phase("absent"))

	if listening(up.Addr) {
		t.Fatal("process still running")
	}

	if _, err := os.Stat(filepath.Join(r.dir, string(in.DatabaseID))); !os.IsNotExist(err) {
		t.Fatalf("data left behind: %v", err)
	}
}

func TestAnInstanceBelongsToOneAgent(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "claimed by a1", phase("running"))

	dir2 := t.TempDir()
	a2 := agent.New(agent.Config{ID: "a2", Dir: dir2, Control: &agentapi.Client{Base: r.srv.URL, Token: token}, Binaries: bins(t),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: 100 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { _ = a2.Run(ctx); close(done) }()
	time.Sleep(600 * time.Millisecond)
	cancel()
	<-done

	if entries, _ := os.ReadDir(dir2); len(entries) != 0 {
		t.Fatalf("a2 touched an instance it does not own: %v", entries)
	}

	if got := r.get(string(in.DatabaseID)); got.AgentID != "a1" || got.Phase != "running" {
		t.Fatalf("ownership changed: %+v", got)
	}
}

func TestStoppingTheAgentStopsItsProcesses(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	up := r.until(string(in.DatabaseID), "running", phase("running"))
	r.shutdown()

	if listening(up.Addr) {
		t.Fatal("a child outlived the agent")
	}
}

func TestALeftoverProcessFromACrashedAgentIsStopped(t *testing.T) {
	bin := stub(t)
	r := newRig(t, "a1", bins(t))
	r.shutdown() // no agent is running now

	id := ids.New()
	dir := filepath.Join(r.dir, id)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "store.mq-db"), []byte("x"), 0o600)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cmd := exec.Command(bin, "serve", "--db", filepath.Join(dir, "store.mq-db"), "--host", "127.0.0.1", "--port", strconv.Itoa(p))

	cmd.Env = []string{"MQ_DB_API_KEY=k"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})

	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	_ = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)+" "+bin+"\n"), 0o600)

	deadline := time.Now().Add(5 * time.Second)
	for !listening("127.0.0.1:"+strconv.Itoa(p)) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	r.start("a1", bins(t)) // the restarted agent finds the leftover

	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the leftover process was not stopped")
	}
}

// While the control plane is unreachable, running databases keep serving, and the agent catches
// up with whatever changed as soon as the control plane is back.
func TestInstancesKeepServingWhileTheControlPlaneIsDown(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	up := r.until(string(in.DatabaseID), "running", phase("running"))

	r.down.Store(true)
	time.Sleep(600 * time.Millisecond) // several failed polls

	if c := call(t, up.Addr, "/sql", in.DataKey); c != 200 {
		t.Fatalf("the database stopped serving while the control plane was down: %d", c)
	}
	// A change made meanwhile (scale to zero) is applied once the control plane is back, not before.
	if err := r.st.SetInstanceRun(context.Background(), in.DatabaseID, "stopped", time.Now()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	if !listening(up.Addr) {
		t.Fatal("a change was applied without the control plane")
	}
	r.down.Store(false)
	r.until(string(in.DatabaseID), "stopped after recovery", phase("stopped"))

	if listening(up.Addr) {
		t.Fatal("still listening after the change")
	}
}

func TestControlWaitGrowsIsCappedAndJittered(t *testing.T) {
	mk := func(rnd float64) *agent.Agent {
		return agent.New(agent.Config{ID: "a", Dir: t.TempDir(), ControlBackoff: time.Second, ControlBackoffMax: 30 * time.Second, Rand: func() float64 { return rnd }})
	}
	lo, hi := mk(0), mk(0.999999)
	prevLo := time.Duration(0)

	for n, nominal := range []time.Duration{1, 2, 4, 8, 16, 30, 30, 30} {
		nominal *= time.Second
		if got := lo.ControlWait(n + 1); got != nominal/2 {
			t.Errorf("attempt %d, no jitter: %v, want %v", n+1, got, nominal/2)
		}

		if got := hi.ControlWait(n + 1); got < nominal*99/100 || got >= nominal {
			t.Errorf("attempt %d, full jitter: %v, want just under %v", n+1, got, nominal)
		}

		if lo.ControlWait(n+1) < prevLo {
			t.Errorf("wait shrank at attempt %d", n+1)
		}
		prevLo = lo.ControlWait(n + 1)
	}

	if got := hi.ControlWait(1000); got >= 30*time.Second {
		t.Errorf("not capped: %v", got)
	}
}

func TestRotatingTheKeyReloadsItInPlaceAndRevokesTheOldOne(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	ctx := context.Background()
	in := r.put("running", 1, store.DatabaseConfig{})
	got := r.until(string(in.DatabaseID), "running", phase("running"))
	pid := func() string {
		b, _ := os.ReadFile(filepath.Join(r.dir, string(in.DatabaseID), "pid"))
		return string(b)
	}
	before := pid()
	next := "next-" + ids.Random(8)
	monitor := func(k string) string { return datakey.Derive(k, datakey.Monitor) }

	// Stage the new key: the instance accepts both, and the agent says it has applied that.
	staged, err := r.st.BeginKeyRotation(ctx, in.DatabaseID, next, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.until(string(in.DatabaseID), "epoch applied", func(i store.Instance) bool { return i.ObservedKeyEpoch >= staged.KeyEpoch })

	for _, k := range []string{in.DataKey, next, monitor(in.DataKey), monitor(next)} {
		if call(t, got.Addr, "/version", k) != 200 {
			t.Fatalf("key %q is not accepted while both are", k)
		}
	}

	if call(t, got.Addr, "/sql", monitor(next)) != 401 {
		t.Fatal("a monitor key may read data")
	}

	// Promote: the new key is current, the old one stays accepted for the grace period.
	if ids, err := r.st.PromoteStagedKeys(ctx, time.Now()); err != nil || len(ids) != 1 {
		t.Fatalf("promote: %v %v", ids, err)
	}

	p := r.get(string(in.DatabaseID))
	if p.DataKey != next || p.PrevDataKey != in.DataKey || p.NextDataKey != "" {
		t.Fatalf("after promotion: %+v", p)
	}
	r.until(string(in.DatabaseID), "promoted epoch applied", func(i store.Instance) bool { return i.ObservedKeyEpoch >= p.KeyEpoch })

	if call(t, got.Addr, "/sql", in.DataKey) != 200 || call(t, got.Addr, "/sql", next) != 200 {
		t.Fatal("the previous key must keep working during the grace period")
	}

	// The grace period ends: the old key stops working, and the process was never restarted.
	if ids, err := r.st.ExpirePreviousKeys(ctx, time.Now().Add(time.Minute), time.Now()); err != nil || len(ids) != 1 {
		t.Fatalf("expire: %v %v", ids, err)
	}
	e := r.get(string(in.DatabaseID))
	r.until(string(in.DatabaseID), "expiry applied", func(i store.Instance) bool { return i.ObservedKeyEpoch >= e.KeyEpoch })

	for _, k := range []string{in.DataKey, monitor(in.DataKey)} {
		if call(t, got.Addr, "/sql", k) != 401 || call(t, got.Addr, "/version", k) != 401 {
			t.Fatalf("the old key %q still works", k)
		}
	}

	if call(t, got.Addr, "/sql", next) != 200 {
		t.Fatal("the new key stopped working")
	}

	if pid() != before || r.get(string(in.DatabaseID)).Phase != "running" {
		t.Fatal("rotating restarted the process")
	}
}

func TestRevokingRotationDropsTheOldKeyAtOnce(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	ctx := context.Background()
	in := r.put("running", 1, store.DatabaseConfig{})
	got := r.until(string(in.DatabaseID), "running", phase("running"))
	next := "next-" + ids.Random(8)
	staged, _ := r.st.BeginKeyRotation(ctx, in.DatabaseID, next, true, time.Now())
	r.until(string(in.DatabaseID), "staged", func(i store.Instance) bool { return i.ObservedKeyEpoch >= staged.KeyEpoch })

	if _, err := r.st.PromoteStagedKeys(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	p := r.get(string(in.DatabaseID))
	if p.PrevDataKey != "" {
		t.Fatalf("a revoking rotation kept the old key: %+v", p)
	}
	r.until(string(in.DatabaseID), "applied", func(i store.Instance) bool { return i.ObservedKeyEpoch >= p.KeyEpoch })

	if call(t, got.Addr, "/sql", in.DataKey) != 401 || call(t, got.Addr, "/sql", next) != 200 {
		t.Fatal("the old key must stop and the new one work")
	}
}

func TestAStoppedInstanceAppliesAKeyChangeAtItsNextStart(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	ctx := context.Background()
	in := r.put("stopped", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "stopped", phase("stopped"))
	next := "next-" + ids.Random(8)
	staged, _ := r.st.BeginKeyRotation(ctx, in.DatabaseID, next, false, time.Now())
	r.until(string(in.DatabaseID), "epoch seen while stopped", func(i store.Instance) bool { return i.ObservedKeyEpoch >= staged.KeyEpoch })

	if err := r.st.SetInstanceRun(ctx, in.DatabaseID, "running", time.Now()); err != nil {
		t.Fatal(err)
	}

	got := r.until(string(in.DatabaseID), "running", phase("running"))
	if call(t, got.Addr, "/sql", next) != 200 || call(t, got.Addr, "/sql", in.DataKey) != 200 {
		t.Fatal("both keys must work after the start")
	}
}

// The control plane's data directory defaults to ./marquire-data, and mq-db runs in other
// directories, so a relative directory or binary path must still work.
func TestRelativeDirectoryAndBinaryPathsWork(t *testing.T) {
	stub := stub(t)
	wd := t.TempDir()
	t.Chdir(wd)

	rel, err := filepath.Rel(wd, stub)
	if err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(context.Background(), "sqlite:"+filepath.Join(wd, "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	api := &agentapi.Server{Store: st, Unseal: func(s string) (string, error) { return s, nil }, Token: token, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Poll: 10 * time.Millisecond}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	a := agent.New(agent.Config{ID: "a1", Dir: "data/agent", Control: &agentapi.Client{Base: srv.URL, Token: token},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Binaries: map[string]string{"0.4.2": rel},
		Wait: 200 * time.Millisecond, StartTimeout: 5 * time.Second, StopTimeout: 3 * time.Second})
	done := make(chan struct{})

	go func() { _ = a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	now := time.Now()

	in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Generation: 1, DataKey: "k-" + ids.Random(8), Run: "running", CreatedAt: now, UpdatedAt: now}
	if err := st.PutInstance(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)

	for {
		got, _ := st.GetInstance(context.Background(), in.DatabaseID)
		if got.Phase == "running" {
			if call(t, got.Addr, "/sql", in.DataKey) != 200 {
				t.Fatal("does not serve")
			}
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("never ran: %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := os.Stat(filepath.Join(wd, "data", "agent", string(in.DatabaseID), "store.mq-db")); err != nil {
		t.Fatalf("the store is not under the data directory: %v", err)
	}
}

// A running database's size is read from mq-db's /version (with the monitor key) and reported; a
// stopped one keeps its last reading.
func TestTheSizeOfARunningDatabaseIsReported(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})

	got := r.until(string(in.DatabaseID), "a size reading", func(i store.Instance) bool { return i.StoreBytes != nil && i.Documents != nil && i.MeasuredAt != nil })
	if *got.StoreBytes != 4096 || *got.Documents != 3 || got.Phase != "running" {
		t.Fatalf("%+v", got)
	}
}

func TestTheSizeIsReadOnceMoreBeforeADatabaseStops(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	r.shutdown()
	r.measureEvery = time.Hour // no periodic reading gets in first
	r.start("a1", bins(t))

	in := r.put("running", 1, store.DatabaseConfig{})
	if got := r.until(string(in.DatabaseID), "running", phase("running")); got.StoreBytes != nil {
		t.Fatalf("measured already: %+v", got)
	}

	if err := r.st.SetInstanceRun(context.Background(), in.DatabaseID, "stopped", time.Now()); err != nil {
		t.Fatal(err)
	}

	got := r.until(string(in.DatabaseID), "stopped", phase("stopped"))
	if got.StoreBytes == nil || *got.StoreBytes != 4096 || got.Documents == nil || *got.Documents != 3 {
		t.Fatalf("%+v", got)
	}
}

// Two agents share one control plane. The first has room for one database, so the second
// database goes to the other agent; databases an agent owns are never taken away.
func TestAFullAgentLeavesNewDatabasesToAnother(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	r.shutdown()
	r.max = 1
	r.start("a1", bins(t))
	a2dir := t.TempDir()
	a2 := agent.New(agent.Config{ID: "a2", Dir: a2dir, Control: &agentapi.Client{Base: r.srv.URL, Token: token}, Binaries: bins(t),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Wait: 100 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	first := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(first.DatabaseID), "claimed by a1", phase("running"))
	second := r.put("running", 1, store.DatabaseConfig{})
	time.Sleep(500 * time.Millisecond) // a1 is the only agent and is offered it: it must decline

	go func() { _ = a2.Run(ctx); close(done) }()

	got := r.until(string(second.DatabaseID), "claimed by a2", phase("running"))
	if got.AgentID != "a2" || r.get(string(first.DatabaseID)).AgentID != "a1" {
		t.Fatalf("placement: first on %q, second on %q", r.get(string(first.DatabaseID)).AgentID, got.AgentID)
	}

	if _, err := os.Stat(filepath.Join(r.dir, string(second.DatabaseID))); !os.IsNotExist(err) {
		t.Fatalf("the full agent made room for a database it did not take: %v", err)
	}
}

// A move that cannot make its copy costs no downtime: the database stays where it is, serving,
// and says why.
func TestAMoveThatCannotCopyKeepsServing(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))

	if err := r.st.SetInstanceMove(context.Background(), in.DatabaseID, "a1", "a2", time.Now()); err != nil {
		t.Fatal(err)
	}
	got := r.until(string(in.DatabaseID), "a reason", func(in store.Instance) bool { return strings.Contains(in.Message, "cannot move") })

	if got.AgentID != "a1" || got.MoveTo != "a2" || got.Phase != store.PhaseRunning || !listening(got.Addr) {
		t.Fatalf("%+v", got)
	}

	if err := r.st.SetInstanceMove(context.Background(), in.DatabaseID, "a1", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.until(string(in.DatabaseID), "called off", func(in store.Instance) bool { return in.Message == "" && in.Phase == store.PhaseRunning })
}

func (r *rig) reportsFor(id string) int32 {
	n, ok := r.reports.Load("/agent/v1/instances/" + id + "/report")
	if !ok {
		return 0
	}

	return n.(*atomic.Int32).Load()
}

// quiet starts the agent again without size readings, which are reports of their own.
func (r *rig) quiet(id string) {
	r.shutdown()
	r.measureEvery = -1
	r.start(id, bins(r.t))
}

func TestAChangeToOneDatabaseDoesNotMakeTheOthersReport(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	r.quiet("a1")
	first := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(first.DatabaseID), "running", phase(store.PhaseRunning))
	before := r.reportsFor(string(first.DatabaseID))

	for range 3 {
		other := r.put("running", 1, store.DatabaseConfig{})
		r.until(string(other.DatabaseID), "running", phase(store.PhaseRunning))
	}

	if got := r.reportsFor(string(first.DatabaseID)); got != before {
		t.Fatalf("an unchanged database reported %d more times", got-before)
	}
}

func TestALostReportIsSentAgain(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	r.quiet("a1")
	r.loseReports.Store(3) // starting, running, and running sent again
	in := r.put("running", 1, store.DatabaseConfig{})

	r.until(string(in.DatabaseID), "running", phase(store.PhaseRunning))
}
