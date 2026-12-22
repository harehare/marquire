package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/harehare/marquire/client"
)

// The commands below talk to a running Marquire service as a user. They keep the service URL and a
// token in a config file (or MARQUIRE_URL and MARQUIRE_TOKEN).

const cliUsage = `usage: marquire <command> [flags]

user commands:
  signup     create an account
  login      sign in and save a token
  logout     forget the saved token
  whoami     show the signed-in user and organization
  db         ls | create <name> [-idle-after s] | branch <db> <name> [-ttl 168h] [-at <time|ago>] | compact <db> | detach <branch> | merge <branch> [-n] | reset <branch> [-to-fork] [-n] | protect <db> | unprotect <db> | wake <db> [-wait] | diff <before> <after> | insights <db> [-sort total_time|count|max_time|errors|bytes_out] [-days 7] [-n 20] | metrics <db> [-range 1h|24h|7d] | rm <db>
  query      run SQL (or -mq) against a database: marquire query <db> "SELECT ..."
  upload     upload Markdown files: marquire upload <db> <dir|file>...
  import     import a .zip or .tar.gz archive of Markdown: marquire import <db> <archive>
  docs       list documents: marquire docs <db> [prefix] [-n 100]
  search     full-text search: marquire search <db> "words" [-n 20]
  rm-doc     delete a document: marquire rm-doc <db> <path>
  token      ls | create | rm
  session    ls | rm <id> | rm-others   (where you are signed in)
  backup     ls <db> | create <db> | restore <db> <backup-id> <new-name>
  usage      show this month's usage
  activity   the organization's audit log, newest first: marquire activity [-action token.] [-n 50]
  webhook    ls | create <url> [-events a,b] | test <id> | log <id> | pause <id> | resume <id> | rm <id>
  password   reset (forgot it) | change
  sso        show | set <issuer> -client-id <id> | require | unrequire | unlink | rm   (the organization's own OpenID Connect provider)
  member     ls | rm <user-id>
  invite     create <email> [-role member|admin|owner] | ls | rm <id> | accept <token>

<db> is a database name or ID.`

type cliConfig struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func configPath() (string, error) {
	if p := os.Getenv("MARQUIRE_CONFIG"); p != "" {
		return p, nil
	}

	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(d, "marquire", "config.json"), nil
}

func loadConfig() cliConfig {
	var c cliConfig

	if p, err := configPath(); err == nil {
		if b, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(b, &c)
		}
	}

	// The saved token is for the saved service: it does not follow the address elsewhere.
	if v := os.Getenv("MARQUIRE_URL"); v != "" {
		if strings.TrimRight(v, "/") != strings.TrimRight(c.URL, "/") {
			c.Token = ""
		}
		c.URL = v
	}

	if v := os.Getenv("MARQUIRE_TOKEN"); v != "" {
		c.Token = v
	}

	return c
}

func saveConfig(c cliConfig) error {
	p, err := configPath()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")

	return os.WriteFile(p, append(b, '\n'), 0o600)
}

// api returns a client for the saved service and token.
func api() (*client.Client, error) {
	c := loadConfig()
	if c.URL == "" || c.Token == "" {
		return nil, errors.New("not signed in: run `marquire login -url https://...`")
	}

	return newClient(c.URL, c.Token), nil
}

// newClient identifies this program, so a sign-in shows up as "marquire-cli" in the session list.
func newClient(url, token string) *client.Client {
	c := client.New(url, token)
	c.UserAgent = "marquire-cli/" + version
	c.AllowPlaintext = os.Getenv("MARQUIRE_ALLOW_HTTP") == "1"

	return c
}

func ctxTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// readPassword reads from MARQUIRE_PASSWORD, a terminal prompt, or the first line of stdin.
func readPassword(prompt string) (string, error) { return readSecret(prompt, "MARQUIRE_PASSWORD") }

func readSecret(prompt, env string) (string, error) {
	if v := os.Getenv(env); v != "" {
		return v, nil
	}

	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)

		return string(b), err
	}

	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("no password: set %s or pipe it on stdin", env)
	}

	return strings.TrimRight(line, "\r\n"), nil
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	return fs
}

func authCmd(name string, args []string) error {
	fs := newFlags(name)
	cur := loadConfig()
	url := fs.String("url", cur.URL, "service URL (saved for next time)")
	email := fs.String("email", "", "email address")
	mfa := fs.String("mfa", "", "TOTP or recovery code (login, when MFA is on)")

	org := fs.String("org", "", "organization name (signup) or ID (login)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *url == "" || *email == "" {
		return errors.New("-url and -email are required")
	}

	pw, err := readPassword("Password: ")
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()
	c := newClient(*url, "")

	var res client.AuthResult
	if name == "signup" {
		res, err = c.Signup(ctx, *email, pw, *org)
	} else {
		res, err = c.Login(ctx, *email, pw, *mfa, *org)
	}

	if err != nil {
		return err
	}

	if err := saveConfig(cliConfig{URL: *url, Token: res.Secret()}); err != nil {
		return err
	}
	printf("signed in as %s (organization %s)\n", res.User.Email, res.Org.Name)

	if name == "signup" && !res.User.EmailVerified {
		fmt.Println("check your mail for the verification link: databases cannot be created until the address is verified")
	}

	return nil
}

