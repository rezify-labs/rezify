package api_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

var testKeys = func() *secrets.KeyRing {
	r, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		panic(err)
	}
	return r
}()

type identity struct{ id, hash string }

func clientSetup(t *testing.T, o api.Options) fixture {
	t.Helper()
	o.IDVKeys = testKeys
	return setupWith(t, o)
}

func (f fixture) secret(t *testing.T, env uuid.UUID) []byte {
	t.Helper()
	s, err := idv.New(f.st, testKeys).Rotate(context.Background(), env, 0, "test")
	if err != nil {
		t.Fatal(err)
	}
	return []byte(s)
}

func clientCall(t *testing.T, f fixture, path, pk string, who *identity, body string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if pk != "" {
		req.Header.Set(api.HeaderAppKey, pk)
	}
	if who != nil {
		if who.id != "" {
			req.Header.Set(api.HeaderSubscriberID, who.id)
		}
		if who.hash != "" {
			req.Header.Set(api.HeaderSubscriberHash, who.hash)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func register(t *testing.T, f fixture, pk string, who *identity, token string) (int, string) {
	t.Helper()
	code, _, body := clientCall(t, f, "/v1/client/devices", pk, who, `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"`+token+`"}`)
	return code, body
}

func deactivate(t *testing.T, f fixture, pk string, who *identity, token string) (int, string) {
	t.Helper()
	code, _, body := clientCall(t, f, "/v1/client/devices:deactivate", pk, who, `{"provider":"PROVIDER_FCM","token":"`+token+`"}`)
	return code, body
}

// owner returns the external id of the subscriber a token belongs to ("" if anonymous)
// and whether it is active.
func owner(t *testing.T, f fixture, env uuid.UUID, token string) (string, bool) {
	t.Helper()
	ctx := context.Background()
	var ext string
	var active bool
	err := f.st.InEnv(ctx, env, func(q *db.Queries) error {
		d, err := q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: env, Provider: "fcm", Token: token})
		if err != nil {
			return err
		}
		active = d.Active
		if d.SubscriberID == nil {
			return nil
		}
		subs, err := q.GetSubscriberByID(ctx, db.GetSubscriberByIDParams{EnvID: env, ID: *d.SubscriberID})
		ext = subs.ExternalID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ext, active
}

func token() string { return "tok-" + uuid.NewString() }

func TestClientAnonymousAndVerifiedRegistration(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	alice := &identity{"alice", idv.Sign(sec, "alice")}

	anon := token()
	if code, body := register(t, f, pk, nil, anon); code != 200 || body != "{}" {
		t.Fatalf("anonymous register: %d %s", code, body)
	}
	if ext, active := owner(t, f, f.prod, anon); ext != "" || !active {
		t.Fatalf("anonymous device owner = %q active=%v", ext, active)
	}

	tok := token()
	if code, body := register(t, f, pk, alice, tok); code != 200 || body != "{}" {
		t.Fatalf("verified register: %d %s", code, body)
	}
	if ext, _ := owner(t, f, f.prod, tok); ext != "alice" {
		t.Fatalf("verified device owner = %q", ext)
	}

	// The same calls over the Connect protocol.
	code, _, body := clientCall(t, f, "/rezify.v1.ClientService/RegisterDevice", pk, alice,
		`{"platform":"PLATFORM_IOS","provider":"PROVIDER_APNS","token":"`+token()+`"}`)
	if code != 200 {
		t.Fatalf("Connect register: %d %s", code, body)
	}
}

func TestClientAuthenticationFailures(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	other := f.secret(t, f.dev)
	for name, c := range map[string]struct {
		pk   string
		who  *identity
		want int
	}{
		"no app key":                {"", nil, 401},
		"unknown app key":           {"pk_live_" + strings.Repeat("a", 32), nil, 401},
		"malformed app key":         {"pk_live_../../x", nil, 401},
		"a service key as app key":  {"rzf_live_" + strings.Repeat("a", 43), nil, 401},
		"id without hash":           {pk, &identity{id: "alice"}, 401},
		"another user's hash":       {pk, &identity{"alice", idv.Sign(sec, "bob")}, 401},
		"hash from another env":     {pk, &identity{"alice", idv.Sign(other, "alice")}, 401},
		"garbage hash":              {pk, &identity{"alice", "zz"}, 401},
		"hash without id":           {pk, &identity{hash: idv.Sign(sec, "alice")}, 400},
		"id longer than 255 bytes":  {pk, &identity{strings.Repeat("a", 256), "00"}, 400},
		"production key as dev key": {"pk_test_" + strings.TrimPrefix(pk, "pk_live_"), nil, 401},
	} {
		code, body := register(t, f, c.pk, c.who, token())
		if code != c.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, c.want)
		}
		if strings.Contains(body, "alice") || strings.Contains(body, f.prod.String()) {
			t.Errorf("%s: error echoes input: %s", name, body)
		}
	}
}

func TestServerAndClientCredentialsDoNotCross(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.dev)
	key := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	// A service key is not accepted by the client API.
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.url+"/v1/client/devices",
		strings.NewReader(`{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"t"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("service key on the client API: %d", resp.StatusCode)
	}
	// A public app key is not accepted by the server API.
	code, _, _ := clientCall(t, f, "/v1/environments/"+f.dev.String()+"/devices", pk, nil,
		`{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"t"}`)
	if code != 401 {
		t.Fatalf("app key on the server API: %d", code)
	}
	// Server methods are not reachable through the client server's path.
	code, _, _ = clientCall(t, f, "/rezify.v1.ClientService/UpsertSubscriber", pk, nil, `{}`)
	if code == 200 {
		t.Fatal("a server method answered on the client path")
	}
}

func TestAnonymousCallerCannotTakeOverAUsersDevice(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	alice := &identity{"alice", idv.Sign(sec, "alice")}
	bob := &identity{"bob", idv.Sign(sec, "bob")}
	tok := token()
	register(t, f, pk, alice, tok)

	// Someone holding only the public key and the token.
	if code, body := register(t, f, pk, nil, tok); code != 200 || body != "{}" {
		t.Fatalf("anonymous re-register: %d %s; must look like success", code, body)
	}
	if code, _ := deactivate(t, f, pk, nil, tok); code != 200 {
		t.Fatalf("anonymous deactivate: %d", code)
	}
	if code, _ := deactivate(t, f, pk, bob, tok); code != 200 {
		t.Fatalf("another user's deactivate: %d", code)
	}
	if ext, active := owner(t, f, f.prod, tok); ext != "alice" || !active {
		t.Fatalf("after others' calls: owner %q active=%v; want alice, active", ext, active)
	}

	// Alice logs out, then the app registers anonymously.
	if code, _ := deactivate(t, f, pk, alice, tok); code != 200 {
		t.Fatalf("own deactivate: %d", code)
	}
	if _, active := owner(t, f, f.prod, tok); active {
		t.Fatal("own deactivate left the device active")
	}
	register(t, f, pk, nil, tok)
	if ext, active := owner(t, f, f.prod, tok); ext != "" || !active {
		t.Fatalf("after logout and anonymous register: owner %q active=%v", ext, active)
	}

	// Bob logs in on the same phone: a verified registration moves the token.
	register(t, f, pk, alice, tok)
	register(t, f, pk, bob, tok)
	if ext, _ := owner(t, f, f.prod, tok); ext != "bob" {
		t.Fatalf("after bob's verified login: owner %q", ext)
	}
}

func TestDeactivateRevealsNothing(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	alice := &identity{"alice", idv.Sign(sec, "alice")}
	tok := token()
	register(t, f, pk, alice, tok)
	_, own := deactivate(t, f, pk, alice, tok)
	_, missing := deactivate(t, f, pk, alice, token())
	_, ghost := deactivate(t, f, pk, &identity{"nobody", idv.Sign(sec, "nobody")}, tok)
	if own != missing || own != ghost {
		t.Fatalf("responses differ: own %q, missing token %q, unknown subscriber %q", own, missing, ghost)
	}
}

func TestRelaxedVerificationInDevelopment(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.dev)
	sec := f.secret(t, f.dev)
	ctx := context.Background()
	if err := f.st.Admin(ctx, func(q *db.Queries) error {
		_, err := q.SetIDVRequired(ctx, db.SetIDVRequiredParams{ID: f.dev, IdvRequired: false})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tok := token()
	if code, body := register(t, f, pk, &identity{id: "dev-user"}, tok); code != 200 {
		t.Fatalf("unverified id where verification is relaxed: %d %s", code, body)
	}
	if ext, _ := owner(t, f, f.dev, tok); ext != "dev-user" {
		t.Fatalf("owner %q", ext)
	}
	// A hash that is sent is still checked, so signing bugs surface in development.
	if code, _ := register(t, f, pk, &identity{"dev-user", idv.Sign(sec, "someone-else")}, token()); code != 401 {
		t.Fatalf("wrong hash where verification is relaxed: %d, want 401", code)
	}
}

func TestRotatedSecretTakesEffectAfterTheCache(t *testing.T) {
	f := clientSetup(t, api.Options{ClientCacheTTL: 50 * time.Millisecond})
	pk := storetest.PublicKey(t, f.st, f.prod)
	old := f.secret(t, f.prod)
	if code, _ := register(t, f, pk, &identity{"alice", idv.Sign(old, "alice")}, token()); code != 200 {
		t.Fatalf("with the first secret: %d", code)
	}
	next := f.secret(t, f.prod) // grace 0: the old secret ends now
	time.Sleep(100 * time.Millisecond)
	if code, _ := register(t, f, pk, &identity{"alice", idv.Sign(old, "alice")}, token()); code != 401 {
		t.Fatalf("old secret after rotation without grace: %d, want 401", code)
	}
	if code, _ := register(t, f, pk, &identity{"alice", idv.Sign(next, "alice")}, token()); code != 200 {
		t.Fatalf("new secret: %d", code)
	}
}

func TestClientLimits(t *testing.T) {
	f := clientSetup(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerDevice: slow(1), ClientAuthFailures: slow(2)})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	tok := token()
	if code, _ := register(t, f, pk, nil, tok); code != 200 {
		t.Fatalf("first register: %d", code)
	}
	wantTooMany(t, func() (int, http.Header, string) {
		return clientCall(t, f, "/v1/client/devices", pk, nil, `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"`+tok+`"}`)
	})
	if code, _ := register(t, f, pk, nil, token()); code != 200 {
		t.Fatal("another device limited by the first device's calls")
	}
	// Wrong hashes are failed logins: after the allowance even a correct one is refused.
	for range 2 {
		register(t, f, pk, &identity{"alice", idv.Sign(sec, "mallory")}, token())
	}
	wantTooMany(t, func() (int, http.Header, string) {
		return clientCall(t, f, "/v1/client/devices", pk, &identity{"alice", idv.Sign(sec, "alice")},
			`{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"`+token()+`"}`)
	})
}

func TestClientCORS(t *testing.T) {
	f := clientSetup(t, api.Options{})
	preflight := func(path string) *http.Response {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodOptions, f.url+path, nil)
		req.Header.Set("Origin", "https://shop.example")
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "x-rezify-app-key, content-type")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	resp := preflight("/v1/client/devices")
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), api.HeaderSubscriberHash) ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("client preflight: %d %v", resp.StatusCode, resp.Header)
	}
	if resp := preflight("/v1/environments/" + f.dev.String() + "/devices"); resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("the server API answers CORS; browsers must not call it")
	}
	_, h, _ := clientCall(t, f, "/v1/client/devices", "", nil, `{}`)
	if h.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(h.Get("Access-Control-Expose-Headers"), "Retry-After") {
		t.Fatalf("client response headers: %v", h)
	}
}

func TestClientValidation(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.dev)
	for name, body := range map[string]string{
		"apns on android":  `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_APNS","token":"t"}`,
		"no token":         `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM"}`,
		"token too long":   `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"` + strings.Repeat("t", 4097) + `"}`,
		"version too long": `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"t","appVersion":"` + strings.Repeat("v", 65) + `"}`,
		"NUL in token":     `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"a\u0000b"}`,
	} {
		if code, _, b := clientCall(t, f, "/v1/client/devices", pk, nil, body); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, b)
		}
	}
}

