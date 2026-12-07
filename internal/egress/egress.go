// Package egress guards outbound requests to URLs that come from users, such as webhook
// endpoints (spec 9.7). It refuses addresses inside the install's network or the
// cloud's (loopback, private, link-local and metadata, CGNAT and the like), resolves a
// name once per connection and connects to the address it checked, so a DNS record
// that changes after the check (rebinding) gains nothing. It never follows redirects and
// ignores proxy settings, which would bypass the check.
package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrBlocked means the URL's host is, or resolves to, an address the guard refuses.
var ErrBlocked = errors.New("egress: address not allowed")

// MaxURL bounds a URL's length.
const MaxURL = 2048

// blockedPrefixes are refused besides what netip classifies (loopback, private,
// link-local, multicast, unspecified).
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, and broadcast
	netip.MustParsePrefix("100::/64"),        // discard
	netip.MustParsePrefix("2001::/32"),       // Teredo: tunnels to any IPv4 address
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 relay anycast
	netip.MustParsePrefix("::/96"),           // IPv4-compatible (deprecated): may route to IPv4
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated (SIIT)
	netip.MustParsePrefix("fec0::/10"),       // site-local (deprecated)
	netip.MustParsePrefix("2001:10::/28"),    // ORCHID
	netip.MustParsePrefix("3fff::/20"),       // documentation (RFC 9637)
	netip.MustParsePrefix("5f00::/16"),       // segment routing SIDs
}

var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	nat64Loc  = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// Blocked reports whether a may not be connected to. IPv6 forms that carry an IPv4
// address (mapped, NAT64, 6to4) are judged by that address.
func Blocked(a netip.Addr) bool {
	if !a.IsValid() {
		return true
	}
	a = a.Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(a) {
			return true
		}
	}
	if a.Is6() {
		b := a.As16()
		switch {
		case nat64.Contains(a):
			return Blocked(netip.AddrFrom4([4]byte(b[12:16])))
		case nat64Loc.Contains(a):
			return true // local-use NAT64 maps to whatever the operator chose
		case sixToFour.Contains(a):
			return Blocked(netip.AddrFrom4([4]byte(b[2:6])))
		}
	}
	return false
}

// Resolver looks up a host's addresses; *net.Resolver is one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Guard checks URLs and sends requests to them. Zero values take the defaults shown.
type Guard struct {
	// AllowPrivate allows plain http and every address: for local development and tests
	// only (REZIFY_WEBHOOK_ALLOW_PRIVATE).
	AllowPrivate bool
	Resolver     Resolver      // net.DefaultResolver
	Timeout      time.Duration // 10s for a whole request, the response body included
	MaxBody      int64         // 64 KB of a response is read; the rest is dropped

	once   sync.Once
	client *http.Client // one per Guard, so connections are reused
}

// checkTimeout bounds the lookup CheckURL makes while a caller waits.
const checkTimeout = 5 * time.Second

func (g *Guard) resolver() Resolver {
	if g.Resolver == nil {
		return net.DefaultResolver
	}
	return g.Resolver
}

// CheckURL parses raw and refuses what the guard would never send to: anything but
// https (http too with AllowPrivate), user info, fragments, an overlong URL, and a host
// that is or resolves to a blocked address. Checked again at every connection.
func (g *Guard) CheckURL(ctx context.Context, raw string) (*url.URL, error) {
	if len(raw) > MaxURL {
		return nil, fmt.Errorf("egress: a URL must be at most %d bytes", MaxURL)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || !u.IsAbs() {
		return nil, errors.New("egress: not an absolute URL")
	}
	if u.Scheme != "https" && (!g.AllowPrivate || u.Scheme != "http") {
		return nil, errors.New("egress: the URL must use https")
	}
	if u.User != nil {
		return nil, errors.New("egress: the URL must not contain a user name or password")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, errors.New("egress: the URL must not contain a fragment")
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if _, err := g.addresses(ctx, u.Hostname()); err != nil {
		return nil, err
	}
	return u, nil
}

// addresses resolves host and refuses it if any answer is blocked: a name that mixes
// public and private answers is not one to trust.
func (g *Guard) addresses(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		if !g.AllowPrivate && Blocked(a) {
			return nil, ErrBlocked
		}
		return []netip.Addr{a}, nil
	}
	as, err := g.resolver().LookupNetIP(ctx, "ip", host)
	if err != nil || len(as) == 0 {
		return nil, fmt.Errorf("egress: %s does not resolve", host)
	}
	if !g.AllowPrivate {
		for _, a := range as {
			if Blocked(a) {
				return nil, ErrBlocked
			}
		}
	}
	return as, nil
}

// dial resolves once and connects to a checked address.
func (g *Guard) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	as, err := g.addresses(ctx, host)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	var last error
	for _, a := range as {
		c, err := d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// Client returns the guard's HTTP client, made once: it connects only through the
// guard, follows no redirect and uses no proxy. Connections are kept per scheme, host
// and port, so reuse never carries a request to another host.
func (g *Guard) Client() *http.Client {
	g.once.Do(func() { g.client = g.newClient() })
	return g.client
}

func (g *Guard) newClient() *http.Client {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         g.dial,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: timeout,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Response is what Post returns of an answer: its status and the start of its body.
type Response struct {
	Status int
	Body   []byte
}

// Post sends body as JSON to rawURL with the given headers. A non-2xx status is not an
// error; failing to connect or to read in time is.
func (g *Guard) Post(ctx context.Context, rawURL string, headers map[string]string, body []byte) (Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader(string(body)))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Rezify-Webhooks/1")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := g.Client().Do(req)
	if err != nil {
		return Response{}, err
	}
	defer res.Body.Close() //nolint:errcheck // read only
	limit := g.MaxBody
	if limit <= 0 {
		limit = 64 << 10
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit))
	return Response{Status: res.StatusCode, Body: b}, err
}
