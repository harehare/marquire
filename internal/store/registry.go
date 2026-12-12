package store

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Opener opens a Store from a URL such as "sqlite:data/cp.db" or "postgres://host/db".
type Opener func(ctx context.Context, rawURL string) (Store, error)

var (
	mu      sync.RWMutex
	openers = map[string]Opener{}
)

// Register makes a backend available under a URL scheme. A backend package calls it from init,
// and the program selects the backend by importing the package.
func Register(scheme string, o Opener) {
	mu.Lock()
	defer mu.Unlock()
	openers[scheme] = o
}

// Open picks the backend by the URL's scheme.
func Open(ctx context.Context, rawURL string) (Store, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid database url: %w", err)
	}
	mu.RLock()
	o, ok := openers[u.Scheme]
	mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("no store backend for scheme %q (available: %s)", u.Scheme, strings.Join(Schemes(), ", "))
	}

	return o(ctx, rawURL)
}

// Schemes lists the registered schemes.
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
