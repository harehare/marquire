// Command stubdb stands in for mq-db in tests: same flags, same API-key rule, same signals.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("mq-db 0.5.0")
		return
	}
	flags := map[string]string{}

	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") { // a subcommand such as "wal enable"
			continue
		}

		if args[i] == "--writable" { // the one flag without a value
			flags[args[i]] = "true"
			continue
		}

		if i+1 < len(args) {
			flags[args[i]] = args[i+1]
			i++
		}
	}

	switch args[0] {
	case "index":
		if flags["-o"] == "" {
			fmt.Fprintln(os.Stderr, "index needs -o")
			os.Exit(1)
		}

		if err := os.WriteFile(flags["-o"], []byte("stub store"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "serve":
		serve(args, flags)
	case "wal":
		if len(args) > 1 && args[1] == "status" {
			// The generation moves with each revert.
			b, _ := os.ReadFile(filepath.Join(filepath.Dir(flags["--db"]), "reverted-by-stub"))
			fmt.Printf("{\"generation\":%d}\n", 1+len(b))

			return
		}

		if len(args) > 1 && args[1] == "archive" {
			f, err := os.OpenFile(filepath.Join(flags["--to"], "archived"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Fprintln(f, "x")
			f.Close()

			return
		}
		_ = os.WriteFile(flags["--db"]+".wal", []byte("wal"), 0o600)
	case "branch":
		if len(args) > 1 && (args[1] == "merge" || args[1] == "reset") {
			branchCommand(args)
			return
		}

		if len(args) > 2 && args[1] == "revert" {
			base, _ := os.ReadFile(filepath.Join(filepath.Dir(args[2]), "cow-base"))
			dir := filepath.Join(filepath.Dir(filepath.Dir(args[2])), strings.TrimSpace(string(base)))

			f, err := os.OpenFile(filepath.Join(dir, "reverted-by-stub"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Fprint(f, "x")
			f.Close()

			return
		}
		// Like mq-db: a new file that holds its own pages and names its base.
		if _, err := os.Stat(flags["--db"]); err != nil {
			fmt.Fprintln(os.Stderr, "Error: Store file not found")
			os.Exit(1)
		}

		if err := os.WriteFile(flags["--to"], []byte("branch of "+flags["--db"]), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "vacuum":
		// Compacts: the store is rewritten (and, as in mq-db, a new log timeline starts).
		if _, err := os.Stat(filepath.Join(filepath.Dir(flags["--db"]), "vacuum-fails")); err == nil {
			fmt.Fprintln(os.Stderr, "Error: simulated vacuum failure")
			os.Exit(1)
		}

		if err := os.WriteFile(flags["--db"], []byte("vacuumed"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "backup":
		// Like mq-db: a directory holding a base copy.
		if _, err := os.Stat(filepath.Join(filepath.Dir(flags["--db"]), "backup-fails")); err == nil {
			// Fail half way, like a full disk: a partial backup is left behind.
			_ = os.MkdirAll(flags["--to"], 0o700)
			_ = os.WriteFile(filepath.Join(flags["--to"], "base-partial.mq-db"), []byte("half"), 0o600)
			fmt.Fprintln(os.Stderr, "Error: simulated backup failure")
			os.Exit(1)
		}

		b, err := os.ReadFile(flags["--db"])
		if err == nil {
			err = os.MkdirAll(flags["--to"], 0o700)
		}

		if err == nil {
			err = os.WriteFile(filepath.Join(flags["--to"], "base-1-g1.mq-db"), b, 0o600)
		}

		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(`{"backup":{"file":"base-1-g1.mq-db"}}`)
	case "restore":
		if t := flags["--to-time"]; t != "" {
			if t == "2000-01-01T00:00:00.000Z" {
				fmt.Fprintln(os.Stderr, "Error: Storage error: no base backup was taken before that point; the oldest one is newer")
				os.Exit(1)
			}
			_ = os.WriteFile(flags["--output"]+".to-time", []byte(t), 0o600)
		}

		b, err := os.ReadFile(filepath.Join(flags["--from"], "base-1-g1.mq-db"))
		if err == nil {
			if _, e := os.Stat(flags["--output"]); e == nil {
				err = fmt.Errorf("output exists")
			}
		}

		if err == nil {
			err = os.WriteFile(flags["--output"], b, 0o600)
		}

		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func serve(args []string, flags map[string]string) {
	dir := strings.TrimSuffix(flags["--db"], "store.mq-db")
	if _, err := os.Stat(flags["--db"]); err != nil {
		fmt.Fprintln(os.Stderr, "Error: Store file not found:", flags["--db"])
		os.Exit(1)
	}

	keys := &keyFile{path: flags["--keys-file"]}
	if err := keys.load(); err != nil {
		fmt.Fprintln(os.Stderr, "Error: keys file:", err)
		os.Exit(1)
	}
	hup := make(chan os.Signal, 1)

	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := keys.load(); err != nil {
				fmt.Fprintln(os.Stderr, "keeping the previous keys:", err)
			}
		}
	}()

	var env []string
	for _, e := range os.Environ() {
		env = append(env, strings.SplitN(e, "=", 2)[0])
	}
	sort.Strings(env)
	_ = os.WriteFile(dir+"argv.txt", []byte(strings.Join(args, " ")), 0o600)
	wd, _ := os.Getwd()
	_ = os.WriteFile(dir+"cwd.txt", []byte(wd), 0o600)

	_ = os.WriteFile(dir+"env.txt", []byte(strings.Join(env, "\n")), 0o600)
	if _, err := os.Stat(dir + "crash-on-start"); err == nil {
		leak, _ := os.ReadFile(dir + "crash-on-start") // a secret the test wants to see redacted
		fmt.Fprintln(os.Stderr, "Error: simulated failure with key", string(leak))
		os.Exit(2)
	}
	mux := http.NewServeMux()
	guard := func(scope string, h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !keys.allows(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), scope) {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	// Like mq-db's probes: no key, and it says when it is shutting down.
	mux.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"status":"ready"}`) })
	mux.HandleFunc("/health", guard("read", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"status":"ok"}`) }))
	mux.HandleFunc("/sql", guard("read", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, `{"echo":"sql","db":%q}`, dir) }))
	mux.HandleFunc("/version", guard("metrics", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"stub","store_bytes":4096,"documents":3}`)
	}))
	mux.HandleFunc("/die", guard("read", func(w http.ResponseWriter, r *http.Request) { os.Exit(7) }))

	ln, err := net.Listen("tcp", flags["--host"]+":"+flags["--port"])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	srv := &http.Server{Handler: mux}

	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM, syscall.SIGINT)
		<-c
		os.Exit(0)
	}()
	fmt.Printf("{\"event\":\"listening\",\"addr\":%q,\"tls\":false}\n", ln.Addr().String())

	serveOn := srv.Serve
	if cert := flags["--tls-cert"]; cert != "" {
		serveOn = func(l net.Listener) error { return srv.ServeTLS(l, cert, flags["--tls-key"]) }
	}

	if err := serveOn(ln); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// keyFile is mq-db's --keys-file: keys by the hash of their secret, each with scopes.
type keyFile struct {
	path string
	mu   sync.Mutex
	by   map[string][]string
}

func (k *keyFile) load() error {
	b, err := os.ReadFile(k.path)
	if err != nil {
		return err
	}

	var f struct {
		Keys []struct {
			SHA256 string   `json:"sha256"`
			Scopes []string `json:"scopes"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(b, &f); err != nil || len(f.Keys) == 0 {
		return fmt.Errorf("invalid keys file: %v", err)
	}

	by := map[string][]string{}
	for _, e := range f.Keys {
		by[e.SHA256] = e.Scopes
	}
	k.mu.Lock()
	k.by = by
	k.mu.Unlock()

	return nil
}

func (k *keyFile) allows(secret, scope string) bool {
	h := sha256.Sum256([]byte(secret))
	k.mu.Lock()
	defer k.mu.Unlock()

	for _, s := range k.by[hex.EncodeToString(h[:])] {
		if s == scope {
			return true
		}
	}

	return false
}

// branchCommand is mq-db branch merge and branch reset, with --json. The files beside the branch
// steer it: "old-mqdb" makes it refuse --json as an older mq-db would, "merge-conflict" makes a
// merge conflict, and "branch-merge-fails" makes it fail for another reason.
func branchCommand(args []string) {
	path, jsonOut := "", false

	for _, a := range args[2:] {
		switch {
		case a == "--json":
			jsonOut = true
		case !strings.HasPrefix(a, "-") && path == "":
			path = a
		}
	}
	dir := filepath.Dir(path)

	exists := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }

	if exists("old-mqdb") {
		fmt.Fprintln(os.Stderr, "error: unexpected argument '--json' found")
		os.Exit(2)
	}

	body, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(body), "branch of ") {
		fmt.Fprintln(os.Stderr, "Error: not a branch")
		os.Exit(1)
	}
	base := strings.TrimPrefix(string(body), "branch of ")

	if exists("branch-merge-fails") {
		fmt.Fprintln(os.Stderr, "Error: Failed to merge branch: simulated failure")
		os.Exit(1)
	}

	if !jsonOut {
		fmt.Println("  Branch  " + path)
		return
	}

	if args[1] == "reset" {
		_ = os.WriteFile(filepath.Join(dir, "reset-by-stub"), []byte(strings.Join(args, " ")), 0o600)
		fmt.Printf(`{"branch":%q,"to_fork":%v,"generation":3,"shared_pages":7}`+"\n", path, strings.Contains(strings.Join(args, " "), "--to-fork"))

		return
	}

	if exists("merge-conflict") {
		fmt.Printf(`{"branch":%q,"base":%q,"strategy":"by document path","conflicts":[{"path":"a.md","reason":"changed differently on both sides"},{"path":"b.md","reason":"deleted in the base, changed in the branch"}]}`+"\n", path, base)
		os.Exit(2)
	}
	// The merge writes the base: its directory is where it is noted.
	if f, err := os.OpenFile(filepath.Join(filepath.Dir(base), "merged-by-stub"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, path)
		f.Close()
	}

	if exists("fast-forward") {
		fmt.Printf(`{"branch":%q,"base":%q,"strategy":"fast-forward","generation":9,"pages_merged":12}`+"\n", path, base)
		return
	}
	fmt.Printf(`{"branch":%q,"base":%q,"strategy":"by document path","added":["a.md","b.md"],"changed":["c.md"],"deleted":[],"already_applied":1}`+"\n", path, base)
}
