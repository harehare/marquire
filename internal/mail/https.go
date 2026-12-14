package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPSMailer posts each message to a mail service's HTTPS API, for hosts that block outbound
// SMTP. The request is the JSON {"from", "to": [..], "subject", "text"} with a bearer token, and
// any 2xx answer means the message was accepted. Redirects are not followed, so they are failures.
type HTTPSMailer struct {
	// Endpoint is the https:// address messages are posted to.
	Endpoint, From, Token string
	// Timeout bounds one message; 10s when zero.
	Timeout time.Duration
	// Client is http.DefaultClient when nil.
	Client *http.Client
}

// Send does not stop when ctx is cancelled, for the same reason as SMTPMailer.Send.
func (h HTTPSMailer) Send(ctx context.Context, m Message) error {
	timeout := h.Timeout
	if timeout == 0 {
		timeout = sendTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	body, err := json.Marshal(map[string]any{"from": h.From, "to": []string{m.To}, "subject": m.Subject, "text": m.Body})
	if err != nil {
		return fmt.Errorf("mail api: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("mail api: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "marquire") // some services refuse a request without their client's name

	base := h.Client
	if base == nil {
		base = http.DefaultClient
	}
	// Following a 301, 302 or 303 sends a GET without the message, and its 2xx would pass for
	// delivery. The copy leaves the shared client as it was.
	client := *base
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("mail api: %w", err)
	}
	defer res.Body.Close()

	if res.StatusCode/100 != 2 {
		// The answer says why, for example that the sender is not allowed.
		why, _ := io.ReadAll(io.LimitReader(res.Body, 512))

		return fmt.Errorf("mail api: %s: %s", res.Status, strings.TrimSpace(string(why)))
	}

	return nil
}

func init() {
	Register("https", func(u *url.URL) (Mailer, error) {
		q := u.Query()
		from, token := q.Get("from"), u.User.Username()
		_, hasPassword := u.User.Password()

		if token == "" || hasPassword || u.Host == "" || from == "" {
			return nil, fmt.Errorf("https mail url is https://<token>@<host>/<path>?from=<address>")
		}

		// The token and the sender are for this service, not part of the address.
		endpoint := *u
		q.Del("from")
		endpoint.User, endpoint.RawQuery = nil, q.Encode()

		return HTTPSMailer{Endpoint: endpoint.String(), From: from, Token: token}, nil
	})
}
