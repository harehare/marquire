// Package gateway is the data path: it authenticates a request with the same tokens as the API,
// finds the database's mq-db instance, wakes it if it was scaled to zero, and proxies the query.
// The instance's own API key never leaves the platform: the client authenticates to the gateway
// and the gateway authenticates to mq-db.
package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

// Caller is what the gateway needs to know about a request's sender.
type Caller struct {
	OrgID ids.OrgID
	// UserID is whose changes the caller's are; "" when they are not a member's own (a CI workflow).
	UserID string
	Can    func(scope gen.Scope) bool
	// CanUseDatabase is nil for a caller that reaches every database of the org.
	CanUseDatabase func(ids.DatabaseID) bool
	// CanWriteDatabase is nil for a caller that may change every database it reaches.
	CanWriteDatabase func(ids.DatabaseID) bool
	// AllowsRequest says whether the organization accepts the address of a request; nil means any.
	AllowsRequest func(r *http.Request) bool
}

func (c Caller) mayWrite(id ids.DatabaseID) bool {
	return c.CanWriteDatabase == nil || c.CanWriteDatabase(id)
}

// Auth authenticates requests and writes errors in the API's problem+json shape.
type Auth interface {
	// Authenticate checks the request's credential. Denied has written the error response;
	// Unavailable (the store failed) has written nothing, so the gateway can fall back.
	Authenticate(w http.ResponseWriter, r *http.Request) (Caller, Outcome)
	Problem(w http.ResponseWriter, r *http.Request, status int, code problem.Code, title, detail string, retryAfter time.Duration)
}

type Gateway struct {
	Store  store.Store
	Auth   Auth
	Unseal func(string) (string, error)
	Log    *slog.Logger
	Now    func() time.Time

	// ColdStartTimeout bounds how long a request waits for a stopped database to start.
	ColdStartTimeout time.Duration
	// IdleAfter is how long a running database may go without a request before it is stopped.
	IdleAfter time.Duration
	// KeyGrace is how long the previous key stays accepted after a rotation (default 15
	// minutes). Keep it longer than StaleFor, so a gateway working from memory never presents a
	// key that has been dropped.
	KeyGrace time.Duration
	// UpstreamTimeout bounds one query.
	UpstreamTimeout time.Duration
	// UpstreamTLS verifies instances that serve TLS (an address starting with https://); nil
	// trusts the system's authorities.
	UpstreamTLS *tls.Config
	Poll        time.Duration
	// MaxInflightPerDB and MaxInflight cap concurrent requests (defaults 64 and 512).
	MaxInflightPerDB, MaxInflight int
	// MinFreeDisk is the free space below which the databases of a host take no writes (default
	// DefaultMinFreeDisk; negative turns it off).
	MinFreeDisk int64
	// StaleFor is how long remembered credentials and routes may stand in for an unreachable
	// store (default 10m). A token revoked during an outage stays usable until then.
	StaleFor time.Duration
	// BreakerThreshold consecutive connection failures open an instance's circuit for
	// BreakerOpenFor (defaults 5 and 10s).
	BreakerThreshold int
	BreakerOpenFor   time.Duration
	// NoHousekeeping leaves scaling to zero, key rotation and the counting of running time to the
	// control plane, for a process that is only a gateway: there may be several, and each would
	// count the same time again.
	NoHousekeeping bool
	// Embed makes vectors for the databases that ask for semantic search; nil means there is none.
	Embed Embedder
	// Tel records metrics and spans; nil means none.
	Tel *telemetry.Telemetry

	once     sync.Once
	mem      *memory
	storage  *storageMeter
	shares   *orgShares
	disks    diskWatch
	meter    *meter
	syncs    *syncs
	breakers breakers
	proxy    *httputil.ReverseProxy
	keys     keyCache
	touched  activity
	writers  writers
	expiries expiries
	inflight inflight
	buffers  buffers
}

// buffers lends the proxy what it copies answers through, instead of 32 KiB of garbage for each.
type buffers struct{ pool sync.Pool }

func (b *buffers) Get() []byte {
	if p, ok := b.pool.Get().(*[]byte); ok {
		return *p
	}

	return make([]byte, 32<<10)
}

func (b *buffers) Put(p []byte) { b.pool.Put(&p) }

// touchEvery is how often, at most, a database's activity is written to the store.
const touchEvery = 2 * time.Second

