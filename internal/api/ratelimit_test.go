package api_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/clientip"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/ratelimit"
)

// slow allows a burst and then nothing for the rest of the test.
func slow(burst int) ratelimit.Limit {
	l := ratelimit.Limit{Rate: 0.001, Burst: burst}
	if !l.Valid() { // an invalid limit is switched off, which would make a test pass vacuously
		panic("slow: burst too large for a valid limit")
	}
	return l
}

func do(t *testing.T, method, url, key string, hdr map[string]string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func wantTooMany(t *testing.T, call func() (int, http.Header, string)) {
	t.Helper()
	code, h, body := call()
	if code != http.StatusTooManyRequests {
		t.Fatalf("status %d %s, want 429", code, body)
	}
	if n, err := strconv.Atoi(h.Get("Retry-After")); err != nil || n < 1 {
		t.Fatalf("Retry-After = %q, want whole seconds >= 1", h.Get("Retry-After"))
	}
}

func TestPerKeyLimitOverREST(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerKey: slow(2)})
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	other := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	for i := range 2 {
		if code, _, body := do(t, http.MethodPut, f.subURL(f.dev, "u"), k, nil); code != 200 {
			t.Fatalf("call %d: %d %s", i+1, code, body)
		}
	}
	wantTooMany(t, func() (int, http.Header, string) { return do(t, http.MethodPut, f.subURL(f.dev, "u"), k, nil) })
	if code, _, body := do(t, http.MethodPut, f.subURL(f.dev, "u"), other, nil); code != 200 {
		t.Fatalf("another key limited by the first key's traffic: %d %s", code, body)
	}
}

func TestPerKeyLimitOverGRPC(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerKey: slow(1)})
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	client := rezifyv1connect.NewSubscriberServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: &http.Transport{Protocols: p}}, f.url, connecthttp.WithGRPC())))
	req := &rezifyv1.UpsertSubscriberRequest{EnvironmentId: f.dev.String(), ExternalId: "g"}
	var err error
	var info *connect.CallInfo
	for range 2 {
		var ctx context.Context
		ctx, info = connect.NewClientContext(context.Background())
		info.RequestHeader().Set("Authorization", "Bearer "+k)
		_, err = client.UpsertSubscriber(ctx, req)
	}
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeResourceExhausted {
		t.Fatalf("second gRPC call: %v, want ResourceExhausted", err)
	}
	if n, perr := strconv.Atoi(info.ResponseHeader().Get("Retry-After")); perr != nil || n < 1 {
		t.Fatalf("gRPC Retry-After = %q", info.ResponseHeader().Get("Retry-After"))
	}
}

func TestPerIPLimitAppliesBeforeAuthentication(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerIP: slow(2)})
	for range 2 {
		if code, _, _ := do(t, http.MethodPut, f.subURL(f.dev, "u"), "", nil); code != 401 {
			t.Fatalf("status %d, want 401 within the burst", code)
		}
	}
	wantTooMany(t, func() (int, http.Header, string) { return do(t, http.MethodPut, f.subURL(f.dev, "u"), "", nil) })
}

func TestFailedAuthenticationsAreLimited(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), AuthFailures: slow(3)})
	good := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	// Successful calls are not charged: far more than the burst still pass.
	for i := range 10 {
		if code, _, body := do(t, http.MethodPut, f.subURL(f.dev, "u"), good, nil); code != 200 {
			t.Fatalf("good call %d: %d %s", i+1, code, body)
		}
	}
	bad := "rzf_test_" + strings.Repeat("b", 43)
	for range 3 {
		if code, _, _ := do(t, http.MethodPut, f.subURL(f.dev, "u"), bad, nil); code != 401 {
			t.Fatalf("bad key within the burst: %d, want 401", code)
		}
	}
	wantTooMany(t, func() (int, http.Header, string) { return do(t, http.MethodPut, f.subURL(f.dev, "u"), bad, nil) })
	// The address is refused before authentication, so even a valid key is turned away
	// without a database lookup.
	wantTooMany(t, func() (int, http.Header, string) { return do(t, http.MethodPut, f.subURL(f.dev, "u"), good, nil) })
}

func TestTrustedProxyGivesEachClientItsOwnBucket(t *testing.T) {
	trusted, _ := clientip.ParseTrusted("127.0.0.1,::1")
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerIP: slow(1), Proxies: clientip.New(trusted)})
	for _, ip := range []string{"198.51.100.1", "198.51.100.2", "2001:db8::1"} {
		if code, _, _ := do(t, http.MethodPut, f.subURL(f.dev, "u"), "", map[string]string{"X-Forwarded-For": ip}); code != 401 {
			t.Fatalf("first call from %s: %d, want 401", ip, code)
		}
	}
	wantTooMany(t, func() (int, http.Header, string) {
		return do(t, http.MethodPut, f.subURL(f.dev, "u"), "", map[string]string{"X-Forwarded-For": "198.51.100.1"})
	})
	// Another address in the same IPv6 /64 shares that client's bucket.
	wantTooMany(t, func() (int, http.Header, string) {
		return do(t, http.MethodPut, f.subURL(f.dev, "u"), "", map[string]string{"X-Forwarded-For": "2001:db8::ffff"})
	})
}