// logout ends the saved session on the server, if it is one (a token made with `token create`
// is not), and forgets it here. A service that cannot be reached does not stop the log out.
func logout() error {
	cfg := loadConfig()
	if cfg.URL != "" && cfg.Token != "" {
		ctx, cancel := ctxTimeout(10 * time.Second)
		defer cancel()

		cl := newClient(cfg.URL, cfg.Token)
		if ss, err := cl.ListSessions(ctx); err == nil {
			for _, s := range ss {
				if s.Current {
					_ = cl.RevokeSession(ctx, s.ID)
				}
			}
		}
	}
	cfg.Token = ""

	return saveConfig(cfg)
}

func whoami() error {
	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Second)
	defer cancel()

	me, err := c.Me(ctx)
	if err != nil {
		return err
	}
	printf("%s  org %s (%s, %s)  mfa=%v\n", me.User.Email, me.Org.Name, me.Org.Plan, me.Role, me.MFAEnabled)

	return nil
}

func dbCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire db ls | create <name> [-idle-after s] | branch <db> <name> [-ttl 168h] [-at <time|ago>] | merge <branch> [-n] | reset <branch> [-to-fork] [-n] | detach <branch> | protect <db> | unprotect <db> | compact <db> | wake <db> [-wait] | diff <before> <after> | insights <db> [-sort total_time|count|max_time|errors|bytes_out] [-days 7] [-n 20] | metrics <db> [-range 1h|24h|7d] | rm <db>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(6 * time.Minute)
	defer cancel()

	switch args[0] {
	case "ls":
		dbs, err := c.ListDatabases(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tID\tSTATE\tCREATED\tBRANCH OF")

		for _, d := range dbs {
			of := ""
			if d.Branch != nil {
				of = d.Branch.DatabaseID + " until " + d.Branch.ExpireTime
			}
			fprintf(w, "%s\t%s\t%s\t%s\t%s\n", d.Name, d.ID, d.State, d.CreateTime, of)
		}

		return w.Flush()
	case "create":
		fs := newFlags("db create")

		idle := fs.Int("idle-after", -1, "seconds without a query before it scales to zero (30 and up; 0 keeps it running; default: the service's)")
		if err := fs.Parse(reorder(args[1:], "idle-after")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire db create <name> [-idle-after s]")
		}

		spec := client.DatabaseSpec{Name: fs.Arg(0)}
		if *idle >= 0 {
			spec.Config = &client.DatabaseConfig{IdleAfterS: idle}
		}

		d, err := c.CreateDatabaseWith(ctx, spec)
		if err != nil {
			return err
		}
		say(d.ID)

		return nil
	case "protect", "unprotect":
		if len(args) != 2 {
			return fmt.Errorf("usage: marquire db %s <db>", args[0])
		}

		src, err := c.FindDatabase(ctx, args[1])
		if err != nil {
			return err
		}
		on := args[0] == "protect"

		_, err = c.UpdateDatabase(ctx, src.ID, client.DatabasePatch{Config: &client.DatabaseConfig{Protected: &on}})

		return err
	case "branch":
		fs := newFlags("db branch")

		ttl := fs.Duration("ttl", 0, "how long the branch lives (5m to 720h; default 168h)")
		at := fs.String("at", "", "make it from the database as it was then: a time (2026-01-02T15:04:05Z) or how long ago (90m, 36h)")
		if err := fs.Parse(reorder(args[1:], "ttl", "at")); err != nil || fs.NArg() != 2 {
			return errors.New("usage: marquire db branch <db> <name> [-ttl 168h] [-at 2026-01-02T15:04:05Z|90m]")
		}

		from, err := parseAt(*at, time.Now())
		if err != nil {
			return err
		}

		src, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}

		nd, err := c.BranchAt(ctx, src.ID, fs.Arg(1), *ttl, from)
		if err != nil {
			return err
		}
		say(nd.ID)

		return nil
	case "merge":
		fs := newFlags("db merge")
		dry := fs.Bool("n", false, "only show what differs between the source and the branch; change nothing")

		if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire db merge <branch> [-n]  (a branch made with --branch-cow; it is published on the database it was made from)")
		}

		d, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}

		if *dry {
			return previewBranch(ctx, c, d, "merge publishes the branch's side of it")
		}

		fmt.Fprintln(os.Stderr, "merging; the branch and the database it was made from are stopped until it is done")

		if err := c.Merge(ctx, d.ID); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "merged. The branch is as it was: db reset it to take what the source now holds")

		return nil
	case "reset":
		fs := newFlags("db reset")

		toFork := fs.Bool("to-fork", false, "go back to the commit the branch was cut from, not to its source as it is now")
		dry := fs.Bool("n", false, "only show what differs between the source and the branch; change nothing")

		if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire db reset <branch> [-to-fork] [-n]")
		}

		d, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}

		if *dry {
			note := "reset throws the branch's side away"
			if *toFork {
				note += " (to where it was cut: the source may have changed since, so this over-reports what is lost)"
			}

			return previewBranch(ctx, c, d, note)
		}

		fmt.Fprintln(os.Stderr, "resetting; the branch is stopped until it is done, and loses its changes")

		return c.Reset(ctx, d.ID, *toFork)
	case "compact":
		if len(args) != 2 {
			return errors.New("usage: marquire db compact <db>")
		}

		d, err := c.FindDatabase(ctx, args[1])
		if err != nil {
			return err
		}

		fmt.Fprintln(os.Stderr, "compacting; the database is stopped until it is done")

		return c.Compact(ctx, d.ID)
	case "detach":
		if len(args) != 2 {
			return errors.New("usage: marquire db detach <branch>")
		}

		d, err := c.FindDatabase(ctx, args[1])
		if err != nil {
			return err
		}

		fmt.Fprintln(os.Stderr, "making the branch standalone; it is stopped until that is done")

		return c.Detach(ctx, d.ID)
	case "wake":
		fs := newFlags("db wake")

		wait := fs.Bool("wait", false, "wait until it serves queries, showing its phase")
		if err := fs.Parse(reorder(args[1:], "")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire db wake <db> [-wait]")
		}

		d, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}

		if !*wait {
			state, err := c.Wake(ctx, d.ID)
			if err != nil {
				return err
			}
			say(state)

			return nil
		}

		last := ""

		if err := c.WakeAndWait(ctx, d.ID, func(p string) {
			if p != last {
				fprintf(os.Stderr, "phase: %s\n", p)
				last = p
			}
		}); err != nil {
			return err
		}
		fmt.Println("running")

		return nil
	case "diff":
		if len(args) != 3 {
			return errors.New("usage: marquire db diff <before> <after>  (for a branch: the database it was made from, then the branch)")
		}

		a, err := c.FindDatabase(ctx, args[1])
		if err != nil {
			return err
		}

		b, err := c.FindDatabase(ctx, args[2])
		if err != nil {
			return err
		}

		d, err := c.DiffDatabases(ctx, a.ID, b.ID)
		if err != nil {
			return err
		}

		for _, x := range d.Added {
			printf("+ %s (%d blocks)\n", x.Path, x.BlocksAfter)
		}

		for _, x := range d.Removed {
			printf("- %s (%d blocks)\n", x.Path, x.BlocksBefore)
		}

		for _, x := range d.Changed {
			printf("~ %s (%d of %d blocks differ)\n", x.Path, x.BlocksChanged, max(x.BlocksBefore, x.BlocksAfter))
		}
		printf("%d added, %d removed, %d changed, %d unchanged (documents only)\n", len(d.Added), len(d.Removed), len(d.Changed), d.Unchanged)

		return nil
	case "insights":
		fs := newFlags("db insights")
		sortBy := fs.String("sort", "total_time", "total_time, count, max_time, errors or bytes_out")
		days := fs.Int("days", 7, "how many days back, up to 30")
		n := fs.Int("n", 20, "how many statements")

		if err := fs.Parse(reorder(args[1:], "sort", "days", "n")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire db insights <db> [-sort total_time|count|max_time|errors|bytes_out] [-days 7] [-n 20]")
		}

		d, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}

		today := time.Now().UTC()
		items, err := c.Insights(ctx, d.ID, client.InsightOptions{
			From: today.AddDate(0, 0, -(max(*days, 1) - 1)).Format("2006-01-02"), To: today.Format("2006-01-02"), Sort: *sortBy, Limit: *n})
		if err != nil {
			return err
		}

		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "QUERIES\tERRORS\tTOTAL\tAVG\tMAX\tSTATEMENT")

		for _, x := range items {
			fprintf(w, "%d\t%d\t%s\t%s\t%s\t%s\n", x.Queries, x.Errors, ms(x.TotalMS), ms(int64(x.AvgMS)), ms(x.MaxMS), x.Shape)
		}

		return w.Flush()
	case "metrics":
		fs := newFlags("db metrics")
		rng := fs.String("range", "24h", "1h, 24h or 7d")

		if err := fs.Parse(reorder(args[1:], "range")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire db metrics <db> [-range 1h|24h|7d]")
		}

		d, err := c.FindDatabase(ctx, fs.Arg(0))
		if err != nil {
			return err
		}

		m, err := c.Metrics(ctx, d.ID, *rng)
		if err != nil {
			return err
		}

		if len(m.Points) == 0 {
			fmt.Println("no readings in this range (the database was stopped, or has not been running for a minute)")
			return nil
		}

		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "TIME\tCPU\tMEMORY\tSTORE\tDOCUMENTS")

		for _, p := range m.Points {
			cpu, mem := "-", "-"
			if p.CPUCores != nil {
				cpu = fmt.Sprintf("%.2f", *p.CPUCores)
			}

			if p.MemoryBytes != nil {
				mem = humanBytes(*p.MemoryBytes)
			}
			fprintf(w, "%s\t%s\t%s\t%s\t%d\n", p.Time.Local().Format("01-02 15:04"), cpu, mem, humanBytes(p.StoreBytes), p.Documents)
		}

		if err := w.Flush(); err != nil {
			return err
		}

		if m.MemoryLimitBytes > 0 || m.CPULimit > 0 {
			printf("limits: %.2f cores, %s memory\n", m.CPULimit, humanBytes(m.MemoryLimitBytes))
		}

		return nil
	case "rm":
		rest, purge := args[1:], false
		if len(rest) > 0 && (rest[0] == "-purge" || rest[0] == "--purge") {
			rest, purge = rest[1:], true
		}

		if len(rest) != 1 {
			return errors.New("usage: marquire db rm [-purge] <db>")
		}

		d, err := c.FindDatabase(ctx, rest[0])
		if err != nil {
			return err
		}

		if purge {
			return c.DeleteDatabaseNow(ctx, d.ID)
		}

		return c.DeleteDatabase(ctx, d.ID)
	case "deleted":
		list, err := c.ListDeletedDatabases(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tREMOVED AT")

		for _, d := range list {
			fprintf(w, "%s\t%s\t%s\n", d.ID, d.Name, d.PurgeTime)
		}

		return w.Flush()
	case "undelete":
		if len(args) != 2 && len(args) != 3 {
			return errors.New("usage: marquire db undelete <id|name> [new name]")
		}

		d, err := findDeleted(ctx, c, args[1])
		if err != nil {
			return err
		}
		name := ""

		if len(args) == 3 {
			name = args[2]
		}
		_, err = c.UndeleteDatabase(ctx, d.ID, name)

		return err
	case "purge":
		if len(args) != 2 {
			return errors.New("usage: marquire db purge <id|name>")
		}

		d, err := findDeleted(ctx, c, args[1])
		if err != nil {
			return err
		}

		return c.PurgeDatabase(ctx, d.ID)
	}

	return fmt.Errorf("unknown db command %q", args[0])
}

