// Package app wires the control plane from settings: it is the only place that chooses
// concrete infrastructure (store, mailer), by URL scheme.
package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	apispec "github.com/harehare/marquire/api"
	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/apidocs"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/backupstore"
	"github.com/harehare/marquire/internal/browserauth"
	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/checks"
	"github.com/harehare/marquire/internal/console"
	"github.com/harehare/marquire/internal/embed"
	"github.com/harehare/marquire/internal/gateway"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/mcpserver"
	"github.com/harehare/marquire/internal/oauth"
	"github.com/harehare/marquire/internal/pki"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/provision"
	_ "github.com/harehare/marquire/internal/provision/agentprov" // registers agent:
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore" // registers sqlite and postgres
	"github.com/harehare/marquire/internal/supervise"
	"github.com/harehare/marquire/internal/telemetry"
	"github.com/harehare/marquire/internal/webhook"
	"golang.org/x/crypto/acme/autocert"
)

// Settings come from flags and environment variables. Every field has a working default, so
// `marquire serve` needs no configuration.
type Settings struct {
	DataDir string // MARQUIRE_DATA_DIR, default ./marquire-data
	Addr    string // MARQUIRE_ADDR, default 127.0.0.1:0 (a free port)
	// DBURL is sqlite:<path> or postgres://...; default sqlite:<DataDir>/marquire.db.
	DBURL string // MARQUIRE_DB_URL
	// MailURL is file:<dir>, smtp://user:pass@host:587?from=addr, https://token@host/path?from=addr
	// or discard:; default file:<DataDir>/mailbox.
	MailURL string // MARQUIRE_MAIL_URL
	// Pepper keys token hashes and sealed MFA secrets; default is generated into <DataDir>/pepper.
	Pepper string // MARQUIRE_TOKEN_PEPPER
	// PepperPrevious lists peppers being retired, comma-separated. Values keyed with them still
	// verify and open, and move to Pepper as they are used or by `marquire pepper rewrap`.
	PepperPrevious     string // MARQUIRE_TOKEN_PEPPER_PREVIOUS
	DefaultMqdbVersion string // MARQUIRE_MQDB_VERSION
	// ProvisionerURL selects the infrastructure that databases run on: agent: (real mq-db, the
	// default) or fake:<dir>, a stand-in chosen unasked only for a local run without mq-db.
	ProvisionerURL string // MARQUIRE_PROVISIONER_URL
	// Workers is how many operations run at once; 0 means the default (2), negative disables
	// the job executor (an API-only process).
	Workers int // MARQUIRE_WORKERS
	// MqdbBin is the mq-db executable agents run; default: the one on PATH.
	MqdbBin string // MARQUIRE_MQDB_BIN
	// AgentToken authenticates agents; default is generated into <DataDir>/agent-token.
	AgentToken string // MARQUIRE_AGENT_TOKEN
	// TrustedProxies is a comma-separated list of CIDRs or addresses of reverse proxies in front
	// of the service; their X-Forwarded-For is used as the client address for rate limits.
	TrustedProxies string // MARQUIRE_TRUSTED_PROXIES
	// DBMemory and DBCPUs limit each mq-db started by the in-process agent (see OpenCgroup).
	// PlansFile defines plans besides the built-in free and pro, or changes them (package plan).
	PlansFile string  // MARQUIRE_PLANS_FILE
	DBMemory  string  // MARQUIRE_DB_MEMORY, such as 1GiB
	DBCPUs    float64 // MARQUIRE_DB_CPUS
	// MinFreeDisk is the free space below which a host's databases take no writes, such as "1GiB".
	MinFreeDisk string // MARQUIRE_MIN_FREE_DISK
	// DeleteGrace is how long a deleted database can be brought back, such as "168h".
	DeleteGrace string // MARQUIRE_DELETE_GRACE, default 168h; "0" removes at once
	// IdleAfter is how long a database may go without a query before it is scaled to zero.
	IdleAfter time.Duration // MARQUIRE_IDLE_AFTER, default 5m
	// ArchiveEvery is how often the in-process agent copies each database's write-ahead log into
	// its backups (MARQUIRE_ARCHIVE_EVERY, default 1m).
	ArchiveEvery time.Duration
	// ChecksEvery is how often due checks are looked for; 0 is every 30 seconds.
	ChecksEvery time.Duration
	// AutoUpgrade moves databases to DefaultMqdbVersion when it is newer than theirs
	// (MARQUIRE_AUTO_UPGRADE=1): at once for those scaled to zero, in the organization's
	// maintenance window for those running. See jobs.Scheduler.Upgrade.
	AutoUpgrade bool
	// AuditDays is how many days audit log entries are kept (MARQUIRE_AUDIT_DAYS); 0 keeps them all.
	AuditDays int
	// BackupURL is where backups are also copied (MARQUIRE_BACKUP_URL): file:, s3: or rclone:.
	BackupURL string
	// Role is which part of the service this process is: all (default), gateway or control.
	Role string // MARQUIRE_ROLE
	// NoAgent runs no agent in this process: agents connect from elsewhere (`marquire agent`).
	NoAgent bool // MARQUIRE_NO_AGENT
	// TLSCert and TLSKey make the control plane serve HTTPS. AgentClientCA additionally makes the
	// agent API demand a client certificate from that CA (mutual TLS).
	TLSCert, TLSKey, AgentClientCA string // MARQUIRE_TLS_CERT, MARQUIRE_TLS_KEY, MARQUIRE_AGENT_CLIENT_CA
	// TLSDomain serves this name on ports 443 and 80 with a certificate from Let's Encrypt, beside
	// the plain listener of Addr, which the in-process agent uses.
	TLSDomain string // MARQUIRE_TLS_DOMAIN
	// AgentCertAnyName accepts an agent certificate issued under a name other than the agent's.
	AgentCertAnyName bool // MARQUIRE_AGENT_CERT_ANY_NAME
	// DataCA is the authority the gateway trusts for databases served over TLS by agents on
	// other hosts; without it, the system's.
	DataCA string // MARQUIRE_DATA_CA
	// MetricsToken protects GET /metrics; default is generated into <DataDir>/metrics-token.
	MetricsToken string // MARQUIRE_METRICS_TOKEN
	// WebhookAllowPrivate lets webhooks use http and local or private addresses. It is for
	// development: otherwise a webhook could be pointed at the network the service runs in.
	WebhookAllowPrivate bool // MARQUIRE_WEBHOOK_ALLOW_PRIVATE
	// PublicURL is the address browsers reach the service at, for example
	// https://marquire.example.com. Signing in with GitHub or Google needs it: the provider sends
	// the browser back to it.
	PublicURL string // MARQUIRE_PUBLIC_URL
	// StatusURL is a status page hosted somewhere else, which stays up when this service is down.
	// The console's "Status" links go there; without it they go to its own /status.
	StatusURL string // MARQUIRE_STATUS_URL
	// EmbedURL is an OpenAI-compatible API that databases with semantic search send their text to.
	EmbedURL, EmbedModel, EmbedAPIKey string // MARQUIRE_EMBED_URL, MARQUIRE_EMBED_MODEL, MARQUIRE_EMBED_API_KEY
	EmbedDimensions                   string // MARQUIRE_EMBED_DIMENSIONS
	// Client credentials registered with each provider. A provider with an ID needs a secret
	// too. They are environment-only, so they do not show in a process listing.
	GitHubClientID, GitHubClientSecret string // MARQUIRE_OAUTH_GITHUB_CLIENT_ID, MARQUIRE_OAUTH_GITHUB_CLIENT_SECRET
	GoogleClientID, GoogleClientSecret string // MARQUIRE_OAUTH_GOOGLE_CLIENT_ID, MARQUIRE_OAUTH_GOOGLE_CLIENT_SECRET
	// Version is reported in telemetry.
	Version string
}

