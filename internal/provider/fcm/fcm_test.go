package fcm

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

func serviceAccount(t *testing.T, project string) ([]byte, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	b, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": project, "private_key_id": "kid1",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "sender@" + project + ".iam.gserviceaccount.com",
		"token_uri":    "https://evil.example/token", // must be ignored
	})
	return b, key
}

// tokenServer checks the JWT bearer grant the way Google does and hands out tok.
func tokenServer(t *testing.T, key *rsa.PrivateKey, tok string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		parts := strings.Split(r.PostForm.Get("assertion"), ".")
		if r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(parts) != 3 {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var c map[string]any
		_ = json.Unmarshal(raw, &c)
		if c["aud"] != srv.URL || c["scope"] != scope || !strings.HasPrefix(c["iss"].(string), "sender@") {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "expires_in": 3600})
	}))
	t.Cleanup(srv.Close)
	return srv
}

type fixture struct {
	sender provider.Sender
	fake   *fakeproviders.FCM
	tokens *atomic.Int32
}

func setup(t *testing.T, project string, b fakeproviders.Behavior) fixture {
	t.Helper()
	cred, key := serviceAccount(t, project)
	var calls atomic.Int32
	tok := tokenServer(t, key, fakeproviders.FakeAccessToken, &calls)
	fake := fakeproviders.NewFCM("demo-project", b)
	fcm := httptest.NewServer(fake.Handler())
	t.Cleanup(fcm.Close)
	s, err := New(Options{Endpoint: fcm.URL, TokenURL: tok.URL})(cred)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{sender: s, fake: fake, tokens: &calls}
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func TestSendAndCacheTheAccessToken(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	for range 3 {
		r := f.sender.Send(context.Background(), provider.Target{Token: "device-1"}, msg)
		if r.Class != provider.Sent || !strings.HasPrefix(r.MessageID, "projects/demo-project/messages/") {
			t.Fatalf("send: %+v", r)
		}
	}
	if n := f.tokens.Load(); n != 1 {
		t.Fatalf("%d token requests for 3 sends, want 1 (cached)", n)
	}
}

func TestClassifiesProviderAnswers(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.fake.MarkUnregistered("gone")
	if r := f.sender.Send(context.Background(), provider.Target{Token: "gone"}, msg); r.Class != provider.Invalid {
		t.Fatalf("unregistered token: %+v", r)
	}
	if r := f.sender.Send(context.Background(), provider.Target{Token: ""}, msg); r.Class != provider.BadRequest {
		t.Fatalf("bad request: %+v", r)
	}
	if r := setup(t, "demo-project", fakeproviders.Behavior{FailureRate: 1}).sender.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Retryable {
		t.Fatalf("503: %+v", r)
	}
	throttled := setup(t, "demo-project", fakeproviders.Behavior{RatePerSec: 0.001, Burst: 1})
	throttled.sender.Send(context.Background(), provider.Target{Token: "t"}, msg)
	if r := throttled.sender.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Retryable || r.RetryAfter != time.Second {
		t.Fatalf("429: %+v, want retryable after 1s", r)
	}
	if r := setup(t, "other-project", fakeproviders.Behavior{}).sender.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Credential {
		t.Fatalf("a project the credential does not own: %+v", r)
	}
}

func TestRefusedServiceAccountIsACredentialError(t *testing.T) {
	cred, _ := serviceAccount(t, "demo-project")
	_, otherKey := serviceAccount(t, "demo-project") // the token server knows a different key
	var calls atomic.Int32
	tok := tokenServer(t, otherKey, "x", &calls)
	s, _ := New(Options{Endpoint: "http://127.0.0.1:1", TokenURL: tok.URL})(cred)
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Credential {
		t.Fatalf("refused service account: %+v", r)
	}
}

// A fresh access token that FCM refuses means the account may not send; an older one
// may just have been revoked, so it is forgotten and the send retried.
func TestUnauthorizedDependsOnTheTokensAge(t *testing.T) {
	cred, key := serviceAccount(t, "demo-project")
	var calls atomic.Int32
	tok := tokenServer(t, key, "tok", &calls)
	var refuse atomic.Bool
	fcm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if refuse.Load() {
			http.Error(w, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"name":"projects/demo-project/messages/1"}`))
	}))
	defer fcm.Close()
	now := time.Now()
	s, _ := New(Options{Endpoint: fcm.URL, TokenURL: tok.URL, Now: func() time.Time { return now }})(cred)

	refuse.Store(true)
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Credential {
		t.Fatalf("a fresh token refused: %+v, want a credential error", r)
	}
	refuse.Store(false)
	now = now.Add(2 * time.Minute)
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	now = now.Add(2 * time.Minute) // the cached token is now two minutes old
	refuse.Store(true)
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Retryable {
		t.Fatalf("an older token refused: %+v, want a retry", r)
	}
	before := calls.Load()
	refuse.Store(false)
	s.Send(context.Background(), provider.Target{Token: "t"}, msg)
	if calls.Load() == before {
		t.Fatal("the refused token was not forgotten")
	}
}

func TestMessageShape(t *testing.T) {
	cred, key := serviceAccount(t, "demo-project")
	var calls atomic.Int32
	tok := tokenServer(t, key, "tok", &calls)
	var got map[string]any
	fcm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"name":"projects/demo-project/messages/1"}`))
	}))
	defer fcm.Close()
	s, _ := New(Options{Endpoint: fcm.URL, TokenURL: tok.URL})(cred)
	s.Send(context.Background(), provider.Target{Token: "dev", Transactional: true}, pipeline.Message{Title: "T", Data: map[string]string{"a": "b"}, ImageURL: "https://x/i.png"})
	m := got["message"].(map[string]any)
	n := m["notification"].(map[string]any)
	if m["token"] != "dev" || n["title"] != "T" || n["image"] != "https://x/i.png" || n["body"] != nil ||
		m["data"].(map[string]any)["a"] != "b" || m["android"].(map[string]any)["priority"] != "HIGH" {
		t.Fatalf("message = %v", got)
	}
}

