// Command marquire is the whole Marquire service in one binary.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/loadtest"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/auditlog"
	"github.com/harehare/marquire/internal/pki"
	"github.com/harehare/marquire/internal/probe"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

var version = "dev"

const usage = `usage: marquire <command> [flags]

commands:
  serve      run the service (default)
  agent      run an agent on a host: it starts mq-db for the control plane
  pki        create a CA and issue the certificates for mutual TLS between the control plane and agents
  audit      verify the audit log's hash chain, or anchor its head
  probe      create, query and delete a database against a running service, and report timings
  loadtest   drive a running service with many concurrent users and report throughput and latency
  healthcheck  probe /healthz of a running service (for container health checks)
  mailbox    print the newest mails written by the file mailer
  operator   grant|revoke platform administrators, clear-ip-allowlist, move, takeover [-db URL]; run on the server
  pepper     rewrap: re-encrypt stored secrets after rotating MARQUIRE_TOKEN_PEPPER
  version    print the version

  signup, login, logout, whoami, db, query, upload, import, docs, search, rm-doc, token, backup, usage,
             activity, webhook, password, sso, member, invite, session
             use the service as a user; run "marquire help-user" for details

Run "marquire <command> -h" for flags. Settings can also come from MARQUIRE_* environment variables.`

func main() {
	cmd, args := "serve", os.Args[1:]
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	args = takeJSONFlag(cmd, args)
	var err error

	switch cmd {
	case "serve":
		err = serve(args)
	case "agent":
		err = agentCmd(args)
	case "pki":
		err = pkiCmd(args)
	case "audit":
		err = auditCmd(args)
	case "operator":
		err = operatorCmd(args)
	case "pepper":
		err = pepperCmd(args)
	case "probe":
		err = probeCmd(args)
	case "loadtest":
		err = loadtestCmd(args)
	case "healthcheck":
		err = healthcheck(args)
	case "signup", "login":
		err = authCmd(cmd, args)
	case "logout":
		err = logout()
	case "whoami":
		err = whoami()
	case "db":
		err = dbCmd(args)
	case "query":
		err = queryCmd(args)
	case "upload":
		err = uploadCmd(args)
	case "import":
		err = importCmd(args)
	case "docs":
		err = docsCmd(args)
	case "search":
		err = searchCmd(args)
	case "rm-doc":
		err = rmDocCmd(args)
	case "token":
		err = tokenCmd(args)
	case "ci":
		err = ciCmd(args)
	case "session":
		err = sessionCmd(args)
	case "backup":
		err = backupCmd(args)
	case "usage":
		err = usageCmd(args)
	case "org":
		err = orgCmd(args)
	case "maintenance":
		err = maintenanceCmd(args)
	case "op":
		err = opCmd(args)
	case "mfa":
		err = mfaCmd(args)
	case "ip-allowlist":
		err = allowlistCmd(args)
	case "webhook":
		err = webhookCmd(args)
	case "activity":
		err = activityCmd(args)
	case "password":
		err = passwordCmd(args)
	case "sso":
		err = ssoCmd(args)
	case "member":
		err = memberCmd(args)
	case "invite":
		err = inviteCmd(args)
	case "mailbox":
		err = mailbox(args)
	case "version":
		fmt.Println("marquire", version)
	case "help":
		fmt.Println(usage)
	case "help-user":
		fmt.Println(cliUsage)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "marquire:", cleanLines(err.Error()))
		os.Exit(1)
	}
}