// oauthProviders builds the identity providers the settings configure. It refuses a half
// configuration, so that a typo does not quietly turn sign-in off.
func (s Settings) oauthProviders() ([]oauth.Provider, error) {
	var out []oauth.Provider

	for _, c := range []struct {
		name, id, secret string
		make             func(oauth.Config) oauth.Provider
	}{
		{"GITHUB", s.GitHubClientID, s.GitHubClientSecret, func(c oauth.Config) oauth.Provider { return oauth.NewGitHub(c) }},
		{"GOOGLE", s.GoogleClientID, s.GoogleClientSecret, func(c oauth.Config) oauth.Provider { return oauth.NewGoogle(c) }},
	} {
		switch {
		case c.id == "" && c.secret == "":
			continue
		case c.id == "" || c.secret == "":
			return nil, fmt.Errorf("set both MARQUIRE_OAUTH_%s_CLIENT_ID and MARQUIRE_OAUTH_%s_CLIENT_SECRET, or neither", c.name, c.name)
		}
		out = append(out, c.make(oauth.Config{ClientID: c.id, ClientSecret: c.secret}))
	}

	if len(out) == 0 {
		return nil, nil
	}

	u, err := url.Parse(s.PublicURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return nil, errors.New("signing in with a provider needs MARQUIRE_PUBLIC_URL, the address browsers use, such as https://marquire.example.com")
	}

	return out, nil
}

