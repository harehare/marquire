package handler

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientIPTrustsForwardedForOnlyFromProxies(t *testing.T) {
	s := &Server{cfg: Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}}

	cases := []struct{ name, peer, xff, want string }{
		{"direct client ignores the header", "203.0.113.9:1234", "1.2.3.4", "203.0.113.9"},
		{"proxy forwards the client", "10.0.0.2:80", "198.51.100.7", "198.51.100.7"},
		{"forged leading entry is skipped", "10.0.0.2:80", "1.2.3.4, 198.51.100.7", "198.51.100.7"},
		{"chain of proxies", "10.0.0.2:80", "198.51.100.7, 10.0.0.3", "198.51.100.7"},
		{"garbage falls back to the peer", "10.0.0.2:80", "nonsense", "10.0.0.2"},
		{"no header", "10.0.0.2:80", "", "10.0.0.2"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)

		r.RemoteAddr = c.peer
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}

		if got := clientIP(s.withClientIP(r)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