const maxBody = 1 << 20

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (g *Gateway) init() {
	g.once.Do(func() {
		if g.Now == nil {
			g.Now = time.Now
		}

		if g.Tel == nil {
			g.Tel = telemetry.Noop()
		}

		if g.Log == nil {
			g.Log = slog.Default()
		}

		if g.ColdStartTimeout == 0 {
			g.ColdStartTimeout = 30 * time.Second
		}

		if g.KeyGrace == 0 {
			g.KeyGrace = 15 * time.Minute
		}

		if g.IdleAfter == 0 {
			g.IdleAfter = 5 * time.Minute
		}

		if g.UpstreamTimeout == 0 {
			g.UpstreamTimeout = 60 * time.Second
		}

		if g.Poll == 0 {
			g.Poll = 100 * time.Millisecond
		}

		if g.MaxInflightPerDB == 0 {
			g.MaxInflightPerDB = 64
		}

		if g.MaxInflight == 0 {
			g.MaxInflight = 512
		}

		if g.StaleFor == 0 {
			g.StaleFor = 10 * time.Minute
		}

		if g.BreakerThreshold == 0 {
			g.BreakerThreshold = 5
		}

		if g.BreakerOpenFor == 0 {
			g.BreakerOpenFor = 10 * time.Second
		}
		if g.MinFreeDisk == 0 {
			g.MinFreeDisk = DefaultMinFreeDisk
		}
		g.mem = newMemory()
		g.shares = newOrgShares()
		g.meter = newMeter()
		g.syncs = newSyncs()
		g.storage = newStorageMeter()
		g.proxy = &httputil.ReverseProxy{
			Rewrite: func(*httputil.ProxyRequest) {}, // set per request; see serve
			Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, ResponseHeaderTimeout: g.UpstreamTimeout, MaxIdleConnsPerHost: g.MaxInflightPerDB, IdleConnTimeout: 30 * time.Second,
				TLSClientConfig: g.UpstreamTLS.Clone(), TLSHandshakeTimeout: 5 * time.Second},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				// The instance vanished between lookup and proxy (it was stopped, or it crashed).
				// The clients send a 503 again, so it is only for what may run twice (see proxyTo).
				g.Log.WarnContext(r.Context(), "gateway: upstream error", "error", err)
				g.Auth.Problem(w, r, http.StatusServiceUnavailable, problem.UpstreamUnavailable, "Service Unavailable", "the database is not reachable right now; retry", time.Second)
			},
		}
	})
}

// route is one thing the gateway forwards to an instance.
type route struct {
	path  string    // on the instance
	scope gen.Scope // what the caller's token must allow
	// keepPath forwards the "path" query parameter (and nothing else of the query).
	keepPath bool
	// limit is the largest request body; zero means maxBody.
	limit int64
	// handle serves the request itself instead of proxying it, to the target instance.
	// It reports whether the instance failed, which the circuit breaker counts.
	handle func(g *Gateway, w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool)
	// full is what becomes of the request when the organization is at its storage limit.
	full whenFull
	// reads runs the request with the reader's key, whatever else the caller may do.
	reads bool
}

type whenFull int

const (
	fullAllows   whenFull = iota // it frees space
	fullRefuses                  // it only adds
	fullReadOnly                 // it may do either, so the instance gets the reader key
)

var (
	routeSQL = route{path: "/sql", scope: gen.DbRead, full: fullReadOnly}
	// routeSQLBatch runs several statements in a request (see sqlBatch).
	routeSQLBatch = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).sqlBatch, full: fullReadOnly}
	// routeSQLTransaction runs several statements as one (see sqlTransaction).
	routeSQLTransaction = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).sqlTransaction, full: fullReadOnly}
	// routeSearch finds blocks by the words in them (see search).
	routeSearch    = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).search, reads: true}
	routePutDoc    = route{path: "/documents", scope: gen.DbWrite, full: fullRefuses}
	routeDeleteDoc = route{path: "/documents", scope: gen.DbWrite, keepPath: true}
	// routeListDocs and routeReadDoc only read, by statements made here (see listDocuments).
	routeListDocs = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).listDocuments, reads: true}
	routeReadDoc  = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).readDocument, reads: true}
	// routeImport unpacks an archive of Markdown files into documents (see importArchive).
	routeImport = route{path: "/documents", scope: gen.DbWrite, limit: maxArchive, handle: (*Gateway).importArchive, full: fullRefuses}
	// What documents were before (see recordChanges). Clearing it is not a change to a document, so
	// a protected database allows it.
	routeHistory      = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).documentHistory, reads: true}
	routeDeletedDocs  = route{path: "/sql", scope: gen.DbRead, handle: (*Gateway).deletedDocuments, reads: true}
	routeRestoreDoc   = route{path: "/documents", scope: gen.DbWrite, handle: (*Gateway).restoreDocument, full: fullRefuses}
	routeClearHistory = route{path: "/documents", scope: gen.DbAdmin, handle: (*Gateway).clearHistory}
)

