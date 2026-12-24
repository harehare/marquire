// Package agentapi is the wire protocol between the control plane and agents. Agents pull:
// they long-poll for the instances they should run and report what they observe, so the control
// plane never needs a route to an agent. It is separate from the tenant-facing /v1 API, has its
// own credential, and is not part of api/openapi.yaml.
package agentapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"

	"github.com/harehare/marquire/internal/pki"
	"github.com/harehare/marquire/internal/store"
)

// Instance is one entry of an agent's work list. DataKey is the secret the agent gives to
// mq-db as its API key, so it must only travel over a channel the operator trusts (TLS).
type Instance struct {
	ID          string               `json:"id"`
	MqdbVersion string               `json:"mqdb_version"`
	Generation  int64                `json:"generation"`
	Run         store.RunState       `json:"run"`
	Config      store.DatabaseConfig `json:"config"`
	DataKey     string               `json:"data_key"`
	// NextDataKey and PrevDataKey are further keys the instance must accept (a rotation in
	// progress, and the key it moved from). KeyEpoch changes whenever the set of keys does.
	NextDataKey string `json:"next_data_key,omitempty"`
	PrevDataKey string `json:"prev_data_key,omitempty"`
	KeyEpoch    int64  `json:"key_epoch,omitempty"`
	// Traceparent lets the agent continue the trace of the job that wrote this spec.
	Traceparent string `json:"traceparent,omitempty"`
	// Epoch counts takeovers; ReplicaEpoch is the one whose replica was last copied, to rebuild from.
	Epoch        int64 `json:"epoch,omitempty"`
	ReplicaEpoch int64 `json:"replica_epoch,omitempty"`
	// Copied says there is a copy, so a host without the store must rebuild it, not start empty.
	Copied bool `json:"copied,omitempty"`
	// MoveTo asks the agent to hand the database to another (Report.Handoff).
	MoveTo string `json:"move_to,omitempty"`
	// Limits are what the database may use while it runs: its organization's plan, and whatever an
	// operator set for the organization. A zero field leaves it to the agent's own default.
	Limits *Limits `json:"limits,omitempty"`
}

// Limits of a running database. A change does not restart it: memory and CPU reach the running
// process, the rest applies when it next starts.
type Limits struct {
	MemoryBytes int64   `json:"memory_bytes,omitempty"`
	CPUs        float64 `json:"cpus,omitempty"`
	// QueryTimeoutS is the longest one request may run.
	QueryTimeoutS int `json:"query_timeout_s,omitempty"`
	// MaxFileBytes is the size no file of the database may pass.
	MaxFileBytes int64 `json:"max_file_bytes,omitempty"`
}

// Op is a one-off job for the agent's host: take a backup, restore one, or remove one. The
// agent runs every pending op it is shown and reports the result; ops are repeatable, because an
// agent that dies mid-way is shown the op again.
type Op struct {
	ID               string               `json:"id"`
	Kind             store.InstanceOpKind `json:"kind"`
	DatabaseID       string               `json:"database_id"`
	SourceDatabaseID string               `json:"source_database_id,omitempty"`
	BackupID         string               `json:"backup_id"`
	// ToTime is for a restore: the point in time to restore to (RFC 3339); empty means the latest.
	ToTime      string `json:"to_time,omitempty"`
	MqdbVersion string `json:"mqdb_version"`
	// Asked is when the op was last asked for. A failed one asked for again must not look like
	// the list the agent already has, or it would never be sent.
	Asked int64 `json:"asked,omitempty"`
}

type List struct {
	Instances []Instance `json:"instances"`
	Ops       []Op       `json:"ops"`
}

// OpReport is the result of an op. State is succeeded, failed (the control plane may ask again)
// or rejected (it can never succeed, such as a backup this host does not have).
type OpReport struct {
	Agent   string                `json:"agent"`
	State   store.InstanceOpState `json:"state"`
	Bytes   int64                 `json:"bytes,omitempty"`
	Message string                `json:"message,omitempty"`
}

