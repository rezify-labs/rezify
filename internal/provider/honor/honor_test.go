package honor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/providertest"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

const secret = "honor-client-secret-0123456789"

func credential(s string) []byte {
	b, _ := json.Marshal(map[string]string{"app_id": "10005", "client_id": "20005", "client_secret": s})
	return b
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func fake(t *testing.T, b fakeproviders.Behavior) (*fakeproviders.Honor, string, *atomic.Int32) {
	t.Helper()
	f := fakeproviders.NewHonor("10005", "20005", secret, b)
	var mints atomic.Int32
	h := f.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/token" {
			mints.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL, &mints
}

func TestContract(t *testing.T) {
	providertest.Run(t, providertest.Harness{
		New: func(t *testing.T, b fakeproviders.Behavior) (provider.Sender, providertest.Fake) {
			f, u, _ := fake(t, b)
			s, err := New(Options{Endpoint: u, TokenURL: u + "/auth/token"})(credential(secret))
			if err != nil {
				t.Fatal(err)
			}
			return s, f
		},
		Token:   providertest.Token("honor"),
		Secrets: []string{secret, fakeproviders.FakeHonorAccessToken},
		Message: msg,
	})
}

func send(s provider.Sender, token string) provider.Result {
	return s.Send(context.Background(), provider.Target{Token: token, CollapseID: "n1"}, msg)
}

func TestTokenIsCachedAndARefusedClientAskedOnce(t *testing.T) {
	_, u, mints := fake(t, fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: u, TokenURL: u + "/auth/token"})(credential(secret))
	for range 3 {
		send(s, "t")
	}
	if mints.Load() != 1 {
		t.Fatalf("%d token requests for 3 sends, want 1", mints.Load())
	}
	_, u, mints = fake(t, fakeproviders.Behavior{})
	s, _ = New(Options{Endpoint: u, TokenURL: u + "/auth/token"})(credential("wrong"))
	for range 20 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("refused client: %+v", r)
		}
	}
	if mints.Load() != 1 {
		t.Fatalf("%d token requests for 20 sends with a refused client, want 1", mints.Load())
	}
}

type server struct {
	mints  atomic.Int32
	status atomic.Int32
	body   atomic.Value
	mu     sync.Mutex
	req    *http.Request
	sent   map[string]any
}

func answers(t *testing.T, status int, body string, now func() time.Time) (provider.Sender, *server) {
	t.Helper()
	sv := &server{}
	sv.status.Store(int32(status))
	sv.body.Store(body)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/token" {
			sv.mints.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		sv.mu.Lock()
		sv.req = r
		sv.sent = map[string]any{}
		_ = json.Unmarshal(b, &sv.sent)
		sv.mu.Unlock()
		w.WriteHeader(int(sv.status.Load()))
		_, _ = w.Write([]byte(sv.body.Load().(string)))
	}))
	t.Cleanup(srv.Close)
	s, err := New(Options{Endpoint: srv.URL, TokenURL: srv.URL + "/auth/token", Now: now})(credential(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s, sv
}

func TestAnswerClasses(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   provider.Class
	}{
		"sent":            {200, `{"code":200,"data":{"sendResult":true,"requestId":"r"}}`, provider.Sent},
		"expired token":   {200, `{"code":200,"data":{"sendResult":false,"expireTokens":["t"]}}`, provider.BadRequest}, // nothing delivered yet
		"failed token":    {200, `{"code":200,"data":{"sendResult":false,"failTokens":["t"]}}`, provider.BadRequest},
		"not sent":        {200, `{"code":200,"data":{"sendResult":false}}`, provider.BadRequest},
		"bad parameter":   {400, `{"code":400}`, provider.BadRequest},
		"forbidden":       {403, `{"code":403}`, provider.Credential},
		"app id unknown":  {200, `{"code":10205}`, provider.Credential},
		"throttled":       {429, `{"code":429}`, provider.Retryable},
		"internal":        {500, `{"code":500}`, provider.Retryable},
		"500 in the body": {200, `{"code":500}`, provider.Retryable},
		"tokens invalid":  {200, `{"code":80300007}`, provider.BadRequest},
		"unknown":         {200, `{"code":12345}`, provider.BadRequest},
		"not JSON":        {200, `<html>`, provider.BadRequest},
	} {
		s, _ := answers(t, c.status, c.body, nil)
		if r := send(s, "t"); r.Class != c.want {
			t.Errorf("%s: %+v, want %v", name, r, c.want)
		}
	}
}

func TestExpiredTokenIsGoneOnceTheCredentialHasDelivered(t *testing.T) {
	s, sv := answers(t, 200, `{"code":200,"data":{"sendResult":true,"requestId":"r"}}`, nil)
	send(s, "good")
	sv.body.Store(`{"code":200,"data":{"sendResult":false,"expireTokens":["t"]}}`)
	if r := send(s, "t"); r.Class != provider.Invalid {
		t.Fatalf("expired after a delivery: %+v", r)
	}
	if r := send(s, "other"); r.Class != provider.BadRequest {
		t.Fatalf("a token not named: %+v", r)
	}
	sv.body.Store(`{"code":200,"data":{"sendResult":false,"failTokens":["t"]}}`)
	if r := send(s, "t"); r.Class != provider.BadRequest {
		t.Fatalf("a failed token is not a gone one: %+v", r)
	}
}

