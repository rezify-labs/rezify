// Package clientip finds the address of the client behind a request. It believes
// X-Forwarded-For only from proxies the operator declared, and reads it right to left,
// so a client cannot pick its own address by sending the header itself.
package clientip

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
)

// minTrustedBits is the shortest range that may be trusted. Real proxy ranges are far
// narrower (10.0.0.0/8 and fd00::/8 are the widest private ones); anything wider, such as
// two /1 halves that together cover everything, would let anyone choose the address
// they are limited by.
const minTrustedBits = 8

// ParseTrusted reads a comma-separated list of proxy addresses or CIDR ranges.
// IPv4-mapped IPv6 forms are read as the IPv4 addresses they are, since client
// addresses are compared unmapped.
func ParseTrusted(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		var p netip.Prefix
		if strings.Contains(f, "/") {
			var err error
			if p, err = netip.ParsePrefix(f); err != nil {
				return nil, errors.New("not an IP address or CIDR range")
			}
			if p.Addr().Is4In6() {
				if p.Bits() < 96 {
					return nil, errors.New("an IPv4-mapped range must be /96 or narrower")
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
		} else {
			a, err := netip.ParseAddr(f)
			if err != nil || a.Zone() != "" {
				return nil, errors.New("not an IP address or CIDR range")
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		if p.Bits() < minTrustedBits {
			return nil, errors.New("ranges wider than /8 cannot be trusted")
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Resolver finds client addresses.
type Resolver struct{ trusted []netip.Prefix }

// New returns a resolver that believes forwarding headers only from trusted proxies.
func New(trusted []netip.Prefix) *Resolver { return &Resolver{trusted: trusted} }

func (r *Resolver) isTrusted(a netip.Addr) bool {
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// maxHops bounds how far back X-Forwarded-For is followed.
const maxHops = 32

// Resolve returns the client's address. Behind trusted proxies it is the right-most
// X-Forwarded-For entry that is not itself a trusted proxy. If a trusted proxy passed
// on an entry that is not an address, that proxy is the client: nothing before it can
// be believed. It returns the zero Addr only if the connection's own address is unreadable.
func (r *Resolver) Resolve(req *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(req.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	client := ap.Addr().Unmap().WithZone("")
	if !r.isTrusted(client) {
		return client
	}
	var hops []string
	for _, v := range req.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i, n := len(hops)-1, 0; i >= 0 && n < maxHops; i, n = i-1, n+1 {
		a, ok := parseHop(hops[i])
		if !ok {
			return client
		}
		client = a
		if !r.isTrusted(a) {
			return a
		}
	}
	return client
}

// parseHop reads one X-Forwarded-For entry: an address, optionally with a port.
func parseHop(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	a, err := netip.ParseAddr(s)
	if err != nil {
		ap, perr := netip.ParseAddrPort(s)
		if perr != nil {
			return netip.Addr{}, false
		}
		a = ap.Addr()
	}
	return a.Unmap().WithZone(""), true
}

type ctxKey struct{}

// Middleware stores the client's address in the request context for From.
func (r *Resolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), ctxKey{}, r.Resolve(req))))
	})
}

// From returns the client address Middleware stored, or the zero Addr.
func From(ctx context.Context) netip.Addr {
	a, _ := ctx.Value(ctxKey{}).(netip.Addr)
	return a
}

// Key names the bucket a client address is limited in. An IPv6 client is limited by
// its /64, the block a single subscriber is normally given, so rotating through
// addresses in it gains nothing.
// LoginKey is Key with IPv6 widened to its /48, a typical customer allocation: sign-in
// buckets must not let one holder of an IPv6 block count as thousands of addresses.
func LoginKey(a netip.Addr) string {
	if a.IsValid() && !a.Is4() {
		return netip.PrefixFrom(a, 48).Masked().String()
	}
	return Key(a)
}

func Key(a netip.Addr) string {
	switch {
	case !a.IsValid():
		return "unknown"
	case a.Is4():
		return a.String()
	default:
		return netip.PrefixFrom(a, 64).Masked().String()
	}
}
