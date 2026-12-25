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
	if helpOnly {
		return helpClient(), nil
	}

	c := loadConfig()
	if c.Token == "" {
		var err error
		if c.Token, err = ciToken(c.URL); err != nil {
			return nil, err
		}
	}

	if c.URL == "" || c.Token == "" {
		return nil, errors.New("not signed in\n  marquire login -url <url> -email <you>, or marquire signup")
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
	fs.Usage = func() {
		if helpOnly {
			printFlags(fs)
		} else {
			flagsRefused = true
		}
	}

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