func settingsFlags(fs *flag.FlagSet) *app.Settings {
	s := app.FromEnv()
	fs.StringVar(&s.DataDir, "data", s.DataDir, "data directory (default ./marquire-data)")

	return &s
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	s := settingsFlags(fs)
	fs.StringVar(&s.Addr, "addr", s.Addr, "listen address; port 0 picks a free port (default 127.0.0.1:0)")
	fs.StringVar(&s.DBURL, "db", s.DBURL, "sqlite:<path> or postgres://... (default sqlite in the data directory)")
	fs.StringVar(&s.MailURL, "mail", s.MailURL, "file:<dir>, smtp://user:pass@host:587?from=addr, https://token@host/path?from=addr or discard: (default file in the data directory)")
	fs.StringVar(&s.ProvisionerURL, "provisioner", s.ProvisionerURL, "agent: (default) runs mq-db; fake:<dir> is a stand-in, chosen unasked only for a local run without mq-db")
	fs.StringVar(&s.MqdbBin, "mqdb-bin", s.MqdbBin, "path to the mq-db executable (default: mq-db on PATH)")
	fs.DurationVar(&s.IdleAfter, "idle-after", s.IdleAfter, "scale a database to zero after this long without queries (default 5m)")
	fs.BoolVar(&s.AutoUpgrade, "auto-upgrade", s.AutoUpgrade, "move databases to the mq-db version new ones get: at once if scaled to zero, in the organization's maintenance window if running")
	fs.StringVar(&s.Role, "role", s.Role, "which part of the service to be: all (default), gateway (queries and documents) or control (the rest); the parts share -db and secrets, and need `marquire agent`")
	fs.BoolVar(&s.NoAgent, "no-agent", s.NoAgent, "do not run an agent in this process; start `marquire agent` elsewhere")
	fs.StringVar(&s.TLSDomain, "tls-domain", s.TLSDomain, "also serve this name on ports 443 and 80, with a certificate from Let's Encrypt (accepting its terms)")
	fs.StringVar(&s.TLSCert, "tls-cert", s.TLSCert, "serve HTTPS with this certificate (PEM)")
	fs.StringVar(&s.TLSKey, "tls-key", s.TLSKey, "private key for -tls-cert")
	fs.StringVar(&s.AgentClientCA, "agent-client-ca", s.AgentClientCA, "require agents to present a client certificate issued by this CA (mutual TLS); needs -tls-cert")
	fs.BoolVar(&s.AgentCertAnyName, "agent-cert-any-name", s.AgentCertAnyName, "accept an agent certificate issued under a name other than the agent's -id; any agent can then speak for another")
	fs.StringVar(&s.DataCA, "data-ca", s.DataCA, "trust this CA for databases that agents serve over TLS (PEM; default the system's)")
	fs.StringVar(&s.TrustedProxies, "trusted-proxies", s.TrustedProxies, "comma-separated CIDRs of reverse proxies whose X-Forwarded-For is trusted for rate limiting")
	fs.StringVar(&s.PublicURL, "public-url", s.PublicURL, "the address browsers use, e.g. https://marquire.example.com; needed for signing in with GitHub or Google")
	fs.StringVar(&s.BackupURL, "backup-url", s.BackupURL, "also copy backups here: file:<dir>, s3://bucket/prefix or rclone:remote:path")
	fs.StringVar(&s.StatusURL, "status-url", s.StatusURL, "a status page hosted elsewhere, which the console links to")
	fs.StringVar(&s.EmbedURL, "embed-url", s.EmbedURL, "an OpenAI-compatible API for semantic search, such as http://localhost:11434/v1")
	fs.StringVar(&s.EmbedModel, "embed-model", s.EmbedModel, "the model it makes vectors with")
	fs.BoolVar(&s.WebhookAllowPrivate, "webhook-allow-private", s.WebhookAllowPrivate, "development only: let webhooks use http and local or private addresses")
	fs.StringVar(&s.PlansFile, "plans-file", s.PlansFile, "JSON file that defines plans, or changes free and pro (docs/deployment.md)")
	fs.StringVar(&s.MinFreeDisk, "min-free-disk", s.MinFreeDisk, "take no writes for the databases of a host with less free space than this (default 1GiB; 0: never)")
	fs.StringVar(&s.DeleteGrace, "delete-grace", s.DeleteGrace, "how long a deleted database can be brought back (default 168h; 0: remove at once)")
	fs.StringVar(&s.DBMemory, "db-memory", s.DBMemory, "most memory one database may use, such as 512MiB (default 1GiB); above it the process is killed and restarted. Linux with cgroup v2")
	fs.Float64Var(&s.DBCPUs, "db-cpus", s.DBCPUs, "most CPU cores one database may use (default 1)")
	fs.IntVar(&s.Workers, "workers", s.Workers, "operations that run at once (default 2); negative disables the job executor")
	_ = fs.Parse(args)

	// Correlate logs with traces, and redact anything that looks like a secret.
	log := slog.New(telemetry.NewLogHandler(slog.NewJSONHandler(os.Stderr, nil)))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	s.Version = version

	a, err := app.Open(ctx, *s, log)
	if err != nil {
		return err
	}
	defer a.Close()

	if err := a.CheckAgent(); err != nil {
		return err
	}

	jobsDone := make(chan struct{})

	go func() { a.RunJobs(ctx); close(jobsDone) }()

	// The public ports are taken before anything starts, so that a lack of permission stops the
	// service instead of leaving it unreachable.
	var public, redirect net.Listener
	if a.PublicTLS != nil {
		if public, err = net.Listen("tcp", ":443"); err != nil {
			return err
		}

		if redirect, err = net.Listen("tcp", ":80"); err != nil {
			return err
		}
	}

	// Port 0 asks the OS for a free port; the address actually used is printed below.
	ln, err := net.Listen("tcp", s.Defaults().Addr)
	if err != nil {
		return err
	}

	scheme := "http"
	if a.TLS != nil {
		scheme = "https"
		ln = tls.NewListener(ln, a.TLS)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"event": "listening", "addr": ln.Addr().String(), "scheme": scheme})
	fmt.Fprintf(os.Stderr, "marquire listening on %s://%s (data: %s)\n", scheme, ln.Addr(), s.Defaults().DataDir)

	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)

		port := ln.Addr().(*net.TCPAddr).Port
		if err := a.RunAgent(ctx, fmt.Sprintf("http://127.0.0.1:%d", port)); err != nil {
			log.Error("agent stopped", "error", err)
		}
	}()

	srv := newServer(a.Handler)
	servers := []*http.Server{srv}

	errc := make(chan error, 3)
	go func() { errc <- srv.Serve(ln) }()

	if a.PublicTLS != nil {
		web, plain := newServer(a.Handler), newServer(a.PublicTLS.HTTPHandler(nil))
		web.TLSConfig = a.PublicTLS.TLSConfig()
		web.TLSConfig.MinVersion = tls.VersionTLS12
		servers = append(servers, web, plain)

		go func() { errc <- web.ServeTLS(public, "", "") }()
		go func() { errc <- plain.Serve(redirect) }()

		fmt.Fprintf(os.Stderr, "marquire also serving %s\n", s.Defaults().TLSDomain)
	}

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The public servers first; the in-process agent still reports through the local one.
	for _, p := range servers[1:] {
		err = errors.Join(err, p.Shutdown(shutdown))
	}
	err = errors.Join(err, srv.Shutdown(shutdown))
	<-agentDone
	<-jobsDone // workers stop at the next step boundary; an unfinished operation resumes after restart

	return err
}