// FromEnv reads Settings from the environment.
func FromEnv() Settings {
	s := Settings{
		DataDir: os.Getenv("MARQUIRE_DATA_DIR"), Addr: os.Getenv("MARQUIRE_ADDR"), DBURL: os.Getenv("MARQUIRE_DB_URL"),
		MailURL: os.Getenv("MARQUIRE_MAIL_URL"), Pepper: os.Getenv("MARQUIRE_TOKEN_PEPPER"), PepperPrevious: os.Getenv("MARQUIRE_TOKEN_PEPPER_PREVIOUS"),
		DefaultMqdbVersion:  os.Getenv("MARQUIRE_MQDB_VERSION"),
		PublicURL:           os.Getenv("MARQUIRE_PUBLIC_URL"),
		StatusURL:           os.Getenv("MARQUIRE_STATUS_URL"),
		EmbedURL:            os.Getenv("MARQUIRE_EMBED_URL"),
		EmbedModel:          os.Getenv("MARQUIRE_EMBED_MODEL"),
		EmbedAPIKey:         os.Getenv("MARQUIRE_EMBED_API_KEY"),
		EmbedDimensions:     os.Getenv("MARQUIRE_EMBED_DIMENSIONS"),
		GitHubClientID:      os.Getenv("MARQUIRE_OAUTH_GITHUB_CLIENT_ID"),
		GitHubClientSecret:  os.Getenv("MARQUIRE_OAUTH_GITHUB_CLIENT_SECRET"),
		GoogleClientID:      os.Getenv("MARQUIRE_OAUTH_GOOGLE_CLIENT_ID"),
		GoogleClientSecret:  os.Getenv("MARQUIRE_OAUTH_GOOGLE_CLIENT_SECRET"),
		ProvisionerURL:      os.Getenv("MARQUIRE_PROVISIONER_URL"),
		MqdbBin:             os.Getenv("MARQUIRE_MQDB_BIN"),
		AgentToken:          os.Getenv("MARQUIRE_AGENT_TOKEN"),
		Role:                os.Getenv("MARQUIRE_ROLE"),
		NoAgent:             os.Getenv("MARQUIRE_NO_AGENT") == "1",
		MetricsToken:        os.Getenv("MARQUIRE_METRICS_TOKEN"),
		TrustedProxies:      os.Getenv("MARQUIRE_TRUSTED_PROXIES"),
		TLSDomain:           os.Getenv("MARQUIRE_TLS_DOMAIN"),
		TLSCert:             os.Getenv("MARQUIRE_TLS_CERT"),
		TLSKey:              os.Getenv("MARQUIRE_TLS_KEY"),
		AgentClientCA:       os.Getenv("MARQUIRE_AGENT_CLIENT_CA"),
		AgentCertAnyName:    os.Getenv("MARQUIRE_AGENT_CERT_ANY_NAME") == "1",
		DataCA:              os.Getenv("MARQUIRE_DATA_CA"),
		WebhookAllowPrivate: os.Getenv("MARQUIRE_WEBHOOK_ALLOW_PRIVATE") == "1",
	}
	if d, err := time.ParseDuration(os.Getenv("MARQUIRE_IDLE_AFTER")); err == nil {
		s.IdleAfter = d
	}

	s.AutoUpgrade = os.Getenv("MARQUIRE_AUTO_UPGRADE") == "1"
	// A mistake here must not remove anything: what is not a number from 1 up keeps everything.
	if n, err := strconv.Atoi(os.Getenv("MARQUIRE_AUDIT_DAYS")); err == nil {
		s.AuditDays = max(n, 0)
	}
	s.BackupURL = os.Getenv("MARQUIRE_BACKUP_URL")
	if d, err := time.ParseDuration(os.Getenv("MARQUIRE_ARCHIVE_EVERY")); err == nil {
		s.ArchiveEvery = d
	}

	s.PlansFile = os.Getenv("MARQUIRE_PLANS_FILE")
	s.MinFreeDisk = os.Getenv("MARQUIRE_MIN_FREE_DISK")
	s.DeleteGrace = os.Getenv("MARQUIRE_DELETE_GRACE")
	s.DBMemory = os.Getenv("MARQUIRE_DB_MEMORY")
	if n, err := strconv.ParseFloat(os.Getenv("MARQUIRE_DB_CPUS"), 64); err == nil {
		s.DBCPUs = n
	}

	if n, err := strconv.Atoi(os.Getenv("MARQUIRE_WORKERS")); err == nil {
		s.Workers = n
	}

	return s
}

// Defaults fills empty fields.
func (s Settings) Defaults() Settings {
	if s.Role == "" {
		s.Role = RoleAll
	}

	// An agent takes its databases with it when its process stops, which is what a role is to avoid.
	if s.Role != RoleAll {
		s.NoAgent = true
	}

	if s.Role == RoleGateway {
		s.Workers = -1
	}

	if s.DataDir == "" {
		s.DataDir = "marquire-data"
	}

	if s.Addr == "" {
		s.Addr = "127.0.0.1:0"
	}

	if s.DBURL == "" {
		s.DBURL = "sqlite:" + filepath.Join(s.DataDir, "marquire.db")
	}

	if s.MailURL == "" {
		s.MailURL = "file:" + filepath.Join(s.DataDir, "mailbox")
	}

	if s.MqdbBin == "" {
		s.MqdbBin, _ = exec.LookPath("mq-db")
	}

	if s.ProvisionerURL == "" {
		// Real mq-db. Only a local run without it gets the fake, so the control plane can still be
		// tried out; anywhere else a missing mq-db is an error (see CheckAgent).
		s.ProvisionerURL = "agent:"
		if s.MqdbBin == "" && s.local() {
			s.ProvisionerURL = "fake:" + filepath.Join(s.DataDir, "plane")
		}
	}

	if s.IdleAfter == 0 {
		s.IdleAfter = 5 * time.Minute
	}

	if s.Workers == 0 {
		s.Workers = 2
	}

	return s
}

// local reports whether these settings describe a try-out on one machine: reachable only from it,
// with the built-in database and the agent in this process.
func (s Settings) local() bool {
	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return false
	}

	ip, err := netip.ParseAddr(host)
	loopback := host == "localhost" || (err == nil && ip.IsLoopback())

	return loopback && s.PublicURL == "" && !s.NoAgent && strings.HasPrefix(s.DBURL, "sqlite:")
}

