package agentapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/pki"
)

// With mutual TLS on, the agent API needs the token and a certificate from the agent CA.
func TestMutualTLSNeedsBothTheTokenAndACertificate(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	for _, f := range []func() error{
		func() error { return pki.Init(dir, now) },
		func() error { return pki.Issue(dir, "cp", []string{"127.0.0.1"}, now) },
		func() error { return pki.Issue(dir, "agent-1", nil, now) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	p := func(n string) string { return filepath.Join(dir, n) }
	st, _, _ := setup(t, "secret")
	in := put(t, st)
	if err := st.ClaimInstance(ctx, in.DatabaseID, "agent-1"); err != nil {
		t.Fatal(err)
	}
	s := &agentapi.Server{Store: st, Token: "secret", RequireClientCert: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Poll: 10 * time.Millisecond, Unseal: func(v string) (string, error) { return strings.TrimPrefix(v, "sealed:"), nil }}
	srv := httptest.NewUnstartedServer(s.Handler())

	cfg, err := pki.ServerConfig(p("cp.crt"), p("cp.key"), p("ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = cfg

	srv.StartTLS()
	defer srv.Close()

	client := func(cert bool) *http.Client {
		c, err := pki.ClientConfig(p("ca.crt"), map[bool]string{true: p("agent-1.crt")}[cert], map[bool]string{true: p("agent-1.key")}[cert])
		if err != nil {
			t.Fatal(err)
		}

		return &http.Client{Transport: &http.Transport{TLSClientConfig: c}, Timeout: 5 * time.Second}
	}

	status := func(c *http.Client, token string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/agent/v1/instances?agent=agent-1", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()

		return res.StatusCode
	}
	if got := status(client(true), "secret"); got != 200 {
		t.Fatalf("certificate and token: %d", got)
	}

	if got := status(client(true), "wrong"); got != 401 {
		t.Fatalf("certificate, wrong token: %d", got)
	}

	if got := status(client(false), "secret"); got != 403 {
		t.Fatalf("token without a certificate: %d", got)
	}
	// The certificate names one agent: it cannot speak for another.
	req, _ := http.NewRequest("GET", srv.URL+"/agent/v1/instances?agent=agent-2", nil)
	req.Header.Set("Authorization", "Bearer secret")

	res, err := client(true).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	if res.StatusCode != 403 {
		t.Fatalf("another agent's name: %d", res.StatusCode)
	}

	other := &agentapi.Client{Base: srv.URL, Token: "secret", HTTP: client(true)}
	if err := other.Claim(ctx, "agent-2", "any"); err == nil {
		t.Fatal("claimed under another name")
	}

	s.AllowAnyCertName = true
	if res, err = client(true).Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("with any name allowed: %v %v", res, err)
	}
	res.Body.Close()
	// And the real client works over it.
	ac := &agentapi.Client{Base: srv.URL, Token: "secret", HTTP: client(true)}
	if list, _, _, err := ac.List(ctx, "agent-1", "", 0); err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
}
