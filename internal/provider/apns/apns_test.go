package apns

import (
	"context"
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
	"math/big"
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

var token = strings.Repeat("ab", 32)

func credential(t *testing.T, sandbox bool) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	b, _ := json.Marshal(Credential{
		KeyID: "ABC123DEFG", TeamID: "TEAM123456", BundleID: "com.example.app", Sandbox: sandbox,
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	return b, key
}

func fake(t *testing.T, b fakeproviders.Behavior) (*fakeproviders.APNs, *httptest.Server) {
	t.Helper()
	a := fakeproviders.NewAPNs(b)
	srv := httptest.NewUnstartedServer(a.Handler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return a, srv
}

func newSender(t *testing.T, srv *httptest.Server, now func() time.Time) provider.Sender {
	t.Helper()
	cred, _ := credential(t, false)
	s, err := New(Options{Endpoint: srv.URL, Client: srv.Client(), Now: now})(cred)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func TestSendOverHTTP2(t *testing.T) {
	a, srv := fake(t, fakeproviders.Behavior{})
	r := newSender(t, srv, nil).Send(context.Background(), provider.Target{Token: token}, msg)
	if r.Class != provider.Sent || r.MessageID == "" || a.Stats().Accepted.Load() != 1 {
		t.Fatalf("send: %+v", r)
	}
}

func TestClassifiesAnswers(t *testing.T) {
	a, srv := fake(t, fakeproviders.Behavior{})
	s := newSender(t, srv, nil)
	a.MarkUnregistered(token)
	if r := s.Send(context.Background(), provider.Target{Token: token}, msg); r.Class != provider.Invalid {
		t.Fatalf("410 Unregistered: %+v", r)
	}
	if r := s.Send(context.Background(), provider.Target{Token: "not-hex"}, msg); r.Class != provider.Invalid {
		t.Fatalf("a token that can never be an APNs token: %+v, want invalid", r)
	}
	_, busy := fake(t, fakeproviders.Behavior{FailureRate: 1})
	if r := newSender(t, busy, nil).Send(context.Background(), provider.Target{Token: token}, msg); r.Class != provider.Retryable {
		t.Fatalf("503: %+v", r)
	}
	big := pipeline.Message{Body: strings.Repeat("x", 5000)}
	if r := s.Send(context.Background(), provider.Target{Token: strings.Repeat("cd", 32)}, big); r.Class != provider.BadRequest {
		t.Fatalf("payload too large: %+v", r)
	}
}

// answering serves one APNs answer, checking what Apple checks on the way.
func answering(t *testing.T, key *ecdsa.PrivateKey, code int, reason string, got *http.Request, body *[]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got != nil {
			*got = *r.Clone(context.Background())
		}
		if body != nil {
			*body, _ = io.ReadAll(r.Body)
		}
		if key != nil && !validJWT(strings.TrimPrefix(r.Header.Get("authorization"), "bearer "), key) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"reason":"InvalidProviderToken"}`))
			return
		}
		if code == http.StatusOK {
			w.Header().Set("apns-id", "id-1")
			return
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"reason":"` + reason + `"}`))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func validJWT(jwt string, key *ecdsa.PrivateKey) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	h, _ := base64.RawURLEncoding.DecodeString(parts[0])
	c, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	var hdr, claims map[string]any
	_ = json.Unmarshal(h, &hdr)
	_ = json.Unmarshal(c, &claims)
	if hdr["alg"] != "ES256" || hdr["kid"] != "ABC123DEFG" || claims["iss"] != "TEAM123456" || len(sig) != 64 {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return ecdsa.Verify(&key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:]))
}