type Report struct {
	Agent              string              `json:"agent"`
	ObservedGeneration int64               `json:"observed_generation"`
	ObservedKeyEpoch   int64               `json:"observed_key_epoch,omitempty"`
	Phase              store.InstancePhase `json:"phase"`
	// Epoch is the instance's, so that a report from before a takeover is refused.
	Epoch   int64  `json:"epoch,omitempty"`
	Addr    string `json:"addr,omitempty"`
	Message string `json:"message,omitempty"`
	// StoreBytes and Documents are a fresh size reading, sent now and then; absent otherwise.
	StoreBytes *int64 `json:"store_bytes,omitempty"`
	Documents  *int64 `json:"documents,omitempty"`
	// MemoryBytes and CPUMicros come with a size reading: what the process holds, and the CPU time
	// it has used since it started. Absent where the agent cannot read them.
	MemoryBytes *int64 `json:"memory_bytes,omitempty"`
	CPUMicros   *int64 `json:"cpu_micros,omitempty"`
	// Handoff says the data is stopped and wholly copied: the agent it moves to may have it.
	Handoff bool `json:"handoff,omitempty"`
	// ReplicatedAt is up to when a replicated database's data is off the host.
	ReplicatedAt *time.Time `json:"replicated_at,omitempty"`
}

type claim struct {
	Agent string `json:"agent"`
}

var (
	agentRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	addrRe  = regexp.MustCompile(`^(https://)?[A-Za-z0-9.\-\[\]:]{1,100}:[0-9]{1,5}$`)
	phases  = map[store.InstancePhase]bool{store.PhaseStarting: true, store.PhaseRunning: true, store.PhaseStopped: true, store.PhaseFailed: true, store.PhaseAbsent: true}
)

const maxWait = 30 * time.Second

// Server serves the agent protocol.
type Server struct {
	Store  store.Store
	Unseal func(string) (string, error)
	Token  string // shared secret; empty disables the API
	Log    *slog.Logger
	Now    func() time.Time
	// Poll is the shortest time between two reads of the store by a waiting request. If the store
	// cannot signal changes (store.Watcher), it is how often the request looks.
	Poll time.Duration
	// Fallback is how often a waiting request looks without a signal, in case one was lost.
	Fallback time.Duration
	// RequireClientCert demands a client certificate verified by the TLS layer (mutual TLS) in
	// addition to the token: either one alone is not enough.
	RequireClientCert bool
	// AllowAnyCertName stops requiring that the certificate's name is the agent's name. It is
	// for certificates issued under other names; any agent can then speak for any other.
	AllowAnyCertName bool
	// ExportDir is where uploaded backup exports are kept (<op id>.tar.gz). Empty disables uploads.
	ExportDir string
	// MaxExportBytes caps one upload; default 16 GiB.
	MaxExportBytes int64
}

func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}

	if s.Poll == 0 {
		s.Poll = 250 * time.Millisecond
	}

	if s.Fallback == 0 {
		s.Fallback = 5 * time.Second
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent/v1/instances", s.list)
	mux.HandleFunc("POST /agent/v1/instances/{id}/claim", s.claim)
	mux.HandleFunc("POST /agent/v1/instances/{id}/report", s.report)
	mux.HandleFunc("POST /agent/v1/ops/{id}/report", s.reportOp)
	mux.HandleFunc("PUT /agent/v1/ops/{id}/artifact", s.artifact)
	mux.HandleFunc("GET /agent/v1/uploads", func(w http.ResponseWriter, _ *http.Request) {
		if s.ExportDir == "" {
			fail(w, http.StatusMisdirectedRequest, "exports are kept by the control plane")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	return s.auth(mux)
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.RequireClientCert {
			if _, ok := pki.VerifiedPeer(r.TLS); !ok {
				fail(w, http.StatusForbidden, "a client certificate issued by the agent CA is required")
				return
			}
		}

		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.Token == "" || !ok || subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "invalid agent credentials")

			return
		}
		next.ServeHTTP(w, r)
	})
}