// newServer is a server with the limits every listener needs. No ReadTimeout or WriteTimeout:
// they would cut long polls, cold starts and downloads. The application bounds how long a
// request body may take.
func newServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
}

// agentCmd runs an agent that connects to a control plane elsewhere. The token comes from the
// environment or a file, never from a flag: command lines are visible to every local user.
func agentCmd(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	cp := fs.String("cp", "", "control plane URL, e.g. https://marquire.example.com (required); several with commas between, such as gateways first and then the control plane, are used in turn when one cannot be reached")
	id := fs.String("id", "", "agent name (default: the host name)")
	dir := fs.String("dir", "marquire-agent", "directory for instance data")
	archiveEvery := fs.Duration("archive-every", time.Minute, "how often to copy each database's write-ahead log into its backups (negative: never)")
	backupURL := fs.String("backup-url", os.Getenv("MARQUIRE_BACKUP_URL"), "also copy backups here: file:<dir>, s3://bucket/prefix or rclone:remote:path")
	maxDBs := fs.Int("max-databases", 0, "take at most this many databases; with several agents a full one leaves new databases to the others (0: no limit)")
	bin := fs.String("mqdb-bin", os.Getenv("MARQUIRE_MQDB_BIN"), "path to the mq-db executable (default: mq-db on PATH)")
	tokenFile := fs.String("token-file", "", "file holding the agent token (default: $MARQUIRE_AGENT_TOKEN)")
	tlsCA := fs.String("tls-ca", "", "trust only this CA for the control plane (PEM); use with an https:// -cp")
	clientCert := fs.String("client-cert", "", "this agent's client certificate (mutual TLS)")
	clientKey := fs.String("client-key", "", "private key for -client-cert")
	var data agent.DataPath
	fs.StringVar(&data.Host, "data-host", "", "address databases listen on (default 127.0.0.1, which only a control plane on this host can reach)")
	fs.StringVar(&data.Advertise, "data-advertise", "", "name or address the control plane uses to reach them (default -data-host)")
	fs.StringVar(&data.CertFile, "data-cert", "", "serve databases over TLS with this certificate (PEM); required off the loopback address")
	fs.StringVar(&data.KeyFile, "data-key", "", "private key for -data-cert")
	dataCA := fs.String("data-ca", "", "CA that issued -data-cert (default -tls-ca)")
	dbCPUs, _ := strconv.ParseFloat(os.Getenv("MARQUIRE_DB_CPUS"), 64)
	dbMemory := fs.String("db-memory", os.Getenv("MARQUIRE_DB_MEMORY"), "most memory one database may use, such as 512MiB (default 1GiB)")
	fs.Float64Var(&dbCPUs, "db-cpus", dbCPUs, "most CPU cores one database may use (default 1)")
	_ = fs.Parse(args)

	if *cp == "" {
		return fmt.Errorf("-cp is required")
	}
	token := os.Getenv("MARQUIRE_AGENT_TOKEN")

	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}

	if token == "" {
		return fmt.Errorf("set MARQUIRE_AGENT_TOKEN or -token-file")
	}

	if *id == "" {
		h, _ := os.Hostname()
		*id = strings.ToLower(strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.' {
				return r
			}

			return '-'
		}, h))
	}

	if *bin == "" {
		*bin, _ = exec.LookPath("mq-db")
	}

	bins, err := app.Binaries(*bin)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Info("agent starting", "id", *id, "control_plane", *cp)

	client := &agentapi.Client{Base: *cp, Token: token}
	if *tlsCA != "" || *clientCert != "" {
		if *tlsCA == "" {
			return fmt.Errorf("-client-cert needs -tls-ca")
		}

		cfg, err := pki.ClientConfig(*tlsCA, *clientCert, *clientKey)
		if err != nil {
			return err
		}
		client.HTTP = &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, ResponseHeaderTimeout: 60 * time.Second}}
	} else if slices.ContainsFunc(strings.Split(*cp, ","), func(u string) bool {
		u = strings.TrimSpace(u)
		return strings.HasPrefix(u, "http://") && !strings.Contains(u, "127.0.0.1") && !strings.Contains(u, "localhost")
	}) {
		log.Warn("the control plane URL is plain http: the agent token and every database key will cross the network unencrypted; use https with -tls-ca and a client certificate")
	}

	if *dataCA == "" {
		*dataCA = *tlsCA
	}

	if data.CertFile != "" && *dataCA != "" {
		cfg, err := pki.ClientConfig(*dataCA, "", "")
		if err != nil {
			return err
		}
		data.TLS = cfg
	}

	if data.Host == "" && data.Advertise == "" && slices.ContainsFunc(strings.Split(*cp, ","), func(u string) bool { return !strings.Contains(u, "127.0.0.1") && !strings.Contains(u, "localhost") }) {
		log.Warn("databases listen on the loopback address only: a control plane on another host cannot query them; see -data-host and -data-cert")
	}

	remote, err := app.OpenBackupURL(*backupURL)
	if err != nil {
		return err
	}

	sandboxed, err := sandbox.Enabled(true, log)
	if err != nil {
		return err
	}

	limits, err := app.OpenCgroup(*dbMemory, dbCPUs, log)
	if err != nil {
		return err
	}

	return agent.New(agent.Config{Sandbox: sandboxed, Cgroup: limits, Data: data, Remote: remote, ID: *id, Dir: *dir, Log: log, Binaries: bins, Control: client, ArchiveEvery: *archiveEvery, MaxDatabases: *maxDBs}).Run(ctx)
}