// App is a built control plane.
type App struct {
	Handler     http.Handler
	Store       store.Store
	Mailer      mail.Mailer
	Provisioner provision.Provisioner

	workers    []*jobs.Worker
	reconciler *jobs.Reconciler
	scheduler  *jobs.Scheduler
	webhooks   *webhook.Worker
	alerter    *jobs.UsageAlerter
	alerts     *jobs.Alerts
	checks     *checks.Runner
	exportDir  string
	gateway    *gateway.Gateway
	settings   Settings
	log        *slog.Logger
	agentToken string

	Telemetry *telemetry.Telemetry
	// PublicTLS is non-nil when a public domain is to be served as well.
	PublicTLS *autocert.Manager
	// TLS is non-nil when the control plane should serve HTTPS.
	TLS *tls.Config
}

// FlushUsage writes the gateway's pending usage counts to the store now.
func (a *App) FlushUsage(ctx context.Context) error { return a.gateway.Flush(ctx) }

func (a *App) Close() error {
	if a.gateway != nil {
		_ = a.gateway.Flush(context.Background()) // the last counts
	}

	if a.Telemetry != nil {
		a.Telemetry.Shutdown(context.Background())
	}

	return a.Store.Close()
}

// sampler feeds the gauges from the store.
func sampler(st store.Store) telemetry.Sampler {
	return func(ctx context.Context) (telemetry.Snapshot, error) {
		var s telemetry.Snapshot

		ops, oldest, err := st.OperationStats(ctx)
		if err != nil {
			return s, err
		}

		s.OperationsByState = make(map[string]int, len(ops))
		for state, n := range ops {
			s.OperationsByState[string(state)] = n
		}

		if oldest != nil {
			s.OldestUnfinishedAge = time.Since(*oldest)
		}

		if s.InstancesByPhase, err = st.InstanceStats(ctx); err != nil {
			return s, err
		}

		agents, err := st.ListAgents(ctx)
		if err != nil {
			return s, err
		}

		for _, a := range agents {
			if time.Since(a.LastSeen) < store.AgentLostAfter {
				s.AgentsAlive++
			} else {
				s.AgentsLost++
			}
		}

		return s, nil
	}
}

// RunJobs runs the job workers and the reconciler until ctx ends. It is separate from the HTTP
// handler; a gateway (see Role) runs none of it but its own upkeep.
func (a *App) RunJobs(ctx context.Context) {
	var wg sync.WaitGroup
	super := a.supervisor()
	// Each loop is supervised on its own, so a panic in one does not take the service down.
	start := func(name string, fn func(context.Context)) {
		wg.Add(1)
		go func() { defer wg.Done(); super.Loop(ctx, name, fn) }()
	}

	for _, w := range a.workers {
		w.Super = super
		start("job worker", func(ctx context.Context) { w.Run(ctx, 250*time.Millisecond) })
	}

	if a.reconciler != nil {
		start("reconciler", func(ctx context.Context) { a.reconciler.Run(ctx, 5*time.Second) })
	}

	if a.scheduler != nil {
		start("scheduler", func(ctx context.Context) { a.scheduler.Run(ctx, 30*time.Second) })
	}

	if a.settings.Role != RoleGateway {
		start("export cleanup", func(ctx context.Context) { a.cleanExports(ctx, time.Hour) })
	}

	if a.alerter != nil {
		start("usage alerts", func(ctx context.Context) { a.alerter.Run(ctx, 10*time.Minute) })
		start("alerts", func(ctx context.Context) { a.alerts.Run(ctx, time.Minute) })
	}

	if a.checks != nil {
		start("checks", func(ctx context.Context) { a.checks.Loop(ctx, cmp.Or(a.settings.ChecksEvery, 30*time.Second)) })
	}

	if a.webhooks != nil {
		a.webhooks.Super = super
		start("webhooks", func(ctx context.Context) { a.webhooks.Run(ctx, 2*time.Second) })
	}

	if a.gateway != nil {
		start("gateway reaper", func(ctx context.Context) { a.gateway.Reap(ctx, time.Second) })
	}
	wg.Wait()
}

// supervisor restarts the background work of this process and counts its failures.
func (a *App) supervisor() supervise.Supervisor {
	return supervise.Supervisor{Log: a.log.With("component", "supervisor"), OnFailure: func(ctx context.Context, name string) {
		a.Telemetry.M.Failures.Add(context.WithoutCancel(ctx), 1, telemetry.Attr("component", name))
	}}
}

func (s Settings) embedder() (*embed.Client, error) {
	dims := 0

	if s.EmbedDimensions != "" {
		n, err := strconv.Atoi(s.EmbedDimensions)
		if err != nil {
			return nil, errors.New("MARQUIRE_EMBED_DIMENSIONS must be a number")
		}
		dims = n
	}

	return embed.New(s.EmbedURL, s.EmbedModel, s.EmbedAPIKey, dims)
}

// runsAgent says whether this process will run an agent of its own.
func (a *App) runsAgent() bool {
	return strings.HasPrefix(a.settings.ProvisionerURL, "agent:") && !a.settings.NoAgent && a.TLS == nil
}

// OpenBackupURL opens the destination backups are copied to; nil if none is set.
func OpenBackupURL(rawURL string) (backupstore.Store, error) {
	if rawURL == "" {
		return nil, nil
	}

	return backupstore.Open(rawURL)
}