// speaksFor refuses a certificate issued to another agent: the CA says who is calling, so nobody
// may be shown another agent's keys, or report for it, by giving its name.
func (s *Server) speaksFor(w http.ResponseWriter, r *http.Request, agent string) bool {
	if !s.RequireClientCert || s.AllowAnyCertName {
		return true
	}

	name, _ := pki.VerifiedPeer(r.TLS)
	if name == agent {
		return true
	}
	s.Log.Warn("agent: certificate issued for another name", "certificate", name, "agent", agent)
	fail(w, http.StatusForbidden, "the client certificate was issued for another agent name")

	return false
}

func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "detail": msg})
}

func (s *Server) snapshot(ctx context.Context, agent string) (List, string, error) {
	rows, err := s.Store.ListInstances(ctx, agent)
	if err != nil {
		return List{}, "", err
	}

	if rows, err = s.offered(ctx, agent, rows); err != nil {
		return List{}, "", err
	}
	out := List{Instances: []Instance{}}
	orgs := map[ids.OrgID]*Limits{} // what each organization's databases may use, read once

	for _, in := range rows {
		item := Instance{ID: string(in.DatabaseID), MqdbVersion: in.MqdbVersion, Generation: in.Generation, Run: in.Run, Config: in.Config, KeyEpoch: in.KeyEpoch, Traceparent: in.Traceparent}
		// Every agent is shown a database nobody has claimed, so it carries no keys: the one
		// that claims it sees them in its next list.
		if in.AgentID == "" {
			out.Instances = append(out.Instances, item)
			continue
		}

		key, err := s.Unseal(in.DataKey)
		if err != nil {
			return List{}, "", fmt.Errorf("instance %s: %w", in.DatabaseID, err)
		}

		item.DataKey, item.Epoch, item.ReplicaEpoch = key, in.Epoch, in.ReplicaEpoch
		item.Copied, item.MoveTo = in.ReplicatedAt != nil, in.MoveTo

		limits, seen := orgs[in.OrgID]
		if !seen {
			if limits, err = s.limitsOf(ctx, in.OrgID); err != nil {
				return List{}, "", err
			}
			orgs[in.OrgID] = limits
		}
		item.Limits = limits
		for sealed, dst := range map[string]*string{in.NextDataKey: &item.NextDataKey, in.PrevDataKey: &item.PrevDataKey} {
			if sealed == "" {
				continue
			}

			if *dst, err = s.Unseal(sealed); err != nil {
				return List{}, "", fmt.Errorf("instance %s: %w", in.DatabaseID, err)
			}
		}
		out.Instances = append(out.Instances, item)
	}

	ops, err := s.Store.ListPendingOps(ctx, agent)
	if err != nil {
		return List{}, "", err
	}

	out.Ops = []Op{}
	for _, op := range ops {
		out.Ops = append(out.Ops, Op{ID: op.ID, Kind: op.Kind, DatabaseID: string(op.DatabaseID), SourceDatabaseID: string(op.SourceDatabaseID), BackupID: op.BackupID, ToTime: op.ToTime, MqdbVersion: op.MqdbVersion, Asked: op.UpdatedAt.UnixMicro()})
	}
	b, _ := json.Marshal(out)
	sum := sha256.Sum256(b)

	return out, `"` + hex.EncodeToString(sum[:12]) + `"`, nil
}

