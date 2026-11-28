package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
)

// Admins upload, list, test and delete credentials from the dashboard; the secret is
// never returned, a bad file is refused without quoting it, and others are refused.
func TestDashboardCredentials(t *testing.T) {
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	var tested string
	f := setupWith(t, api.Options{CredentialKeys: keys, TestSend: func(_ context.Context, _ uuid.UUID, p, token string) (provider.Result, error) {
		tested = p + ":" + token
		return provider.Result{Class: provider.Sent, MessageID: "m-1"}, nil
	}})
	app := f.appOf(t, f.dev)
	login := func(role string) session {
		_, email := f.newMember(t, false, map[uuid.UUID]string{app: role})
		return f.mustLogin(t, email)
	}
	admin, editor := login("admin"), login("editor")
	base := f.url + "/v1/dashboard/environments/" + f.dev.String() + "/credentials"

	vapid, err := webpush.Generate("mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	file, _ := json.Marshal(vapid)
	body, _ := json.Marshal(map[string]string{"secret": string(file)})

	if r := dcall(t, http.MethodPut, base+"/webpush", editor, string(body)); r.status != http.StatusForbidden {
		t.Fatalf("an editor uploading: %d", r.status)
	}
	if r := dcall(t, http.MethodPut, base+"/webpush", admin, `{"secret":"not a key SECRETVALUE"}`); r.status != http.StatusBadRequest || strings.Contains(r.body, "SECRETVALUE") {
		t.Fatalf("a bad file: %d %s", r.status, r.body)
	}
	// The app's google-services.json is the usual mistake for FCM: say so, quoting nothing.
	gs, _ := json.Marshal(map[string]string{"secret": `{"project_info":{"project_id":"SECRETPROJECT"},"client":[{"api_key":[{"current_key":"SECRETKEY"}]}]}`})
	if r := dcall(t, http.MethodPut, base+"/fcm", admin, string(gs)); r.status != http.StatusBadRequest ||
		!strings.Contains(r.body, "google-services.json") || !strings.Contains(r.body, "Service accounts") || strings.Contains(r.body, "SECRET") {
		t.Errorf("google-services.json as an fcm credential: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodPut, base+"/nope", admin, string(body)); r.status != http.StatusBadRequest {
		t.Fatalf("an unknown provider: %d", r.status)
	}
	r := dcall(t, http.MethodPut, base+"/webpush", admin, string(body))
	if r.status != http.StatusOK || !strings.Contains(r.body, "fingerprint") || strings.Contains(r.body, vapid.PrivateKey) {
		t.Fatalf("upload: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodGet, base, admin, ""); !strings.Contains(r.body, `"webpush"`) || strings.Contains(r.body, vapid.PrivateKey) {
		t.Fatalf("list: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodPost, base+"/webpush/test", admin, `{"token":"tok-123"}`); r.status != http.StatusOK || !strings.Contains(r.body, `"sent"`) || tested != "webpush:tok-123" {
		t.Fatalf("test send: %d %s (%s)", r.status, r.body, tested)
	}
	if r := dcall(t, http.MethodPost, base+"/webpush/test", admin, `{"token":""}`); r.status != http.StatusBadRequest {
		t.Fatalf("an empty token: %d", r.status)
	}
	if r := dcall(t, http.MethodDelete, base+"/webpush", admin, ""); r.status != http.StatusOK {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	if r := dcall(t, http.MethodDelete, base+"/webpush", admin, ""); r.status != http.StatusNotFound {
		t.Fatalf("delete twice: %d", r.status)
	}
	key := f.key(t, f.dev, "notifications:send")
	if code, _ := call(t, http.MethodGet, base, key, ""); code < 400 {
		t.Fatalf("an API key listing credentials: %d", code)
	}
}

// Test sends are limited per environment, whoever asks: two admins share the budget,
// and another environment has its own.
func TestDashboardTestSendLimit(t *testing.T) {
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	f := setupWith(t, api.Options{
		CredentialKeys: keys, Limiter: ratelimit.NewMemory(1000), DashboardTestSends: slow(2),
		TestSend: func(context.Context, uuid.UUID, string, string) (provider.Result, error) {
			return provider.Result{Class: provider.Sent}, nil
		},
	})
	app := f.appOf(t, f.dev)
	_, a := f.newMember(t, false, map[uuid.UUID]string{app: "admin"})
	_, b := f.newMember(t, false, map[uuid.UUID]string{app: "admin"})
	sa, sb := f.mustLogin(t, a), f.mustLogin(t, b)
	test := func(s session, env uuid.UUID) reply {
		return dcall(t, http.MethodPost, f.url+"/v1/dashboard/environments/"+env.String()+"/credentials/webpush/test", s, `{"token":"tok"}`)
	}
	for i, s := range []session{sa, sb} {
		if r := test(s, f.dev); r.status != http.StatusOK {
			t.Fatalf("test send %d: %d %s", i, r.status, r.body)
		}
	}
	r := test(sa, f.dev)
	if r.status != http.StatusTooManyRequests || r.header.Get("Retry-After") == "" {
		t.Fatalf("third test send: %d %s", r.status, r.body)
	}
	if r := test(sb, f.prod); r.status != http.StatusOK {
		t.Fatalf("another environment: %d %s", r.status, r.body)
	}
}