// findDeleted is the deleted database with that ID or name. Names are free to be used again once
// deleted, so two can share one; those are told apart by ID.
func findDeleted(ctx context.Context, c *client.Client, idOrName string) (client.Database, error) {
	list, err := c.ListDeletedDatabases(ctx)
	if err != nil {
		return client.Database{}, err
	}
	var named []client.Database

	for _, d := range list {
		if d.ID == idOrName {
			return d, nil
		}

		if d.Name == idOrName {
			named = append(named, d)
		}
	}

	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
		return client.Database{}, fmt.Errorf("no deleted database %q", idOrName)
	}

	return client.Database{}, fmt.Errorf("%d deleted databases are named %q: use the ID (marquire db deleted)", len(named), idOrName)
}

func queryCmd(args []string) error {
	fs := newFlags("query")

	file := fs.String("f", "", "read the query from a file (- for stdin)")
	if err := fs.Parse(reorder(args, "f")); err != nil {
		return err
	}

	rest := fs.Args()
	if len(rest) < 1 || (*file == "" && len(rest) != 2) {
		return errors.New(`usage: marquire query <db> "<query>" | marquire query <db> -f <file>`)
	}
	q := ""

	switch {
	case *file == "-":
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		q = string(b)
	case *file != "":
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		q = string(b)
	default:
		q = rest[1]
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, rest[0])
	if err != nil {
		return err
	}

	out, err := c.SQL(ctx, d.ID, q)
	if err != nil {
		return err
	}
	printJSON(out)

	return nil
}