func TestRequestAsAppleExpects(t *testing.T) {
	cred, key := credential(t, false)
	var got http.Request
	var body []byte
	srv := answering(t, key, http.StatusOK, "", &got, &body)
	s, _ := New(Options{Endpoint: srv.URL, Client: srv.Client()})(cred)
	r := s.Send(context.Background(), provider.Target{Token: token, Transactional: true}, pipeline.Message{Title: "T", Data: map[string]string{"k": "v"}, ImageURL: "https://x/i.png"})
	if r.Class != provider.Sent || r.MessageID != "id-1" {
		t.Fatalf("send with a valid ES256 token: %+v", r)
	}
	if got.ProtoMajor != 2 || got.Header.Get("apns-topic") != "com.example.app" || got.Header.Get("apns-push-type") != "alert" || got.Header.Get("apns-priority") != "10" {
		t.Fatalf("request: HTTP/%d %v", got.ProtoMajor, got.Header)
	}
	var p map[string]any
	_ = json.Unmarshal(body, &p)
	aps := p["aps"].(map[string]any)
	if aps["alert"].(map[string]any)["title"] != "T" || aps["mutable-content"] != float64(1) || p["k"] != "v" ||
		p["rezify"].(map[string]any)["image"] != "https://x/i.png" {
		t.Fatalf("payload %s", body)
	}
}

// BadDeviceToken is what Apple answers for every device when the credential's sandbox
// setting does not match the build. It must not read as a gone token.
func TestEnvironmentMismatchDeactivatesNothing(t *testing.T) {
	cred, _ := credential(t, false)
	for reason, want := range map[string]provider.Class{
		"BadDeviceToken":         provider.BadRequest,
		"DeviceTokenNotForTopic": provider.Credential,
		"TopicDisallowed":        provider.Credential,
		"InvalidProviderToken":   provider.Credential,
		"TooManyRequests":        provider.Retryable,
		"IdleTimeout":            provider.Retryable,
	} {
		code := http.StatusBadRequest
		switch reason {
		case "InvalidProviderToken":
			code = http.StatusForbidden
		case "TooManyRequests":
			code = http.StatusTooManyRequests
		}
		srv := answering(t, nil, code, reason, nil, nil)
		s, _ := New(Options{Endpoint: srv.URL, Client: srv.Client()})(cred)
		if r := s.Send(context.Background(), provider.Target{Token: token}, msg); r.Class != want {
			t.Errorf("%s: %v, want %v", reason, r.Class, want)
		}
	}
}

