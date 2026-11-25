package fakeproviders

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var validToken = strings.Repeat("ab", 32)

func newAPNsServer(t *testing.T, b Behavior) (*APNs, *httptest.Server) {
	a := NewAPNs(b)
	srv := httptest.NewUnstartedServer(a.Handler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return a, srv
}

func apnsPush(t *testing.T, srv *httptest.Server, token string, body []byte, auth bool) (result, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/3/device/"+token, bytes.NewReader(body))
	req.Header.Set("apns-topic", "com.example.app")
	req.Header.Set("apns-push-type", "alert")
	if auth {
		req.Header.Set("authorization", "bearer fake.jwt.token")
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r := read(t, resp)
	return r, r.Body
}

func TestAPNsAcceptsOverHTTP2(t *testing.T) {
	a, srv := newAPNsServer(t, Behavior{})
	resp, _ := apnsPush(t, srv, validToken, []byte(`{"aps":{"alert":"hi"}}`), true)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("apns-id") == "" {
		t.Fatalf("code = %d apns-id = %q", resp.StatusCode, resp.Header.Get("apns-id"))
	}
	if resp.ProtoMajor != 2 {
		t.Fatalf("protocol = HTTP/%d, APNs requires HTTP/2", resp.ProtoMajor)
	}
	if a.Stats().Accepted.Load() != 1 {
		t.Fatal("accepted counter not incremented")
	}
}

func TestAPNsUnregistered(t *testing.T) {
	a, srv := newAPNsServer(t, Behavior{})
	a.MarkUnregistered(validToken)
	resp, body := apnsPush(t, srv, validToken, []byte(`{"aps":{}}`), true)
	if resp.StatusCode != http.StatusGone || !strings.Contains(body, `"reason":"Unregistered"`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestAPNsErrors(t *testing.T) {
	_, srv := newAPNsServer(t, Behavior{})
	cases := []struct {
		name, token string
		body        []byte
		auth        bool
		code        int
		reason      string
	}{
		{"missing auth", validToken, []byte(`{}`), false, http.StatusForbidden, "MissingProviderToken"},
		{"bad token", "xyz", []byte(`{}`), true, http.StatusBadRequest, "BadDeviceToken"},
		{"empty payload", validToken, nil, true, http.StatusBadRequest, "PayloadEmpty"},
		{"too large", validToken, bytes.Repeat([]byte("a"), 4097), true, http.StatusRequestEntityTooLarge, "PayloadTooLarge"},
	}
	for _, c := range cases {
		resp, body := apnsPush(t, srv, c.token, c.body, c.auth)
		if resp.StatusCode != c.code || !strings.Contains(body, c.reason) {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, body)
		}
	}
}

func TestAPNsThrottle(t *testing.T) {
	_, srv := newAPNsServer(t, Behavior{RatePerSec: 1, Burst: 1})
	apnsPush(t, srv, validToken, []byte(`{}`), true)
	resp, body := apnsPush(t, srv, validToken, []byte(`{}`), true)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "TooManyRequests") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