// Handler serves POST /v1/databases/{id}/sql, /search and /import, GET, PUT and DELETE .../documents, GET .../documents/content, the history of documents, and POST /v1/search.
func (g *Gateway) Handler() http.Handler {
	g.init()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/databases/{id}/sql", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeSQL) })
	mux.HandleFunc("POST /v1/databases/{id}/sql/batch", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeSQLBatch) })
	mux.HandleFunc("POST /v1/databases/{id}/sql/transaction", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeSQLTransaction) })
	mux.HandleFunc("POST /v1/databases/{id}/search", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeSearch) })
	mux.HandleFunc("POST /v1/search", g.searchAll)
	mux.HandleFunc("GET /v1/databases/{id}/documents", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeListDocs) })
	mux.HandleFunc("GET /v1/databases/{id}/documents/content", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeReadDoc) })
	mux.HandleFunc("GET /v1/databases/{id}/documents/history", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeHistory) })
	mux.HandleFunc("DELETE /v1/databases/{id}/documents/history", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeClearHistory) })
	mux.HandleFunc("GET /v1/databases/{id}/documents/deleted", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeDeletedDocs) })
	mux.HandleFunc("POST /v1/databases/{id}/documents/restore", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeRestoreDoc) })
	mux.HandleFunc("PUT /v1/databases/{id}/documents", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routePutDoc) })
	mux.HandleFunc("POST /v1/databases/{id}/import", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeImport) })
	mux.HandleFunc("DELETE /v1/databases/{id}/documents", func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, routeDeleteDoc) })

	return g.Tel.HTTPServer(func(r *http.Request) string {
		switch {
		case strings.HasSuffix(r.URL.Path, "/documents/content"):
			return "/databases/{id}/documents/content"
		case strings.HasSuffix(r.URL.Path, "/documents/history"):
			return "/databases/{id}/documents/history"
		case strings.HasSuffix(r.URL.Path, "/documents/deleted"):
			return "/databases/{id}/documents/deleted"
		case strings.HasSuffix(r.URL.Path, "/documents/restore"):
			return "/databases/{id}/documents/restore"
		case strings.HasSuffix(r.URL.Path, "/documents"):
			return "/databases/{id}/documents"
		case strings.HasSuffix(r.URL.Path, "/sql/batch"):
			return "/databases/{id}/sql/batch"
		case strings.HasSuffix(r.URL.Path, "/sql/transaction"):
			return "/databases/{id}/sql/transaction"
		case r.URL.Path == "/v1/search":
			return "/search"
		case strings.HasSuffix(r.URL.Path, "/search"):
			return "/databases/{id}/search"
		case strings.HasSuffix(r.URL.Path, "/import"):
			return "/databases/{id}/import"
		}

		return "/databases/{id}/sql"
	}, mux)
}

func (g *Gateway) problem(w http.ResponseWriter, r *http.Request, status int, code problem.Code, title, detail string) {
	g.Auth.Problem(w, r, status, code, title, detail, 0)
}

// refusal is why a request is not forwarded: the metric label and the error to answer with.
type refusal struct {
	result        string
	status        int // 0 means nothing is written (the caller has gone)
	code          problem.Code
	title, detail string
	retryAfter    time.Duration
}

var (
	refuseNotFound         = &refusal{"not_found", http.StatusNotFound, problem.NotFound, "Not Found", "database not found", 0}
	refuseStoreUnavailable = &refusal{"store_unavailable", http.StatusServiceUnavailable, problem.ServiceUnavailable, "Service Unavailable", "the service cannot reach its database right now; retry shortly", 2 * time.Second}
)

func refuseQuota(limit int64) *refusal {
	return &refusal{"quota_exceeded", http.StatusForbidden, problem.QuotaExceeded, "Quota Exceeded",
		fmt.Sprintf("the plan allows at most %d queries per month; the allowance renews at the start of next month (UTC)", limit), 0}
}

// readOnly is c with nothing but the reading it could already do, so the instance gets the
// reader's key.
func readOnly(c *Caller) *Caller {
	narrowed, can := *c, c.Can
	narrowed.Can = func(s gen.Scope) bool { return s == gen.DbRead && can(s) }

	return &narrowed
}

// ReadOnlyHeader makes a SQL request run with the reader's key, whatever the token may do.
const ReadOnlyHeader = "X-Marquire-Read-Only"

// asksReadOnly takes any value but false for a yes: a mistyped one must not let a write through.
func asksReadOnly(r *http.Request) bool {
	v := r.Header.Get(ReadOnlyHeader)

	return v != "" && !strings.EqualFold(v, "false")
}

// target is where an admitted request goes.
type target struct {
	id        ids.DatabaseID
	addr, key string
	cold      bool // the request waited for the database to start
	// logSearches keeps what is searched for (see recordSearch).
	logSearches bool
	semantic    bool
	history     bool   // versions of documents are kept
	owner       string // the key that may do anything, for what the gateway keeps in the database
	// reader says key is the reader's, with which nothing can be changed.
	reader bool
}