// list answers with the agent's work list. With If-None-Match and ?wait=N it holds the request
// until the list changes (long poll) or N seconds pass (304).
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	agent := r.URL.Query().Get("agent")
	if !agentRe.MatchString(agent) {
		fail(w, http.StatusBadRequest, "agent must match "+agentRe.String())
		return
	}

	if !s.speaksFor(w, r, agent) {
		return
	}
	wait := time.Duration(0)

	if v := r.URL.Query().Get("wait"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			fail(w, http.StatusBadRequest, "wait must be a number of seconds")
			return
		}
		wait = min(time.Duration(n)*time.Second, maxWait)
	}
	// A poll is the agent's heartbeat.
	if err := s.Store.TouchAgent(r.Context(), agent, s.Now()); err != nil {
		s.Log.Error("agent heartbeat", "error", err)
	}

	free, ferr := strconv.ParseInt(r.URL.Query().Get("free"), 10, 64)
	maxDBs, merr := strconv.Atoi(r.URL.Query().Get("max"))
	if ferr == nil && merr == nil { // an agent from before it said
		if err := s.Store.SetAgentCapacity(r.Context(), agent, free, maxDBs); err != nil {
			s.Log.Error("agent capacity", "error", err)
		}
	}
	have := r.Header.Get("If-None-Match")

	waiting, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()

	for {
		changed := store.Changed(s.Store)
		out, etag, err := s.snapshot(r.Context(), agent)
		if err != nil {
			s.Log.Error("agent list", "error", err)
			fail(w, http.StatusInternalServerError, "internal error")

			return
		}

		if etag != have {
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(out)

			return
		}

		if store.WaitChange(waiting, changed, s.Poll, s.Fallback) != nil {
			if r.Context().Err() == nil { // the wait is over, not the request
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusNotModified)
			}

			return
		}
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}

	return true
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	var c claim
	if !decode(w, r, &c) {
		return
	}

	if !agentRe.MatchString(c.Agent) {
		fail(w, http.StatusBadRequest, "invalid agent")
		return
	}

	if !s.speaksFor(w, r, c.Agent) {
		return
	}
	s.reply(w, s.Store.ClaimInstance(r.Context(), ids.DatabaseID(r.PathValue("id")), c.Agent))
}

func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	var rep Report
	if !decode(w, r, &rep) {
		return
	}

	switch {
	case !agentRe.MatchString(rep.Agent):
		fail(w, http.StatusBadRequest, "invalid agent")
		return
	case !phases[rep.Phase]:
		fail(w, http.StatusBadRequest, "unknown phase")
		return
	case rep.Addr != "" && !addrRe.MatchString(rep.Addr):
		fail(w, http.StatusBadRequest, "addr must be host:port, or https://host:port")
		return
	}

	if !s.speaksFor(w, r, rep.Agent) {
		return
	}

	if len(rep.Message) > 2000 {
		rep.Message = rep.Message[:2000]
	}
	id := r.PathValue("id")

	ir := store.InstanceReport{Epoch: rep.Epoch, ObservedGeneration: rep.ObservedGeneration, ObservedKeyEpoch: rep.ObservedKeyEpoch, Phase: rep.Phase, Addr: rep.Addr, Message: rep.Message}
	ir.ReplicatedAt = rep.ReplicatedAt
	if rep.StoreBytes != nil && rep.Documents != nil && *rep.StoreBytes >= 0 && *rep.Documents >= 0 {
		ir.Measure = &store.Measure{StoreBytes: *rep.StoreBytes, Documents: *rep.Documents}
		if rep.MemoryBytes != nil && rep.CPUMicros != nil && *rep.MemoryBytes >= 0 && *rep.CPUMicros >= 0 {
			ir.Measure.MemoryBytes, ir.Measure.CPUMicros = rep.MemoryBytes, rep.CPUMicros
		}
	}
	if rep.Handoff {
		s.reply(w, s.Store.FinishMove(r.Context(), ids.DatabaseID(id), rep.Agent, rep.Epoch, s.Now()))
		return
	}
	err := s.Store.ReportInstance(r.Context(), ids.DatabaseID(id), rep.Agent, ir, s.Now())
	s.reply(w, err)
}

var opStates = map[store.InstanceOpState]bool{store.InstanceOpSucceeded: true, store.InstanceOpFailed: true, store.InstanceOpRejected: true}

func (s *Server) reportOp(w http.ResponseWriter, r *http.Request) {
	var rep OpReport
	if !decode(w, r, &rep) {
		return
	}

	switch {
	case !agentRe.MatchString(rep.Agent):
		fail(w, http.StatusBadRequest, "invalid agent")
		return
	case !opStates[rep.State]:
		fail(w, http.StatusBadRequest, "unknown state")
		return
	case rep.Bytes < 0:
		fail(w, http.StatusBadRequest, "bytes must not be negative")
		return
	}

	if !s.speaksFor(w, r, rep.Agent) {
		return
	}

	if len(rep.Message) > 2000 {
		rep.Message = rep.Message[:2000]
	}
	s.reply(w, s.Store.ReportOp(r.Context(), r.PathValue("id"), rep.Agent, rep.State, rep.Bytes, rep.Message, s.Now()))
}

