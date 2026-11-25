package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRFC8291Example reproduces the worked example in RFC 8291 Appendix A, byte for byte.
func TestRFC8291Example(t *testing.T) {
	as, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	ua, err := ecdh.P256().NewPublicKey(mustB64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encrypt(ua, mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg"), as, mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw"), []byte("When I grow up, I want to be a watermelon"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Fatalf("encrypted body:\n got %s\nwant %s", b64.EncodeToString(got), want)
	}
}

// decrypt is the browser's side of RFC 8291, written from the RFC separately from encrypt.
func decrypt(t *testing.T, ua *ecdh.PrivateKey, auth, body []byte) []byte {
	t.Helper()
	if len(body) < 21 {
		t.Fatal("body shorter than its header")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != 4096 || idlen != 65 || len(body) > int(rs)+21+idlen {
		t.Fatalf("header: rs %d idlen %d length %d", rs, idlen, len(body))
	}
	as, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(as)
	prkKey, _ := hkdf.Extract(sha256.New, shared, auth)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(as.Bytes()), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal("the browser cannot decrypt the body")
	}
	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		t.Fatal("the only record must end with the last-record delimiter")
	}
	return plain[:len(plain)-1]
}

// browser is one subscribed browser: its keys and its subscription token.
type browser struct {
	key   *ecdh.PrivateKey
	auth  []byte
	token string
}

func newBrowser(t *testing.T, endpoint string) browser {
	t.Helper()
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	var s Subscription
	s.Endpoint, s.Keys.P256DH, s.Keys.Auth = endpoint, b64.EncodeToString(k.PublicKey().Bytes()), b64.EncodeToString(auth)
	tok, _ := json.Marshal(s)
	return browser{key: k, auth: auth, token: string(tok)}
}

func TestEncryptRoundTrips(t *testing.T) {
	b := newBrowser(t, "https://fcm.googleapis.com/fcm/send/x")
	_, ua, auth, err := Parse(b.token, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 1, 100, 3000} {
		as, _ := ecdh.P256().GenerateKey(rand.Reader)
		salt := make([]byte, 16)
		_, _ = rand.Read(salt)
		plain := bytes.Repeat([]byte{'x'}, n)
		body, err := encrypt(ua, auth, as, salt, plain)
		if err != nil {
			t.Fatal(err)
		}
		if got := decrypt(t, b.key, b.auth, body); !bytes.Equal(got, plain) {
			t.Fatalf("%d bytes: round trip changed the message", n)
		}
	}
}

func subscription(endpoint, p256dh, auth string) string {
	var s Subscription
	s.Endpoint, s.Keys.P256DH, s.Keys.Auth = endpoint, p256dh, auth
	b, _ := json.Marshal(s)
	return string(b)
}