func TestForwardedHeaderIgnoredWithoutTrustedProxies(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerIP: slow(1)})
	do(t, http.MethodPut, f.subURL(f.dev, "u"), "", map[string]string{"X-Forwarded-For": "198.51.100.1"})
	wantTooMany(t, func() (int, http.Header, string) {
		return do(t, http.MethodPut, f.subURL(f.dev, "u"), "", map[string]string{"X-Forwarded-For": "198.51.100.2"})
	})
}

type broken struct{}

func (broken) Allow(context.Context, string, ratelimit.Limit) (ratelimit.Decision, error) {
	return ratelimit.Decision{}, errors.New("boom")
}

func (broken) Peek(context.Context, string, ratelimit.Limit) (ratelimit.Decision, error) {
	return ratelimit.Decision{}, errors.New("boom")
}

func (broken) Charge(context.Context, string, ratelimit.Limit) error { return errors.New("boom") }

func TestBrokenLimiterFailsOpen(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: broken{}, PerIP: slow(1), AuthFailures: slow(1), PerKey: slow(1)})
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	for i := range 3 {
		if code, _, body := do(t, http.MethodPut, f.subURL(f.dev, "u"), k, nil); code != 200 {
			t.Fatalf("call %d with a broken limiter: %d %s", i+1, code, body)
		}
	}
}

// A client cannot escape the failed-login limit by giving the server a deadline that has
// passed before the key lookup (grpc-timeout of one nanosecond): the lookup runs on the
// server's clock and the failure is charged.
func TestClientDeadlineDoesNotEscapeFailedLoginLimit(t *testing.T) {
	f := setupWith(t, api.Options{Limiter: ratelimit.NewMemory(1000), AuthFailures: slow(3)})
	good := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	h2c := &http.Client{Transport: &http.Transport{Protocols: p}}
	url := f.url + "/" + rezifyv1connect.SubscriberServiceName + "/UpsertSubscriber"
	for i := range 10 {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(make([]byte, 5))) // one empty message
		req.Header.Set("Content-Type", "application/grpc")
		req.Header.Set("Te", "trailers")
		req.Header.Set("Grpc-Timeout", "1n")
		req.Header.Set("Authorization", "Bearer rzf_test_"+strings.Repeat(string(rune('c'+i)), 43)) // new each time: no cache hit
		resp, err := h2c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	wantTooMany(t, func() (int, http.Header, string) { return do(t, http.MethodPut, f.subURL(f.dev, "u"), good, nil) })
}

// recordingLimiter allows everything and records what the interceptor asks of it.
type recordingLimiter struct {
	mu      sync.Mutex
	charges map[string]int
	allows  map[string]int
}

func (r *recordingLimiter) Allow(_ context.Context, k string, _ ratelimit.Limit) (ratelimit.Decision, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.allows[k]++
	return ratelimit.Decision{Allowed: true}, nil
}

func (r *recordingLimiter) Peek(context.Context, string, ratelimit.Limit) (ratelimit.Decision, error) {
	return ratelimit.Decision{Allowed: true}, nil
}

func (r *recordingLimiter) Charge(_ context.Context, k string, _ ratelimit.Limit) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.charges[k]++
	return nil
}

// Every failed authentication is charged with Charge, which records it whatever the
// bucket holds; Allow would drop failures once the bucket is full, so requests that
// passed the check together would go unpaid. (That Charge records past the burst is the
// limiter contract's own test.)
func TestEveryFailedAuthenticationIsCharged(t *testing.T) {
	rec := &recordingLimiter{charges: map[string]int{}, allows: map[string]int{}}
	f := setupWith(t, api.Options{Limiter: rec, AuthFailures: slow(3)})
	good := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	for i := range 10 {
		do(t, http.MethodPut, f.subURL(f.dev, "u"), "rzf_test_"+strings.Repeat(string(rune('d'+i)), 43), nil)
	}
	do(t, http.MethodPut, f.subURL(f.dev, "u"), good, nil)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	charged, allowed := 0, 0
	for k, n := range rec.charges {
		if strings.HasPrefix(k, "authfail:") {
			charged += n
		}
	}
	for k, n := range rec.allows {
		if strings.HasPrefix(k, "authfail:") {
			allowed += n
		}
	}
	if charged != 10 || allowed != 0 {
		t.Fatalf("failed logins charged %d times and allowed %d, want 10 charges (the good one is not charged)", charged, allowed)
	}
}
