package unifiedpush

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

var b64 = base64.RawURLEncoding

func token(t *testing.T, endpoint string) string {
	t.Helper()
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	b, _ := json.Marshal(map[string]any{"endpoint": endpoint, "keys": map[string]string{
		"p256dh": b64.EncodeToString(k.PublicKey().Bytes()), "auth": b64.EncodeToString(auth)}})
	return string(b)
}

func vapid(t *testing.T) []byte {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub, _ := k.PublicKey.ECDH()
	priv, _ := k.ECDH()
	b, _ := json.Marshal(map[string]string{"public_key": b64.EncodeToString(pub.Bytes()),
		"private_key": b64.EncodeToString(priv.Bytes()), "subject": "mailto:ops@example.com"})
	return b
}

func TestPublicAddresses(t *testing.T) {
	for addr, want := range map[string]bool{
		"1.1.1.1": true, "93.184.215.14": true, "2606:4700:4700::1111": true,
		"127.0.0.1": false, "10.0.0.1": false, "172.16.5.4": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "0.1.2.3": false,
		"224.0.0.1": false, "255.255.255.255": false, "240.0.0.1": false, "192.0.0.8": false,
		"192.0.2.1": false, "198.18.0.1": false, "198.51.100.1": false, "203.0.113.1": false,
		"::1": false, "::": false, "fc00::1": false, "fd12::1": false, "fe80::1": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "64:ff9b::7f00:1": false,
		"::ffff:100.64.0.1": false, "::ffff:192.0.2.1": false, "::ffff:1.1.1.1": true,
		"::7f00:1": false, "::a00:1": false, "::ffff:0:7f00:1": false, "3fff::1": false, "5f00::1": false,
		"2001:db8::1": false, "2002:7f00:1::": false, "2001::1": false, "fec0::1": false,
	} {
		if got := Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Public(%s) = %v, want %v", addr, got, want)
		}
	}
}

// The check happens when connecting, on the address actually dialled, so DNS that
// changes between a check and the request (rebinding) cannot reach an internal address.
func TestClientRefusesNonPublicAddresses(t *testing.T) {
	var hit atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	for _, target := range []string{srv.URL, "https://localhost:" + u.Port()} {
		resp, err := Client().Post(target, "text/plain", strings.NewReader("x"))
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, provider.ErrRefusedAddress) {
			t.Errorf("%s: err = %v, want a refused address", target, err)
		}
	}
	if hit.Load() {
		t.Fatal("a loopback server was reached")
	}
}

// A proxy from the environment would dial in Rezify's place and skip the check.
func TestClientIgnoresProxySettings(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	tr, ok := Client().Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatal("the client uses a proxy")
	}
	if Client().CheckRedirect == nil {
		t.Fatal("the client follows redirects")
	}
}

