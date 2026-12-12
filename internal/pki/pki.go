// Package pki is a small certificate authority for the link between the control plane and its
// agents: one CA, a server certificate for the control plane, and one client certificate per
// agent. It is enough for mutual TLS on a private network; it is not a general PKI (no
// revocation lists: remove the agent's trust by issuing from a new CA, or by firewalling).
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const (
	caFile   = "ca.crt"
	caKey    = "ca.key"
	caLife   = 5 * 365 * 24 * time.Hour
	leafLife = 365 * 24 * time.Hour
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// Init creates a CA in dir. It refuses to overwrite one.
func Init(dir string, now time.Time) error {
	if _, err := os.Stat(filepath.Join(dir, caKey)); err == nil {
		return fmt.Errorf("%s already holds a CA; remove it first if you mean to replace it (every certificate it issued stops working)", dir)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "marquire CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(caLife),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}

	if err := writePEM(filepath.Join(dir, caKey), "EC PRIVATE KEY", mustKey(key), 0o600); err != nil {
		return err
	}

	return writePEM(filepath.Join(dir, caFile), "CERTIFICATE", der, 0o644)
}

// Issue writes <name>.crt and <name>.key into dir, signed by the CA there. A server certificate
// (hosts non-empty) is valid for those DNS names and IP addresses; otherwise it is an agent's
// client certificate whose common name is name.
func Issue(dir, name string, hosts []string, now time.Time) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("name %q must be lowercase letters, digits, '.' and '-'", name)
	}

	ca, caPriv, err := loadCA(dir)
	if err != nil {
		return err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}

	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: name},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(leafLife),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	if len(hosts) > 0 {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}

		for _, h := range hosts {
			if ip := net.ParseIP(h); ip != nil {
				tpl.IPAddresses = append(tpl.IPAddresses, ip)
			} else {
				tpl.DNSNames = append(tpl.DNSNames, h)
			}
		}
	} else {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}

	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caPriv)
	if err != nil {
		return err
	}

	if err := writePEM(filepath.Join(dir, name+".key"), "EC PRIVATE KEY", mustKey(key), 0o600); err != nil {
		return err
	}

	return writePEM(filepath.Join(dir, name+".crt"), "CERTIFICATE", der, 0o644)
}

// ServerConfig is the control plane's TLS setup. With a clientCA, clients that present a
// certificate must present one that chains to it; whether a request *needs* one is decided per
// route (see VerifiedPeer), so browsers and API clients keep working.
func ServerConfig(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}

	if clientCAFile != "" {
		pool, err := poolFrom(clientCAFile)
		if err != nil {
			return nil, err
		}
		cfg.ClientCAs, cfg.ClientAuth = pool, tls.VerifyClientCertIfGiven
	}

	return cfg, nil
}

// ClientConfig is an agent's TLS setup: it trusts only caFile for the server, and presents its
// own certificate when certFile is given.
func ClientConfig(caFile, certFile, keyFile string) (*tls.Config, error) {
	pool, err := poolFrom(caFile)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}

	if certFile != "" {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{cert}
	}

	return cfg, nil
}

// VerifiedPeer returns the common name of the client certificate that the TLS layer verified,
// or false if the connection has none.
func VerifiedPeer(cs *tls.ConnectionState) (string, bool) {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return "", false
	}

	return cs.VerifiedChains[0][0].Subject.CommonName, true
}

func poolFrom(file string) (*x509.CertPool, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("%s holds no certificate", file)
	}

	return pool, nil
}

func loadCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, err := os.ReadFile(filepath.Join(dir, caFile))
	if err != nil {
		return nil, nil, fmt.Errorf("no CA in %s (run `marquire pki init`): %w", dir, err)
	}

	kb, err := os.ReadFile(filepath.Join(dir, caKey))
	if err != nil {
		return nil, nil, err
	}
	cp, _ := pem.Decode(cb)

	kp, _ := pem.Decode(kb)
	if cp == nil || kp == nil {
		return nil, nil, errors.New("CA files are not PEM")
	}

	cert, err := x509.ParseCertificate(cp.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, err := x509.ParseECPrivateKey(kp.Bytes)

	return cert, key, err
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err)
	}

	return n
}

func mustKey(k *ecdsa.PrivateKey) []byte {
	b, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		panic(err)
	}

	return b
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}
