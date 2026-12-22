package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/harehare/marquire/client"
	"golang.org/x/term"
)

// The commands below talk to a running Marquire service as a user. They keep the service URL and a
// token in a config file (or MARQUIRE_URL and MARQUIRE_TOKEN).

const cliUsage = `usage: marquire <command> [flags]

user commands:
  signup     create an account
  login      sign in and save a token
  logout     forget the saved token
  whoami     show the signed-in user and organization
  db         ls | create <name> [-idle-after s] | branch <db> <name> [-ttl 168h] [-at <time|ago>] | compact <db> | detach <branch> | merge <branch> [-n] | reset <branch> [-to-fork] [-n] | protect <db> | unprotect <db> | wake <db> [-wait] | diff <before> <after> | insights <db> [-sort total_time|count|max_time|errors|bytes_out] [-days 7] [-n 20] | metrics <db> [-range 1h|24h|7d] | rotate-key <db> [-revoke-previous] | rm [-purge] <db> | deleted | undelete <id|name> [new name] | purge <id|name>
  query      run SQL against a database: marquire query <db> "SELECT ... WHERE x = $1" [-p value]... | -f <file> | -tx '[...]'
  upload     upload Markdown files: marquire upload <db> <dir|file>...
  import     import a .zip or .tar.gz archive of Markdown: marquire import <db> <archive>
  docs       list documents: marquire docs <db> [prefix] [-n 100]
  search     full-text search: marquire search <db> "words" [-n 20]
  rm-doc     delete a document: marquire rm-doc <db> <path>
  token      ls | create | rm
  session    ls | rm <id> | rm-others   (where you are signed in)
  backup     ls <db> | create <db> | restore <db> <backup-id> <new-name> | download <db> <backup-id> | rm <db> <backup-id> | policy <db> [-every 24h -keep 7 | -off]
  org        ls | create <name>   (the organizations you belong to)
  maintenance  show | set <days> <HH:MM> [-for 2h] [-auto-compact] | clear   (when scheduled work may run, UTC)
  op         ls [db] | cancel <id>   (what the service is doing to your databases)
  mfa        enable | disable | recovery-codes
  ip-allowlist  show | set <cidr>... | clear   (where the organization's tokens work from)
  usage      show this month's usage
  activity   the organization's audit log, newest first: marquire activity [-action token.] [-n 50]
  webhook    ls | create <url> [-events a,b] | test <id> | log <id> | pause <id> | resume <id> | rm <id>
  password   reset (forgot it) | change
  sso        show | set <issuer> -client-id <id> | require | unrequire | unlink | rm   (the organization's own OpenID Connect provider)
  member     ls | rm <user-id>
  invite     create <email> [-role member|admin|owner] | ls | rm <id> | accept <token>

Lists print as JSON with --json.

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
