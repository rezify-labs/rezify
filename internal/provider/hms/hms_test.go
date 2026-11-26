package hms

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

const secret = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func credential(app, client string) []byte {
	b, _ := json.Marshal(map[string]string{"app_id": app, "client_id": client, "client_secret": secret})
	return b
}

type fixture struct {
	sender provider.Sender
	fake   *fakeproviders.HMS
	tokens *atomic.Int32
	sends  *atomic.Int32
}

// setup points a sender for app at a fake HMS that knows app 10001 and its client.
func setup(t *testing.T, app string, b fakeproviders.Behavior) fixture {
	t.Helper()
	fake := fakeproviders.NewHMS("10001", "10001", secret, b)
	var tokens, sends atomic.Int32
	h := fake.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			tokens.Add(1)
		} else {
			sends.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s, err := New(Options{Endpoint: srv.URL, TokenURL: srv.URL + "/oauth2/v3/token"})(credential(app, "10001"))
	if err != nil {
		t.Fatal(err)
	}
	return fixture{sender: s, fake: fake, tokens: &tokens, sends: &sends}
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func send(s provider.Sender, token string) provider.Result {
	return s.Send(context.Background(), provider.Target{Token: token, Platform: "android"}, msg)
}

func TestSendAndCacheTheAccessToken(t *testing.T) {
	f := setup(t, "10001", fakeproviders.Behavior{})
	for range 3 {
		if r := send(f.sender, "device-1"); r.Class != provider.Sent || !strings.HasPrefix(r.MessageID, "hms-") {
			t.Fatalf("send: %+v", r)
		}
	}
	if n := f.tokens.Load(); n != 1 {
		t.Fatalf("%d token requests for 3 sends, want 1 (cached)", n)
	}
}

// Huawei answers 80300007 both for a token that is gone and for every token of another
// app, which is how a credential for the wrong app answers. A token is treated as gone
// only once this credential has delivered something, or a setup mistake would
// deactivate every device.
func TestGoneTokenIsInvalidOnlyOnceTheCredentialHasDelivered(t *testing.T) {
	f := setup(t, "10001", fakeproviders.Behavior{})
	f.fake.MarkUnregistered("gone")
	if r := send(f.sender, "gone"); r.Class != provider.BadRequest {
		t.Fatalf("before any delivery: %+v, want a bad request", r)
	}
	if r := send(f.sender, "good"); r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	if r := send(f.sender, "gone"); r.Class != provider.Invalid {
		t.Fatalf("after a delivery: %+v, want invalid", r)
	}
}

func TestClassifiesProviderAnswers(t *testing.T) {
	if r := send(setup(t, "10001", fakeproviders.Behavior{FailureRate: 1}).sender, "t"); r.Class != provider.Retryable {
		t.Fatalf("81000001: %+v", r)
	}
	throttled := setup(t, "10001", fakeproviders.Behavior{RatePerSec: 0.001, Burst: 1})
	send(throttled.sender, "t")
	if r := send(throttled.sender, "t"); r.Class != provider.Retryable || r.RetryAfter != time.Second {
		t.Fatalf("429: %+v, want retryable after 1s", r)
	}
	if r := send(setup(t, "10001", fakeproviders.Behavior{}).sender, ""); r.Class != provider.Invalid {
		t.Fatalf("no token: %+v, want invalid without a request", r)
	}
	big := pipeline.Message{Title: "x", Body: strings.Repeat("b", 5000)}
	if r := setup(t, "10001", fakeproviders.Behavior{}).sender.Send(context.Background(), provider.Target{Token: "t"}, big); r.Class != provider.BadRequest {
		t.Fatalf("too big: %+v", r)
	}
}

// answers serves fixed Push Kit answers and counts requests.
func answers(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		n.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func newSender(t *testing.T, srv *httptest.Server, now func() time.Time) provider.Sender {
	t.Helper()
	s, err := New(Options{Endpoint: srv.URL, TokenURL: srv.URL + "/oauth2/v3/token", Now: now})(credential("10001", "10001"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAnswerClasses(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		code   string
		want   provider.Class
	}{
		"parameter error":    {400, "80100001", provider.BadRequest},
		"message structure":  {400, "80100003", provider.BadRequest},
		"ttl":                {400, "80100004", provider.BadRequest},
		"sensitive content":  {400, "80100016", provider.BadRequest},
		"body too big":       {400, "80300008", provider.BadRequest},
		"internal error":     {500, "81000001", provider.Retryable},
		"unknown 503":        {503, "", provider.Retryable},
		"no permission":      {403, "80300002", provider.Credential},
		"unknown 403":        {403, "", provider.Credential},
		"unknown 200 code":   {200, "80999999", provider.BadRequest},
		"unknown 400 code":   {400, "80999999", provider.BadRequest},
		"partial, one token": {200, "80100000", provider.BadRequest}, // a token refused before any delivery
		"all tokens invalid": {400, "80300007", provider.BadRequest},
	} {
		srv, _ := answers(t, c.status, `{"code":"`+c.code+`","msg":"m","requestId":"r"}`)
		if r := send(newSender(t, srv, nil), "t"); r.Class != c.want {
			t.Errorf("%s: %+v, want %v", name, r, c.want)
		}
	}
}

func TestRefusedClientIsACredentialErrorAndNotAskedAgain(t *testing.T) {
	f := setup(t, "10001", fakeproviders.Behavior{})
	s, _ := New(Options{Endpoint: "http://127.0.0.1:1", TokenURL: f.tokenURL(t)})(
		[]byte(`{"app_id":"10001","client_id":"10001","client_secret":"wrong-secret"}`))
	for range 50 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("refused client: %+v", r)
		}
	}
	if n := f.tokens.Load(); n != 1 {
		t.Fatalf("%d token requests for 50 sends with a refused client, want 1", n)
	}
}

// tokenURL serves the fixture's fake token endpoint on its own server, counted.
func (f fixture) tokenURL(t *testing.T) string {
	t.Helper()
	h := f.fake.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.tokens.Add(1)
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/oauth2/v3/token"
}

// 80300002 is also how Huawei answers a token it may not send to (another app's, or a
// region the app has no rights in), and anyone can register a token: it fails only that
// send, never the environment's others.
func TestNoPermissionStopsOnlyThatSend(t *testing.T) {
	srv, n := answers(t, http.StatusForbidden, `{"code":"80300002","msg":"no permission"}`)
	s := newSender(t, srv, nil)
	for range 3 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if n.Load() != 3 {
		t.Fatalf("%d requests for 3 sends, want 3", n.Load())
	}
}

// 80100000 is a partial failure, whose msg lists the refused tokens, and is also reported
// for a parameter error. Only a token the answer names is gone.
func TestPartialFailureNamesTheGoneToken(t *testing.T) {
	var answer atomic.Value
	answer.Store(`{"code":"80000000","msg":"Success","requestId":"r"}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		_, _ = w.Write([]byte(answer.Load().(string)))
	}))
	defer srv.Close()
	s := newSender(t, srv, nil)
	send(s, "good") // the credential has delivered
	answer.Store(`{"code":"80100000","msg":"{\"success\":0,\"failure\":1,\"illegal_tokens\":[\"gone\"]}","requestId":"r"}`)
	if r := send(s, "gone"); r.Class != provider.Invalid {
		t.Fatalf("named token: %+v, want invalid", r)
	}
	if r := send(s, "other"); r.Class != provider.BadRequest {
		t.Fatalf("token not named: %+v, want a bad request", r)
	}
	answer.Store(`{"code":"80100000","msg":"Some parameters are incorrect","requestId":"r"}`)
	if r := send(s, "gone"); r.Class != provider.BadRequest {
		t.Fatalf("parameter error: %+v, want a bad request", r)
	}
}

// A fresh token refused means the client may not send: the sender stops minting for a
// minute rather than once per device.
func TestFreshTokenRefusedStopsMinting(t *testing.T) {
	var mints atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			mints.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"80200001","msg":"Oauth authentication error"}`))
	}))
	defer srv.Close()
	s := newSender(t, srv, nil)
	for range 20 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if mints.Load() != 1 {
		t.Fatalf("%d mints for 20 sends refused on a fresh token, want 1", mints.Load())
	}
}

