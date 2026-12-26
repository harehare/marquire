package webhook

import (
	"net/netip"
	"testing"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "169.254.169.254": false, "::ffff:10.0.0.1": false, "100.64.0.1": false,
		"192.0.0.192": false, "255.255.255.255": false, "fd00::1": false, "fec0::1": false,
		// An IPv4 address inside an IPv6 one counts as itself.
		"64:ff9b::8.8.8.8": true, "64:ff9b::169.254.169.254": false, "64:ff9b::10.0.0.1": false, "64:ff9b:1::a00:1": false,
		"2002:808:808::1": true, "2002:a9fe:a9fe::1": false, "2001:0:1::1": false,
	} {
		if got := publicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("publicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}