// sandbox says whether the in-process agent confines mq-db. Anything beyond a try-out on one
// machine must, on Linux.
func (a *App) sandbox() (bool, error) {
	return sandbox.Enabled(!a.settings.local() || a.settings.TLSDomain != "", a.log)
}

// Default limits of each database. A database of a few thousand documents needs about 100 MB.
const (
	DefaultDBMemory = 1 << 30
	DefaultDBCPUs   = 1.0
)

// OpenCgroup limits the memory and CPU of each mq-db an agent starts, 1 GiB and one core unless
// told otherwise. When the limits are set explicitly, a Linux host that cannot apply them is an
// error; otherwise it is a warning.
func OpenCgroup(memory string, cpus float64, log *slog.Logger) (*cgroup.Manager, error) {
	l := cgroup.Limits{Memory: DefaultDBMemory, CPUs: DefaultDBCPUs}

	if memory != "" {
		n, err := cgroup.ParseBytes(memory)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("the memory limit of a database: %q is not a size such as 512MiB or 2GiB", memory)
		}
		l.Memory = n
	}

	if cpus < 0 {
		return nil, errors.New("the CPU limit of a database cannot be negative")
	}

	if cpus > 0 {
		l.CPUs = cpus
	}

	return cgroup.Open(l, memory != "" || cpus > 0, log)
}

// CheckAgent fails if the in-process agent could not run, for example because mq-db is missing
// or its version cannot be read. Call it before serving: a control plane that cannot start databases should not
// look healthy.
func (a *App) CheckAgent() error {
	if !a.runsAgent() {
		return nil
	}

	if _, err := Binaries(a.settings.MqdbBin); err != nil {
		return err
	}

	if _, err := a.sandbox(); err != nil {
		return err
	}

	if _, err := cgroup.ParseBytes(a.settings.DBMemory); a.settings.DBMemory != "" && err != nil {
		return fmt.Errorf("MARQUIRE_DB_MEMORY: %w", err)
	}
	_, err := OpenBackupURL(a.settings.BackupURL)

	return err
}

// RunAgent runs the agent that lives in this process, talking to the control plane at baseURL.
// It does nothing (and returns nil) unless the provisioner is the agent one and NoAgent is unset.
func (a *App) RunAgent(ctx context.Context, baseURL string) error {
	if !strings.HasPrefix(a.settings.ProvisionerURL, "agent:") || a.settings.NoAgent {
		return nil
	}

	if a.TLS != nil {
		// An agent inside this process would have to trust the server certificate and present its own; TLS is for agents on other hosts.
		a.log.Info("TLS is on: not starting the in-process agent; run `marquire agent` with -tls-ca and a client certificate")
		return nil
	}

	bins, err := Binaries(a.settings.MqdbBin)
	if err != nil {
		return err
	}

	WarnOldMqdb(a.log, bins)

	remote, err := OpenBackupURL(a.settings.BackupURL)
	if err != nil {
		return err
	}
	sandboxed, err := a.sandbox()
	if err != nil {
		return err
	}
	limits, err := OpenCgroup(a.settings.DBMemory, a.settings.DBCPUs, a.log)
	if err != nil {
		return err
	}
	super := a.supervisor()
	super.Run(ctx, "in-process agent", func(ctx context.Context) error {
		return agent.New(agent.Config{Sandbox: sandboxed, Cgroup: limits, Remote: remote, ID: "local", Dir: filepath.Join(a.settings.DataDir, "agent"), Log: a.log.With("component", "agent"),
			Control: &agentapi.Client{Base: baseURL, Token: a.agentToken}, Binaries: bins, Tel: a.Telemetry, ArchiveEvery: a.settings.ArchiveEvery, Super: super}).Run(ctx)
	})

	return nil
}

// Binaries maps the version an mq-db executable reports to its path.
func Binaries(bin string) (map[string]string, error) {
	if bin == "" {
		return nil, errors.New("no mq-db executable: install mq-db or set MARQUIRE_MQDB_BIN")
	}

	v, err := MqdbVersion(bin)
	if err != nil {
		return nil, err
	}

	if err := CheckMqdbVersion(v); err != nil {
		return nil, fmt.Errorf("%s: %w", bin, err)
	}

	return map[string]string{v: bin}, nil
}

// MinMqdbVersion is the oldest mq-db release Marquire is written for. It is not enforced.
const MinMqdbVersion = provision.MinMqdbVersion

// CheckMqdbVersion says why version cannot be used, in words an operator can act on. Only a version
// that cannot be read is refused: a build from source may have what Marquire needs and still report
// the release before MinMqdbVersion.
func CheckMqdbVersion(version string) error {
	if _, ok := parseVersion(version); !ok {
		return fmt.Errorf("cannot read the mq-db version %q", version)
	}

	return nil
}

// WarnOldMqdb says so when an mq-db reports a release before MinMqdbVersion. What it lacks fails
// later, one feature at a time, with messages that do not name the cause.
func WarnOldMqdb(log *slog.Logger, bins map[string]string) {
	oldest, _ := parseVersion(MinMqdbVersion)
	for version, bin := range bins {
		if v, ok := parseVersion(version); ok && slices.Compare(v[:], oldest[:]) < 0 {
			log.Warn("this mq-db is older than Marquire is written for: databases or some features may fail", "mqdb", bin, "version", version, "want", MinMqdbVersion+" or later")
		}
	}
}

