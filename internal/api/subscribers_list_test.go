package api_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/rezify-labs/rezify/internal/auth"
)

// Subscribers page by external id and search by prefix; a subscriber's devices list
// without their tokens (spec: dashboard v1, 2.3c).
func TestListSubscribersAndDevices(t *testing.T) {
	f := setup(t)
	w := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	r := f.key(t, f.dev, auth.ScopeSubscribersRead)
	ids := []string{"alice", "alina", "bob", "Ali", "ali%", "ali_x", "zed", "আলী"}
	for _, id := range ids {
		if code, raw := call(t, http.MethodPut, f.envURL(f.dev, "/subscribers/"+url.PathEscape(id)), w, `{"attributes":{"plan":"pro"}}`); code != http.StatusOK {
			t.Fatalf("upsert %s: %d %s", id, code, raw)
		}
	}
	pw := f.key(t, f.prod, auth.ScopeSubscribersWrite)
	call(t, http.MethodPut, f.envURL(f.prod, "/subscribers/alien"), pw, `{}`)

	list := func(q string) ([]string, string) {
		t.Helper()
		code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers?"+q), r, "")
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", q, code, raw)
		}
		var p struct {
			Subscribers []struct{ ExternalID string }
			Next        string `json:"nextPageToken"`
		}
		_ = json.Unmarshal([]byte(raw), &p)
		var out []string
		for _, s := range p.Subscribers {
			out = append(out, s.ExternalID)
		}
		return out, p.Next
	}
	var all []string
	for tok, first := "", true; first || tok != ""; first = false {
		var got []string
		got, tok = list("pageSize=3&pageToken=" + url.QueryEscape(tok))
		all = append(all, got...)
	}
	// Byte order ("C"): upper case first, then %, _, and non-ASCII last.
	if strings.Join(all, ",") != "Ali,ali%,ali_x,alice,alina,bob,zed,আলী" {
		t.Fatalf("all pages: %v", all)
	}
	for q, want := range map[string]string{
		"ali":  "ali%,ali_x,alice,alina", // case-sensitive; % and _ are literal
		"ali%": "ali%",
		"ali_": "ali_x",
		"আ":    "আলী",
		"zz":   "",
	} {
		if got, _ := list("prefix=" + url.QueryEscape(q)); strings.Join(got, ",") != want {
			t.Errorf("prefix %q: %v, want %s", q, got, want)
		}
	}
	got, next := list("prefix=ali&pageSize=2")
	if strings.Join(got, ",") != "ali%,ali_x" || next == "" {
		t.Fatalf("prefix page 1: %v %q", got, next)
	}
	if got, next = list("prefix=ali&pageSize=2&pageToken=" + url.QueryEscape(next)); strings.Join(got, ",") != "alice,alina" {
		t.Fatalf("prefix page 2: %v %q", got, next)
	}
	for _, bad := range []string{"pageSize=500", "pageToken=%21", "prefix=" + strings.Repeat("a", 256)} {
		if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers?"+bad), r, ""); code != http.StatusBadRequest {
			t.Errorf("%.30s: %d", bad, code)
		}
	}

	// Devices: active ones, never the token.
	token := "tok-" + strings.Repeat("x", 40)
	if code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/devices"), w, `{"subscriberExternalId":"alice","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"`+token+`","appVersion":"2.1"}`); code != http.StatusOK {
		t.Fatalf("register: %d %s", code, raw)
	}
	code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers/alice/devices"), r, "")
	if code != http.StatusOK || !strings.Contains(raw, "PROVIDER_FCM") || !strings.Contains(raw, `"appVersion":"2.1"`) || strings.Contains(raw, token) {
		t.Fatalf("devices: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/subscribers/nobody/devices"), r, ""); code != http.StatusNotFound {
		t.Errorf("devices of nobody: %d", code)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.prod, "/subscribers/alien/devices"), r, ""); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("another environment: %d", code)
	}
}