func TestParseOnlyAcceptsKnownPushServices(t *testing.T) {
	good := newBrowser(t, "x")
	var gs Subscription
	_ = json.Unmarshal([]byte(good.token), &gs)
	p, a := gs.Keys.P256DH, gs.Keys.Auth
	for _, ep := range []string{
		"https://fcm.googleapis.com/fcm/send/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/abc",
		"https://web.push.apple.com/abc",
		"https://wns2-par02p.notify.windows.com/w/?token=abc",
		"https://FCM.googleapis.com:443/fcm/send/abc",
	} {
		if _, _, _, err := Parse(subscription(ep, p, a), nil); err != nil {
			t.Errorf("%s: %v", ep, err)
		}
	}
	for _, ep := range []string{
		"http://fcm.googleapis.com/fcm/send/abc",            // not https
		"https://fcm.googleapis.com:8443/fcm/send/abc",      // another port
		"https://evilfcm.googleapis.com/abc",                // not a subdomain
		"https://fcm.googleapis.com.evil.example/abc",       // a lookalike
		"https://user:pw@fcm.googleapis.com/abc",            // credentials
		"https://169.254.169.254/latest/meta-data",          // cloud metadata
		"https://127.0.0.1/push",                            // loopback
		"https://localhost/push",                            //
		"https:///push",                                     // no host
		"https://example.com/?u=https://fcm.googleapis.com", // the host is what counts
		"https://fcm.googleapis.com/" + strings.Repeat("a", 2100),
		"https://x.fcm.googleapis.com/abc",     // only the exact host
		"https://a.b.notify.windows.com/w/",    // one label only
		"https://-x.notify.windows.com/w/",     // not a hostname label
		"https://notify.windows.com/w/",        // the label is required
		"https://fcm.googleapis.com/a b",       // not a URI character
		"https://fcm.googleapis.com/<script>",  //
		"https://fcm.googleapis.com/\u2028",    // a line separator
		"https://fcm.googleapis.com/caf\u00e9", // not ASCII
		"https:fcm.googleapis.com/abc",         // opaque
	} {
		if _, _, _, err := Parse(subscription(ep, p, a), nil); err == nil {
			t.Errorf("%s: accepted", ep)
		}
	}
	ep := "https://fcm.googleapis.com/x"
	for name, tok := range map[string]string{
		"not json":         "abc",
		"p256dh not a key": subscription(ep, b64.EncodeToString(make([]byte, 65)), a),
		"p256dh short":     subscription(ep, p[:40], a),
		"auth 15 bytes":    subscription(ep, p, b64.EncodeToString(make([]byte, 15))),
		"auth missing":     subscription(ep, p, ""),
	} {
		if _, _, _, err := Parse(tok, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, _, err := Parse(subscription("https://127.0.0.1:8443/push/x", p, a), []string{"127.0.0.1:8443"}); err != nil {
		t.Errorf("an exact host:port entry: %v", err)
	}
	if _, _, _, err := Parse(subscription("https://127.0.0.1:8444/push/x", p, a), []string{"127.0.0.1:8443"}); err == nil {
		t.Error("an exact host:port entry matched another port")
	}
}

func TestNormalizeMakesOneFormPerSubscription(t *testing.T) {
	b := newBrowser(t, "https://fcm.googleapis.com/fcm/send/abc")
	var s Subscription
	_ = json.Unmarshal([]byte(b.token), &s)
	padded := `{"keys":{"auth":"` + s.Keys.Auth + `==","p256dh":"` + s.Keys.P256DH + `="},"expirationTime":null,"endpoint":"` + s.Endpoint + `"}`
	n1, err := Normalize(b.token)
	if err != nil {
		t.Fatal(err)
	}
	n2, err := Normalize(padded)
	if err != nil {
		t.Fatal(err)
	}
	if n1 != n2 {
		t.Fatalf("one subscription, two forms:\n%s\n%s", n1, n2)
	}
	if again, _ := Normalize(n1); again != n1 {
		t.Fatal("normalizing a normal form changed it")
	}
	if _, err := Normalize(subscription("https://example.com/x", s.Keys.P256DH, s.Keys.Auth)); err == nil {
		t.Fatal("normalized an endpoint off the allowlist")
	}
	// The host in one form: each would otherwise be another device, and another audience.
	for _, ep := range []string{"https://FCM.GoogleAPIs.com/fcm/send/abc", "https://fcm.googleapis.com:443/fcm/send/abc", "https://fcm.googleapis.com:/fcm/send/abc", "HTTPS://fcm.googleapis.com/fcm/send/abc"} {
		if n, err := Normalize(subscription(ep, s.Keys.P256DH, s.Keys.Auth)); err != nil || n != n1 {
			t.Errorf("%s: %v\n%s\nwant\n%s", ep, err, n, n1)
		}
	}
}

// Normalizing never makes a token longer than the API stores, which the database refuses.
func TestNormalizeStaysWithinTheTokenLimit(t *testing.T) {
	b := newBrowser(t, "x")
	var s Subscription
	_ = json.Unmarshal([]byte(b.token), &s)
	amps := subscription("https://fcm.googleapis.com/?"+strings.Repeat("&", 2000), s.Keys.P256DH, s.Keys.Auth)
	n, err := Normalize(amps)
	if err != nil || len(n) > len(amps) {
		t.Fatalf("%d bytes became %d: %v", len(amps), len(n), err)
	}
	long := subscription("https://fcm.googleapis.com/"+strings.Repeat("a", 2000), s.Keys.P256DH, s.Keys.Auth)
	if n, err := Normalize(long); err != nil || len(n) > maxTokenLen {
		t.Fatalf("a long subscription: %d bytes, %v", len(n), err)
	}
}

func TestCredential(t *testing.T) {
	c, err := Generate("mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(c)
	if _, k, err := ParseCredential(b); err != nil || k.Curve != elliptic.P256() {
		t.Fatalf("a generated credential does not parse: %v", err)
	}
	if !strings.Contains(Fingerprint(c), c.PublicKey) || strings.Contains(Fingerprint(c), c.PrivateKey) {
		t.Fatal("the fingerprint must name the public key and never the private one")
	}
	other, _ := Generate("https://example.com")
	for name, bad := range map[string]Credential{
		"mismatched public key": {PublicKey: other.PublicKey, PrivateKey: c.PrivateKey, Subject: c.Subject},
		"no subject":            {PublicKey: c.PublicKey, PrivateKey: c.PrivateKey},
		"http subject":          {PublicKey: c.PublicKey, PrivateKey: c.PrivateKey, Subject: "http://example.com"},
		"bare mailto":           {PublicKey: c.PublicKey, PrivateKey: c.PrivateKey, Subject: "mailto:"},
		"short private key":     {PublicKey: c.PublicKey, PrivateKey: c.PrivateKey[:20], Subject: c.Subject},
	} {
		b, _ := json.Marshal(bad)
		if _, _, err := ParseCredential(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Generate("ops@example.com"); err == nil {
		t.Fatal("generated a credential with a subject that is not a URL")
	}
}

type harness struct {
	cred   Credential
	sender provider.Sender
	host   string
	now    *atomic.Int64
}

func newHarness(t *testing.T, h http.Handler) (*harness, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	c, _ := Generate("mailto:ops@example.com")
	b, _ := json.Marshal(c)
	now := &atomic.Int64{}
	now.Store(time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC).Unix())
	s, err := New(Options{AllowedHosts: []string{u.Host}, Client: srv.Client(), Now: func() time.Time { return time.Unix(now.Load(), 0) }})(b)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{cred: c, sender: s, host: u.Host, now: now}, srv
}

var msg = pipeline.Message{Title: "Hi", Body: "There", Data: map[string]string{"k": "v"}}

func TestSendsToThePushService(t *testing.T) {
	f := fakeproviders.NewWebPush(fakeproviders.Behavior{})
	h, srv := newHarness(t, f.Handler())
	b := newBrowser(t, srv.URL+"/push/one")
	if r := h.sender.Send(context.Background(), provider.Target{Token: b.token}, msg); r.Class != provider.Sent || r.MessageID == "" {
		t.Fatalf("send: %+v", r)
	}
	f.MarkUnregistered("one")
	if r := h.sender.Send(context.Background(), provider.Target{Token: b.token}, msg); r.Class != provider.Invalid {
		t.Fatalf("410: %+v, want invalid", r)
	}
	big := pipeline.Message{Body: strings.Repeat("x", 5000)}
	if r := h.sender.Send(context.Background(), provider.Target{Token: newBrowser(t, srv.URL+"/push/two").token}, big); r.Class != provider.BadRequest {
		t.Fatalf("413: %+v, want bad request", r)
	}
	if f.Stats().Accepted.Load() != 1 || f.Stats().Rejected.Load() != 0 {
		t.Fatalf("accepted %d", f.Stats().Accepted.Load())
	}
}

func TestBusyPushServiceIsRetried(t *testing.T) {
	f := fakeproviders.NewWebPush(fakeproviders.Behavior{RatePerSec: 0.001, Burst: 1})
	h, srv := newHarness(t, f.Handler())
	tok := newBrowser(t, srv.URL+"/push/one").token
	_ = h.sender.Send(context.Background(), provider.Target{Token: tok}, msg)
	if r := h.sender.Send(context.Background(), provider.Target{Token: tok}, msg); r.Class != provider.Retryable || r.RetryAfter != time.Second {
		t.Fatalf("429: %+v, want retryable after 1s", r)
	}
	f2 := fakeproviders.NewWebPush(fakeproviders.Behavior{FailureRate: 1})
	h2, srv2 := newHarness(t, f2.Handler())
	if r := h2.sender.Send(context.Background(), provider.Target{Token: newBrowser(t, srv2.URL+"/push/one").token}, msg); r.Class != provider.Retryable {
		t.Fatalf("503: %+v, want retryable", r)
	}
}

// recorder answers code and keeps what it was sent.
type recorder struct {
	code  atomic.Int32
	calls atomic.Int32
	last  atomic.Pointer[http.Request]
	body  atomic.Pointer[[]byte]
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.calls.Add(1)
	b, _ := io.ReadAll(req.Body)
	r.body.Store(&b)
	r.last.Store(req)
	if c := r.code.Load(); c == http.StatusFound {
		http.Redirect(w, req, "https://169.254.169.254/latest", http.StatusFound)
		return
	}
	w.WriteHeader(int(r.code.Load()))
}

func verifyVAPID(t *testing.T, authz, audience string, c Credential, now time.Time) {
	t.Helper()
	parts := strings.SplitN(strings.TrimPrefix(authz, "vapid "), ", ", 2)
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "t=") || parts[1] != "k="+c.PublicKey {
		t.Fatalf("Authorization %q is not vapid t=..., k=<public key>", authz)
	}
	jwt := strings.Split(strings.TrimPrefix(parts[0], "t="), ".")
	if len(jwt) != 3 {
		t.Fatal("the token is not a JWT")
	}
	sig := mustB64(t, jwt[2])
	pub := mustB64(t, c.PublicKey)
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(jwt[0] + "." + jwt[1]))
	if len(sig) != 64 || !ecdsa.Verify(key, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the VAPID signature does not verify with the public key")
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	_ = json.Unmarshal(mustB64(t, jwt[1]), &claims)
	if claims.Aud != audience || claims.Sub != c.Subject || claims.Exp <= now.Unix() || claims.Exp > now.Add(24*time.Hour).Unix() {
		t.Fatalf("claims %+v, want aud %s, sub %s, exp within 24h", claims, audience, c.Subject)
	}
}

func TestRequestAsPushServicesExpect(t *testing.T) {
	rec := &recorder{}
	rec.code.Store(http.StatusCreated)
	h, srv := newHarness(t, rec)
	b := newBrowser(t, srv.URL+"/push/one")
	m := pipeline.Message{Title: "T", Body: "B", ImageURL: "https://img.example/x.png", Data: map[string]string{"k": "v"}}
	id := "0190f7a2-1c3b-7d4e-8f5a-6b7c8d9e0f1a"
	if r := h.sender.Send(context.Background(), provider.Target{Token: b.token, Transactional: true, CollapseID: id}, m); r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	req := rec.last.Load()
	verifyVAPID(t, req.Header.Get("Authorization"), "https://"+h.host, h.cred, time.Unix(h.now.Load(), 0))
	for k, want := range map[string]string{
		"Content-Encoding": "aes128gcm", "TTL": "86400", "Urgency": "high", "Topic": strings.ReplaceAll(id, "-", ""),
	} {
		if got := req.Header.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	var got map[string]any
	if err := json.Unmarshal(decrypt(t, b.key, b.auth, *rec.body.Load()), &got); err != nil {
		t.Fatal(err)
	}
	if got["title"] != "T" || got["body"] != "B" || got["image"] != m.ImageURL || got["notification_id"] != id || got["data"].(map[string]any)["k"] != "v" {
		t.Fatalf("payload %v", got)
	}
	_ = h.sender.Send(context.Background(), provider.Target{Token: b.token}, m)
	if u := rec.last.Load().Header.Get("Urgency"); u != "normal" {
		t.Fatalf("a non-transactional message's urgency %q, want normal", u)
	}
	if rec.last.Load().Header.Get("Topic") != "" {
		t.Fatal("a Topic without a notification id")
	}
}

func TestAudienceIsTheOrigin(t *testing.T) {
	rec := &recorder{}
	rec.code.Store(http.StatusCreated)
	h, srv := newHarness(t, rec)
	b := newBrowser(t, strings.Replace(srv.URL, "https://", "HTTPS://", 1)+"/push/one")
	if r := h.sender.Send(context.Background(), provider.Target{Token: b.token}, msg); r.Class != provider.Sent {
		t.Fatalf("send: %+v", r)
	}
	verifyVAPID(t, rec.last.Load().Header.Get("Authorization"), "https://"+h.host, h.cred, time.Unix(h.now.Load(), 0))
}

func TestVAPIDTokenIsReusedThenRenewed(t *testing.T) {
	rec := &recorder{}
	rec.code.Store(http.StatusCreated)
	h, srv := newHarness(t, rec)
	tok := newBrowser(t, srv.URL+"/push/one").token
	authz := func() string {
		_ = h.sender.Send(context.Background(), provider.Target{Token: tok}, msg)
		return rec.last.Load().Header.Get("Authorization")
	}
	first := authz()
	h.now.Add(int64((10 * time.Hour).Seconds()))
	if authz() != first {
		t.Fatal("renewed a token 10h old")
	}
	h.now.Add(int64((90 * time.Minute).Seconds()))
	renewed := authz()
	if renewed == first {
		t.Fatal("kept a token an hour from expiring")
	}
	verifyVAPID(t, renewed, "https://"+h.host, h.cred, time.Unix(h.now.Load(), 0))
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	rec := &recorder{}
	rec.code.Store(http.StatusFound)
	h, srv := newHarness(t, rec)
	if r := h.sender.Send(context.Background(), provider.Target{Token: newBrowser(t, srv.URL+"/push/one").token}, msg); r.Class != provider.BadRequest {
		t.Fatalf("302: %+v, want bad request", r)
	}
	if rec.calls.Load() != 1 {
		t.Fatalf("%d requests", rec.calls.Load())
	}
}

func TestEndpointIsCheckedAgainWhenSending(t *testing.T) {
	rec := &recorder{}
	rec.code.Store(http.StatusCreated)
	h, srv := newHarness(t, rec)
	other := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	// Not invalid: a host left off the list by mistake must not deactivate its devices.
	if r := h.sender.Send(context.Background(), provider.Target{Token: newBrowser(t, other+"/push/one").token}, msg); r.Class != provider.BadRequest {
		t.Fatalf("an endpoint off the allowlist: %+v, want bad request", r)
	}
	if r := h.sender.Send(context.Background(), provider.Target{Token: `{"endpoint":"` + srv.URL + `/push/one","keys":{"p256dh":"AAAA","auth":"AAAA"}}`}, msg); r.Class != provider.Invalid {
		t.Fatalf("a subscription with unusable keys: %+v, want invalid", r)
	}
	if rec.calls.Load() != 0 {
		t.Fatal("sent to an endpoint off the allowlist")
	}
}

// A subscription made with another VAPID key is refused by its push service. Anyone can
// register one, so a refusal must not stop sends to other subscriptions.
func TestOneRefusedSubscriptionDoesNotStopOthers(t *testing.T) {
	var calls atomic.Int32
	h, srv := newHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.HasSuffix(r.URL.Path, "/bad") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	bad, good := newBrowser(t, srv.URL+"/push/bad").token, newBrowser(t, srv.URL+"/push/good").token
	for range 3 {
		if r := h.sender.Send(context.Background(), provider.Target{Token: bad}, msg); r.Class != provider.Credential {
			t.Fatalf("403: %+v, want credential", r)
		}
		if r := h.sender.Send(context.Background(), provider.Target{Token: good}, msg); r.Class != provider.Sent {
			t.Fatalf("after another subscription was refused: %+v, want sent", r)
		}
	}
	if calls.Load() != 6 {
		t.Fatalf("%d requests, want 6", calls.Load())
	}
}

func TestClassifiesAnswers(t *testing.T) {
	rec := &recorder{}
	h, srv := newHarness(t, rec)
	tok := newBrowser(t, srv.URL+"/push/one").token
	for code, want := range map[int]provider.Class{
		200: provider.Sent, 201: provider.Sent, 202: provider.Sent,
		404: provider.Invalid, 410: provider.Invalid,
		400: provider.BadRequest, 413: provider.BadRequest,
		429: provider.Retryable, 500: provider.Retryable, 502: provider.Retryable,
		401: provider.Credential, 403: provider.Credential,
	} {
		rec.code.Store(int32(code)) //nolint:gosec // small HTTP codes
		if r := h.sender.Send(context.Background(), provider.Target{Token: tok}, msg); r.Class != want {
			t.Errorf("%d: %v, want %v", code, r.Class, want)
		}
	}
}