// serve runs one request through the checks, in the order that matters, and forwards it.
func (g *Gateway) serve(w http.ResponseWriter, r *http.Request, rt route) {
	start := time.Now()

	result := "ok"
	defer func() {
		a := telemetry.Attr("result", result)
		g.Tel.M.GatewayRequests.Add(r.Context(), 1, a)
		g.Tel.M.GatewayDuration.Record(r.Context(), time.Since(start).Seconds(), a)
	}()
	refuse := func(no *refusal) {
		result = no.result

		if no.status != 0 {
			g.Auth.Problem(w, r, no.status, no.code, no.title, no.detail, no.retryAfter)
		}
	}

	// stale: something was answered from memory because the store could not be read.
	caller, staleCaller, no := g.authenticate(w, r)
	if no != nil {
		refuse(no)
		return
	}

	if caller == nil { // Auth has written the response
		result = "unauthorized"
		return
	}

	id := ids.DatabaseID(r.PathValue("id"))

	staleDB, db, no := g.checkDatabase(r, rt, *caller, id)
	if no != nil {
		refuse(no)
		return
	}

	if rt.reads || (rt.path == "/sql" && asksReadOnly(r)) || !caller.mayWrite(id) {
		caller = readOnly(caller)
	}

	// A protected database takes no write from here, whatever the token: documents are refused, and
	// SQL runs with the reader's key, so the database itself refuses anything that changes it.
	// Merging a branch into it is how it changes, and that does not pass through here.
	if db.Config.IsProtected() {
		if rt.path != "/sql" && rt.scope == gen.DbWrite {
			result = "protected"
			g.Auth.Problem(w, r, http.StatusForbidden, problem.DatabaseProtected, "Forbidden", "the database is protected: change it by merging a branch, or turn protection off", 0)

			return
		}

		if rt.path == "/sql" {
			w.Header().Set("X-Marquire-Protected", "true")

			caller = readOnly(caller)
		}
	}

	// A branch under review: SQL only reads, so that what is merged is what was looked at, and
	// documents can change, which leaves an approval behind.
	if db.BranchedFrom != "" {
		write := rt.path != "/sql" && rt.scope == gen.DbWrite

		reviewed, merging, err := g.underReview(r.Context(), caller.OrgID, id)

		switch {
		case write && err != nil:
			refuse(refuseStoreUnavailable)
			return
		case write && merging:
			refuse(&refusal{"merging", http.StatusConflict, problem.Conflict, "Conflict", "the branch is being merged; retry when that is done", time.Second})
			return
		case write:
			if err := g.noteWriter(r.Context(), caller, id); err != nil {
				g.Log.ErrorContext(r.Context(), "gateway: note who changes a branch", "database", id, "error", err)
				refuse(refuseStoreUnavailable)

				return
			}

			done, no := g.beginReviewedWrite(r.Context(), caller.OrgID, id, reviewed)
			if no != nil {
				refuse(no)
				return
			}
			defer done()
		case rt.path == "/sql" && (reviewed || err != nil):
			if reviewed {
				w.Header().Set("X-Marquire-In-Review", "true")
			}
			caller = readOnly(caller)
		case rt.path == "/sql":
			if caller, err = g.branchSQL(w, r, caller, id); err != nil {
				g.Log.ErrorContext(r.Context(), "gateway: note who changes a branch", "database", id, "error", err)
				refuse(refuseStoreUnavailable)

				return
			}
		}
	}

	if ok, limit, wait := g.takeRequest(r.Context(), caller.OrgID); !ok {
		refuse(&refusal{"org_rate_limited", http.StatusTooManyRequests, problem.TooManyRequests, "Too Many Requests",
			fmt.Sprintf("the plan allows at most %d requests a second; retry shortly", limit), max(wait, time.Second)})

		return
	}

	if rt.full != fullAllows && g.hostLow(r.Context(), id) {
		if rt.full == fullRefuses {
			refuse(&refusal{"host_disk_low", http.StatusServiceUnavailable, problem.ServiceUnavailable, "Service Unavailable",
				"the host of this database is short of disk space and takes no writes for now", time.Minute})

			return
		}

		if caller.Can(gen.DbWrite) || caller.Can(gen.DbAdmin) {
			w.Header().Set("X-Marquire-Storage-Full", "true")

			caller = readOnly(caller)
		}
	}

	switch {
	case rt.full == fullRefuses:
		// An import is counted document by document; here it only has to have some room.
		var incoming int64
		if rt.handle == nil {
			incoming = max(r.ContentLength, 0)
		}

		if ok, limit := g.reserve(r.Context(), caller.OrgID, id, incoming); !ok {
			refuse(&refusal{"storage_full", http.StatusForbidden, problem.QuotaExceeded, "Quota Exceeded",
				fmt.Sprintf("the plan allows at most %d bytes of databases and backups; delete a database or a backup", limit), 0})

			return
		}
	case rt.full == fullReadOnly && (caller.Can(gen.DbWrite) || caller.Can(gen.DbAdmin)):
		if ok, _ := g.reserve(r.Context(), caller.OrgID, id, 0); !ok {
			w.Header().Set("X-Marquire-Storage-Full", "true")

			caller = readOnly(caller)
		}
	}

	// Before the database is woken: a request that will be refused must not start it or keep it
	// running, and one that waits for the start has its place among those in flight.
	if spent, limit := g.spent(r.Context(), caller.OrgID); spent {
		refuse(refuseQuota(limit))
		return
	}

	if ok, limit := g.beginOrg(r.Context(), caller.OrgID); !ok {
		refuse(&refusal{"org_shed", http.StatusTooManyRequests, problem.TooManyRequests, "Too Many Requests",
			fmt.Sprintf("the plan allows at most %d requests in flight; retry shortly", limit), time.Second})

		return
	}
	defer g.endOrg(caller.OrgID)

	t, no := g.route(r, *caller, id)
	if no != nil {
		refuse(no)
		return
	}

	t.logSearches, t.semantic = db.Config.LogsSearches(), db.Config.Semantic()
	if t.history = db.Config.KeepsHistory(); t.history && rt.path == "/documents" && rt.handle == nil {
		rt.handle = (*Gateway).putRecorded
		if rt.keepPath {
			rt.handle = (*Gateway).deleteRecorded
		}
	}

	allowed, giveBack := g.breakers.allow(id, g.Now(), g.BreakerThreshold)
	// The request may still be refused below, or end with a panic (a caller that went away while the
	// answer was relayed). It then says nothing of the instance, and the next one is the trial.
	defer giveBack()

	if !allowed {
		refuse(&refusal{"circuit_open", http.StatusServiceUnavailable, problem.CircuitOpen, "Service Unavailable", "the database is not accepting connections; retry shortly", g.BreakerOpenFor})
		return
	}

	if !g.begin(id) {
		refuse(&refusal{"shed", http.StatusTooManyRequests, problem.TooManyRequests, "Too Many Requests", "the database has too many queries in flight; retry shortly", time.Second})
		return
	}
	defer g.end(id)

	ok, limit, over := g.admit(r.Context(), caller.OrgID)
	if !ok {
		refuse(refuseQuota(limit))

		return
	}

	if over {
		// Past the monthly allowance, within the overage the plan lets pass. Say so, so a caller can warn.
		w.Header().Set("X-Marquire-Over-Limit", "true")
	}

	if t.cold {
		g.recordColdStart(caller.OrgID, id)
	}

	switch {
	case !g.forward(w, r, rt, caller.OrgID, t):
		result = "upstream_unavailable"
		if r.Context().Err() != nil {
			result = "canceled"
		}
	case staleCaller || staleDB:
		result = "ok_stale"
	}
}