// pkiCmd manages the small CA behind mutual TLS.
func pkiCmd(args []string) error {
	usage := fmt.Errorf("usage: marquire pki init -dir DIR\n       marquire pki issue -dir DIR -name NAME [-hosts host,ip,...]   (with -hosts: the control plane's server certificate; without: an agent's client certificate)")
	if len(args) == 0 {
		return usage
	}
	fs := flag.NewFlagSet("pki "+args[0], flag.ExitOnError)
	dir := fs.String("dir", "marquire-pki", "directory holding the CA and the issued files")
	name := fs.String("name", "", "certificate name (issue)")
	hosts := fs.String("hosts", "", "comma-separated DNS names and IPs for a server certificate")

	_ = fs.Parse(args[1:])
	switch args[0] {
	case "init":
		if err := pki.Init(*dir, time.Now()); err != nil {
			return err
		}
		fmt.Printf("CA written to %s/ca.crt (keep %s/ca.key private; it can mint agents)\n", *dir, *dir)
	case "issue":
		var hs []string
		if *hosts != "" {
			hs = strings.Split(*hosts, ",")
		}

		if err := pki.Issue(*dir, *name, hs, time.Now()); err != nil {
			return err
		}
		fmt.Printf("wrote %s/%s.crt and %s/%s.key\n", *dir, *name, *dir, *name)
	default:
		return usage
	}

	return nil
}

