// Package unifiedpush sends to UnifiedPush push servers, which de-Googled Android phones
// use instead of FCM. UnifiedPush servers speak Web Push (RFC 8030, encrypted with RFC
// 8291, VAPID per RFC 8292), so the Web Push sender does the sending; this package
// decides where it may send.
//
// The app chooses its push server, so a device token names a URL Rezify's servers will
// POST to: the one place a registered device could point them at an address of its
// choosing. So Rezify sends only to push servers an admin has reviewed and allowed (an
// empty list means UnifiedPush is off), over https, never following redirects, and only
// to public addresses, checked on the address actually dialled.
package unifiedpush

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
)

// MaxEndpoint is the UnifiedPush specification's limit on an endpoint.
const MaxEndpoint = 1000

// Normalize checks a token against the allowed push servers and returns it in one
// canonical form. The token is the endpoint and keys, as a web push subscription.
func Normalize(token string, hosts []string) (string, error) {
	return webpush.NormalizeFor(token, exact(hosts), MaxEndpoint)
}

// exact keeps exact host entries only: Web Push reads "*." as any one label. A nil list
// becomes an empty one, so it means none allowed, never the browsers' push services.
func exact(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if !strings.HasPrefix(h, "*.") {
			out = append(out, h)
		}
	}
	return out
}

// Options configures the sender.
type Options struct {
	Hosts  func() ([]string, bool) // the allowed push servers, read at each send; false: not known yet
	Client *http.Client            // tests only: nil is Client(), which dials only public addresses
	Now    func() time.Time
}

// New returns a factory for UnifiedPush senders; the credential is a VAPID key, as for
// Web Push.
func New(o Options) provider.Factory {
	if o.Client == nil {
		o.Client = Client()
	}
	hosts := func() ([]string, bool) {
		if o.Hosts == nil {
			return []string{}, true
		}
		h, known := o.Hosts()
		return exact(h), known
	}
	// One push server's Retry-After must not hold back other servers' devices in a job.
	return webpush.New(webpush.Options{Hosts: hosts, Client: o.Client, Now: o.Now, MaxRetryAfter: time.Minute})
}

// blocked are ranges that are not reachable public hosts, beyond what netip already
// knows (private, loopback, link-local, multicast, unspecified).
var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),  // documentation
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),  // reserved, and broadcast
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64: may embed an internal IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),        // discard
	netip.MustParsePrefix("2001::/23"),       // IETF protocol assignments, Teredo
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4: embeds an IPv4 address
	netip.MustParsePrefix("fec0::/10"),       // site-local
	netip.MustParsePrefix("::/96"),           // IPv4-compatible: a translator may map it to IPv4
	netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated (SIIT)
	netip.MustParsePrefix("3fff::/20"),       // documentation (RFC 9637)
	netip.MustParsePrefix("5f00::/16"),       // segment routing SIDs
}

// Public reports whether a is a public unicast address.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() ||
		a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// control refuses a connection to anything but a public address. It runs on the
// address being dialled, after DNS, so a name that resolves differently later is still
// checked.
func control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return provider.ErrRefusedAddress
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !Public(a) {
		return provider.ErrRefusedAddress
	}
	return nil
}

// Client is the HTTP client for push servers: it dials only public addresses, uses no
// proxy (a proxy would dial in its place, unchecked), and never follows a redirect.
func Client() *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, Control: control}
	t := &http.Transport{
		Proxy:                 nil,
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	}
	return &http.Client{Transport: t, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}
