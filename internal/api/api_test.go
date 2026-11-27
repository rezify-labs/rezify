package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/google/uuid"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

type fixture struct {
	url       string
	dev, prod uuid.UUID
	authn     *auth.Authenticator
	svc       uuid.UUID
	st        *store.Store
}

func setup(t *testing.T) fixture { return setupWith(t, api.Options{}) }

func setupWith(t *testing.T, o api.Options) fixture {
	t.Helper()
	st := storetest.Get(t)
	a := auth.New(st)
	h, err := api.New(st, a, slog.New(slog.DiscardHandler), o)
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
	return fixture{url: srv.URL, dev: dev, prod: prod, authn: a, svc: storetest.NewService(t, st), st: st}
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
	_ = rezifyv1.File_rezify_v1_subscribers_proto // registers the package's files
	_ = rezifyv1.File_rezify_v1_client_proto
	_ = rezifyv1.File_rezify_v1_dashboard_proto
	_ = rezifyv1.File_rezify_v1_templates_proto
	_ = rezifyv1.File_rezify_v1_webhooks_proto
	_ = rezifyv1.File_rezify_v1_notifications_proto
	checked := 0
	protoregistry.GlobalFiles.RangeFilesByPackage("rezify.v1", func(fd protoreflect.FileDescriptor) bool {
		services := fd.Services()
		for i := range services.Len() {
			s := services.Get(i)
			methods := s.Methods()
			for j := range methods.Len() {
				checked++
				proc := "/" + string(s.FullName()) + "/" + string(methods.Get(j).Name())
				_, scoped := api.ScopeFor(proc)
				client, dash := api.IsClientProcedure(proc), api.IsDashboardProcedure(proc)
				// Server methods are served to members too (each with a permission, checked
				// in TestEveryServerProcedureHasADashboardPermission); client methods are
				// apps' alone.
				if client && (scoped || dash) || !client && !scoped && !dash {
					t.Errorf("%s must be a client method only, or a server and/or dashboard method with a scope or permission", proc)
				}
			}
		}
		return true
	})
	if checked == 0 {
		t.Fatal("no rezify.v1 methods found")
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

// 1.5 MiB is over Rezify's 1 MiB limit but under Vanguard's 4 MiB default, so only the
// configured limit can produce ResourceExhausted; the 8 KiB attribute check would say 400.
func TestBodySizeIsLimited(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	blob := strings.Repeat("x", 3<<19)
	if code, body := call(t, http.MethodPut, f.subURL(f.dev, "u"), k, `{"attributes":{"blob":"`+blob+`"}}`); code != 429 {
		t.Fatalf("REST 1.5 MiB body: %d %s, want 429", code, body)
	}
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	client := rezifyv1connect.NewSubscriberServiceClient(connect.NewClient(
		connecthttp.NewTransport(&http.Client{Transport: &http.Transport{Protocols: p}}, f.url, connecthttp.WithGRPC())))
	ctx, info := connect.NewClientContext(context.Background())
	info.RequestHeader().Set("Authorization", "Bearer "+k)
	attrs, _ := structpb.NewStruct(map[string]any{"blob": blob})
	_, err := client.UpsertSubscriber(ctx, &rezifyv1.UpsertSubscriberRequest{EnvironmentId: f.dev.String(), ExternalId: "u", Attributes: attrs})
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeResourceExhausted {
		t.Fatalf("gRPC 1.5 MiB message: %v, want resource_exhausted", err)
	}
}

func TestStoredAttributesStayWithinLimits(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	batch := func(prefix string, n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `"` + prefix + strings.Repeat("k", i%7) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `":1`
		}
		return `{"attributes":{` + strings.Join(parts, ",") + `}}`
	}
	if code, body := call(t, http.MethodPut, f.subURL(f.dev, "grow"), k, batch("a", 30)); code != 200 {
		t.Fatalf("first batch: %d %s", code, body)
	}
	if code, body := call(t, http.MethodPut, f.subURL(f.dev, "grow"), k, batch("b", 30)); code != 400 {
		t.Fatalf("merging past 50 keys: %d %s, want 400", code, body)
	}
	long := strings.Repeat("v", 3000)
	for i, want := range []int{200, 200, 200, 400} {
		body := `{"attributes":{"big` + string(rune('a'+i)) + `":"` + long + `"}}`
		if code, b := call(t, http.MethodPut, f.subURL(f.dev, "heavy"), k, body); code != want {
			t.Fatalf("write %d of 3 KB: %d %s, want %d", i+1, code, b, want)
		}
	}
}

func TestNULBytesAreRejectedNotLogged(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	devices := f.url + "/v1/environments/" + f.dev.String() + "/devices"
	for name, c := range map[string]struct{ method, url, body string }{
		"token":           {http.MethodPost, devices, `{"platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"a\u0000b"}`},
		"subscriber id":   {http.MethodPost, devices, `{"subscriberExternalId":"x\u0000","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"t"}`},
		"attribute value": {http.MethodPut, f.subURL(f.dev, "u"), `{"attributes":{"a":"\u0000"}}`},
		"nested value":    {http.MethodPut, f.subURL(f.dev, "u"), `{"attributes":{"a":{"b":["\u0000"]}}}`},
		"path":            {http.MethodPut, f.url + "/v1/environments/" + f.dev.String() + "/subscribers/u%00", `{}`},
	} {
		if code, body := call(t, c.method, c.url, k, c.body); code != 400 {
			t.Errorf("%s: %d %s, want 400", name, code, body)
		}
	}
}

func TestBearerSchemeParsing(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersRead)
	for header, want := range map[string]int{
		"Bearer " + k:  404, // authenticated; the subscriber simply does not exist
		"bearer " + k:  404,
		"Bearer  " + k: 404,
		k:              401, // a bare key is not a credential
		"Basic " + k:   401,
	} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, f.subURL(f.dev, "nobody"), nil)
		req.Header.Set("Authorization", header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("Authorization %q: %d, want %d", header[:min(len(header), 12)], resp.StatusCode, want)
		}
	}
}

