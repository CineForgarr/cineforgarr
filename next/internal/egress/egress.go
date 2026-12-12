// Package egress builds the only HTTP transports live provider adapters may
// use. Destinations come from the owner's configuration file, never from API
// input, and every connection is checked again at dial time so DNS rebinding,
// redirects or environment proxies cannot widen what an adapter can reach.
package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// Host is one allowlisted destination. Plain HTTP is accepted only for a host
// explicitly marked PrivateHTTP, and such a host must resolve exclusively to
// loopback, private (RFC 1918/ULA) or tailnet (100.64.0.0/10) addresses so
// credentials sent in clear text never leave the owner's network.
type Host struct {
	Name        string `json:"host"`
	Port        int    `json:"port,omitempty"`
	PrivateHTTP bool   `json:"private_http,omitempty"`
}

type Policy struct {
	hosts    map[string]Host
	resolver *net.Resolver
	dialer   net.Dialer
	// lookup is replaceable in tests; production uses the system resolver.
	lookup func(context.Context, string) ([]netip.Addr, error)
}

var (
	ErrNotAllowed  = errors.New("destination is not on the configured egress allowlist")
	ErrForbiddenIP = errors.New("destination resolved to a forbidden address")
	ErrPlainHTTP   = errors.New("plain HTTP is only permitted for private destinations marked private_http")
)

func normalHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

func New(hosts []Host) (*Policy, error) {
	p := &Policy{hosts: map[string]Host{}, resolver: net.DefaultResolver, dialer: net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}}
	for _, h := range hosts {
		name := normalHost(h.Name)
		if name == "" || strings.ContainsAny(name, "/@?#* ") || len(name) > 253 {
			return nil, fmt.Errorf("invalid egress host %q", h.Name)
		}
		if h.Port < 0 || h.Port > 65535 {
			return nil, fmt.Errorf("invalid egress port for %s", name)
		}
		if ip, err := netip.ParseAddr(name); err == nil && forbidden(ip) {
			return nil, fmt.Errorf("egress host %s is a forbidden address", name)
		}
		h.Name = name
		p.hosts[key(name, h.Port)] = h
	}
	p.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return p.resolver.LookupNetIP(ctx, "ip", host)
	}
	return p, nil
}

func key(host string, port int) string { return fmt.Sprintf("%s|%d", host, port) }

// match returns the allowlist entry for host:port, preferring an exact port.
func (p *Policy) match(host string, port int) (Host, bool) {
	if p == nil {
		return Host{}, false
	}
	host = normalHost(host)
	if h, ok := p.hosts[key(host, port)]; ok {
		return h, true
	}
	h, ok := p.hosts[key(host, 0)]
	return h, ok
}

func defaultPort(scheme string) int {
	if scheme == "http" {
		return 80
	}
	return 443
}

func portOf(u *url.URL) int {
	if s := u.Port(); s != "" {
		var n int
		_, _ = fmt.Sscanf(s, "%d", &n)
		return n
	}
	return defaultPort(u.Scheme)
}

// Check validates a configured endpoint before any client is built. It does
// not resolve DNS; the dialer enforces address rules for every connection.
func (p *Policy) Check(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return ErrNotAllowed
	}
	h, ok := p.match(u.Hostname(), portOf(u))
	if !ok {
		return ErrNotAllowed
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if !h.PrivateHTTP {
			return ErrPlainHTTP
		}
		return nil
	default:
		return ErrNotAllowed
	}
}

// AllowsPlainHTTP reports whether an adapter may accept an http:// endpoint
// for this destination. The dialer still refuses public addresses.
func (p *Policy) AllowsPlainHTTP(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" {
		return false
	}
	h, ok := p.match(u.Hostname(), portOf(u))
	return ok && h.PrivateHTTP
}

// forbidden addresses are never dialed, whatever the allowlist says: they
// include cloud metadata (169.254.169.254) and other link-local services.
func forbidden(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsValid() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

var tailnet = netip.MustParsePrefix("100.64.0.0/10")

func privateNetwork(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || tailnet.Contains(ip)
}

func (p *Policy) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrNotAllowed
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		return nil, ErrNotAllowed
	}
	entry, ok := p.match(host, port)
	if !ok {
		return nil, ErrNotAllowed
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else if addrs, err = p.lookup(ctx, normalHost(host)); err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: %w", normalHost(host), errors.Join(err, errors.New("no addresses")))
	}
	for _, ip := range addrs {
		if forbidden(ip) {
			return nil, ErrForbiddenIP
		}
		// The transport marks plain-text dials; a private_http host must not
		// silently resolve to a public address.
		if entry.PrivateHTTP && plainText(ctx) && !privateNetwork(ip) {
			return nil, ErrPlainHTTP
		}
	}
	var last error
	for _, ip := range addrs {
		conn, err := p.dialer.DialContext(ctx, network, netip.AddrPortFrom(ip, uint16(port)).String())
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

type plainKey struct{}

func plainText(ctx context.Context) bool { v, _ := ctx.Value(plainKey{}).(bool); return v }

type marker struct{ base http.RoundTripper }

func (m marker) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme == "http" {
		r = r.WithContext(context.WithValue(r.Context(), plainKey{}, true))
	}
	return m.base.RoundTrip(r)
}

// Client returns an HTTP client bound to the policy: no proxy, no redirects,
// bounded connection reuse and the given overall timeout.
func (p *Policy) Client(timeout time.Duration) *http.Client {
	t := &http.Transport{
		Proxy:                 nil,
		DialContext:           p.dial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{Transport: marker{t}, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