// parseVersion reads "1.2.3", "v1.2.3" or "1.2.3-rc1" as three numbers.
func parseVersion(v string) (out [3]int, ok bool) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}

	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}

	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}

	return out, true
}

// MqdbVersion runs `mq-db --version` ("mq-db 0.4.2") and returns the version.
func MqdbVersion(bin string) (string, error) {
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", bin, err)
	}

	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", fmt.Errorf("%s --version printed nothing", bin)
	}

	return f[len(f)-1], nil
}

// Open builds the control plane from settings.
func Open(ctx context.Context, s Settings, log *slog.Logger) (*App, error) {
	s = s.Defaults()
	if err := os.MkdirAll(s.DataDir, 0o700); err != nil {
		return nil, err
	}

	if err := s.checkRole(); err != nil {
		return nil, err
	}
	s.logRole(log)

	if err := plan.Load(s.PlansFile); err != nil {
		return nil, fmt.Errorf("plans: %w", err)
	}

	autoCerts, err := publicTLS(&s)
	if err != nil {
		return nil, err
	}

	pepper, previous, err := loadPeppers(s)
	if err != nil {
		return nil, err
	}

	if strings.HasPrefix(s.DBURL, "sqlite:") {
		path := strings.TrimPrefix(strings.TrimPrefix(s.DBURL, "sqlite://"), "sqlite:")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}

	st, err := store.Open(ctx, s.DBURL)
	if err != nil {
		return nil, err
	}

	tel, err := telemetry.New(ctx, telemetry.Config{Service: "marquire", Version: s.Version, Sampler: sampler(st)})
	if err != nil {
		st.Close()
		return nil, err
	}

	mailer, err := mail.Open(s.MailURL)
	if err != nil {
		st.Close()
		return nil, err
	}
	sealer := auth.NewSealer(pepper, previous...)

	prov, err := provision.Open(s.ProvisionerURL, provision.Deps{Store: st, Seal: sealer.Seal, Unseal: sealer.Open, Log: log})
	if err != nil {
		st.Close()
		return nil, err
	}

	if s.DefaultMqdbVersion == "" && s.MqdbBin != "" {
		s.DefaultMqdbVersion, _ = MqdbVersion(s.MqdbBin) // new databases get the version agents have
	}
	exportDir := filepath.Join(s.DataDir, "exports")

	proxies, err := parseProxies(s.TrustedProxies)
	if err != nil {
		st.Close()
		return nil, err
	}
	// The console turns this into a link, so only an ordinary web address will do.
	if s.StatusURL != "" {
		if u, err := url.Parse(s.StatusURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			st.Close()
			return nil, errors.New("MARQUIRE_STATUS_URL must be an http or https address, such as https://status.example.com")
		}
	}

	providers, err := s.oauthProviders()
	if err != nil {
		st.Close()
		return nil, err
	}
	// A service people rely on (it has a public address) that keeps its backups only on the disk
	// the databases are on loses both with that disk. Say so at every start, so it is not forgotten.
	if s.PublicURL != "" && s.BackupURL == "" && !s.NoAgent && strings.HasPrefix(s.ProvisionerURL, "agent:") {
		log.Warn("no backup destination: backups and replicas live on this host's disk only, so a lost disk loses the databases and their backups; set --backup-url (s3://, rclone: or file:) to copy them elsewhere")
	}

	grace, err := parseDeleteGrace(s.DeleteGrace)
	if err != nil {
		st.Close()
		return nil, err
	}

	checker := &checks.Runner{Store: st, Log: log.With("component", "checks"), Now: time.Now}
	h, auth_, err := handler.NewWithAuth(handler.Config{
		Checks:         checker,
		DeleteGrace:    grace,
		TrustedProxies: proxies,
		Store:          st, Mailer: mailer, Hasher: auth.NewHasher(pepper, previous...), Sealer: sealer,
		Logger: log, DefaultMqdbVersion: s.DefaultMqdbVersion, Telemetry: tel, AllowPrivateWebhooks: s.WebhookAllowPrivate, SSOAllowPrivate: s.WebhookAllowPrivate, ExportDir: exportDir, OAuth: providers, PublicURL: s.PublicURL,
		// Agents elsewhere have their own destinations, which only they know.
		NoReplication: s.BackupURL == "" && !s.NoAgent, NoSemanticSearch: s.EmbedURL == "",
	})
	if err != nil {
		st.Close()
		return nil, err
	}
	// The API lives under /v1; everything else is the web console.
	root := http.NewServeMux()

	agentToken, err := loadSecret(s.AgentToken, filepath.Join(s.DataDir, "agent-token"))
	if err != nil {
		st.Close()
		return nil, err
	}

	metricsToken, err := loadSecret(s.MetricsToken, filepath.Join(s.DataDir, "metrics-token"))
	if err != nil {
		st.Close()
		return nil, err
	}
	minFree, err := parseMinFreeDisk(s.MinFreeDisk)
	if err != nil {
		st.Close()
		return nil, err
	}
	gw := &gateway.Gateway{Store: st, Auth: gatewayAuth{auth_}, Unseal: sealer.Open, Log: log.With("component", "gateway"), IdleAfter: s.IdleAfter, Tel: tel, MinFreeDisk: minFree, NoHousekeeping: s.Role == RoleGateway}
	checker.Read = gw.Read

	if s.EmbedURL != "" {
		if gw.Embed, err = s.embedder(); err != nil {
			st.Close()
			return nil, err
		}
	}
	api := &agentapi.Server{Store: st, Unseal: sealer.Open, Token: agentToken, Log: log.With("component", "agentapi"), RequireClientCert: s.AgentClientCA != "", AllowAnyCertName: s.AgentCertAnyName, ExportDir: exportDir}
	if s.Role == RoleGateway {
		api.ExportDir = "" // people download exports from the control plane
	}

	if s.DataCA != "" {
		if gw.UpstreamTLS, err = pki.ClientConfig(s.DataCA, "", ""); err != nil {
			st.Close()
			return nil, err
		}
	}

	docs, err := apidocs.Handler(apispec.Spec)
	if err != nil {
		st.Close()
		return nil, err
	}
	root.Handle("/v1/", h)
	root.Handle("GET /v1/openapi.yaml", docs)
	root.Handle("GET /api", docs)
	root.Handle("GET /api/style.css", docs)
	root.Handle("GET /api/app.js", docs)
	data := gw.Handler()
	for _, p := range dataPaths {
		root.Handle(p, data)
	}
	agents := api.Handler()
	root.Handle("/agent/v1/", agents)
	// Remote MCP calls the API above in process, so a token can do no more here than there.
	// With a public URL, MCP clients can also sign in with OAuth.
	authz, resourceMetadata := auth_.OAuth()
	if authz != nil {
		for _, pattern := range handler.OAuthPatterns {
			root.Handle(pattern, authz)
		}
	}
	root.Handle("/mcp", mcpserver.Handler(root, mcpserver.HTTPOptions{PublicURL: s.PublicURL, Version: s.Version, ResourceMetadata: resourceMetadata}))
	root.Handle("/metrics", tel.MetricsHandler(metricsToken))
	// Liveness for load balancers and container orchestrators. It needs no credentials and
	// reveals nothing.
	root.HandleFunc("GET /healthz", healthz)
	root.Handle("/", console.Handler(console.Options{StatusURL: s.StatusURL, Version: s.Version}))
	var tlsCfg *tls.Config

	if s.TLSCert != "" || s.TLSKey != "" || s.AgentClientCA != "" {
		if s.TLSCert == "" || s.TLSKey == "" {
			st.Close()
			return nil, errors.New("mutual TLS needs a server certificate: set both MARQUIRE_TLS_CERT and MARQUIRE_TLS_KEY")
		}

		if tlsCfg, err = pki.ServerConfig(s.TLSCert, s.TLSKey, s.AgentClientCA); err != nil {
			st.Close()
			return nil, err
		}
	}

	crossSite := func(w http.ResponseWriter, r *http.Request) {
		auth_.Problem(w, r, http.StatusForbidden, problem.Forbidden, "Forbidden", "the console's sessions work from the console only", 0)
	}
	a := &App{exportDir: exportDir, PublicTLS: autoCerts, TLS: tlsCfg, Handler: limitBodyTime(secureHeaders(browserauth.Handler(s.forRole(root, data, agents, auth_, tel, metricsToken), s.PublicURL, crossSite), strings.HasPrefix(s.PublicURL, "https://")), bodyTime), Telemetry: tel, gateway: gw, settings: s, log: log, agentToken: agentToken, Store: st, Mailer: mailer, Provisioner: prov}
	if s.Workers >= 0 {
		a.webhooks = &webhook.Worker{Store: st, Unseal: sealer.Open, Client: webhook.NewClient(s.WebhookAllowPrivate, 10*time.Second), Log: log.With("component", "webhooks")}
	}

	if s.Workers > 0 {
		host, _ := os.Hostname()
		for i := 0; i < s.Workers; i++ {
			w := jobs.NewWorker(st, prov, fmt.Sprintf("%s/%d/%d", host, os.Getpid(), i), log)
			w.Tel, w.Mailer = tel, mailer
			a.workers = append(a.workers, w)
		}
		a.reconciler = jobs.NewReconciler(st, log)
		a.reconciler.Tel = tel
		a.scheduler = jobs.NewScheduler(st, log.With("component", "scheduler"))
		a.scheduler.Tel = tel
		a.scheduler.AuditDays = s.AuditDays

		if s.AutoUpgrade {
			a.scheduler.UpgradeTo = s.DefaultMqdbVersion
		}
		a.checks = checker
		a.alerter = &jobs.UsageAlerter{Store: st, Mailer: mailer, Log: log.With("component", "usage-alerts"), Now: time.Now}
		a.alerts = &jobs.Alerts{Store: st, Mailer: mailer, Log: log.With("component", "alerts"), Now: time.Now}
	}

	return a, nil
}

