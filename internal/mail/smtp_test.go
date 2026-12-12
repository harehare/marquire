package mail_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/mail"
)

// fakeSMTP accepts one message and reports what it was sent.
func fakeSMTP(t *testing.T) (addr string, got <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan string, 1)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		r, data, all := bufio.NewReader(conn), false, ""
		_, _ = io.WriteString(conn, "220 test\r\n")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			all += line

			switch {
			case data && line == ".\r\n":
				data = false
				_, _ = io.WriteString(conn, "250 ok\r\n")
			case data:
			case strings.HasPrefix(line, "DATA"):
				data = true
				_, _ = io.WriteString(conn, "354 go\r\n")
			case strings.HasPrefix(line, "QUIT"):
				_, _ = io.WriteString(conn, "221 bye\r\n")
				ch <- all

				return
			default:
				_, _ = io.WriteString(conn, "250 ok\r\n")
			}
		}
	}()

	return ln.Addr().String(), ch
}

func TestSMTPSend(t *testing.T) {
	addr, got := fakeSMTP(t)
	// A request that has ended does not stop its notice.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := mail.SMTPMailer{Addr: addr, From: "from@example.com"}.Send(ctx, mail.Message{To: "to@example.com", Subject: "Hello", Body: "the body"})
	if err != nil {
		t.Fatal(err)
	}

	sent := <-got
	for _, want := range []string{"MAIL FROM:<from@example.com>", "RCPT TO:<to@example.com>", "Subject: Hello\r\n", "\r\nthe body\r\n"} {
		if !strings.Contains(sent, want) {
			t.Errorf("no %q in %q", want, sent)
		}
	}
}

// A server that takes the connection and says nothing is given up on.
func TestSMTPSendTimesOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	start := time.Now()
	err = mail.SMTPMailer{Addr: ln.Addr().String(), From: "a@example.com", Timeout: 200 * time.Millisecond}.Send(context.Background(), mail.Message{To: "b@example.com"})

	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}