// reorder lets flags come after positional arguments (`query mydb "SELECT 1" -mq`). valued names
// the flags that take a value.
func reorder(args []string, valued ...string) []string {
	var flags, pos []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)

			name := strings.TrimLeft(a, "-")
			for _, v := range valued {
				if name == v && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		pos = append(pos, a)
	}

	return append(flags, pos...)
}

// maxDocBytes mirrors the console: the gateway refuses request bodies over 1 MiB, JSON escaping included.
const maxDocBytes = 900 * 1024

func uploadCmd(args []string) error {
	flags := newFlags("upload")
	prefix := flags.String("prefix", "", "prepend this to every document path")

	dry := flags.Bool("n", false, "list what would be uploaded without uploading")
	if err := flags.Parse(reorder(args, "prefix")); err != nil {
		return err
	}

	rest := flags.Args()
	if len(rest) < 2 {
		return errors.New("usage: marquire upload [-prefix p/] [-n] <db> <dir|file>...")
	}
	type item struct{ file, doc string }
	var items []item

	for _, root := range rest[1:] {
		info, err := os.Stat(root)
		if err != nil {
			return err
		}

		if !info.IsDir() {
			items = append(items, item{root, *prefix + filepath.Base(root)})
			continue
		}

		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if d.IsDir() {
				if p != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}

				return nil
			}

			if ext := strings.ToLower(filepath.Ext(p)); ext != ".md" && ext != ".markdown" {
				return nil
			}
			// A link could point at any file of this computer, such as a key, under a name ending in .md.
			if !d.Type().IsRegular() {
				fprintf(os.Stderr, "%s: not a regular file (symbolic links are not followed)\n", p)
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			items = append(items, item{p, *prefix + filepath.ToSlash(rel)})

			return nil
		})
		if err != nil {
			return err
		}
	}

	if len(items) == 0 {
		return errors.New("no Markdown files found")
	}

	if *dry {
		for _, it := range items {
			say(it.doc)
		}

		return nil
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, rest[0])
	if err != nil {
		return err
	}
	// Files are sent in batches, each one request, instead of one request per document.
	i, tooBig := 0, 0
	next := func() (client.File, bool, error) {
		for i < len(items) {
			it := items[i]
			i++

			b, err := os.ReadFile(it.file)
			if err != nil {
				return client.File{}, false, err
			}

			if len(b) > maxDocBytes {
				tooBig++
				fprintf(os.Stderr, "%s: %d bytes is over the %d byte limit\n", it.doc, len(b), maxDocBytes)
				continue
			}

			return client.File{Path: it.doc, Content: b}, true, nil
		}

		return client.File{}, false, nil
	}

	res, err := c.ImportFilesBatched(ctx, d.ID, next, func(done int) { fprintf(os.Stderr, "%d/%d\r", done+tooBig, len(items)) })
	if err != nil {
		return err
	}

	return report(res, tooBig)
}