func TestNormalizeChecksTheAllowlist(t *testing.T) {
	hosts := []string{"push.example.org", "up.example.net:8443"}
	good := token(t, "https://Push.Example.Org:443/up/abcdef")
	n, err := Normalize(good, hosts)
	if err != nil || !strings.Contains(n, `"endpoint":"https://push.example.org/up/abcdef"`) {
		t.Fatalf("allowed host: %q %v", n, err)
	}
	if _, err := Normalize(token(t, "https://up.example.net:8443/x"), hosts); err != nil {
		t.Fatalf("allowed host and port: %v", err)
	}
	if _, err := Normalize(token(t, "https://fcm.googleapis.com/fcm/send/abc"), nil); err == nil {
		t.Fatal("with no list, a browser push service was accepted: none is allowed")
	}
	for name, ep := range map[string]string{
		"no allowlist":    "",
		"http":            "http://push.example.org/up/x",
		"credentials":     "https://u:p@push.example.org/up/x",
		"other host":      "https://evil.example.org/up/x",
		"subdomain":       "https://a.push.example.org/up/x",
		"other port":      "https://push.example.org:8443/x",
		"over 1000 bytes": "https://push.example.org/" + strings.Repeat("a", 1000),
		"metadata":        "https://169.254.169.254/latest",
	} {
		h := hosts
		if name == "no allowlist" {
			h, ep = nil, "https://push.example.org/up/x"
		}
		if _, err := Normalize(token(t, ep), h); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func fakeServer(t *testing.T) (*fakeproviders.WebPush, *httptest.Server, string) {
	t.Helper()
	f := fakeproviders.NewWebPush(fakeproviders.Behavior{})
	srv := httptest.NewTLSServer(f.Handler())
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return f, srv, u.Host
}

var msg = pipeline.Message{Title: "Hi", Body: "There"}

func list(h ...string) func() ([]string, bool) { return func() ([]string, bool) { return h, true } }

func TestSendsThroughAnAllowedServer(t *testing.T) {
	f, srv, host := fakeServer(t)
	s, err := New(Options{Hosts: list(host), Client: srv.Client()})(vapid(t))
	if err != nil {
		t.Fatal(err)
	}
	r := s.Send(context.Background(), provider.Target{Token: token(t, srv.URL+"/push/sub-1"), CollapseID: "n1"}, msg)
	if r.Class != provider.Sent || f.Stats().Accepted.Load() != 1 {
		t.Fatalf("send: %+v", r)
	}
}

// A push server an admin has since revoked is not sent to, and its devices are not
// deactivated: allowing it again restores them.
func TestRevokedServerIsNotSentTo(t *testing.T) {
	f, srv, host := fakeServer(t)
	var hosts atomic.Value
	hosts.Store([]string{})
	s, _ := New(Options{Hosts: func() ([]string, bool) { return hosts.Load().([]string), true }, Client: srv.Client()})(vapid(t))
	tok := token(t, srv.URL+"/push/sub-1")
	if r := s.Send(context.Background(), provider.Target{Token: tok}, msg); r.Class != provider.BadRequest || f.Stats().Accepted.Load() != 0 {
		t.Fatalf("revoked: %+v", r)
	}
	hosts.Store([]string{host})
	if r := s.Send(context.Background(), provider.Target{Token: tok}, msg); r.Class != provider.Sent {
		t.Fatalf("allowed again: %+v", r)
	}
}

// An allowed host that resolves to an internal address is refused at connect time: a
// bad request for that device, not a retry.
func TestNonPublicAddressIsABadRequest(t *testing.T) {
	f, srv, host := fakeServer(t)
	s, _ := New(Options{Hosts: list(host)})(vapid(t)) // the production client
	r := s.Send(context.Background(), provider.Target{Token: token(t, srv.URL+"/push/sub-1")}, msg)
	if r.Class != provider.BadRequest || f.Stats().Accepted.Load() != 0 {
		t.Fatalf("loopback push server: %+v", r)
	}
}

type counting struct{ n atomic.Int32 }

func (c *counting) RoundTrip(*http.Request) (*http.Response, error) {
	c.n.Add(1)
	return nil, errors.New("no network in tests")
}

// A list that reads as nil allows nothing, not the browsers' push services.
func TestNilListAllowsNothing(t *testing.T) {
	rt := &counting{}
	s, _ := New(Options{Hosts: func() ([]string, bool) { return nil, true }, Client: &http.Client{Transport: rt}})(vapid(t))
	r := s.Send(context.Background(), provider.Target{Token: token(t, "https://fcm.googleapis.com/fcm/send/abc")}, msg)
	if r.Class != provider.BadRequest || rt.n.Load() != 0 {
		t.Fatalf("nil list: %+v after %d requests", r, rt.n.Load())
	}
}

// Until the list has been read it is unknown: a send is retried, not failed.
func TestUnknownListIsRetried(t *testing.T) {
	rt := &counting{}
	s, _ := New(Options{Hosts: func() ([]string, bool) { return nil, false }, Client: &http.Client{Transport: rt}})(vapid(t))
	if r := s.Send(context.Background(), provider.Target{Token: token(t, "https://ntfy.example.org/up")}, msg); r.Class != provider.Retryable || rt.n.Load() != 0 {
		t.Fatalf("unknown list: %+v after %d requests", r, rt.n.Load())
	}
}

// A wildcard entry would match any one label; the list holds exact hosts only.
func TestWildcardEntriesMatchNothing(t *testing.T) {
	if _, err := Normalize(token(t, "https://a.example.org/up"), []string{"*.example.org"}); err == nil {
		t.Fatal("a wildcard entry matched")
	}
}

// One push server's Retry-After must not hold back devices on other servers in the same
// job for long: it is capped at a minute.
func TestRetryAfterIsCapped(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	s, _ := New(Options{Hosts: list(u.Host), Client: srv.Client()})(vapid(t))
	if r := s.Send(context.Background(), provider.Target{Token: token(t, srv.URL+"/up")}, msg); r.Class != provider.Retryable || r.RetryAfter != time.Minute {
		t.Fatalf("429 with an hour's Retry-After: %+v, want a minute", r)
	}
}
