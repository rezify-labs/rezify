package api_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// UnifiedPush is off until an admin allows a push server: both APIs refuse endpoints on
// any other, without echoing them, and accept them once allowed.
func TestUnifiedPushNeedsAnAllowedServer(t *testing.T) {
	var hosts atomic.Value
	hosts.Store([]string{})
	o := api.Options{PushServers: func() ([]string, bool) { return hosts.Load().([]string), true }}
	f := setupWith(t, o)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	devices := f.url + "/v1/environments/" + f.dev.String() + "/devices"
	sub := pushSubscription(t, "https://ntfy.example.org/upAbCdEf123?up=1")
	register := func(token, platform string) (int, string) {
		return call(t, http.MethodPost, devices, k, deviceBody(t, map[string]string{
			"subscriberExternalId": "degoogled", "platform": platform, "provider": "PROVIDER_UNIFIEDPUSH", "token": token,
		}))
	}
	if code, body := register(sub, "PLATFORM_ANDROID"); code != 400 || strings.Contains(body, "ntfy") {
		t.Fatalf("no server allowed: %d %s, want 400 without the endpoint", code, body)
	}
	hosts.Store([]string{"ntfy.example.org"})
	if code, body := register(sub, "PLATFORM_ANDROID"); code != 200 {
		t.Fatalf("allowed server: %d %s", code, body)
	}
	if code, _ := register(sub, "PLATFORM_IOS"); code != 400 {
		t.Fatalf("UnifiedPush on iOS: %d, want 400", code)
	}
	for name, ep := range map[string]string{
		"other host":    "https://evil.example.org/up",
		"http":          "http://ntfy.example.org/up",
		"metadata":      "https://169.254.169.254/latest",
		"browser host":  "https://fcm.googleapis.com/fcm/send/abc", // not a reviewed UnifiedPush server
		"long endpoint": "https://ntfy.example.org/" + strings.Repeat("a", 1000),
	} {
		if code, body := register(pushSubscription(t, ep), "PLATFORM_ANDROID"); code != 400 || strings.Contains(body, "example") || strings.Contains(body, "googleapis") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	code, body := call(t, http.MethodPost, devices+":deactivate", k, deviceBody(t, map[string]string{"provider": "PROVIDER_UNIFIEDPUSH", "token": sub}))
	if code != 200 || !strings.Contains(body, `"deactivated":true`) {
		t.Fatalf("deactivate: %d %s", code, body)
	}
}

func TestClientUnifiedPushNeedsAnAllowedServer(t *testing.T) {
	var hosts atomic.Value
	hosts.Store([]string{})
	f := clientSetup(t, api.Options{PushServers: func() ([]string, bool) { return hosts.Load().([]string), true }})
	pk := storetest.PublicKey(t, f.st, f.dev)
	sub := pushSubscription(t, "https://ntfy.example.org/upXyZ")
	reg := func() int {
		code, _, _ := clientCall(t, f, "/v1/client/devices", pk, nil, deviceBody(t, map[string]string{
			"platform": "PLATFORM_ANDROID", "provider": "PROVIDER_UNIFIEDPUSH", "token": sub,
		}))
		return code
	}
	if c := reg(); c != 400 {
		t.Fatalf("no server allowed: %d", c)
	}
	hosts.Store([]string{"ntfy.example.org"})
	if c := reg(); c != 200 {
		t.Fatalf("allowed server: %d", c)
	}
}

// Without a push server list the API allows none.
func TestUnifiedPushIsOffByDefault(t *testing.T) {
	f := setup(t)
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	code, _ := call(t, http.MethodPost, f.url+"/v1/environments/"+f.dev.String()+"/devices", k, deviceBody(t, map[string]string{
		"subscriberExternalId": "u", "platform": "PLATFORM_ANDROID", "provider": "PROVIDER_UNIFIEDPUSH",
		"token": pushSubscription(t, "https://ntfy.sh/upAbc"),
	}))
	if code != 400 {
		t.Fatalf("UnifiedPush with no list: %d, want 400", code)
	}
}

// Until the list has been read, registration is unavailable (retry), not refused.
func TestUnifiedPushListUnknownIsUnavailable(t *testing.T) {
	f := setupWith(t, api.Options{PushServers: func() ([]string, bool) { return nil, false }})
	k := f.key(t, f.dev, auth.ScopeSubscribersWrite)
	code, _ := call(t, http.MethodPost, f.url+"/v1/environments/"+f.dev.String()+"/devices", k, deviceBody(t, map[string]string{
		"subscriberExternalId": "u", "platform": "PLATFORM_ANDROID", "provider": "PROVIDER_UNIFIEDPUSH",
		"token": pushSubscription(t, "https://ntfy.sh/upAbc"),
	}))
	if code != http.StatusServiceUnavailable {
		t.Fatalf("unknown list: %d, want 503", code)
	}
}