// Phones share addresses behind carrier NAT: failed client logins must not lock out a
// backend calling the server API from the same address, nor the reverse.
func TestClientAndServerFailuresAreCountedApart(t *testing.T) {
	f := clientSetup(t, api.Options{Limiter: ratelimit.NewMemory(1000), ClientAuthFailures: slow(2), AuthFailures: slow(2)})
	pk := storetest.PublicKey(t, f.st, f.dev)
	good := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	for range 2 {
		register(t, f, "pk_test_"+strings.Repeat("z", 32), nil, token())
	}
	if code, _ := register(t, f, pk, nil, token()); code != 429 {
		t.Fatalf("client call after the client allowance: %d, want 429", code)
	}
	if code, _, body := do(t, http.MethodPut, f.subURL(f.dev, "u"), good, nil); code != 200 {
		t.Fatalf("server API locked out by client failures: %d %s", code, body)
	}
}

func TestClientPerEnvironmentLimit(t *testing.T) {
	f := clientSetup(t, api.Options{Limiter: ratelimit.NewMemory(1000), ClientPerEnv: slow(2)})
	dev, prod := storetest.PublicKey(t, f.st, f.dev), storetest.PublicKey(t, f.st, f.prod)
	for range 2 {
		if code, _ := register(t, f, dev, nil, token()); code != 200 {
			t.Fatalf("within the environment's allowance: %d", code)
		}
	}
	if code, _ := register(t, f, dev, nil, token()); code != 429 {
		t.Fatalf("beyond the environment's allowance: %d, want 429", code)
	}
	if code, _ := register(t, f, prod, nil, token()); code != 200 {
		t.Fatalf("another environment limited: %d", code)
	}
}