// authenticate identifies the sender, from memory if the store cannot be read. A nil caller with
// no refusal means the credential was rejected and the response is already written.
func (g *Gateway) authenticate(w http.ResponseWriter, r *http.Request) (caller *Caller, stale bool, no *refusal) {
	if inside, ok := r.Context().Value(insideKey{}).(*Caller); ok {
		return inside, false, nil
	}

	authz := r.Header.Get("Authorization")
	c, out := g.Auth.Authenticate(w, r)

	switch out {
	case Denied:
		return nil, false, nil
	case Unavailable:
		remembered, ok := g.mem.caller(authz, g.Now(), g.StaleFor)
		if !ok {
			return nil, false, refuseStoreUnavailable
		}

		// The allowlist is remembered too, and the address may not be the one it was checked for.
		if remembered.AllowsRequest != nil && !remembered.AllowsRequest(r) {
			return nil, false, &refusal{"ip_not_allowed", http.StatusForbidden, problem.IPNotAllowed, "Forbidden", "this organization accepts requests only from its allowed addresses", 0}
		}

		return &remembered, true, nil
	}

	g.mem.putCaller(authz, c, g.Now())

	return &c, false, nil
}

// checkDatabase says whether the caller may send this kind of request to this database.
func (g *Gateway) checkDatabase(r *http.Request, rt route, caller Caller, id ids.DatabaseID) (stale bool, db store.Database, no *refusal) {
	if !caller.Can(rt.scope) {
		return false, db, &refusal{"forbidden", http.StatusForbidden, problem.Forbidden, "Forbidden", "token lacks scope " + string(rt.scope), 0}
	}

	if !uuidRe.MatchString(string(id)) {
		return false, db, refuseNotFound
	}

	// A limited token cannot tell a database it may not use from one that does not exist.
	if caller.CanUseDatabase != nil && !caller.CanUseDatabase(id) {
		return false, db, refuseNotFound
	}

	if rt.scope != gen.DbRead && !caller.mayWrite(id) {
		return false, db, &refusal{"forbidden", http.StatusForbidden, problem.Forbidden, "Forbidden", "you may only read this database; an owner or admin of the organization can let you change it", 0}
	}

	// Scoped to the caller's org: another tenant's database is indistinguishable from a missing one.
	db, err := g.Store.GetDatabase(r.Context(), caller.OrgID, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, db, refuseNotFound
	}

	if err != nil {
		g.Log.ErrorContext(r.Context(), "gateway: database lookup", "error", err)

		remembered, ok := g.mem.db(caller.OrgID, id, g.Now(), g.StaleFor)
		if !ok {
			return false, db, refuseStoreUnavailable
		}
		db, stale = remembered, true
	} else {
		g.mem.putDB(caller.OrgID, db, g.Now())
	}

	if db.State != store.DatabaseActive {
		return stale, db, &refusal{"not_active", http.StatusConflict, problem.DatabaseNotActive, "Conflict", "database is " + string(db.State), 0}
	}

	return stale, db, nil
}

