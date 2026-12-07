package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBlocked(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "127.8.9.10", "::1", // loopback
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "fd00:ec2::254", "fc00::1", // private
		"169.254.169.254", "169.254.0.1", "fe80::1", // link-local, cloud metadata
		"100.64.0.1", "100.127.255.255", // CGNAT
		"0.0.0.0", "0.1.2.3", "::", // unspecified, "this network"
		"224.0.0.1", "ff02::1", "255.255.255.255", "240.0.0.1", // multicast, broadcast, reserved
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1", "3fff::1", // documentation
		"5f00::1",                      // segment routing
		"198.18.0.1", "198.19.255.255", // benchmarking
		"192.0.0.1",                                                                            // IETF protocol assignments
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:100.64.0.1", "::ffff:198.18.0.1", // IPv4-mapped
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", // NAT64 of loopback, metadata
		"2002:7f00:1::1", "2002:a9fe:a9fe::1", // 6to4 of loopback, metadata
		"2001:0:4136:e378:8000:63bf:3fff:fdd2",       // Teredo
		"100::1",                                     // discard
		"::7f00:1", "::a9fe:a9fe", "::ffff:0:7f00:1", // IPv4-compatible and -translated
		"fec0::1", "192.88.99.1", "2001:10::1", // site-local, 6to4 relay, ORCHID
	} {
		if !Blocked(netip.MustParseAddr(s)) {
			t.Errorf("%s is not blocked", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111", "64:ff9b::808:808", "2002:808:808::1", "172.32.0.1", "100.128.0.1"} {
		if Blocked(netip.MustParseAddr(s)) {
			t.Errorf("%s is blocked", s)
		}
	}
	if !Blocked(netip.Addr{}) {
		t.Error("the zero address is not blocked")
	}
}

// fakeResolver answers from a map; calls counts lookups.
type fakeResolver struct {
	answers map[string][]netip.Addr
	calls   atomic.Int32
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.calls.Add(1)
	if a, ok := f.answers[host]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

func addrs(s ...string) []netip.Addr {
	out := make([]netip.Addr, len(s))
	for i, a := range s {
		out[i] = netip.MustParseAddr(a)
	}
	return out
}

func TestCheckURL(t *testing.T) {
	g := &Guard{Resolver: &fakeResolver{answers: map[string][]netip.Addr{
		"hooks.example.com": addrs("93.184.216.34"),
		"internal.example":  addrs("10.0.0.5"),
		"mixed.example":     addrs("93.184.216.34", "127.0.0.1"),
	}}}
	ctx := context.Background()
	if _, err := g.CheckURL(ctx, "https://hooks.example.com/rezify?x=1"); err != nil {
		t.Fatalf("a public https URL: %v", err)
	}
	for _, bad := range []string{
		"http://hooks.example.com/",                              // not https
		"ftp://hooks.example.com/",                               // not https
		"https://user:pw@hooks.example.com/",                     // user info
		"https:///path",                                          // no host
		"https://internal.example/",                              // resolves privately
		"https://mixed.example/",                                 // any private answer refuses
		"https://127.0.0.1/",                                     // literal loopback
		"https://[::1]:8443/",                                    // literal IPv6 loopback
		"https://169.254.169.254/latest/",                        // metadata
		"https://nowhere.example/",                               // does not resolve
		"https://hooks.example.com/" + strings.Repeat("a", 2048), // too long
		"not a url",
		"https://hooks.example.com/#frag", // fragments are never sent: refuse rather than drop
	} {
		if _, err := g.CheckURL(ctx, bad); err == nil {
			t.Errorf("%.80s was accepted", bad)
		}
	}
}

// The client resolves at dial time and refuses blocked answers, even for a name that
// was public when it was checked (DNS rebinding).
func TestClientRefusesBlockedAddressesAtDial(t *testing.T) {
	r := &fakeResolver{answers: map[string][]netip.Addr{"rebind.example": addrs("93.184.216.34")}}
	g := &Guard{Resolver: r}
	if _, err := g.CheckURL(context.Background(), "https://rebind.example/"); err != nil {
		t.Fatal(err)
	}
	r.answers["rebind.example"] = addrs("127.0.0.1") // the record changes after the check
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://rebind.example/", nil)
	_, err := g.Client().Do(req)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v; want ErrBlocked", err)
	}
	req, _ = http.NewRequestWithContext(context.Background(), http.MethodPost, "https://10.1.2.3/", nil)
	if _, err := g.Client().Do(req); !errors.Is(err, ErrBlocked) {
		t.Fatalf("a literal private address: err = %v; want ErrBlocked", err)
	}
}

// The client never follows redirects (a public endpoint could redirect to metadata), and
// ignores proxy settings that would bypass the guard.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	g := &Guard{AllowPrivate: true}
	res, err := g.Post(context.Background(), redirect.URL, nil, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != http.StatusTemporaryRedirect || hits.Load() != 0 {
		t.Fatalf("status %d, target hit %d times; want the redirect returned, not followed", res.Status, hits.Load())
	}
}

// Responses are read up to MaxBody, and slow endpoints time out.
func TestPostLimitsBodyAndTime(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 1<<20))
	}))
	defer big.Close()
	g := &Guard{AllowPrivate: true, MaxBody: 1024}
	res, err := g.Post(context.Background(), big.URL, map[string]string{"X-Test": "1"}, []byte("{}"))
	if err != nil || res.Status != 200 || len(res.Body) != 1024 {
		t.Fatalf("status %d, body %d bytes, err %v; want 200 and 1024 bytes", res.Status, len(res.Body), err)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	g = &Guard{AllowPrivate: true, Timeout: 200 * time.Millisecond}
	start := time.Now()
	if _, err := g.Post(context.Background(), slow.URL, nil, nil); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("slow endpoint: err %v after %v; want a timeout near 200ms", err, time.Since(start))
	}
}

// Without AllowPrivate, plain http is refused even when it resolves publicly.
func TestPlainHTTPNeedsAllowPrivate(t *testing.T) {
	g := &Guard{Resolver: &fakeResolver{answers: map[string][]netip.Addr{"h.example": addrs("93.184.216.34")}}}
	if _, err := g.CheckURL(context.Background(), "http://h.example/"); err == nil {
		t.Fatal("plain http accepted")
	}
	g.AllowPrivate = true
	if _, err := g.CheckURL(context.Background(), "http://127.0.0.1:8080/hook"); err != nil {
		t.Fatalf("with AllowPrivate: %v", err)
	}
}

// The client must never use a proxy: one from the environment would carry requests past
// the guard's dialer. (Go caches proxy settings and skips them for localhost, so this
// is checked on the transport rather than end to end.)
func TestClientUsesNoProxy(t *testing.T) {
	tr, ok := (&Guard{}).Client().Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || tr.DialContext == nil || tr.DialTLSContext != nil {
		t.Fatalf("transport %+v; want no proxy, the guard's dialer, and no other dialer", tr)
	}
}

// One Guard keeps one client, so connections are reused instead of each request
// leaving an idle connection (and its goroutines) behind.
func TestGuardReusesItsClient(t *testing.T) {
	g := &Guard{AllowPrivate: true}
	if a, b := g.Client(), g.Client(); a != b {
		t.Fatal("Client returns a new client per call")
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	var conns atomic.Int32
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	for range 50 {
		if _, err := g.Post(context.Background(), srv.URL, nil, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	if n := conns.Load(); n > 2 {
		t.Fatalf("%d connections for 50 sequential posts; want them reused", n)
	}
}
