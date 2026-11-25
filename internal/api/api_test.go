package api_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

type fixture struct {
	url       string
	dev, prod uuid.UUID
	authn     *auth.Authenticator
	svc       uuid.UUID
}

func setup(t *testing.T) fixture {
	t.Helper()
	st := storetest.Get(t)
	a := auth.New(st)
	h, err := api.New(st, a, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv.Config.Protocols = p
	srv.Start()
	t.Cleanup(srv.Close)
	dev, prod := storetest.NewEnvs(t, st)
	return fixture{url: srv.URL, dev: dev, prod: prod, authn: a, svc: storetest.NewService(t, st)}
}

func (f fixture) key(t *testing.T, env uuid.UUID, scopes ...string) string {
	t.Helper()
	k, _, err := f.authn.CreateKey(context.Background(), auth.CreateKeyRequest{ServiceID: f.svc, EnvIDs: []uuid.UUID{env}, Scopes: scopes, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func call(t *testing.T, method, url, key, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (f fixture) subURL(env uuid.UUID, ext string) string {
	return f.url + "/v1/environments/" + env.String() + "/subscribers/" + ext
}

// Deny by default: a procedure added to the contract without a scope is unreachable.
func TestEveryProcedureDeclaresAScope(t *testing.T) {
	services := rezifyv1.File_rezify_v1_subscribers_proto.Services()
	for i := range services.Len() {
		s := services.Get(i)
		methods := s.Methods()
		for j := range methods.Len() {
			proc := "/" + string(s.FullName()) + "/" + string(methods.Get(j).Name())
			if _, ok := api.ScopeFor(proc); !ok {
				t.Errorf("%s has no scope; it would be denied to every key", proc)
			}
		}
	}
	if _, ok := api.ScopeFor("/rezify.v1.SubscriberService/Nope"); ok {
		t.Fatal("unknown procedure has a scope")
	}
}

func TestUpsertAndGetOverREST(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite, auth.ScopeSubscribersRead)
	code, body := call(t, http.MethodPut, f.subURL(f.dev, "user-42"), k, `{"locale":"bn-BD","timezone":"Asia/Dhaka","attributes":{"plan":"free"}}`)
	if code != 200 || !strings.Contains(body, `"externalId":"user-42"`) || !strings.Contains(body, `"plan":"free"`) {
		t.Fatalf("upsert: %d %s", code, body)
	}
	code, body = call(t, http.MethodPut, f.subURL(f.dev, "user-42"), k, `{"attributes":{"plan":"premium"}}`)
	if code != 200 || !strings.Contains(body, `"locale":"bn-BD"`) || !strings.Contains(body, `"plan":"premium"`) {
		t.Fatalf("second upsert should keep locale and merge attributes: %d %s", code, body)
	}
	code, body = call(t, http.MethodGet, f.subURL(f.dev, "user-42"), k, "")
	if code != 200 || !strings.Contains(body, `"timezone":"Asia/Dhaka"`) {
		t.Fatalf("get: %d %s", code, body)
	}
}

func TestGRPCReachesTheSameHandlers(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	client := rezifyv1connect.NewSubscriberServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: &http.Transport{Protocols: p}}, f.url, connecthttp.WithGRPC())))
	ctx, info := connect.NewClientContext(context.Background())
	info.RequestHeader().Set("Authorization", "Bearer "+k)
	res, err := client.UpsertSubscriber(ctx, &rezifyv1.UpsertSubscriberRequest{EnvironmentId: f.dev.String(), ExternalId: "grpc-user"})
	if err != nil || res.GetSubscriber().GetExternalId() != "grpc-user" {
		t.Fatalf("gRPC upsert: %v %v", res, err)
	}
	_, err = client.UpsertSubscriber(context.Background(), &rezifyv1.UpsertSubscriberRequest{EnvironmentId: f.dev.String(), ExternalId: "x"})
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnauthenticated {
		t.Fatalf("gRPC without key: %v", err)
	}
}