// errAsleep: the database is not running, and the request is not to start it (see visit).
var errAsleep = errors.New("the database is not running")

// route finds the running instance, starting it if need be, and the key to present to it.
func (g *Gateway) route(r *http.Request, caller Caller, id ids.DatabaseID) (target, *refusal) {
	start := time.Now()

	in, cold, err := g.wake(r.Context(), id)
	if cold {
		res := "ok"
		if err != nil {
			res = "timeout"
		}
		g.Tel.M.ColdStarts.Add(r.Context(), 1, telemetry.Attr("result", res))
		g.Tel.M.ColdStartDuration.Record(r.Context(), time.Since(start).Seconds())
	}

	switch {
	case errors.Is(err, errAsleep):
		return target{}, &refusal{result: "asleep"}
	case errors.Is(err, context.Canceled):
		return target{}, &refusal{result: "canceled"}
	case errors.Is(err, context.DeadlineExceeded):
		g.Log.WarnContext(r.Context(), "gateway: wake", "instance_id", id, "error", err)

		return target{}, &refusal{"cold_start_timeout", http.StatusServiceUnavailable, problem.ColdStartTimeout, "Service Unavailable", "the database is starting; retry shortly", 2 * time.Second}
	case errors.Is(err, store.ErrHeld):
		return target{}, &refusal{"maintenance", http.StatusServiceUnavailable, problem.ServiceUnavailable, "Service Unavailable", "the database is being compacted (or made standalone) and is back in a few minutes; retry later", 30 * time.Second}
	case err != nil:
		g.Log.ErrorContext(r.Context(), "gateway: wake", "instance_id", id, "error", err)

		return target{}, refuseStoreUnavailable
	}

	key, err := g.key(in.DataKey)
	if err != nil {
		g.Log.ErrorContext(r.Context(), "gateway: unseal", "error", err)

		return target{}, &refusal{"error", http.StatusInternalServerError, problem.Internal, "Internal Server Error", "internal error", 0}
	}

	// The key is the narrowest one the caller's scopes need: the instance itself refuses
	// whatever that key may not do, whatever the request says. Only db:admin gets the full key,
	// which is the one that may change schema.
	reader, owner := false, key

	switch {
	case caller.Can(gen.DbAdmin):
	case caller.Can(gen.DbWrite):
		key = datakey.Derive(key, datakey.Writer)
	default:
		key, reader = datakey.Derive(key, datakey.Reader), true
	}

	return target{id: id, addr: in.Addr, key: key, owner: owner, cold: cold, reader: reader}, nil
}

// forward sends an admitted request to its instance and records the usage. It returns false if
// the instance could not be reached.
func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, rt route, orgID ids.OrgID, t target) (reached bool) {
	failed := false
	sw := &statusWriter{ResponseWriter: w}

	w = sw
	defer func() { g.record(orgID, t.id, failed || sw.status >= 500, sw.bytes) }()

	limit := rt.limit
	if limit == 0 {
		limit = maxBody
	}

	r.Body = http.MaxBytesReader(w, r.Body, limit)

	// repeatable: running the request a second time changes nothing more. Documents are put and
	// deleted by path, so only SQL can be otherwise.
	repeatable := rt.path != "/sql" || t.reader

	// A statement is read for the insights before it is relayed, and noted when it has run.
	if rt.handle == nil && rt.path == "/sql" {
		if sql := readStatement(r); sql != "" {
			repeatable = repeatable || isRead(sql)
			began := time.Now()
			defer func() {
				g.recordInsight(r.Context(), orgID, t.id, sql, time.Since(began), failed || sw.status >= 400, sw.bytes)
			}()
		}
	}

	if t.cold {
		w.Header().Set("X-Marquire-Cold-Start", "true")
	}

	if t.semantic && rt.scope == gen.DbWrite {
		defer func() {
			if !failed && sw.status < 300 {
				g.syncVectors(orgID, t.id, true)
			}
		}()
	}

	if rt.handle != nil {
		failed = rt.handle(g, w, r, orgID, t)
		if failed {
			g.mem.forget(t.id)
		}
	} else {
		g.proxyTo(rt, t, repeatable, func() {
			failed = true
			g.mem.forget(t.id) // the instance may have moved; look it up again
		}).ServeHTTP(w, r)
	}

	// A caller that went away ends the request the same way a dead instance does.
	if !failed || r.Context().Err() == nil {
		g.breakers.record(t.id, !failed, g.Now(), g.BreakerThreshold, g.BreakerOpenFor)
	}

	return !failed
}

// upstreamURL is where an instance is reached. Its address is host:port, or https://host:port
// when it serves TLS.
func upstreamURL(addr, path string) *url.URL {
	if host, ok := strings.CutPrefix(addr, "https://"); ok {
		return &url.URL{Scheme: "https", Host: host, Path: path}
	}

	return &url.URL{Scheme: "http", Host: addr, Path: path}
}

