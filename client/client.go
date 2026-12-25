// Package client is a Go client for the Marquire API: the control plane (accounts, databases,
// tokens, backups) and the data path (SQL, mq and documents). The CLI is built on it.
//
//	c := client.New("https://marquire.example.com", token)
//	db, _ := c.CreateDatabase(ctx, "notes") // waits until it is ready
//	_ = c.PutDocument(ctx, db.ID, "a.md", "# Hello")
//	res, _ := c.SQL(ctx, db.ID, "SELECT path FROM documents")
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to one Marquire service with one token. The zero timeouts are sensible defaults.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// PollInterval and Timeout bound the wait for an asynchronous operation.
	PollInterval time.Duration
	Timeout      time.Duration
	// UserAgent is sent with every request. A sign-in records it, so its owner can recognize
	// the session in their session list. Default: "marquire-go-client".
	UserAgent string
	// AllowPlaintext lets the token go over http to another host, for a network that is
	// trusted as it is.
	AllowPlaintext bool
}

// requestTimeout bounds a request that is not a transfer.
const requestTimeout = 60 * time.Second

func New(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: newHTTPClient()}
}

// Error is an RFC 9457 problem returned by the service.
type Error struct {
	Status int
	// Type identifies the kind of problem, such as "urn:marquire:problem:ip-not-allowed".
	Type       string
	Title      string
	Detail     string
	RetryAfter int
}

func (e *Error) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s (HTTP %d): %s", e.Title, e.Status, e.Detail)
	}

	return fmt.Sprintf("%s (HTTP %d)", e.Title, e.Status)
}

func (c *Client) do(ctx context.Context, method, path string, body any, hdr map[string]string, out any) (http.Header, error) {
	var rd io.Reader
	raw := false

	switch b := body.(type) {
	case nil:
	case io.Reader: // sent as is; the caller sets Content-Type
		rd, raw = b, true
	default:
		j, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(j)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}

	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("User-Agent", cmpOr(c.UserAgent, "marquire-go-client"))

	if body != nil && !raw {
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range hdr {
		req.Header.Set(k, v)
	}

	// A raw body is an archive being sent, which may be large.
	res, err := c.send(req, raw)
	if err != nil {
		return nil, c.redact(err)
	}
	defer res.Body.Close()

	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if res.StatusCode >= 300 {
		e := &Error{Status: res.StatusCode, Title: http.StatusText(res.StatusCode)}

		var p struct {
			Type       string `json:"type"`
			Title      string `json:"title"`
			Detail     string `json:"detail"`
			RetryAfter int    `json:"retry_after_seconds"`
		}
		// The database's own answer, to SQL it cannot run, says why under another name.
		var d struct {
			Error string `json:"error"`
		}

		if json.Unmarshal(b, &p) == nil && p.Title != "" {
			e.Type, e.Title, e.Detail, e.RetryAfter = p.Type, p.Title, p.Detail, p.RetryAfter
		} else if json.Unmarshal(b, &d) == nil {
			e.Detail = d.Error
		}

		return res.Header, e
	}

	if out != nil && len(b) > 0 {
		if raw, ok := out.(*json.RawMessage); ok {
			*raw = append((*raw)[:0], b...)
		} else if err := json.Unmarshal(b, out); err != nil {
			return res.Header, fmt.Errorf("decode response: %w", err)
		}
	}

	return res.Header, nil
}

// redact keeps the token out of an error. One that does not hold it is left as it is, for its type.
func (c *Client) redact(err error) error {
	if c.Token == "" || !strings.Contains(err.Error(), c.Token) {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), c.Token, "[redacted]"))
}

func newKey() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

func idem() map[string]string { return map[string]string{"Idempotency-Key": newKey()} }

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}

	return v
}