// report prints what an import did, and fails if any file did not make it.
func report(res client.ImportResult, alsoSkipped int) error {
	printf("imported %d documents\n", res.Imported)

	for _, x := range res.Skipped {
		fprintf(os.Stderr, "skipped %s: %s\n", x.Path, x.Reason)
	}

	for _, x := range res.Failed {
		fprintf(os.Stderr, "failed %s: %s\n", x.Path, x.Reason)
	}

	if res.Truncated {
		fmt.Fprintln(os.Stderr, "stopped at the service's limit (5000 files or 128 MiB unpacked): import the rest separately")
	}

	if n := res.SkippedCount + res.FailedCount + alsoSkipped; n > 0 || res.Truncated {
		return fmt.Errorf("%d files were not imported", n)
	}

	return nil
}

func importCmd(args []string) error {
	fs := newFlags("import")
	strip := fs.Int("strip", 0, "drop this many leading directories from every path (a GitHub archive wraps everything in one)")

	prefix := fs.String("prefix", "", "put this in front of every document path")
	if err := fs.Parse(reorder(args, "strip", "prefix")); err != nil {
		return err
	}

	if fs.NArg() != 2 {
		return errors.New("usage: marquire import [-strip n] [-prefix p/] <db> <archive.zip|archive.tar.gz>")
	}

	f, err := os.Open(fs.Arg(1))
	if err != nil {
		return err
	}
	defer f.Close()

	if info, err := f.Stat(); err == nil && info.Size() > 32<<20 {
		return fmt.Errorf("%s is %d MiB; the limit is 32 MiB: split it, or use `marquire upload` on the unpacked folder", fs.Arg(1), info.Size()>>20)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	res, err := c.Import(ctx, d.ID, f, client.ImportOptions{Strip: *strip, Prefix: *prefix})
	if err != nil {
		return err
	}

	return report(res, 0)
}

func rmDocCmd(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: marquire rm-doc <db> <path>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, args[0])
	if err != nil {
		return err
	}

	return c.DeleteDocument(ctx, d.ID, args[1])
}

func tokenCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire token ls | create -name n -scope db:read[,db:write] [-days 30] [-db a,b] | rm <id>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	switch args[0] {
	case "ls":
		ts, err := c.ListTokens(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tID\tPREFIX\tSCOPES\tEXPIRES\tFROM")

		for _, t := range ts {
			from := "anywhere"
			if len(t.AllowedCIDRs) > 0 {
				from = strings.Join(t.AllowedCIDRs, ",")
			}
			fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Name, t.ID, t.Prefix, strings.Join(t.Scopes, ","), t.ExpiresAt, from)
		}

		return w.Flush()
	case "create":
		fs := newFlags("token create")
		name := fs.String("name", "", "token name")
		scope := fs.String("scope", "db:read", "comma-separated: db:read, db:write, db:admin, org:admin")
		days := fs.Int("days", 0, "expire after this many days (0: never)")

		dbs := fs.String("db", "", "comma-separated databases (names or IDs) the token is limited to")
		from := fs.String("from", "", "comma-separated addresses or CIDR ranges the token may be used from, such as 203.0.113.0/24")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		if *name == "" {
			return errors.New("-name is required")
		}
		var ids []string

		for _, n := range strings.Split(*dbs, ",") {
			if n = strings.TrimSpace(n); n != "" {
				d, err := c.FindDatabase(ctx, n)
				if err != nil {
					return err
				}
				ids = append(ids, d.ID)
			}
		}

		var cidrs []string

		for _, a := range strings.Split(*from, ",") {
			if a = strings.TrimSpace(a); a != "" {
				cidrs = append(cidrs, a)
			}
		}

		t, err := c.CreateTokenWith(ctx, client.TokenOptions{Name: *name, Scopes: strings.Split(*scope, ","), ExpiresInDays: *days, DatabaseIDs: ids, AllowedCIDRs: cidrs})
		if err != nil {
			return err
		}
		say(t.Secret)
		fmt.Fprintln(os.Stderr, "this secret is shown only once")

		return nil
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire token rm <id>")
		}

		return c.RevokeToken(ctx, args[1])
	}

	return fmt.Errorf("unknown token command %q", args[0])
}

func sessionCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire session ls | rm <id> | rm-others")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	switch args[0] {
	case "ls":
		ss, err := c.ListSessions(ctx)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tCLIENT\tADDRESS\tSIGNED IN\tLAST USED\t")

		for _, s := range ss {
			mark := ""
			if s.Current {
				mark = "(this session)"
			}

			addr := s.LastUsedIP
			if addr == "" {
				addr = s.IP
			}
			fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.UserAgent, addr, s.CreatedAt, s.LastUsedAt, mark)
		}

		return w.Flush()
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire session rm <id>")
		}

		return c.RevokeSession(ctx, args[1])
	case "rm-others":
		n, err := c.RevokeOtherSessions(ctx)
		if err != nil {
			return err
		}
		printf("signed out %d session(s)\n", n)

		return nil
	}

	return fmt.Errorf("unknown session command %q", args[0])
}