// auditCmd verifies the audit log or records its head in an anchor file.
func auditCmd(args []string) error {
	if len(args) == 0 || (args[0] != "verify" && args[0] != "anchor") {
		return fmt.Errorf("usage: marquire audit verify|anchor [-anchors FILE] [-data DIR] [-db URL]")
	}
	fs := flag.NewFlagSet("audit "+args[0], flag.ExitOnError)
	s := settingsFlags(fs)
	fs.StringVar(&s.DBURL, "db", s.DBURL, "database URL (default: sqlite in the data directory)")
	promFile := fs.String("prom-file", "", "write the result as Prometheus text (for node_exporter's textfile collector), so alerts can fire on a failed verification")
	anchors := fs.String("anchors", "", "anchor file: lines of \"<time> <seq> <hash>\"; keep it where database administrators cannot write")
	_ = fs.Parse(args[1:])
	ctx := context.Background()

	st, err := app.OpenStore(ctx, *s)
	if err != nil {
		return err
	}
	defer st.Close()
	var res auditlog.Result

	if args[0] == "anchor" {
		if *anchors == "" {
			return fmt.Errorf("-anchors is required")
		}
		res, err = auditlog.Anchor(ctx, st, *anchors, time.Now())
	} else {
		res, err = auditlog.Verify(ctx, st, *anchors)
	}

	if *promFile != "" {
		ok := 1
		if err != nil {
			ok = 0
		}
		text := fmt.Sprintf("# TYPE marquire_audit_verify_ok gauge\nmarquire_audit_verify_ok %d\n# TYPE marquire_audit_entries gauge\nmarquire_audit_entries %d\n# TYPE marquire_audit_verify_timestamp_seconds gauge\nmarquire_audit_verify_timestamp_seconds %d\n", ok, res.Entries, time.Now().Unix())

		tmp := *promFile + ".tmp"
		if werr := os.WriteFile(tmp, []byte(text), 0o644); werr == nil {
			_ = os.Rename(tmp, *promFile)
		}
	}

	if err != nil {
		return err
	}

	return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "entries": res.Entries, "head_seq": res.HeadSeq, "head_hash": res.HeadHash, "anchors_checked": res.Anchors})
}

// probeCmd runs one synthetic check and exits non-zero if it failed.
func probeCmd(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	url := fs.String("url", "", "service URL, e.g. https://marquire.example.com (required)")
	tokenFile := fs.String("token-file", "", "file holding an API token (default: $MARQUIRE_PROBE_TOKEN)")
	timeout := fs.Duration("timeout", 2*time.Minute, "how long to wait for each step")
	_ = fs.Parse(args)
	token := os.Getenv("MARQUIRE_PROBE_TOKEN")

	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}

	if *url == "" || token == "" {
		return fmt.Errorf("-url and a token (MARQUIRE_PROBE_TOKEN or -token-file) are required")
	}
	res := (&probe.Prober{BaseURL: *url, Token: token, Timeout: *timeout}).Run(context.Background())

	_ = json.NewEncoder(os.Stdout).Encode(res)
	if !res.OK {
		return fmt.Errorf("probe failed at %s", res.Failed)
	}

	return nil
}