// artifact receives the file an export op produces. Only the agent the op was given to may send
// it, and only while the op is pending. It is written beside its final name and renamed when
// complete, so a half-sent file is never served.
func (s *Server) artifact(w http.ResponseWriter, r *http.Request) {
	agent := r.URL.Query().Get("agent")
	if s.ExportDir == "" || !agentRe.MatchString(agent) {
		fail(w, http.StatusBadRequest, "uploads are not enabled, or the agent is invalid")
		return
	}
	id := r.PathValue("id")
	if !s.speaksFor(w, r, agent) {
		return
	}

	ops, err := s.Store.ListPendingOps(r.Context(), agent)
	if err != nil {
		s.reply(w, err)
		return
	}

	found := false
	for _, op := range ops {
		found = found || (op.ID == id && op.Kind == store.InstanceExport)
	}

	if !found {
		fail(w, http.StatusNotFound, "no such pending export")
		return
	}

	limit := s.MaxExportBytes
	if limit <= 0 {
		limit = 16 << 30
	}

	if err := os.MkdirAll(s.ExportDir, 0o700); err != nil {
		s.reply(w, err)
		return
	}
	final := filepath.Join(s.ExportDir, id+".tar.gz")
	tmp := final + ".part"

	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		s.reply(w, err)
		return
	}

	n, err := io.Copy(f, io.LimitReader(r.Body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	switch {
	case err != nil:
		_ = os.Remove(tmp)
		fail(w, http.StatusBadRequest, "upload interrupted")
	case n > limit:
		_ = os.Remove(tmp)
		fail(w, http.StatusRequestEntityTooLarge, "the export is too large")
	default:
		if err := os.Rename(tmp, final); err != nil {
			s.reply(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) reply(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, "no such instance")
	case errors.Is(err, store.ErrConflict):
		fail(w, http.StatusConflict, "instance belongs to another agent")
	default:
		s.Log.Error("agent api", "error", err)
		fail(w, http.StatusInternalServerError, "internal error")
	}
}

// Client is the agent's side of the protocol.
type Client struct {
	// Base is http://host:port, or several with commas between: the control plane and gateways that
	// answer agents. One is used until it cannot be reached, then the next.
	Base  string
	Token string
	HTTP  *http.Client
	// Capacity, if set, is asked at every poll what the host has room for.
	Capacity func() (freeBytes int64, maxDatabases int)

	using atomic.Int64
}

func (c *Client) bases() []string {
	var out []string

	for _, b := range strings.Split(c.Base, ",") {
		if b = strings.TrimRight(strings.TrimSpace(b), "/"); b != "" {
			out = append(out, b)
		}
	}

	return out
}

// uploadBase is the server that keeps exports: not every one does.
func (c *Client) uploadBase(ctx context.Context) (string, error) {
	bases := c.bases()
	if len(bases) == 1 {
		return bases[0], nil
	}

	err := errors.New("no control plane URL")
	for _, b := range bases {
		res, e := c.send(ctx, b, "GET", "/agent/v1/uploads", nil, nil)
		if e != nil {
			err = e
			continue
		}
		res.Body.Close()

		if res.StatusCode == http.StatusNoContent {
			return b, nil
		}
		err = fmt.Errorf("%s does not take exports: %s", b, res.Status)
	}

	return "", err
}

// Upload sends an export's file to the control plane.
func (c *Client) Upload(ctx context.Context, agent, opID string, body io.Reader) error {
	base, err := c.uploadBase(ctx)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/agent/v1/ops/"+opID+"/artifact?agent="+url.QueryEscape(agent), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/gzip")

	h := c.HTTP
	if h == nil {
		h = &http.Client{} // no overall timeout: an export can be large; ctx bounds it
	}

	res, err := h.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	_, _ = io.Copy(io.Discard, res.Body)
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("control plane answered %s", res.Status)
	}

	return nil
}

// ErrConflict means another agent owns the instance.
var ErrConflict = errors.New("instance belongs to another agent")

// ErrGone means the control plane no longer knows the instance.
var ErrGone = errors.New("instance not found")