func TestDevicesPerSubscriberAreCapped(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	sec := f.secret(t, f.prod)
	alice := &identity{"alice", idv.Sign(sec, "alice")}
	var toks []string
	for range api.MaxDevicesPerSubscriber + 5 {
		tok := token()
		toks = append(toks, tok)
		if code, _ := register(t, f, pk, alice, tok); code != 200 {
			t.Fatalf("register: %d", code)
		}
	}
	active := 0
	for i, tok := range toks {
		_, on := owner(t, f, f.prod, tok)
		if on {
			active++
		}
		if i < 5 && on {
			t.Errorf("device %d, among the least recently seen, is still active", i)
		}
	}
	if active != api.MaxDevicesPerSubscriber {
		t.Fatalf("%d active devices, want %d", active, api.MaxDevicesPerSubscriber)
	}
}

// Callers choose tokens, so per-device buckets live in their own limiter and cannot push
// address or failed-login buckets out of a memory limiter.
func TestDeviceBucketsUseTheirOwnLimiter(t *testing.T) {
	main, devices := ratelimit.NewMemory(1000), ratelimit.NewMemory(1000)
	f := clientSetup(t, api.Options{Limiter: main, DeviceLimiter: devices, PerDevice: slow(5), ClientPerIP: ratelimit.Limit{Rate: 1, Burst: 100}})
	pk := storetest.PublicKey(t, f.st, f.dev)
	for range 10 {
		register(t, f, pk, nil, token())
	}
	if devices.Len() != 10 || main.Len() != 1 {
		t.Fatalf("device limiter holds %d keys (want 10), main limiter %d (want 1, the address)", devices.Len(), main.Len())
	}
}
