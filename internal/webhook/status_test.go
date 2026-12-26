package webhook_test

import (
	"io"
	"net"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/webhook"
)

// The endpoint chooses the words after its status code. PostgreSQL refuses some of them, and a
// delivery whose outcome cannot be recorded would be sent for ever.
func TestAnEndpointsStatusTextIsMadeSafe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 64<<10))
			_, _ = io.WriteString(c, "HTTP/1.1 500 \xff\x00"+strings.Repeat("x", 5000)+"\r\nContent-Length: 0\r\n\r\n")
			c.Close()
		}
	}()

	r := newRig(t)
	w := r.hook("http://"+ln.Addr().String(), true, "*")
	must(t, webhook.Emit(ctx, r.st, r.org.ID, webhook.OperationFailed, map[string]string{}, t0))
	_, err = r.worker(true).RunOnce(ctx)
	must(t, err)

	d := r.deliveries(w)[0]
	if d.LastStatus != 500 || len(d.LastError) > 200 || !utf8.ValidString(d.LastError) || strings.Contains(d.LastError, "\x00") {
		t.Fatalf("status %d, error %q", d.LastStatus, d.LastError)
	}
}
