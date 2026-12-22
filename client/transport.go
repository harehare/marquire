package client

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// newHTTPClient follows no redirect: the service sends none, and following one could carry the
// token to another host or off TLS.
func newHTTPClient() *http.Client {
	return &http.Client{Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// send does a request. A transfer, whose body may take any time to move, is bounded only by the
// request's context.
func (c *Client) send(req *http.Request, transfer bool) (*http.Response, error) {
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}

	// A caller that brings its own transport decides where the bytes go.
	if req.URL.Scheme == "http" && hc.Transport == nil && !c.AllowPlaintext && !loopback(req.URL.Hostname()) {
		return nil, fmt.Errorf("refusing to send credentials unencrypted to %s: use https", req.URL.Host)
	}

	if transfer && hc.Timeout == requestTimeout {
		long := *hc
		long.Timeout = 0
		hc = &long
	}

	return hc.Do(req)
}

func loopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}
