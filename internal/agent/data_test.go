//go:build unix

package agent_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/pki"
	"github.com/harehare/marquire/internal/store"
)

// Without TLS a database is only ever offered on the loopback address.
func TestDataPathOffThisHostNeedsTLS(t *testing.T) {
	for name, d := range map[string]agent.DataPath{
		"a reachable address":   {Host: "10.0.0.7"},
		"every address":         {Host: "0.0.0.0", CertFile: "c", KeyFile: "k"},
		"advertised elsewhere":  {Advertise: "db.example.com"},
		"certificate, no key":   {CertFile: "c"},
		"unspecified, no name":  {Host: "::", CertFile: "c", KeyFile: "k"},
		"unspecified, no cert":  {Host: "0.0.0.0", Advertise: "10.0.0.7"},
		"named host, plaintext": {Host: "db.internal"},
	} {
		a := agent.New(agent.Config{ID: "a1", Dir: t.TempDir(), Data: d, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if err := a.Run(ctx); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDatabasesAreServedOverTLS(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	for _, f := range []func() error{
		func() error { return pki.Init(dir, now) },
		func() error { return pki.Issue(dir, "data", []string{"localhost"}, now) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	trust, err := pki.ClientConfig(filepath.Join(dir, "ca.crt"), "", "")
	if err != nil {
		t.Fatal(err)
	}

	r := newRig(t, "a1", map[string]string{"0.4.2": stub(t)})
	// Restart with TLS. The advertised name differs from the address listened on, as it would
	// behind a name: the certificate is checked against the former.
	r.shutdown()
	r.data = agent.DataPath{Advertise: "localhost", CertFile: filepath.Join(dir, "data.crt"), KeyFile: filepath.Join(dir, "data.key"), TLS: trust}
	r.start("a1", map[string]string{"0.4.2": stub(t)})

	in := r.put("running", 1, store.DatabaseConfig{})
	// A size is measured, so the agent's own calls go over TLS as well.
	got := r.until(string(in.DatabaseID), "running and measured over TLS", func(i store.Instance) bool { return i.Phase == store.PhaseRunning && i.StoreBytes != nil })

	if !strings.HasPrefix(got.Addr, "https://localhost:") {
		t.Fatalf("reported address: %q", got.Addr)
	}

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: trust}, Timeout: 3 * time.Second}
	req, _ := http.NewRequest("POST", got.Addr+"/sql", nil)
	req.Header.Set("Authorization", "Bearer "+in.DataKey)

	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	if res.StatusCode != 200 {
		t.Fatalf("query over TLS: %d", res.StatusCode)
	}
}
