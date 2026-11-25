package clientip

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func mustTrusted(t *testing.T, s string) []netip.Prefix {
	t.Helper()
	p, err := ParseTrusted(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseTrusted(t *testing.T) {
	p := mustTrusted(t, " 10.0.0.0/8, 192.168.1.5 ,fd00::/8,::ffff:172.16.0.1, ::ffff:10.20.0.0/112")
	want := []string{"10.0.0.0/8", "192.168.1.5/32", "fd00::/8", "172.16.0.1/32", "10.20.0.0/16"}
	if len(p) != len(want) {
		t.Fatalf("got %v", p)
	}
	for i := range want {
		if p[i].String() != want[i] {
			t.Errorf("entry %d = %v, want %v", i, p[i], want[i])
		}
	}
	for _, bad := range []string{
		"0.0.0.0/0", "::/0", "0.0.0.0/1,128.0.0.0/1", "::/1", "8000::/1", "10.0.0.0/7",
		"::ffff:0.0.0.0/96", "::ffff:0:0/95",
		"10.0.0.0/8,nonsense", "10.0.0.300", "fe80::1%eth0", "10.0.0.0/33",
	} {
		if _, err := ParseTrusted(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestResolve(t *testing.T) {
	r := New(mustTrusted(t, "10.0.0.0/8,2001:db8:ffff::/48"))
	cases := []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"direct client, header ignored", "203.0.113.9:5000", []string{"1.2.3.4"}, "203.0.113.9"},
		{"through one trusted proxy", "10.0.0.2:443", []string{"198.51.100.7"}, "198.51.100.7"},
		{"client forging the header behind a proxy", "10.0.0.2:443", []string{"1.1.1.1, 198.51.100.7"}, "198.51.100.7"},
		{"through a chain of trusted proxies", "10.0.0.2:443", []string{"198.51.100.7, 10.1.1.1, 10.2.2.2"}, "198.51.100.7"},
		{"several headers read as one list", "10.0.0.2:443", []string{"1.1.1.1", "198.51.100.7, 10.1.1.1"}, "198.51.100.7"},
		{"garbage passed on by a trusted proxy", "10.0.0.2:443", []string{"198.51.100.7, nonsense, 10.1.1.1"}, "10.1.1.1"},
		{"garbage straight from the proxy", "10.0.0.2:443", []string{"nonsense"}, "10.0.0.2"},
		{"no header behind a proxy", "10.0.0.2:443", nil, "10.0.0.2"},
		{"only proxies in the header", "10.0.0.2:443", []string{"10.9.9.9, 10.1.1.1"}, "10.9.9.9"},
		{"entries with ports", "10.0.0.2:443", []string{"198.51.100.7:1234, [2001:db8::1]:80"}, "2001:db8::1"},
		{"IPv4-mapped peer is a trusted IPv4 proxy", "[::ffff:10.0.0.2]:443", []string{"198.51.100.7"}, "198.51.100.7"},
		{"IPv6 proxy", "[2001:db8:ffff::1]:443", []string{"2001:db8:1::5"}, "2001:db8:1::5"},
		{"unreadable peer", "garbage", nil, "invalid IP"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = c.remote
			for _, v := range c.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			if got := r.Resolve(req).String(); got != c.want {
				t.Fatalf("Resolve = %s, want %s", got, c.want)
			}
		})
	}
}

func TestResolveWithoutTrustedProxiesIgnoresHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.2:443"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := New(nil).Resolve(req).String(); got != "10.0.0.2" {
		t.Fatalf("Resolve = %s", got)
	}
}

func TestResolveBoundsHops(t *testing.T) {
	r := New(mustTrusted(t, "10.0.0.0/8"))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.2:443"
	req.Header.Set("X-Forwarded-For", "198.51.100.7,"+strings.Repeat("10.0.0.1,", 100)+"10.0.0.1")
	if got := r.Resolve(req).String(); got != "10.0.0.1" {
		t.Fatalf("Resolve = %s; a chain longer than maxHops must stop at a proxy, not reach the client", got)
	}
}

func TestMiddleware(t *testing.T) {
	var got netip.Addr
	h := New(nil).Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = From(r.Context()) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got.String() != "203.0.113.9" {
		t.Fatalf("From = %v", got)
	}
}

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9":          "203.0.113.9",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
	} {
		if got := Key(netip.MustParseAddr(in)); got != want {
			t.Errorf("Key(%s) = %s, want %s", in, got, want)
		}
	}
	if Key(netip.Addr{}) != "unknown" {
		t.Error("invalid address not keyed as unknown")
	}
}

func TestMappedRangeMatchesIPv4Peers(t *testing.T) {
	r := New(mustTrusted(t, "::ffff:10.0.0.0/104"))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:443"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	if got := r.Resolve(req).String(); got != "198.51.100.7" {
		t.Fatalf("Resolve = %s; a proxy inside a mapped range must be trusted", got)
	}
}
