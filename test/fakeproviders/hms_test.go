package fakeproviders

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func newHMSServer(t *testing.T, b Behavior) (*HMS, string) {
	t.Helper()
	f := NewHMS("10001", "10001", "s3cret", b)
	srv := httptest.NewServer(f.Handler())
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func TestHMSToken(t *testing.T) {
	_, base := newHMSServer(t, Behavior{})
	for secret, want := range map[string]int{"s3cret": http.StatusOK, "wrong": http.StatusBadRequest} {
		form := url.Values{"grant_type": {"client_credentials"}, "client_id": {"10001"}, "client_secret": {secret}}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, base+"/oauth2/v3/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if r := read(t, resp); r.StatusCode != want || want == http.StatusOK && !strings.Contains(r.Body, FakeHMSAccessToken) {
			t.Fatalf("secret %q: %d %s", secret, r.StatusCode, r.Body)
		}
	}
}

func TestHMSSendAnswers(t *testing.T) {
	f, base := newHMSServer(t, Behavior{})
	f.MarkUnregistered("gone")
	send := base + "/v1/10001/messages:send"
	auth := "Bearer " + FakeHMSAccessToken
	for name, c := range map[string]struct {
		url, auth, body string
		status          int
		code            string
	}{
		"sent":        {send, auth, `{"message":{"token":["t1"],"notification":{"title":"hi"}}}`, 200, `"80000000"`},
		"gone":        {send, auth, `{"message":{"token":["gone"]}}`, 400, `"80300007"`},
		"no auth":     {send, "", `{"message":{"token":["t1"]}}`, 401, `"80200001"`},
		"other app":   {base + "/v1/999/messages:send", auth, `{"message":{"token":["t1"]}}`, 403, `"80300002"`},
		"no token":    {send, auth, `{"message":{}}`, 400, `"80100001"`},
		"empty token": {send, auth, `{"message":{"token":[""]}}`, 400, `"80100001"`},
		"not JSON":    {send, auth, `nope`, 400, `"80100003"`},
		"too big":     {send, auth, `{"message":{"token":["t1"],"data":"` + strings.Repeat("x", 5000) + `"}}`, 400, `"80300008"`},
	} {
		r, body := postJSON(t, c.url, c.auth, c.body)
		if r.StatusCode != c.status || !strings.Contains(body, c.code) {
			t.Errorf("%s: %d %s", name, r.StatusCode, body)
		}
	}
	if f.Stats().Accepted.Load() != 1 || f.Stats().Unregistered.Load() != 1 {
		t.Fatalf("stats: accepted %d, unregistered %d", f.Stats().Accepted.Load(), f.Stats().Unregistered.Load())
	}
}

func TestHMSThrottlesAndFails(t *testing.T) {
	_, base := newHMSServer(t, Behavior{FailureRate: 1})
	if r, body := postJSON(t, base+"/v1/10001/messages:send", "Bearer "+FakeHMSAccessToken, `{"message":{"token":["t"]}}`); r.StatusCode != 500 || !strings.Contains(body, "81000001") {
		t.Fatalf("failure: %d %s", r.StatusCode, body)
	}
	_, base = newHMSServer(t, Behavior{RatePerSec: 0.001, Burst: 1})
	postJSON(t, base+"/v1/10001/messages:send", "Bearer "+FakeHMSAccessToken, `{"message":{"token":["t"]}}`)
	if r, _ := postJSON(t, base+"/v1/10001/messages:send", "Bearer "+FakeHMSAccessToken, `{"message":{"token":["t"]}}`); r.StatusCode != 429 || r.Header.Get("Retry-After") != "1" {
		t.Fatalf("throttle: %d", r.StatusCode)
	}
}