// OpenStore opens just the control plane's database, for command-line tools.
func OpenStore(ctx context.Context, s Settings) (store.Store, error) {
	return store.Open(ctx, s.Defaults().DBURL)
}

// loadPeppers returns the pepper to write with, which is the configured one or one persisted in
// the data directory (generating it once means tokens survive restarts without the user having
// to invent a secret), and the previous peppers that are still accepted.
func loadPeppers(s Settings) (current []byte, previous [][]byte, err error) {
	v, err := loadSecret(s.Pepper, filepath.Join(s.DataDir, "pepper"))
	if err != nil {
		return nil, nil, err
	}

	for _, p := range strings.Split(s.PepperPrevious, ",") {
		p = strings.TrimSpace(p)
		switch {
		case p == "":
		case p == v:
			return nil, nil, errors.New("MARQUIRE_TOKEN_PEPPER_PREVIOUS contains the current pepper; list only the ones being retired")
		default:
			previous = append(previous, []byte(p))
		}
	}

	return []byte(v), previous, nil
}

// RewrapSecrets re-encrypts every sealed value (MFA secrets, webhook secrets, instance keys)
// under the current pepper. Run it after starting with a new MARQUIRE_TOKEN_PEPPER and the old
// one in MARQUIRE_TOKEN_PEPPER_PREVIOUS; afterwards nothing sealed needs the old pepper. Token
// hashes cannot be rewrapped (the secrets are not stored): they move as the tokens are used.
func RewrapSecrets(ctx context.Context, s Settings) (store.ResealStats, error) {
	s = s.Defaults()
	if len(s.Pepper) == 0 && s.PepperPrevious != "" {
		return store.ResealStats{}, errors.New("set MARQUIRE_TOKEN_PEPPER to the new pepper")
	}

	pepper, previous, err := loadPeppers(s)
	if err != nil {
		return store.ResealStats{}, err
	}

	st, err := store.Open(ctx, s.DBURL)
	if err != nil {
		return store.ResealStats{}, err
	}
	defer st.Close()
	sealer := auth.NewSealer(pepper, previous...)

	return st.ResealSecrets(ctx, func(v string) (string, error) {
		out, _, err := sealer.Reseal(v)
		return out, err
	})
}

