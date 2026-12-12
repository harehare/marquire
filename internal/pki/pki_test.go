package pki_test

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/pki"
)

// serve starts an HTTPS server with the control plane's TLS config; the handler reports the
// verified client's name.
func serve(t *testing.T, dir string) string {
	t.Helper()

	cfg, err := pki.ServerConfig(filepath.Join(dir, "cp.crt"), filepath.Join(dir, "cp.key"), filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := pki.VerifiedPeer(r.TLS)
		if !ok {
			name = "-"
		}
		_, _ = w.Write([]byte(name))
	}))
	srv.TLS = cfg
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv.URL
}

func setup(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	now := time.Now()
	if err := pki.Init(dir, now); err != nil {
		t.Fatal(err)
	}

	if err := pki.Issue(dir, "cp", []string{"127.0.0.1", "localhost"}, now); err != nil {
		t.Fatal(err)
	}

	if err := pki.Issue(dir, "agent-1", nil, now); err != nil {
		t.Fatal(err)
	}

	return dir
}

func get(t *testing.T, url string, cfg *tls.Config) (string, error) {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 5 * time.Second}

	res, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b := make([]byte, 64)
	n, _ := res.Body.Read(b)

	return string(b[:n]), nil
}

func TestAgentWithACertificateIsIdentified(t *testing.T) {
	dir := setup(t)
	url := serve(t, dir)

	cfg, err := pki.ClientConfig(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "agent-1.crt"), filepath.Join(dir, "agent-1.key"))
	if err != nil {
		t.Fatal(err)
	}

	if got, err := get(t, url, cfg); err != nil || got != "agent-1" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// A client without a certificate may still connect (browsers, API clients); the route decides.
func TestAClientWithoutACertificateConnectsButIsNotVerified(t *testing.T) {
	dir := setup(t)
	url := serve(t, dir)

	cfg, err := pki.ClientConfig(filepath.Join(dir, "ca.crt"), "", "")
	if err != nil {
		t.Fatal(err)
	}

	if got, err := get(t, url, cfg); err != nil || got != "-" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestACertificateFromAnotherCAIsRefused(t *testing.T) {
	dir := setup(t)
	url := serve(t, dir)

	other := t.TempDir()
	if err := pki.Init(other, time.Now()); err != nil {
		t.Fatal(err)
	}

	if err := pki.Issue(other, "rogue", nil, time.Now()); err != nil {
		t.Fatal(err)
	}

	cfg, err := pki.ClientConfig(filepath.Join(dir, "ca.crt"), filepath.Join(other, "rogue.crt"), filepath.Join(other, "rogue.key"))
	if err != nil {
		t.Fatal(err)
	}

	if got, err := get(t, url, cfg); err == nil {
		t.Fatalf("a certificate from another CA was accepted: %q", got)
	}
}

func TestAnExpiredCertificateIsRefused(t *testing.T) {
	dir := setup(t)

	url := serve(t, dir)
	if err := pki.Issue(dir, "old", nil, time.Now().AddDate(-3, 0, 0)); err != nil {
		t.Fatal(err)
	}

	cfg, _ := pki.ClientConfig(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "old.crt"), filepath.Join(dir, "old.key"))
	if got, err := get(t, url, cfg); err == nil {
		t.Fatalf("an expired certificate was accepted: %q", got)
	}
}

// The agent trusts only the CA it was given: a server with some other certificate is refused.
func TestTheAgentRefusesAServerFromAnotherCA(t *testing.T) {
	dir := setup(t)
	other := t.TempDir()
	now := time.Now()
	_ = pki.Init(other, now)
	_ = pki.Issue(other, "cp", []string{"127.0.0.1"}, now)
	url := serve(t, other)

	cfg, _ := pki.ClientConfig(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "agent-1.crt"), filepath.Join(dir, "agent-1.key"))
	if got, err := get(t, url, cfg); err == nil {
		t.Fatalf("the agent talked to an untrusted server: %q", got)
	}
}

func TestAClientCertificateCannotBeUsedAsAServerOne(t *testing.T) {
	dir := setup(t)
	pool := x509.NewCertPool()
	ca, _ := os.ReadFile(filepath.Join(dir, "ca.crt"))
	pool.AppendCertsFromPEM(ca)
	// Serve with the agent's certificate, which has no server-auth usage.
	cfg, err := pki.ServerConfig(filepath.Join(dir, "agent-1.crt"), filepath.Join(dir, "agent-1.key"), "")
	if err != nil {
		t.Fatal(err)
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}

			go func() { _ = c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()

	_, err = tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"})
	if err == nil {
		t.Fatal("a client certificate was accepted as a server certificate")
	}
	_ = net.IPv4zero
}

func TestInitRefusesToReplaceACAAndNamesAreChecked(t *testing.T) {
	dir := setup(t)
	if err := pki.Init(dir, time.Now()); err == nil {
		t.Fatal("overwrote the CA")
	}

	if err := pki.Issue(dir, "../evil", nil, time.Now()); err == nil {
		t.Fatal("accepted a path as a name")
	}

	if err := pki.Issue(t.TempDir(), "x", nil, time.Now()); err == nil {
		t.Fatal("issued without a CA")
	}

	st, err := os.Stat(filepath.Join(dir, "ca.key"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the CA key must be private: %v %v", st, err)
	}

	if st, _ := os.Stat(filepath.Join(dir, "agent-1.key")); st.Mode().Perm() != 0o600 {
		t.Fatal("the agent key must be private")
	}
}