func TestProviderTokenIsReusedThenRenewed(t *testing.T) {
	cred, key := credential(t, false)
	var seen []string
	var n atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		n.Add(1)
		seen = append(seen, r.Header.Get("authorization"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	now := time.Now()
	s, _ := New(Options{Endpoint: srv.URL, Client: srv.Client(), Now: func() time.Time { return now }})(cred)
	s.Send(context.Background(), provider.Target{Token: token}, msg)
	now = now.Add(30 * time.Minute)
	s.Send(context.Background(), provider.Target{Token: token}, msg)
	now = now.Add(15 * time.Minute)
	s.Send(context.Background(), provider.Target{Token: token}, msg)
	if seen[0] != seen[1] || seen[1] == seen[2] {
		t.Fatal("the provider token must be reused for 40 minutes, then renewed")
	}
	if !validJWT(strings.TrimPrefix(seen[2], "bearer "), key) {
		t.Fatal("the renewed token does not verify")
	}
}

func TestExpiredTokenDependsOnItsAge(t *testing.T) {
	cred, _ := credential(t, false)
	srv := answering(t, nil, http.StatusForbidden, "ExpiredProviderToken", nil, nil)
	now := time.Now()
	s, _ := New(Options{Endpoint: srv.URL, Client: srv.Client(), Now: func() time.Time { return now }})(cred)
	if r := s.Send(context.Background(), provider.Target{Token: token}, msg); r.Class != provider.Credential {
		t.Fatalf("a fresh token refused as expired: %+v", r)
	}
	s.(*sender).token, s.(*sender).minted = "old", now.Add(-10*time.Minute)
	if r := s.Send(context.Background(), provider.Target{Token: token}, msg); r.Class != provider.Retryable || s.(*sender).token == "old" {
		t.Fatalf("an older token refused as expired: %+v; want a retry with a new token", r)
	}
}

func TestParseRefusesBadCredentials(t *testing.T) {
	good, _ := credential(t, true)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaDER, _ := x509.MarshalPKCS8PrivateKey(rsaKey)
	var m map[string]any
	_ = json.Unmarshal(good, &m)
	with := func(k string, v any) []byte {
		c := map[string]any{}
		for a, b := range m {
			c[a] = b
		}
		c[k] = v
		b, _ := json.Marshal(c)
		return b
	}
	for name, b := range map[string][]byte{
		"not JSON":     []byte("x"),
		"short key id": with("key_id", "ABC"),
		"bad team":     with("team_id", "team12345!"),
		"bad bundle":   with("bundle_id", "nodots"),
		"not PEM":      with("private_key", "abc"),
		"RSA key":      with("private_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rsaDER}))),
	} {
		if _, _, err := Parse(b); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, _, err := Parse(good)
	if err != nil || !strings.Contains(Fingerprint(c), "sandbox") {
		t.Fatalf("good credential: %v %s", err, Fingerprint(c))
	}
}

// r and s go into the JWT as fixed 32-byte halves. One time in about 128 either has a
// leading zero byte, and a variable-length encoding would make Apple refuse the token,
// so many tokens are signed and each is verified.
func TestEverySignatureVerifies(t *testing.T) {
	cred, key := credential(t, false)
	now := time.Now()
	s, _ := New(Options{Endpoint: "https://127.0.0.1:1", Now: func() time.Time { return now }})(cred)
	snd := s.(*sender)
	for i := range 2000 {
		now = now.Add(tokenLife) // force a new token each time
		jwt, _, err := snd.providerToken()
		if err != nil {
			t.Fatal(err)
		}
		if !validJWT(jwt, key) {
			t.Fatalf("signature %d does not verify", i)
		}
	}
}

// Each credential gets its own HTTP/2 connection: Apple refuses tokens of several keys or
// teams on one connection, which a pool shared by every tenant would mix.
func TestEachCredentialHasItsOwnConnection(t *testing.T) {
	var mu sync.Mutex
	conns := map[string]map[string]bool{} // remote address -> key ids seen on it
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("authorization"), "bearer "), ".")
		h, _ := base64.RawURLEncoding.DecodeString(parts[0])
		mu.Lock()
		if conns[r.RemoteAddr] == nil {
			conns[r.RemoteAddr] = map[string]bool{}
		}
		conns[r.RemoteAddr][string(h)] = true
		mu.Unlock()
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	base := srv.Client().Transport.(*http.Transport)
	factory := New(Options{Endpoint: srv.URL, Transport: base})
	key := func(id string) []byte {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		der, _ := x509.MarshalPKCS8PrivateKey(k)
		b, _ := json.Marshal(Credential{KeyID: id, TeamID: "TEAM" + id[4:], BundleID: "com.example.app",
			PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
		return b
	}
	a, _ := factory(key("AAAA111111"))
	b, _ := factory(key("BBBB222222"))
	for range 3 {
		a.Send(context.Background(), provider.Target{Token: token}, msg)
		b.Send(context.Background(), provider.Target{Token: token}, msg)
	}
	for addr, keys := range conns {
		if len(keys) > 1 {
			t.Fatalf("connection %s carried tokens of %d keys", addr, len(keys))
		}
	}
	if len(conns) < 2 {
		t.Fatalf("%d connections for two credentials, want one each", len(conns))
	}
}

// A credential Apple refused is not sent again for a minute.
func TestRefusedCredentialStopsSending(t *testing.T) {
	cred, _ := credential(t, false)
	var n atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"reason":"InvalidProviderToken"}`))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	s, _ := New(Options{Endpoint: srv.URL, Client: srv.Client()})(cred)
	for range 50 {
		if r := s.Send(context.Background(), provider.Target{Token: token}, msg); r.Class != provider.Credential {
			t.Fatalf("send: %+v", r)
		}
	}
	if n.Load() != 1 {
		t.Fatalf("%d requests through a refused credential, want 1", n.Load())
	}
}

func TestCollapseID(t *testing.T) {
	cred, _ := credential(t, false)
	var got http.Request
	srv := answering(t, nil, http.StatusOK, "", &got, nil)
	s, _ := New(Options{Endpoint: srv.URL, Client: srv.Client()})(cred)
	s.Send(context.Background(), provider.Target{Token: token, CollapseID: "notif-1"}, msg)
	if got.Header.Get("apns-collapse-id") != "notif-1" {
		t.Fatalf("collapse id %q", got.Header.Get("apns-collapse-id"))
	}
}
