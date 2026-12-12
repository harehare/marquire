package app

import (
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/acme/autocert"
)

// publicTLS checks the settings for serving a domain with a certificate the server gets itself,
// and returns what gets and renews it (ADR-0037).
func publicTLS(s *Settings) (*autocert.Manager, error) {
	d := strings.ToLower(s.TLSDomain)
	if d == "" {
		return nil, nil
	}

	if !strings.Contains(d, ".") || strings.ContainsAny(d, ":/ *") {
		return nil, errors.New("tls-domain must be a host name, such as marquire.example.com")
	}

	if s.TLSCert != "" || s.TLSKey != "" || s.AgentClientCA != "" {
		return nil, errors.New("tls-domain cannot be combined with tls-cert, tls-key or agent-client-ca")
	}

	if s.PublicURL == "" {
		s.PublicURL = "https://" + d
	}

	return &autocert.Manager{Prompt: autocert.AcceptTOS, HostPolicy: autocert.HostWhitelist(d), Cache: autocert.DirCache(filepath.Join(s.DataDir, "certs"))}, nil
}
