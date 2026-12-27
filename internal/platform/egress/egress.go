// Package egress is the only way Sauti code makes outbound HTTP requests.
// Every request's host is checked against an explicit allowlist before a
// connection is attempted (hard constraint 1; spec §7.8). In production
// nftables default-deny enforces the same rule a second time.
package egress

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrDenied reports a request to a host outside the allowlist.
var ErrDenied = errors.New("egress: host not in allowlist")

// BaseURL parses the base URL of a service that Sauti sends credentials or
// numbers to. Plain http is refused except to this machine: the network
// between would read them (F-64, F-65).
func BaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("egress: the base URL must be https://host[:port]")
	}
	if u.Scheme == "http" && !Loopback(u) {
		return nil, fmt.Errorf("egress: refusing plain http to %s: use https, or a loopback address", u.Hostname())
	}
	return u, nil
}

// Loopback reports whether u is on this machine.
func Loopback(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

type guard struct {
	allow map[string]bool
	next  http.RoundTripper
}

func (g *guard) RoundTrip(req *http.Request) (*http.Response, error) {
	host := strings.ToLower(req.URL.Hostname())
	if !g.allow[host] {
		return nil, fmt.Errorf("%w: %s", ErrDenied, host)
	}
	return g.next.RoundTrip(req)
}

// DefaultTimeout applies when a caller passes a non-positive timeout: every
// external call has a deadline (spec §7.5).
const DefaultTimeout = 10 * time.Second

// NewClient returns an *http.Client that refuses every host not in allow.
// Redirects are re-checked hop by hop because each hop passes through the
// guarded transport.
func NewClient(allow []string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil // a proxy would hide the real destination from the guard
	return NewClientWithTransport(allow, timeout, base)
}

// Guard refuses every host not in allow, then delegates to next.
// Callers that need a custom TLS transport still go through this allowlist.
func Guard(allow []string, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		base := http.DefaultTransport.(*http.Transport).Clone()
		base.Proxy = nil
		next = base
	}
	set := make(map[string]bool, len(allow))
	for _, h := range allow {
		set[strings.ToLower(strings.TrimSpace(h))] = true
	}
	return &guard{allow: set, next: next}
}

// NewClientWithTransport is NewClient with a caller-supplied transport, still
// wrapped by the host allowlist.
func NewClientWithTransport(allow []string, timeout time.Duration, next http.RoundTripper) *http.Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: Guard(allow, next),
	}
}
