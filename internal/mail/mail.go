// Package mail sends the few emails the control plane needs.
package mail

import (
	"context"
	"fmt"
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
}

func (s SMTPMailer) Send(_ context.Context, m Message) error {
	host := s.Addr
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}

	var auth smtp.Auth
	if s.Username != "" {
		auth = smtp.PlainAuth("", s.Username, s.Password, host)
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", s.From, m.To, m.Subject, m.Body)

	return smtp.SendMail(s.Addr, auth, s.From, []string{m.To}, []byte(msg))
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
