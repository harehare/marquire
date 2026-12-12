// Package backupstore is where backups are copied to, off the host that made them. A destination
// is chosen by URL; each scheme is a Store.
package backupstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// ErrNotFound is returned by Get for a key that is not there.
var ErrNotFound = errors.New("not found")

// Store holds objects under slash-separated keys.
type Store interface {
	// Put stores exactly size bytes from r under key, replacing what was there. A reader of the
	// key never sees part of an object.
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Get reads an object; ErrNotFound if there is none.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// List returns the keys under prefix, which ends in "/".
	List(ctx context.Context, prefix string) ([]string, error)
	// Delete removes an object; removing one that is not there succeeds.
	Delete(ctx context.Context, key string) error
}

// Opener builds a Store from its URL.
type Opener func(u *url.URL) (Store, error)

var (
	mu      sync.RWMutex
	openers = map[string]Opener{}
)

// Register makes a destination available under a URL scheme. Another backend calls it from init
// and is selected by importing its package.
func Register(scheme string, o Opener) {
	mu.Lock()
	defer mu.Unlock()
	openers[scheme] = o
}

// Open picks the destination by the URL's scheme.
func Open(rawURL string) (Store, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("invalid backup url") // the error would repeat the URL
	}

	if u.User != nil {
		return nil, errors.New("the backup url must not hold credentials: use the environment (a process listing shows the URL)")
	}

	mu.RLock()
	defer mu.RUnlock()

	o, ok := openers[u.Scheme]
	if !ok {
		var have []string
		for s := range openers {
			have = append(have, s)
		}
		slices.Sort(have)

		return nil, fmt.Errorf("no backup destination for scheme %q (available: %s)", u.Scheme, strings.Join(have, ", "))
	}

	return o(u)
}

// opaqueOrPath is what follows the scheme: "file:data/x" and "file:///data/x" both name a path.
func opaqueOrPath(u *url.URL) string {
	if u.Opaque != "" {
		return u.Opaque
	}

	return u.Host + u.Path
}

// dir is a Store in a directory: a second disk, or anything mounted (NFS, SMB).
type dir struct{ root string }

func (d dir) file(key string) (string, error) {
	p := filepath.FromSlash(key)
	if !filepath.IsLocal(p) {
		return "", fmt.Errorf("unsafe key %q", key)
	}

	return filepath.Join(d.root, p), nil
}

func (d dir) Put(_ context.Context, key string, r io.Reader, size int64) error {
	dst, err := d.file(key)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".put-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // nothing left to remove after the rename

	_, err = io.CopyN(tmp, r, size)
	if err == nil {
		err = tmp.Sync()
	}

	if cerr := tmp.Close(); err == nil {
		err = cerr
	}

	if err != nil {
		return err
	}

	return os.Rename(tmp.Name(), dst)
}

func (d dir) Get(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := d.file(key)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}

	return f, err
}

func (d dir) List(_ context.Context, prefix string) ([]string, error) {
	root, err := d.file(strings.TrimSuffix(prefix, "/"))
	if err != nil {
		return nil, err
	}
	var out []string
	err = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		if err != nil || e.IsDir() || strings.HasPrefix(e.Name(), ".put-") {
			return err
		}
		rel, err := filepath.Rel(d.root, p)
		out = append(out, filepath.ToSlash(rel))

		return err
	})

	return out, err
}

func (d dir) Delete(_ context.Context, key string) error {
	p, err := d.file(key)
	if err != nil {
		return err
	}

	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Drop directories this left empty; a Remove of a full one just fails.
	for k := path.Dir(key); k != "."; k = path.Dir(k) {
		if os.Remove(filepath.Join(d.root, filepath.FromSlash(k))) != nil {
			break
		}
	}

	return nil
}

func init() {
	Register("file", func(u *url.URL) (Store, error) {
		p := opaqueOrPath(u)
		if p == "" {
			return nil, errors.New("file: needs a directory, as in file:/mnt/backups")
		}

		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}

		return dir{abs}, nil
	})
}