func mailbox(args []string) error {
	fs := flag.NewFlagSet("mailbox", flag.ExitOnError)
	s := settingsFlags(fs)
	n := fs.Int("n", 1, "how many of the newest mails to print")
	_ = fs.Parse(args)
	dir := filepath.Join(s.Defaults().DataDir, "mailbox")

	files, _ := filepath.Glob(filepath.Join(dir, "*.txt"))
	if len(files) == 0 {
		return fmt.Errorf("no mail in %s", dir)
	}
	sort.Strings(files) // names start with a timestamp

	if *n < len(files) {
		files = files[len(files)-*n:]
	}

	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		fmt.Printf("--- %s\n%s\n", filepath.Base(f), b)
	}

	return nil
}

// healthcheck probes GET /healthz and exits non-zero on failure. Container images have no curl,
// so a HEALTHCHECK instruction calls this instead.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:8080/healthz", "address to probe")
	_ = fs.Parse(args)
	c := &http.Client{Timeout: 3 * time.Second}

	res, err := c.Get(*url)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: %s", res.Status)
	}

	return nil
}

// operatorCmd marks who runs the service. It writes to the control plane's database directly, so
// only someone with access to the server can do it: there is no API for it.
func operatorCmd(args []string) error {
	usage := fmt.Errorf("usage: marquire operator grant|revoke <email> | clear-ip-allowlist <org-id> | move <database-id> [-agent ID] [-cancel] | takeover <database-id> [-agent ID] [-force]   [-data DIR] [-db URL]")
	if len(args) < 2 || (args[0] != "grant" && args[0] != "revoke" && args[0] != "clear-ip-allowlist" && args[0] != "takeover" && args[0] != "move") {
		return usage
	}
	fs := flag.NewFlagSet("operator "+args[0], flag.ExitOnError)
	s := settingsFlags(fs)
	fs.StringVar(&s.DBURL, "db", s.DBURL, "database URL (default: sqlite in the data directory)")
	agentID := fs.String("agent", "", "move, takeover: the agent to give the database to (default: chosen by free disk and databases held)")
	force := fs.Bool("force", false, "takeover: even though its agent is still in touch")
	cancel := fs.Bool("cancel", false, "move: call off a move that has not happened yet")
	_ = fs.Parse(args[2:])

	st, err := app.OpenStore(context.Background(), *s)
	if err != nil {
		return err
	}
	defer st.Close()

	if args[0] == "move" {
		if *cancel {
			return app.CancelMove(context.Background(), st, ids.DatabaseID(args[1]), time.Now())
		}

		return moveDatabase(st, args[1], *agentID)
	}

	if args[0] == "takeover" { // its host is lost
		done, err := app.TakeOver(context.Background(), st, ids.DatabaseID(args[1]), *agentID, *force, time.Now())
		if err != nil {
			return err
		}
		fmt.Printf("%s: given to agent %s (was %s). It is rebuilt from the copy of %s; later writes are not in it.\n",
			args[1], done.To, done.From, done.CopiedAt.UTC().Format(time.RFC3339))
		if done.Branches > 0 {
			fmt.Printf("Its %d branches read their pages from the old host and are deleted as expired.\n", done.Branches)
		}

		return nil
	}

	if args[0] == "clear-ip-allowlist" { // for an organization whose addresses changed
		if err := st.SetOrgAllowedCIDRs(context.Background(), ids.OrgID(args[1]), nil); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("no organization with the id %s", args[1])
			}

			return err
		}
		fmt.Printf("%s: any address is allowed again\n", args[1])

		return nil
	}

	if err := st.SetPlatformAdmin(context.Background(), args[1], args[0] == "grant"); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no user with the address %s", args[1])
		}

		return err
	}
	fmt.Printf("%s: %s\n", args[0], args[1])

	if args[0] == "grant" {
		fmt.Println("They must turn on multi-factor authentication before the admin pages open.")
	}

	return nil
}