func backupCmd(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: marquire backup ls <db> | create <db> | restore <db> <backup-id> <new-name> | download <db> <backup-id> [-o file.tar.gz]")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(30 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, args[1])
	if err != nil {
		return err
	}

	switch args[0] {
	case "ls":
		bs, err := c.ListBackups(ctx, d.ID)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tKIND\tSTATE\tBYTES\tCREATED")

		for _, b := range bs {
			fprintf(w, "%s\t%s\t%s\t%d\t%s\n", b.ID, b.Kind, b.State, b.Bytes, b.CreateTime)
		}

		return w.Flush()
	case "create":
		return c.CreateBackup(ctx, d.ID)
	case "download":
		fs := newFlags("backup download")

		outPath := fs.String("o", "", "write to this file (default: backup-<id>.tar.gz)")
		if err := fs.Parse(reorder(args[2:], "o")); err != nil || fs.NArg() != 1 {
			return errors.New("usage: marquire backup download <db> <backup-id> [-o file.tar.gz]")
		}
		id := fs.Arg(0)

		name := *outPath
		if name == "" {
			name = "backup-" + id + ".tar.gz"
		}
		fmt.Fprintln(os.Stderr, "asking the agent for a copy...")

		if _, err := c.ExportBackup(ctx, id); err != nil {
			return err
		}

		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}

		n, err := c.DownloadBackup(ctx, id, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}

		if err != nil {
			_ = os.Remove(name)
			return err
		}
		fprintf(os.Stderr, "wrote %s (%d bytes). Restore with: mq-db restore --from <unpacked dir> --output store.mq-db\n", name, n)

		return nil
	case "restore":
		if len(args) != 4 {
			return errors.New("usage: marquire backup restore <db> <backup-id> <new-name>")
		}

		nd, err := c.Restore(ctx, d.ID, args[2], args[3])
		if err != nil {
			return err
		}
		say(nd.ID)

		return nil
	}

	return fmt.Errorf("unknown backup command %q", args[0])
}

func usageCmd(args []string) error {
	fs := newFlags("usage")

	month := fs.String("month", "", "UTC month, YYYY-MM (default: this month)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	out, err := c.Usage(ctx, *month)
	if err != nil {
		return err
	}
	printJSON(out)

	return nil
}

func passwordCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire password reset -url U -email E | reset -url U -token T [-mfa code] | change")
	}

	switch args[0] {
	case "reset":
		fs := newFlags("password reset")
		url := fs.String("url", loadConfig().URL, "service URL")
		email := fs.String("email", "", "ask for a reset token to be mailed to this address")
		token := fs.String("token", "", "the mailed token: set a new password with it")

		mfa := fs.String("mfa", "", "TOTP or recovery code, when the account has MFA")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		if *url == "" || (*email == "") == (*token == "") {
			return errors.New("give -url and exactly one of -email (ask for a token) or -token (use it)")
		}

		ctx, cancel := ctxTimeout(30 * time.Second)
		defer cancel()

		c := newClient(*url, "")
		if *email != "" {
			if err := c.RequestPasswordReset(ctx, *email); err != nil {
				return err
			}
			fmt.Println("if that address has an account, a reset token is on its way")

			return nil
		}

		pw, err := readSecret("New password: ", "MARQUIRE_NEW_PASSWORD")
		if err != nil {
			return err
		}

		if err := c.ConfirmPasswordReset(ctx, *token, pw, *mfa); err != nil {
			return err
		}
		fmt.Println("password changed; sign in again with `marquire login`")

		return nil
	case "change":
		c, err := api()
		if err != nil {
			return err
		}

		cur, err := readSecret("Current password: ", "MARQUIRE_PASSWORD")
		if err != nil {
			return err
		}

		pw, err := readSecret("New password: ", "MARQUIRE_NEW_PASSWORD")
		if err != nil {
			return err
		}

		ctx, cancel := ctxTimeout(30 * time.Second)
		defer cancel()

		if err := c.ChangePassword(ctx, cur, pw); err != nil {
			return err
		}
		fmt.Println("password changed; your other sessions were signed out")

		return nil
	}

	return fmt.Errorf("unknown password command %q", args[0])
}

// orgID is the organization the saved token acts in.
func orgID(ctx context.Context, c *client.Client) (string, error) {
	me, err := c.Me(ctx)
	return me.Org.ID, err
}

func memberCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire member ls | rm <user-id>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "ls":
		ms, err := c.ListMembers(ctx, org)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "EMAIL\tROLE\tUSER ID\tJOINED")

		for _, m := range ms {
			fprintf(w, "%s\t%s\t%s\t%s\n", m.Email, m.Role, m.UserID, m.CreateTime)
		}

		return w.Flush()
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire member rm <user-id>")
		}

		return c.RemoveMember(ctx, org, args[1])
	}

	return fmt.Errorf("unknown member command %q", args[0])
}

func inviteCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire invite create <email> [-role member|admin|owner] | ls | rm <id> | accept <token>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	if args[0] == "accept" {
		if len(args) != 2 {
			return errors.New("usage: marquire invite accept <token>")
		}

		o, err := c.AcceptInvitation(ctx, args[1])
		if err != nil {
			return err
		}
		printf("joined %s as %s\n", o.Name, o.Role)

		return nil
	}

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "create":
		fs := newFlags("invite create")

		role := fs.String("role", "member", "member, admin or owner")
		if err := fs.Parse(reorder(args[1:], "role")); err != nil {
			return err
		}

		if fs.NArg() != 1 {
			return errors.New("usage: marquire invite create <email> [-role member|admin|owner]")
		}

		inv, err := c.Invite(ctx, org, fs.Arg(0), *role)
		if err != nil {
			return err
		}
		printf("invited %s as %s; the invitation expires %s\n", inv.Email, inv.Role, inv.ExpireTime)

		return nil
	case "ls":
		is, err := c.ListInvitations(ctx, org)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "EMAIL\tROLE\tID\tEXPIRES")

		for _, i := range is {
			fprintf(w, "%s\t%s\t%s\t%s\n", i.Email, i.Role, i.ID, i.ExpireTime)
		}

		return w.Flush()
	case "rm":
		if len(args) != 2 {
			return errors.New("usage: marquire invite rm <id>")
		}

		return c.RevokeInvitation(ctx, org, args[1])
	}

	return fmt.Errorf("unknown invite command %q", args[0])
}

func docsCmd(args []string) error {
	fs := newFlags("docs")
	n := fs.Int("n", 100, "at most this many documents (up to 1000)")

	after := fs.String("after", "", "only paths after this one, to page through")
	if err := fs.Parse(reorder(args, "n", "after")); err != nil {
		return err
	}

	if fs.NArg() < 1 || fs.NArg() > 2 {
		return errors.New("usage: marquire docs <db> [prefix] [-n 100] [-after path]")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	prefix := ""
	if fs.NArg() == 2 {
		prefix = fs.Arg(1)
	}

	docs, err := c.ListDocuments(ctx, d.ID, prefix, *after, *n)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "PATH\tTITLE\tTAGS")

	for _, x := range docs {
		fprintf(w, "%s\t%s\t%s\n", x.Path, x.Title, x.Tags)
	}

	return w.Flush()
}

func searchCmd(args []string) error {
	fs := newFlags("search")

	n := fs.Int("n", 20, "at most this many matches (up to 1000)")
	if err := fs.Parse(reorder(args, "n")); err != nil {
		return err
	}

	if fs.NArg() != 2 {
		return errors.New(`usage: marquire search <db> "words" [-n 20]`)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()

	d, err := c.FindDatabase(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	hits, err := c.Search(ctx, d.ID, fs.Arg(1), *n)
	if err != nil {
		return err
	}

	for _, h := range hits {
		text := strings.Join(strings.Fields(h.Content), " ")
		if r := []rune(text); len(r) > 100 {
			text = string(r[:100]) + "…"
		}
		printf("%s  [%s]  %s\n", h.Path, h.BlockType, text)
	}

	if len(hits) == 0 {
		fmt.Fprintln(os.Stderr, "no matches")
	}

	return nil
}

func activityCmd(args []string) error {
	fs := newFlags("activity")
	action := fs.String("action", "", "only events whose action starts with this (token., invitation., member., ...)")

	n := fs.Int("n", 50, "at most this many events")
	if err := fs.Parse(args); err != nil {
		return err
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	evs, err := c.AuditLog(ctx, org, *action, *n)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tACTION\tACTOR\tTARGET\tDETAIL")

	for _, e := range evs {
		fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Time, e.Action, e.Actor, e.Target, e.Detail)
	}

	return w.Flush()
}

func webhookCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: marquire webhook ls | create <url> [-events operation.failed,member.joined] [-desc text] | test <id> | log <id> | pause <id> | resume <id> | rm <id>")
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}
	need1 := func() (string, error) {
		if len(args) != 2 {
			return "", fmt.Errorf("usage: marquire webhook %s <id>", args[0])
		}

		return args[1], nil
	}

	switch args[0] {
	case "ls":
		ws, err := c.ListWebhooks(ctx, org)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tENABLED\tEVENTS\tURL")

		for _, x := range ws {
			fprintf(w, "%s\t%v\t%s\t%s\n", x.ID, x.Enabled, strings.Join(x.Events, ","), x.URL)
		}

		return w.Flush()
	case "create":
		fs := newFlags("webhook create")
		events := fs.String("events", "*", "comma-separated: operation.succeeded, operation.failed, member.joined, or *")

		desc := fs.String("desc", "", "a note")
		if err := fs.Parse(reorder(args[1:], "events", "desc")); err != nil {
			return err
		}

		if fs.NArg() != 1 {
			return errors.New("usage: marquire webhook create <https-url> [-events a,b] [-desc text]")
		}

		made, err := c.CreateWebhook(ctx, org, fs.Arg(0), strings.Split(*events, ","), *desc)
		if err != nil {
			return err
		}
		say(made.Webhook.ID)
		fprintf(os.Stderr, "signing secret (shown only once): %s\n", made.Secret)

		return nil
	case "test":
		id, err := need1()
		if err != nil {
			return err
		}

		_, err = c.TestWebhook(ctx, org, id)
		if err == nil {
			say("queued; see the result with: marquire webhook log " + id)
		}

		return err
	case "log":
		id, err := need1()
		if err != nil {
			return err
		}

		ds, err := c.WebhookDeliveries(ctx, org, id)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "TIME\tEVENT\tSTATE\tTRIES\tSTATUS\tERROR")

		for _, d := range ds {
			fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", d.CreateTime, d.EventType, d.State, d.Attempts, d.LastStatus, d.LastError)
		}

		return w.Flush()
	case "pause", "resume":
		id, err := need1()
		if err != nil {
			return err
		}
		_, err = c.SetWebhookEnabled(ctx, org, id, args[0] == "resume")

		return err
	case "rm":
		id, err := need1()
		if err != nil {
			return err
		}

		return c.DeleteWebhook(ctx, org, id)
	}

	return fmt.Errorf("unknown webhook command %q", args[0])
}