// proxyTo relays a request to the instance, replacing the caller's identity with the platform's key.
// If the instance fails, a request that is repeatable, or never got a connection, is answered 503,
// which clients send again. Any other may have run, and is answered 502, which they do not.
func (g *Gateway) proxyTo(rt route, t target, repeatable bool, onError func()) http.Handler {
	upstream := upstreamURL(t.addr, rt.path)
	began := time.Now()

	var connected atomic.Bool

	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}

	proxy := &httputil.ReverseProxy{
		Transport:  g.proxy.Transport,
		BufferPool: &g.buffers,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("Server-Timing", serverTiming(time.Since(began)))

			if err := describeRefusal(resp); err != nil {
				return err
			}

			return refuseLargeAnswer(resp)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			onError()

			if connected.Load() && !repeatable {
				g.Log.WarnContext(r.Context(), "gateway: upstream error after the statement was sent", "error", err)
				g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", "the database stopped answering; whether the statement took effect is not known")

				return
			}
			g.proxy.ErrorHandler(w, r, err)
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstream)

			pr.Out.URL.Path, pr.Out.URL.RawPath, pr.Out.URL.RawQuery = rt.path, "", ""
			if rt.keepPath {
				pr.Out.URL.RawQuery = url.Values{"path": {pr.In.URL.Query().Get("path")}}.Encode()
			}

			// Nothing of the caller's identity goes upstream; the platform's key replaces it.
			for _, h := range []string{"Authorization", "Api-Key", "Cookie", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				pr.Out.Header.Del(h)
			}
			pr.Out.Header.Set("Authorization", "Bearer "+t.key)
			// mq-db does not read traceparent yet (mq-db G7), but the next hop will.
			telemetry.Inject(pr.In.Context(), pr.Out.Header)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r.WithContext(httptrace.WithClientTrace(r.Context(), trace)))
	})
}

// begin admits a request unless the database or the gateway is at its limit.
func (g *Gateway) begin(id ids.DatabaseID) bool {
	if !g.beginWithoutTouch(id) {
		return false
	}
	g.touch(id)

	return true
}

func (g *Gateway) beginWithoutTouch(id ids.DatabaseID) bool {
	return g.inflight.acquire(id, g.MaxInflightPerDB, g.MaxInflight)
}

func (g *Gateway) end(id ids.DatabaseID) {
	g.release(id)
	g.touch(id)
}

func (g *Gateway) release(id ids.DatabaseID) { g.inflight.release(id) }

// prune drops cache entries that can no longer make a difference, so that the gateway does not
// keep something for every database and every rotated key it has ever seen.
func (g *Gateway) prune() {
	now := g.Now()

	g.touched.prune(now)
	g.keys.prune(now, g.StaleFor)
	g.mem.prune(now, g.StaleFor)
	g.pruneShares(now)
	g.syncs.prune(now)
}

// touch records activity, at most every two seconds per database, to spare the store.
func (g *Gateway) touch(id ids.DatabaseID) {
	now := g.Now()
	if !g.touched.due(id, now) {
		return
	}

	if err := g.Store.TouchInstance(context.Background(), id, now); err != nil {
		g.Log.Warn("gateway: touch", "database", id, "error", err)
	}
}

// touchBusyEvery is well within the shortest idle time a database can have (30 seconds).
const touchBusyEvery = 10 * time.Second

// touchBusy marks the databases with a request under way as in use. The process that scales to
// zero may be another one, which cannot see a long request here.
func (g *Gateway) touchBusy() {
	for _, id := range g.inflight.ids() {
		g.touch(id)
	}
}

func (g *Gateway) key(sealed string) (string, error) {
	now := g.Now()
	if plain, ok := g.keys.get(sealed, now); ok {
		return plain, nil
	}

	plain, err := g.Unseal(sealed)
	if err != nil {
		return "", err
	}
	g.keys.put(sealed, plain, now)

	return plain, nil
}

// wake returns a serving instance, starting it first if it is scaled to zero. cold reports
// whether the caller had to wait for a start.
func (g *Gateway) wake(ctx context.Context, id ids.DatabaseID) (in store.Instance, cold bool, err error) {
	in, err = g.Store.GetInstance(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		// The store is unreachable. A database that was running when we last looked can still be
		// queried; one that needs waking cannot, because waking is a store write.
		if m, ok := g.mem.inst(id, g.Now(), g.StaleFor); ok && m.Run == store.RunRunning && m.Phase == store.PhaseRunning {
			return m, false, nil
		}

		return in, false, err
	}

	if err != nil {
		return in, false, err
	}

	if g.serving(ctx, in) {
		g.mem.putInst(in, g.Now())
		return in, false, nil
	}

	if v := visitOf(ctx); v != nil && !v.wake {
		v.asleep = true
		return in, false, errAsleep
	}

	if in.Run == store.RunAbsent {
		return in, false, errors.New("instance is being removed")
	}

	if in.Run != store.RunRunning {
		if err := g.Store.SetInstanceRun(ctx, id, store.RunRunning, g.Now()); err != nil {
			return in, false, err // ErrHeld: stopped on purpose
		}
		g.Log.Info("gateway: waking", "database", id)
	}

	ctx, cancel := context.WithTimeout(ctx, g.ColdStartTimeout)
	defer cancel()

	for {
		changed := store.Changed(g.Store)
		in, err = g.Store.GetInstance(ctx, id)
		if err != nil {
			return in, true, err
		}

		if g.serving(ctx, in) {
			g.mem.putInst(in, g.Now())
			return in, true, nil
		}

		if err := store.WaitChange(ctx, changed, g.Poll, time.Second); err != nil {
			return in, true, err
		}
	}
}