// moveDatabase asks for a move and waits to see it done.
func moveDatabase(st store.Store, id, to string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	moving, err := app.Move(ctx, st, ids.DatabaseID(id), to, time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("%s: moving from agent %s to agent %s. Queries wait while it moves.\n", id, moving.From, moving.To)

	said := ""
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); {
		in, err := st.GetInstance(ctx, ids.DatabaseID(id))
		if err != nil {
			return err
		}

		serving := in.Phase == store.PhaseRunning || (in.Phase == store.PhaseStopped && in.Run == store.RunStopped)
		switch {
		case in.AgentID == moving.To && serving:
			fmt.Printf("%s: now on agent %s. The old host keeps its data in set-aside/ until you remove it.\n", id, moving.To)
			return nil
		case in.Message != "" && in.Message != said:
			said = in.Message
			fmt.Printf("%s: %s\n", id, said)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("stopped waiting; the move goes on (-cancel calls it off if it has not happened)")
		case <-time.After(500 * time.Millisecond):
		}
	}

	return fmt.Errorf("not done after 10 minutes; see the message above (-cancel calls it off if it has not happened)")
}

// pepperCmd finishes a pepper rotation. See docs/runbooks/rotate-pepper.md.
func pepperCmd(args []string) error {
	if len(args) == 0 || args[0] != "rewrap" {
		return fmt.Errorf("usage: marquire pepper rewrap [-data DIR] [-db URL]   (with MARQUIRE_TOKEN_PEPPER set to the new pepper and MARQUIRE_TOKEN_PEPPER_PREVIOUS to the old one)")
	}
	fs := flag.NewFlagSet("pepper rewrap", flag.ExitOnError)
	s := settingsFlags(fs)
	fs.StringVar(&s.DBURL, "db", s.DBURL, "database URL (default: sqlite in the data directory)")
	_ = fs.Parse(args[1:])

	if s.PepperPrevious == "" {
		return fmt.Errorf("MARQUIRE_TOKEN_PEPPER_PREVIOUS is empty: there is nothing to rewrap from")
	}

	res, err := app.RewrapSecrets(context.Background(), *s)
	if err != nil {
		return err
	}

	return json.NewEncoder(os.Stdout).Encode(map[string]any{"ok": true, "sealed_values": res.Seen, "rewritten": res.Rewritten})
}

// loadtestCmd applies load to a running service. See docs/runbooks/load-test.md.
func loadtestCmd(args []string) error {
	fs := flag.NewFlagSet("loadtest", flag.ExitOnError)
	url := fs.String("url", "", "service URL, e.g. https://marquire.example.com (required)")
	tokenFile := fs.String("token-file", "", "file holding an API token with db:admin (default: $MARQUIRE_LOADTEST_TOKEN)")
	scenario := fs.String("scenario", loadtest.Query, "query (read-only SQL), mixed (9 reads to 1 write) or login (sign in and out)")
	conc := fs.Int("c", 16, "concurrent workers")
	dur := fs.Duration("d", 30*time.Second, "how long to apply load")
	rate := fs.Float64("rate", 0, "requests a second across all workers; 0 sends as fast as the workers can (closed loop)")
	docs := fs.Int("docs", 100, "documents to seed the test database with (query, mixed)")
	query := fs.String("query", "", "SQL for the query scenarios (default: a lookup by path)")
	email := fs.String("email", "", "login scenario: the account's email (the password is read from $MARQUIRE_LOADTEST_PASSWORD)")
	keep := fs.Bool("keep", false, "leave the test database in place")
	maxErr := fs.Float64("max-errors", 0.01, "fail if more than this share of requests fail (0 to not check)")
	maxP99 := fs.Duration("max-p99", 0, "fail if the p99 latency is over this (0 to not check)")
	_ = fs.Parse(args)
	token := os.Getenv("MARQUIRE_LOADTEST_TOKEN")

	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(b))
	}

	if *url == "" || (token == "" && *scenario != loadtest.Login) {
		return fmt.Errorf("-url and a token (MARQUIRE_LOADTEST_TOKEN or -token-file) are required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := loadtest.Run(ctx, loadtest.Config{
		BaseURL: *url, Token: token, Scenario: *scenario, Duration: *dur, Concurrency: *conc, Rate: *rate, Docs: *docs, Query: *query,
		Email: *email, Password: os.Getenv("MARQUIRE_LOADTEST_PASSWORD"), Keep: *keep,
		Log: func(s string) { fmt.Fprintln(os.Stderr, s) },
	})
	if err != nil {
		return err
	}
	fmt.Fprint(os.Stderr, res.Report())
	_ = json.NewEncoder(os.Stdout).Encode(res)

	return res.Verdict(*maxErr, *maxP99)
}