// do sends the request to the server in use. If that cannot be reached, or cannot serve now, it
// tries each of the others once, and stays with the one that answers.
func (c *Client) do(ctx context.Context, method, path string, hdr map[string]string, body any) (*http.Response, error) {
	bases := c.bases()
	if len(bases) == 0 {
		return nil, errors.New("no control plane URL")
	}
	start := c.using.Load()

	for i := range bases {
		at := (start + int64(i)) % int64(len(bases))
		res, err := c.send(ctx, bases[at], method, path, hdr, body)
		last := i == len(bases)-1 || ctx.Err() != nil

		if err == nil && (last || !unavailable(res.StatusCode)) {
			if !unavailable(res.StatusCode) {
				c.using.Store(at)
			}

			return res, nil
		}

		if err == nil {
			res.Body.Close()
		} else if last {
			return nil, err
		}
	}

	return nil, errors.New("unreachable") // the last one always returns
}

func unavailable(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func (c *Client) send(ctx context.Context, base, method, path string, hdr map[string]string, body any) (*http.Response, error) {
	var rd *strings.Reader

	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}

	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range hdr {
		req.Header.Set(k, v)
	}

	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: maxWait + 15*time.Second}
	}

	return h.Do(req)
}

// List returns the instances to run; see Work.
func (c *Client) List(ctx context.Context, agent, etag string, wait time.Duration) (items []Instance, newETag string, changed bool, err error) {
	l, newETag, changed, err := c.Work(ctx, agent, etag, wait)
	return l.Instances, newETag, changed, err
}

// Work returns the agent's whole work list, instances and ops. changed is false when etag is
// still current after waiting.
func (c *Client) Work(ctx context.Context, agent, etag string, wait time.Duration) (work List, newETag string, changed bool, err error) {
	hdr := map[string]string{}
	if etag != "" {
		hdr["If-None-Match"] = etag
	}

	path := fmt.Sprintf("/agent/v1/instances?agent=%s&wait=%d", agent, int(wait.Seconds()))
	if c.Capacity != nil {
		free, maxDBs := c.Capacity()
		path += fmt.Sprintf("&free=%d&max=%d", free, maxDBs)
	}

	res, err := c.do(ctx, "GET", path, hdr, nil)
	if err != nil {
		return List{}, etag, false, err
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusNotModified:
		return List{}, etag, false, nil
	case http.StatusOK:
		var l List
		if err := json.NewDecoder(res.Body).Decode(&l); err != nil {
			return List{}, etag, false, err
		}

		return l, res.Header.Get("ETag"), true, nil
	}

	return List{}, etag, false, fmt.Errorf("control plane answered %s", res.Status)
}

func (c *Client) post(ctx context.Context, path string, body any) error {
	res, err := c.do(ctx, "POST", path, nil, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusConflict:
		return ErrConflict
	case http.StatusNotFound:
		return ErrGone
	}

	return fmt.Errorf("control plane answered %s", res.Status)
}

func (c *Client) Claim(ctx context.Context, agent, id string) error {
	return c.post(ctx, "/agent/v1/instances/"+id+"/claim", claim{Agent: agent})
}

func (c *Client) Report(ctx context.Context, id string, r Report) error {
	return c.post(ctx, "/agent/v1/instances/"+id+"/report", r)
}

// ReportOp reports the result of an op.
func (c *Client) ReportOp(ctx context.Context, id string, r OpReport) error {
	return c.post(ctx, "/agent/v1/ops/"+id+"/report", r)
}

// limitsOf is what the databases of an organization may use, or nil if it has no say.
func (s *Server) limitsOf(ctx context.Context, orgID ids.OrgID) (*Limits, error) {
	org, err := s.Store.GetOrg(ctx, orgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil // the organization is gone; its databases are being removed
	}

	if err != nil {
		return nil, err
	}

	l := plan.For(org.Plan, org.LimitOverrides)

	return &Limits{MemoryBytes: l.DBMemoryBytes, CPUs: l.DBCPUs, QueryTimeoutS: l.QueryTimeoutS, MaxFileBytes: l.MaxDBFileBytes()}, nil
}