// Once Huawei refuses high priority, normal priority is used for an hour, then high
// priority is tried again (the app may have been approved since).
func TestHighPriorityIsTriedAgainAfterAnHour(t *testing.T) {
	var high atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":86400}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), `"urgency":"HIGH"`) {
			high.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"80300011","msg":"no high priority"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"80000000","msg":"Success","requestId":"r"}`))
	}))
	defer srv.Close()
	now := time.Now()
	s := newSender(t, srv, func() time.Time { return now })
	tx := provider.Target{Token: "t", Transactional: true}
	s.Send(context.Background(), tx, msg)
	now = now.Add(30 * time.Minute)
	s.Send(context.Background(), tx, msg)
	if high.Load() != 1 {
		t.Fatalf("high priority asked %d times within the hour, want 1", high.Load())
	}
	now = now.Add(31 * time.Minute)
	s.Send(context.Background(), tx, msg)
	if high.Load() != 2 {
		t.Fatal("high priority was not tried again after an hour")
	}
}

// A fresh access token refused means the client may not send; an older one may have
// been revoked or expired early, so it is forgotten and the send retried.
func TestUnauthorizedDependsOnTheTokensAge(t *testing.T) {
	var tokens atomic.Int32
	var refuse atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			tokens.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		if refuse.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"80200003","msg":"Oauth Token expired"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"80000000","msg":"Success","requestId":"r1"}`))
	}))
	defer srv.Close()
	now := time.Now()
	s := newSender(t, srv, func() time.Time { return now })

	refuse.Store(true)
	if r := send(s, "t"); r.Class != provider.Credential {
		t.Fatalf("a fresh token refused: %+v, want a credential error", r)
	}
	refuse.Store(false)
	now = now.Add(2 * time.Minute)
	if r := send(s, "t"); r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	now = now.Add(2 * time.Minute)
	refuse.Store(true)
	if r := send(s, "t"); r.Class != provider.Retryable {
		t.Fatalf("an older token refused: %+v, want a retry", r)
	}
	before := tokens.Load()
	refuse.Store(false)
	send(s, "t")
	if tokens.Load() == before {
		t.Fatal("the refused token was not forgotten")
	}
}

