package mail

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Opener builds a Mailer from a URL such as "file:data/mailbox" or "smtp://user:pass@host:587?from=a@b".
type Opener func(u *url.URL) (Mailer, error)

var (
	mu      sync.RWMutex
	openers = map[string]Opener{}
)

// Register makes a mail provider available under a URL scheme. A provider package (for example
// one for SES) calls it from init and is selected by importing it.
func Register(scheme string, o Opener) {
	mu.Lock()
	defer mu.Unlock()
	openers[scheme] = o
}

// Open picks the provider by the URL's scheme.
func Open(rawURL string) (Mailer, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid mail url: %w", err)
	}
	mu.RLock()
	o, ok := openers[u.Scheme]
	mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("no mail provider for scheme %q (available: %s)", u.Scheme, strings.Join(Schemes(), ", "))
	}

	return o(u)
}

func Schemes() []string {
	mu.RLock()
	defer mu.RUnlock()

	out := make([]string, 0, len(openers))
	for s := range openers {
		out = append(out, s)
	}
	sort.Strings(out)

	return out
}

// Discard drops every message. Use "discard:" to turn mail off.
type Discard struct{}

func (Discard) Send(context.Context, Message) error { return nil }

func init() {
	Register("file", func(u *url.URL) (Mailer, error) {
		dir := u.Path
		if dir == "" {
			dir = u.Opaque
		}

		if dir == "" {
			return nil, fmt.Errorf("file mail url needs a directory: file:<dir>")
		}

		return FileMailer{Dir: dir}, nil
	})
	Register("discard", func(*url.URL) (Mailer, error) { return Discard{}, nil })
	Register("smtp", func(u *url.URL) (Mailer, error) {
		m := SMTPMailer{Addr: u.Host, From: u.Query().Get("from")}
		if m.From == "" {
			return nil, fmt.Errorf("smtp mail url needs ?from=<address>")
		}

		if u.User != nil {
			m.Username = u.User.Username()
			m.Password, _ = u.User.Password()
		}

		return m, nil
	})
}