// ssoCmd manages the organization's own sign-in provider. Linking an account to it needs a browser,
// so it is done on the console's Account page.
func ssoCmd(args []string) error {
	const usageText = "usage: marquire sso show | set <issuer> -client-id <id> [-keep-secret] | require | unrequire | unlink | rm"

	if len(args) == 0 {
		return errors.New(usageText)
	}

	c, err := api()
	if err != nil {
		return err
	}

	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()

	org, err := orgID(ctx, c)
	if err != nil {
		return err
	}

	switch args[0] {
	case "show":
		s, err := c.GetOrgSSO(ctx, org)
		if err != nil {
			return err
		}

		if !s.Configured {
			fmt.Println("not configured")
		} else {
			printf("issuer    %s\nclient    %s\nrequired  %v\n", s.Issuer, s.ClientID, s.Required)
		}

		if s.CallbackURL != "" {
			printf("redirect  %s\nlogin     %s\n", s.CallbackURL, s.LoginURL)
		}

		return nil
	case "set":
		fs := newFlags("sso set")
		clientID := fs.String("client-id", "", "the client ID registered at the provider")
		keep := fs.Bool("keep-secret", false, "keep the stored client secret (the issuer must not change)")

		if err := fs.Parse(reorder(args[1:], "client-id")); err != nil {
			return err
		}

		if fs.NArg() != 1 || *clientID == "" {
			return errors.New("usage: marquire sso set <issuer> -client-id <id> [-keep-secret]; the secret is read from MARQUIRE_SSO_CLIENT_SECRET, a prompt, or stdin")
		}

		secret := ""
		if !*keep {
			if secret, err = readSecret("client secret: ", "MARQUIRE_SSO_CLIENT_SECRET"); err != nil {
				return err
			}
		}

		s, err := c.SetOrgSSO(ctx, org, fs.Arg(0), *clientID, secret)
		if err != nil {
			return err
		}

		if s.CallbackURL != "" {
			fprintf(os.Stderr, "register this redirect URI at the provider: %s\n", s.CallbackURL)
		}

		return nil
	case "require", "unrequire":
		err := c.RequireSSO(ctx, org, args[0] == "require")
		if err == nil && args[0] == "require" {
			fmt.Fprintln(os.Stderr, "members and admins must now sign in with it; owners can still use a password")
		}

		return err
	case "unlink":
		return c.UnlinkSSO(ctx, org)
	case "rm":
		return c.DeleteOrgSSO(ctx, org)
	}

	return fmt.Errorf("unknown sso command %q; %s", args[0], usageText)
}

// ms writes a duration given in milliseconds.
func ms(n int64) string { return (time.Duration(n) * time.Millisecond).String() }

// parseAt reads the -at of db branch: empty is now (the zero time), a duration is that long ago,
// and anything else is an RFC 3339 time.
func parseAt(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}

	if d, err := time.ParseDuration(v); err == nil {
		if d <= 0 {
			return time.Time{}, errors.New("-at: a time ago must be positive, such as 90m")
		}

		return now.Add(-d), nil
	}

	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("-at: %q is neither a time such as 2026-01-02T15:04:05Z nor a time ago such as 90m", v)
	}

	return t, nil
}

// humanBytes writes a size the way people read it: 1.5 MiB.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0

	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}

// previewBranch prints what differs between a branch and the database it was made from: + only in the
// branch, - only in the source, ~ in both and different. It is what db merge -n and db reset -n show
// instead of acting. It reads both with a query each, and wakes both.
func previewBranch(ctx context.Context, c *client.Client, branch client.Database, note string) error {
	if branch.Branch == nil {
		return fmt.Errorf("%s is not a branch", branch.Name)
	}

	d, err := c.DiffDatabases(ctx, branch.Branch.DatabaseID, branch.ID)
	if err != nil {
		return err
	}

	for _, x := range d.Added {
		printf("+ %s (%d blocks)\n", x.Path, x.BlocksAfter)
	}

	for _, x := range d.Removed {
		printf("- %s (%d blocks)\n", x.Path, x.BlocksBefore)
	}

	for _, x := range d.Changed {
		printf("~ %s (%d of %d blocks differ)\n", x.Path, x.BlocksChanged, max(x.BlocksBefore, x.BlocksAfter))
	}
	printf("%d only in the branch, %d only in the source, %d differ, %d the same (documents only); %s. Nothing was changed.\n", len(d.Added), len(d.Removed), len(d.Changed), d.Unchanged, note)

	return nil
}
