// Package mail sends the few emails the control plane needs.
package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Message struct {
	To      string
	Subject string
	Body    string
}

type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// FileMailer writes each message to a file, for local use without an SMTP server.
type FileMailer struct{ Dir string }

func (f FileMailer) Send(_ context.Context, m Message) error {
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return err
	}
	safe := strings.NewReplacer("@", "_at_", "/", "_", "\\", "_").Replace(m.To)
	name := fmt.Sprintf("%d-%s.txt", time.Now().UnixMicro(), safe)
	body := fmt.Sprintf("To: %s\nSubject: %s\n\n%s\n", m.To, m.Subject, m.Body)

	return os.WriteFile(filepath.Join(f.Dir, name), []byte(body), 0o600)
}

// SMTPMailer sends through an SMTP server (STARTTLS is used when the server offers it).
type SMTPMailer struct {
	Addr, From, Username, Password string
	// Timeout bounds one message, from dialling to the server's goodbye; 10s when zero.
	Timeout time.Duration
}

const sendTimeout = 10 * time.Second

// Send does not stop when ctx is cancelled: what the mail tells of has happened, whether or not
// the request that did it is still being waited for. It stops after Timeout, so that a server
// that does not answer cannot hold requests for ever.
func (s SMTPMailer) Send(ctx context.Context, m Message) error {
	timeout := s.Timeout
	if timeout == 0 {
		timeout = sendTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	host, _, err := net.SplitHostPort(s.Addr)
	if err != nil {
		return fmt.Errorf("smtp: %w", err)
	}

	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Addr)
	if err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return fmt.Errorf("smtp: %w", err)
	}

	c, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("smtp: %w", err)
	}
	defer c.Close()

	return s.deliver(c, host, m)
}

// deliver is the exchange of smtp.SendMail, which offers no way to bound it.
func (s SMTPMailer) deliver(c *smtp.Client, host string, m Message) error {
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("smtp: %w", err)
		}
	}

	if s.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: the server does not accept a login")
		}

		// PlainAuth refuses to send the password over an unencrypted connection to another host.
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, host)); err != nil {
			return fmt.Errorf("smtp: %w", err)
		}
	}

	if err := c.Mail(s.From); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}

	if err := c.Rcpt(m.To); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}

	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp: %w", err)
	}

	if _, err := fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", s.From, m.To, m.Subject, m.Body); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}

	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	// The message is accepted; a failed goodbye does not undo that.
	_ = c.Quit()

	return nil
}

// Recorder keeps messages in memory, for tests.
type Recorder struct {
	mu   sync.Mutex
	msgs []Message
}

func (r *Recorder) Send(_ context.Context, m Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)

	return nil
}

func (r *Recorder) Messages() []Message {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]Message(nil), r.msgs...)
}

// Last returns the newest message to addr.
func (r *Recorder) Last(addr string) (Message, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i := len(r.msgs) - 1; i >= 0; i-- {
		if r.msgs[i].To == addr {
			return r.msgs[i], true
		}
	}

	return Message{}, false
}