// loadSecret returns the configured secret, or one persisted at path (created 0600 on first use).
func loadSecret(configured, path string) (string, error) {
	if configured != "" {
		return configured, nil
	}

	if b, err := os.ReadFile(path); err == nil && len(b) >= 32 {
		return string(b), nil
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}

	v := hex.EncodeToString(raw)
	if err := os.WriteFile(path, []byte(v), 0o600); err != nil {
		return "", fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}

	return v, nil
}

// gatewayAuth adapts the API's authenticator to the gateway's small interface.
type gatewayAuth struct{ a *handler.Authenticator }

func (g gatewayAuth) Authenticate(w http.ResponseWriter, r *http.Request) (gateway.Caller, gateway.Outcome) {
	c, res := g.a.Resolve(w, r)
	switch res {
	case handler.AuthOK:
		return gateway.Caller{OrgID: c.OrgID, UserID: c.Author(), Can: c.Can, CanUseDatabase: c.CanUseDatabase, CanWriteDatabase: c.CanWriteDatabase, AllowsRequest: c.AllowsRequest}, gateway.Authenticated
	case handler.AuthUnavailable:
		return gateway.Caller{}, gateway.Unavailable
	}

	return gateway.Caller{}, gateway.Denied
}

func (g gatewayAuth) Problem(w http.ResponseWriter, r *http.Request, status int, code problem.Code, title, detail string, retryAfter time.Duration) {
	g.a.Problem(w, r, status, code, title, detail, retryAfter)
}

// parseMinFreeDisk reads MARQUIRE_MIN_FREE_DISK: a size, or "0" to take writes however full a
// host is. Empty leaves the gateway's default.
func parseMinFreeDisk(v string) (int64, error) {
	switch v {
	case "":
		return 0, nil
	case "0":
		return -1, nil
	}

	n, err := cgroup.ParseBytes(v)
	if err != nil {
		return 0, fmt.Errorf("MARQUIRE_MIN_FREE_DISK: %q is not a size such as 1GiB", v)
	}

	return n, nil
}

// defaultDeleteGrace is how long a deleted database can be brought back.
const defaultDeleteGrace = 7 * 24 * time.Hour

// parseDeleteGrace reads MARQUIRE_DELETE_GRACE.
func parseDeleteGrace(v string) (time.Duration, error) {
	if v == "" {
		return defaultDeleteGrace, nil
	}

	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("MARQUIRE_DELETE_GRACE: %q is not a duration such as 168h, or 0", v)
	}

	return d, nil
}

// parseProxies reads a comma-separated list of CIDRs or single addresses.
func parseProxies(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix

	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}

		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
			continue
		}

		ip, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("MARQUIRE_TRUSTED_PROXIES: %q is not an address or CIDR", f)
		}
		out = append(out, netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()))
	}

	return out, nil
}

// cleanExports removes exported backups once they are older than the download window, and their ops
// so the backup can be exported again. Half-uploaded files left by a crash go the same way.
func (a *App) cleanExports(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		cutoff := time.Now().Add(-handler.ExportTTL)

		ops, err := a.Store.ListOpsBefore(ctx, store.InstanceExport, cutoff, 200)
		for _, op := range ops {
			_ = os.Remove(filepath.Join(a.exportDir, op.ID+".tar.gz"))
			_ = a.Store.DeleteOp(ctx, store.InstanceExport, op.DatabaseID, op.BackupID)
		}

		if parts, _ := filepath.Glob(filepath.Join(a.exportDir, "*.part")); err == nil {
			for _, f := range parts {
				if st, err := os.Stat(f); err == nil && st.ModTime().Before(cutoff) {
					_ = os.Remove(f)
				}
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