func TestServerDevicesPerSubscriberAreCapped(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	url := f.url + "/v1/environments/" + f.dev.String() + "/devices"
	for i := range api.MaxServerDevicesPerSubscriber + 3 {
		body := fmt.Sprintf(`{"subscriberExternalId":"busy","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"t-%d"}`, i)
		if code, raw := call(t, http.MethodPost, url, k, body); code != 200 {
			t.Fatalf("register %d: %d %s", i, code, raw)
		}
	}
	ctx := context.Background()
	var active int
	_ = f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		s, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: f.dev, ExternalID: "busy"})
		if err != nil {
			return err
		}
		d, err := q.ListActiveDevicesForSubscribers(ctx, db.ListActiveDevicesForSubscribersParams{EnvID: f.dev, SubscriberIds: []uuid.UUID{s.ID}})
		active = len(d)
		return err
	})
	if active != api.MaxServerDevicesPerSubscriber {
		t.Fatalf("%d active devices, want %d", active, api.MaxServerDevicesPerSubscriber)
	}
}

func TestVendorProvidersAndInstallationIDs(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	url := f.url + "/v1/environments/" + f.dev.String() + "/devices"
	reg := func(provider, platform, inst string) int {
		code, _ := call(t, http.MethodPost, url, k, fmt.Sprintf(`{"subscriberExternalId":"u","platform":"%s","provider":"%s","token":"%s","installationId":"%s"}`, platform, provider, provider+"-tok", inst))
		return code
	}
	for _, p := range []string{"PROVIDER_XIAOMI", "PROVIDER_OPPO", "PROVIDER_VIVO", "PROVIDER_HONOR"} {
		if c := reg(p, "PLATFORM_ANDROID", "phone-1"); c != 200 {
			t.Errorf("%s on android: %d", p, c)
		}
		if c := reg(p, "PLATFORM_IOS", "phone-1"); c != 400 {
			t.Errorf("%s on ios: %d, want 400", p, c)
		}
	}
	if c := reg("PROVIDER_FCM", "PLATFORM_ANDROID", strings.Repeat("i", 129)); c != 400 {
		t.Errorf("installation id over 128 characters: %d", c)
	}
	ctx := context.Background()
	var d db.Device
	_ = f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		var err error
		d, err = q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: f.dev, Provider: "xiaomi", Token: "PROVIDER_XIAOMI-tok"})
		return err
	})
	if d.InstallationID == nil || *d.InstallationID != "phone-1" {
		t.Fatalf("installation id stored as %v", d.InstallationID)
	}
	// Registering again without an installation id keeps it.
	reg("PROVIDER_XIAOMI", "PLATFORM_ANDROID", "")
	_ = f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		var err error
		d, err = q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: f.dev, Provider: "xiaomi", Token: "PROVIDER_XIAOMI-tok"})
		return err
	})
	if d.InstallationID == nil {
		t.Fatal("a registration without an installation id cleared it")
	}
}