// serving reports whether in takes requests. A report from before the last change of what is wanted
// may be of a process that is stopping, if it was asked to stop and then to run again: that one is
// tried. An agent that never saw the stop reports nothing new, so waiting for a report could be for long.
func (g *Gateway) serving(ctx context.Context, in store.Instance) bool {
	if in.Run != store.RunRunning || in.Phase != store.PhaseRunning {
		return false
	}

	if in.ReportedAt != nil && in.ReportedAt.After(in.UpdatedAt) {
		return true
	}

	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", upstreamURL(in.Addr, "").Host)
	if err != nil {
		return false
	}
	_ = conn.Close()

	return true
}

// Reap keeps the gateway's own counts and, unless NoHousekeeping, stops databases that have had no
// request for IdleAfter. It runs until ctx ends.
func (g *Gateway) Reap(ctx context.Context, every time.Duration) {
	g.init()

	t := time.NewTicker(every)
	defer t.Stop()
	lastFlush, lastTouch := g.Now(), g.Now()

	for {
		select {
		case <-ctx.Done():
			_ = g.Flush(context.Background()) // the last batch
			return
		case <-t.C:
		}

		if now := g.Now(); now.Sub(lastTouch) >= touchBusyEvery {
			lastTouch = now
			g.touchBusy()
		}

		if !g.NoHousekeeping {
			g.ReapOnce(ctx)
			g.SweepKeys(ctx)
			g.SampleRunning(ctx)
		}

		if now := g.Now(); now.Sub(lastFlush) >= FlushEvery {
			lastFlush = now
			g.prune()
			g.expireInsights(ctx, now)

			if err := g.Flush(ctx); err != nil {
				g.Log.WarnContext(ctx, "gateway: flush usage", "error", err)
			}
		}
	}
}

// SweepKeys moves key rotations along: a staged key becomes current once its agent has applied
// it, and a retired key is dropped once the grace period is over.
func (g *Gateway) SweepKeys(ctx context.Context) {
	g.init()
	now := g.Now()

	promoted, err := g.Store.PromoteStagedKeys(ctx, now)
	if err != nil {
		g.Log.Error("gateway: promote keys", "error", err)
	}

	expired, err := g.Store.ExpirePreviousKeys(ctx, now.Add(-g.KeyGrace), now)
	if err != nil {
		g.Log.Error("gateway: expire keys", "error", err)
	}

	for _, id := range promoted {
		g.Log.InfoContext(ctx, "gateway: key rotated", "instance_id", id)
	}

	for _, id := range expired {
		g.Log.InfoContext(ctx, "gateway: previous key dropped", "instance_id", id)
	}
}

// ReapOnce scales idle databases to zero and returns how many it stopped.
func (g *Gateway) ReapOnce(ctx context.Context) int {
	g.init()

	// A database may carry its own idle time; IdleAfter is for those that do not.
	idle, err := g.Store.ListIdleInstances(ctx, g.Now(), g.IdleAfter, 100)
	if err != nil {
		g.Log.Error("gateway: list idle", "error", err)
		return 0
	}
	n := 0

	// Databases that are kept running are started again if something stopped them (a plan that
	// changed, a database that was stopped before it was made always-on).
	if stopped, err := g.Store.ListAlwaysOnStopped(ctx, 100); err != nil {
		g.Log.Error("gateway: list always-on", "error", err)
	} else {
		for _, in := range stopped {
			if err := g.Store.SetInstanceRun(ctx, in.DatabaseID, store.RunRunning, g.Now()); err == nil {
				g.Log.InfoContext(ctx, "gateway: starting always-on database", "instance_id", in.DatabaseID)
			}
		}
	}

	for _, in := range idle {
		if g.inflight.busy(in.DatabaseID) {
			continue
		}

		if err := g.Store.SetInstanceRun(ctx, in.DatabaseID, store.RunStopped, g.Now()); err == nil {
			g.Tel.M.ScaledToZero.Add(ctx, 1)
			g.Log.InfoContext(ctx, "gateway: scaled to zero", "instance_id", in.DatabaseID)
			n++
		}
	}

	return n
}
