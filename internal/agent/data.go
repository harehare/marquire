//go:build unix

package agent

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
)

// DataPath is where the control plane's gateway reaches this agent's databases. The zero value
// keeps mq-db on the loopback address without TLS, which only a gateway on the same host can use.
type DataPath struct {
	// Host is what mq-db listens on (default 127.0.0.1). Each database takes a free port.
	Host string
	// Advertise is the name or address the gateway uses (default Host). It must be in the
	// certificate. Needed when Host is unspecified, such as 0.0.0.0.
	Advertise string
	// CertFile and KeyFile make mq-db serve TLS. Both are required off the loopback address,
	// since the gateway sends the database's key with every query.
	CertFile, KeyFile string
	// TLS is how the agent verifies its own mq-db; nil trusts the system's authorities.
	TLS *tls.Config
}

const loopback = "127.0.0.1"

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

func isUnspecified(host string) bool {
	ip := net.ParseIP(host)

	return ip != nil && ip.IsUnspecified()
}

func (d DataPath) host() string {
	if d.Host == "" {
		return loopback
	}

	return d.Host
}

func (d DataPath) advertise() string {
	if d.Advertise == "" {
		return d.host()
	}

	return d.Advertise
}

func (d DataPath) secure() bool { return d.CertFile != "" }

func (d DataPath) check() error {
	switch {
	case (d.CertFile == "") != (d.KeyFile == ""):
		return errors.New("the data certificate and its key must be given together")
	case isUnspecified(d.advertise()):
		return fmt.Errorf("databases listen on %s: say which address the gateway should use", d.host())
	case !d.secure() && (!isLoopback(d.host()) || !isLoopback(d.advertise())):
		return errors.New("databases reachable from other hosts need TLS: give a data certificate and key")
	}

	return nil
}

// clientTLS is how the agent dials its own servers; nil for plain text.
func (d DataPath) clientTLS() *tls.Config {
	if !d.secure() {
		return nil
	}

	cfg := &tls.Config{MinVersion: tls.VersionTLS13}
	if d.TLS != nil {
		cfg = d.TLS.Clone()
	}
	// The certificate names the address the gateway uses, not the one dialled here.
	cfg.ServerName = d.advertise()

	return cfg
}

func newDataTransport(d DataPath) http.RoundTripper {
	cfg := d.clientTLS()
	if cfg == nil {
		return http.DefaultTransport
	}

	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig, t.Proxy = cfg, nil

	return t
}

// endpoints turns the address a server says it listens on into the one the agent dials and the one
// it reports to the control plane.
func (d DataPath) endpoints(listening string) (local, reported string, err error) {
	host, port, err := net.SplitHostPort(listening)
	if err != nil {
		return "", "", fmt.Errorf("the database reports an unusable address %q: %w", listening, err)
	}

	if isUnspecified(host) {
		host = loopback
	}

	if !d.secure() {
		return net.JoinHostPort(host, port), net.JoinHostPort(host, port), nil
	}

	return net.JoinHostPort(host, port), "https://" + net.JoinHostPort(d.advertise(), port), nil
}

// absData resolves the certificate paths: servers run in other directories.
func absData(d DataPath) DataPath {
	for _, p := range []*string{&d.CertFile, &d.KeyFile} {
		if *p == "" {
			continue
		}

		if abs, err := filepath.Abs(*p); err == nil {
			*p = abs
		}
	}

	return d
}