func TestDetailsNeverHoldTheToken(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.fake.MarkUnregistered("secret-device-token")
	if r := f.sender.Send(context.Background(), provider.Target{Token: "secret-device-token"}, msg); strings.Contains(r.Detail, "secret-device-token") || strings.Contains(r.Detail, fakeproviders.FakeAccessToken) {
		t.Fatalf("detail leaks a token: %q", r.Detail)
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	good, _ := serviceAccount(t, "demo-project")
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
	var m map[string]string
	_ = json.Unmarshal(good, &m)
	with := func(k, v string) []byte {
		c := map[string]string{}
		for a, b := range m {
			c[a] = b
		}
		c[k] = v
		b, _ := json.Marshal(c)
		return b
	}
	for name, b := range map[string][]byte{
		"not JSON":    []byte("nope"),
		"wrong type":  with("type", "authorized_user"),
		"bad project": with("project_id", "X"),
		"no email":    with("client_email", ""),
		"key not PEM": with("private_key", "abc"),
		"EC key":      with("private_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}))),
	} {
		if _, _, err := Parse(b); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, _, err := Parse(good); err != nil {
		t.Fatal(err)
	}
}

// A credential from the wrong Firebase project gets SENDER_ID_MISMATCH for every
// device. That must not read as "token gone", or every device would be deactivated.
func TestSenderIDMismatchIsACredentialError(t *testing.T) {
	cred, key := serviceAccount(t, "demo-project")
	var calls atomic.Int32
	tok := tokenServer(t, key, "tok", &calls)
	fcm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`))
	}))
	defer fcm.Close()
	s, _ := New(Options{Endpoint: fcm.URL, TokenURL: tok.URL})(cred)
	if r := s.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Credential {
		t.Fatalf("SENDER_ID_MISMATCH: %+v, want a credential error", r)
	}
}

// A refused service account is remembered for a while: a broadcast through it does not
// send one token request per device.
func TestRefusedAccountIsNotAskedAgainAtOnce(t *testing.T) {
	cred, _ := serviceAccount(t, "demo-project")
	_, other := serviceAccount(t, "demo-project")
	var calls atomic.Int32
	tok := tokenServer(t, other, "x", &calls)
	s, _ := New(Options{Endpoint: "http://127.0.0.1:1", TokenURL: tok.URL})(cred)
	for range 50 {
		if r := s.Send(context.Background(), provider.Target{Token: "t"}, msg); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d token requests for 50 sends with a refused account, want 1", n)
	}
}

// A hanging token endpoint holds no one past their own deadline.
func TestCallersDoNotWaitOnAHangingTokenEndpoint(t *testing.T) {
	cred, _ := serviceAccount(t, "demo-project")
	release := make(chan struct{})
	tok := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer tok.Close()
	defer close(release)
	s, _ := New(Options{Endpoint: "http://127.0.0.1:1", TokenURL: tok.URL})(cred)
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