// An app without Huawei's approval for high-priority messages gets 80300011: the message
// still goes, at normal priority, and later ones go at normal priority straight away.
func TestHighPriorityRefusedFallsBackToNormal(t *testing.T) {
	var high, normal atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		var b struct {
			Message struct {
				Android struct {
					Urgency string `json:"urgency"`
				} `json:"android"`
			} `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b.Message.Android.Urgency == "HIGH" {
			high.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"80300011","msg":"No permission to send high-priority messages"}`))
			return
		}
		normal.Add(1)
		_, _ = w.Write([]byte(`{"code":"80000000","msg":"Success","requestId":"r"}`))
	}))
	defer srv.Close()
	s := newSender(t, srv, nil)
	for range 2 {
		if r := s.Send(context.Background(), provider.Target{Token: "t", Transactional: true}, msg); r.Class != provider.Sent {
			t.Fatalf("send: %+v", r)
		}
	}
	if high.Load() != 1 || normal.Load() != 2 {
		t.Fatalf("high %d, normal %d; want 1 high (refused) and 2 normal", high.Load(), normal.Load())
	}
}

func capture(t *testing.T) (*httptest.Server, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/oauth2/") {
			_ = r.ParseForm()
			if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != "20002" || r.PostForm.Get("client_secret") != secret {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		got = map[string]any{}
		_ = json.Unmarshal(b, &got)
		got["_path"], got["_auth"], got["_type"] = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_, _ = w.Write([]byte(`{"code":"80000000","msg":"Success","requestId":"r"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestMessageShape(t *testing.T) {
	srv, got := capture(t)
	s, err := New(Options{Endpoint: srv.URL, TokenURL: srv.URL + "/oauth2/v3/token"})(credential("10001", "20002"))
	if err != nil {
		t.Fatal(err)
	}
	r := s.Send(context.Background(), provider.Target{Token: "dev", Transactional: true, CollapseID: "notif-1"},
		pipeline.Message{Title: "T", Body: "B", Data: map[string]string{"a": "b"}, ImageURL: "https://x/i.png"})
	if r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	g := *got
	if g["_path"] != "/v1/10001/messages:send" || g["_auth"] != "Bearer tok" || !strings.HasPrefix(g["_type"].(string), "application/json") {
		t.Fatalf("request: path %v auth %v type %v", g["_path"], g["_auth"], g["_type"])
	}
	if g["validate_only"] != false {
		t.Fatalf("validate_only = %v", g["validate_only"])
	}
	m := g["message"].(map[string]any)
	n := m["notification"].(map[string]any)
	a := m["android"].(map[string]any)
	an := a["notification"].(map[string]any)
	var data map[string]string
	_ = json.Unmarshal([]byte(m["data"].(string)), &data)
	switch {
	case len(m["token"].([]any)) != 1 || m["token"].([]any)[0] != "dev":
		t.Fatalf("token = %v", m["token"])
	case n["title"] != "T" || n["body"] != "B" || n["image"] != "https://x/i.png":
		t.Fatalf("notification = %v", n)
	case data["a"] != "b":
		t.Fatalf("data = %v", m["data"])
	case a["urgency"] != "HIGH" || a["bi_tag"] != "notif-1":
		t.Fatalf("android = %v", a)
	case an["click_action"].(map[string]any)["type"] != float64(3) || an["tag"] != "notif-1":
		t.Fatalf("android.notification = %v", an)
	}

	// Data only: a data message, at normal priority for bulk sends.
	s.Send(context.Background(), provider.Target{Token: "dev"}, pipeline.Message{Data: map[string]string{"a": "b"}})
	m = (*got)["message"].(map[string]any)
	a = m["android"].(map[string]any)
	if m["notification"] != nil || a["notification"] != nil || a["urgency"] != "NORMAL" || m["data"] == nil {
		t.Fatalf("data message = %v", m)
	}
}

func TestDetailsNeverHoldSecrets(t *testing.T) {
	f := setup(t, "10001", fakeproviders.Behavior{})
	f.fake.MarkUnregistered("secret-device-token")
	for _, r := range []provider.Result{send(f.sender, "secret-device-token"), send(f.sender, "good"), send(f.sender, "secret-device-token")} {
		if strings.Contains(r.Detail, "secret-device-token") || strings.Contains(r.Detail, fakeproviders.FakeHMSAccessToken) || strings.Contains(r.Detail, secret) {
			t.Fatalf("detail leaks a secret: %q", r.Detail)
		}
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	for name, b := range map[string]string{
		"not JSON":          `nope`,
		"no client id":      `{"client_secret":"` + secret + `"}`,
		"non-numeric id":    `{"client_id":"abc","client_secret":"` + secret + `"}`,
		"non-numeric app":   `{"app_id":"x/../y","client_id":"10001","client_secret":"` + secret + `"}`,
		"no secret":         `{"client_id":"10001"}`,
		"secret with space": `{"client_id":"10001","client_secret":"a b"}`,
		"huge secret":       `{"client_id":"10001","client_secret":"` + strings.Repeat("a", 300) + `"}`,
	} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err := Parse([]byte(`{"client_id":"10001","client_secret":"` + secret + `"}`))
	if err != nil || c.AppID != "10001" {
		t.Fatalf("app id defaults to the client id: %+v %v", c, err)
	}
	if fp := Fingerprint(c); strings.Contains(fp, secret) || !strings.Contains(fp, "10001") {
		t.Fatalf("fingerprint %q", fp)
	}
}

// A hanging token endpoint holds no one past their own deadline.
func TestCallersDoNotWaitOnAHangingTokenEndpoint(t *testing.T) {
	release := make(chan struct{})
	tok := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer tok.Close()
	defer close(release)
	s, _ := New(Options{Endpoint: "http://127.0.0.1:1", TokenURL: tok.URL})(credential("10001", "10001"))
	var wg sync.WaitGroup
	start := time.Now()
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			if r := s.Send(ctx, provider.Target{Token: "t"}, msg); r.Class != provider.Retryable {
				t.Errorf("send: %+v", r)
			}
		}()
	}
	wg.Wait()
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("10 sends with 200ms deadlines took %v behind a hanging token endpoint", el)
	}
}

// A 403 without Push Kit's code may come from a gateway refusing one odd request. Anyone
// can register a token through the client API, so it must not stop the environment's
// other sends; only 80300002, the app's own permission, does.
func TestBare403StopsOnlyThatSend(t *testing.T) {
	srv, n := answers(t, http.StatusForbidden, `<html>Forbidden</html>`)
	s := newSender(t, srv, nil)
	for range 3 {
		if r := send(s, "t"); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if n.Load() != 3 {
		t.Fatalf("%d requests for 3 sends, want 3: a bare 403 is not the app's refusal", n.Load())
	}
}

// Redirects are never followed: a 307 from the token endpoint would carry the client
// secret to another host.
func TestRedirectsAreNotFollowed(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Store(true) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	s, _ := New(Options{Endpoint: srv.URL, TokenURL: srv.URL + "/oauth2/v3/token"})(credential("10001", "10001"))
	send(s, "t")
	if leaked.Load() {
		t.Fatal("a redirect was followed")
	}
}

func TestContract(t *testing.T) {
	providertest.Run(t, providertest.Harness{
		New: func(t *testing.T, b fakeproviders.Behavior) (provider.Sender, providertest.Fake) {
			f := setup(t, "10001", b)
			return f.sender, f.fake
		},
		Token:   providertest.Token("hms"),
		Secrets: []string{secret, fakeproviders.FakeHMSAccessToken},
		Message: msg,
	})
}