func TestAccessRules(t *testing.T) {
	f := setup(t)
	devWriter := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	devReader := f.key(t, f.dev, auth.ScopeSubscribersRead)
	for name, c := range map[string]struct {
		method, url, key string
		want             int
	}{
		"no key":                 {http.MethodPut, f.subURL(f.dev, "u"), "", 401},
		"malformed key":          {http.MethodPut, f.subURL(f.dev, "u"), "nope", 401},
		"unknown key":            {http.MethodPut, f.subURL(f.dev, "u"), "rzf_test_" + strings.Repeat("a", 43), 401},
		"another environment":    {http.MethodPut, f.subURL(f.prod, "u"), devWriter, 403},
		"missing scope":          {http.MethodPut, f.subURL(f.dev, "u"), devReader, 403},
		"environment not a uuid": {http.MethodPut, f.url + "/v1/environments/abc/subscribers/u", devWriter, 400},
	} {
		code, body := call(t, c.method, c.url, c.key, `{}`)
		if code != c.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, c.want)
		}
		if strings.Contains(body, f.prod.String()) || strings.Contains(body, f.dev.String()) {
			t.Errorf("%s: error echoes an id: %s", name, body)
		}
	}
}

func TestSubscriberValidation(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	for name, c := range map[string]struct{ ext, body string }{
		"external id too long": {strings.Repeat("a", 256), `{}`},
		"bad timezone":         {"u", `{"timezone":"Mars/Olympus"}`},
		"bad locale":           {"u", `{"locale":"x"}`},
		"too many attributes":  {"u", `{"attributes":{` + manyAttrs(51) + `}}`},
	} {
		if code, body := call(t, http.MethodPut, f.subURL(f.dev, c.ext), k, c.body); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	code, body := call(t, http.MethodGet, f.subURL(f.dev, "missing-user"), f.key(t, f.dev, auth.ScopeSubscribersRead), "")
	if code != 404 || strings.Contains(body, "missing-user") {
		t.Fatalf("missing subscriber: %d %s", code, body)
	}
}

func manyAttrs(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `"k` + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":1`
	}
	return strings.Join(parts, ",")
}

func TestDevices(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	devices := f.url + "/v1/environments/" + f.dev.String() + "/devices"
	code, body := call(t, http.MethodPost, devices, k, `{"subscriberExternalId":"alice","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"tok-1"}`)
	if code != 200 || !strings.Contains(body, `"subscriberExternalId":"alice"`) || strings.Contains(body, "tok-1") {
		t.Fatalf("register: %d %s (the token must not be echoed)", code, body)
	}
	code, body = call(t, http.MethodPost, devices, k, `{"subscriberExternalId":"bob","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"tok-1"}`)
	if code != 200 || !strings.Contains(body, `"subscriberExternalId":"bob"`) {
		t.Fatalf("token should move to bob: %d %s", code, body)
	}
	for name, b := range map[string]string{
		"apns on android": `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_APNS","token":"t"}`,
		"webpush on ios":  `{"platform":"PLATFORM_IOS","provider":"PROVIDER_WEBPUSH","token":"t"}`,
		"no token":        `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM"}`,
		"no platform":     `{"provider":"PROVIDER_FCM","token":"t"}`,
		"token too long":  `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"` + strings.Repeat("t", 4097) + `"}`,
	} {
		if code, body := call(t, http.MethodPost, devices, k, b); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
	code, body = call(t, http.MethodPost, devices+":deactivate", k, `{"provider":"PROVIDER_FCM","token":"tok-1"}`)
	if code != 200 || !strings.Contains(body, `"deactivated":true`) {
		t.Fatalf("deactivate: %d %s", code, body)
	}
	code, body = call(t, http.MethodPost, devices+":deactivate", k, `{"provider":"PROVIDER_FCM","token":"tok-1"}`)
	if code != 200 || strings.Contains(body, `"deactivated":true`) {
		t.Fatalf("second deactivate should report false: %d %s", code, body)
	}
}

func TestBodySizeIsLimited(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	big := `{"attributes":{"blob":"` + strings.Repeat("x", 2<<20) + `"}}`
	if code, _ := call(t, http.MethodPut, f.subURL(f.dev, "u"), k, big); code < 400 {
		t.Fatalf("2 MiB body accepted with %d", code)
	}
}