// A 403 may be about this one token (Honor's service grew out of Huawei's, where 403
// also answers a token the app may not send to): it fails only this send.
func TestForbiddenStopsOnlyThatSend(t *testing.T) {
	s, sv := answers(t, 403, `{"code":403}`, nil)
	for range 3 {
		send(s, "t")
	}
	if sv.mints.Load() != 1 {
		t.Fatalf("%d mints: a 403 must not drop or refuse the token", sv.mints.Load())
	}
	sv.status.Store(200)
	sv.body.Store(`{"code":200,"data":{"sendResult":true,"requestId":"r"}}`)
	if r := send(s, "t"); r.Class != provider.Sent {
		t.Fatalf("after a 403: %+v", r)
	}
}

func TestUnauthorizedDependsOnTheTokensAge(t *testing.T) {
	now := time.Now()
	s, sv := answers(t, 401, `{"code":401}`, func() time.Time { return now })
	if r := send(s, "t"); r.Class != provider.Credential {
		t.Fatalf("fresh token refused: %+v", r)
	}
	if r := send(s, "t"); r.Class != provider.Credential || sv.mints.Load() != 1 {
		t.Fatalf("after a fresh refusal: %+v, %d mints", r, sv.mints.Load())
	}
	now = now.Add(2 * time.Minute)
	sv.status.Store(200)
	sv.body.Store(`{"code":200,"data":{"sendResult":true,"requestId":"r"}}`)
	send(s, "t")
	now = now.Add(2 * time.Minute)
	sv.status.Store(401)
	sv.body.Store(`{"code":401}`)
	if r := send(s, "t"); r.Class != provider.Retryable {
		t.Fatalf("older token refused: %+v", r)
	}
	before := sv.mints.Load()
	send(s, "t")
	if sv.mints.Load() == before {
		t.Fatal("the older token was not forgotten")
	}
}

func TestMessageShape(t *testing.T) {
	s, sv := answers(t, 200, `{"code":200,"data":{"sendResult":true,"requestId":"r"}}`, nil)
	before := time.Now().UnixMilli()
	s.Send(context.Background(), provider.Target{Token: "dev", CollapseID: "notif-1"},
		pipeline.Message{Title: "T", Body: "B", ImageURL: "https://x/i.png", Data: map[string]string{"a": "b"}})
	sv.mu.Lock()
	r, m := sv.req, sv.sent
	sv.mu.Unlock()
	ts, _ := strconv.ParseInt(r.Header.Get("timestamp"), 10, 64)
	a := m["android"].(map[string]any)
	an := a["notification"].(map[string]any)
	var data map[string]string
	_ = json.Unmarshal([]byte(m["data"].(string)), &data)
	switch {
	case r.URL.Path != "/api/v1/10005/sendMessage" || r.Header.Get("Authorization") != "Bearer tok" || ts < before:
		t.Fatalf("request: %s %q %q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("timestamp"))
	case len(m["token"].([]any)) != 1 || m["token"].([]any)[0] != "dev" || data["a"] != "b":
		t.Fatalf("token and data: %v", m)
	case m["notification"].(map[string]any)["title"] != "T" || m["notification"].(map[string]any)["image"] != "https://x/i.png":
		t.Fatalf("notification: %v", m)
	case a["biTag"] != "notif-1" || an["tag"] != "notif-1" || an["clickAction"].(map[string]any)["type"] != float64(3):
		t.Fatalf("android: %v", a)
	}
	s.Send(context.Background(), provider.Target{Token: "dev"}, pipeline.Message{Data: map[string]string{"a": "b"}})
	sv.mu.Lock()
	m = sv.sent
	sv.mu.Unlock()
	if m["notification"] != nil || m["android"].(map[string]any)["notification"] != nil || m["data"] == nil {
		t.Fatalf("data message: %v", m)
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	for name, b := range map[string]string{
		"not JSON":     `nope`,
		"no app id":    `{"client_id":"1","client_secret":"s"}`,
		"non-numeric":  `{"app_id":"a/b","client_id":"1","client_secret":"s"}`,
		"no client":    `{"app_id":"1","client_secret":"s"}`,
		"secret space": `{"app_id":"1","client_id":"1","client_secret":"a b"}`,
	} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err := Parse(credential(secret))
	if err != nil {
		t.Fatal(err)
	}
	if fp := Fingerprint(c); strings.Contains(fp, secret) || !strings.Contains(fp, "10005") {
		t.Fatalf("fingerprint %q", fp)
	}
}
