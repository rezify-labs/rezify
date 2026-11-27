package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func compact(s string) string { return strings.ReplaceAll(s, " ", "") }

func TestServerQuietHours(t *testing.T) {
	f := setup(t)
	w := f.key(t, f.dev, auth.ScopeSubscribersWrite, auth.ScopeSubscribersRead)
	if code, _ := call(t, http.MethodPut, f.subURL(f.dev, "alice"), w, `{}`); code != http.StatusOK {
		t.Fatal(code)
	}
	url := f.subURL(f.dev, "alice") + "/preferences"
	// Quiet hours need a timezone: alice has none yet.
	if code, raw := call(t, http.MethodPut, url, w, `{"quietHours":{"startMinute":1320,"endMinute":420}}`); code != http.StatusBadRequest || !strings.Contains(raw, "timezone") {
		t.Fatalf("without a timezone: %d %s", code, raw)
	}
	for _, bad := range []string{
		`{"quietHours":{"startMinute":1320,"endMinute":1320,"timezone":"Asia/Dhaka"}}`,
		`{"quietHours":{"startMinute":-1,"endMinute":420,"timezone":"Asia/Dhaka"}}`,
		`{"quietHours":{"startMinute":1320,"endMinute":1440,"timezone":"Asia/Dhaka"}}`,
		`{"quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Mars/Olympus"}}`,
		`{"quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Local"}}`,
		`{"quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Asia/Dhaka"},"clearQuietHours":true}`,
		`{}`,
	} {
		if code, raw := call(t, http.MethodPut, url, w, bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, code, raw)
		}
	}
	// Quiet hours alone, with a timezone, which is also stored on the subscriber.
	if code, raw := call(t, http.MethodPut, url, w, `{"quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Asia/Dhaka"}}`); code != http.StatusOK {
		t.Fatalf("set: %d %s", code, raw)
	}
	code, raw := call(t, http.MethodGet, url, w, "")
	if code != http.StatusOK || !strings.Contains(compact(raw), `"quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Asia/Dhaka"}`) {
		t.Fatalf("get: %d %s", code, raw)
	}
	if _, raw := call(t, http.MethodGet, f.subURL(f.dev, "alice"), w, ""); !strings.Contains(compact(raw), `"timezone":"Asia/Dhaka"`) {
		t.Fatalf("the subscriber's timezone was not set: %s", raw)
	}
	// Now the timezone is known, it may be left out; preferences may come along.
	if code, raw := call(t, http.MethodPut, url, w, `{"preferences":[{"category":"marketing","enabled":false}],"quietHours":{"startMinute":0,"endMinute":360}}`); code != http.StatusOK {
		t.Fatalf("set with preferences: %d %s", code, raw)
	}
	if _, raw := call(t, http.MethodGet, url, w, ""); !strings.Contains(compact(raw), `"endMinute":360`) || !strings.Contains(raw, "marketing") {
		t.Fatalf("get after: %s", raw)
	}
	// Preferences alone leave quiet hours as they are.
	_, _ = call(t, http.MethodPut, url, w, `{"preferences":[{"category":"news","enabled":false}]}`)
	if _, raw := call(t, http.MethodGet, url, w, ""); !strings.Contains(compact(raw), `"endMinute":360`) {
		t.Fatalf("preferences cleared quiet hours: %s", raw)
	}
	if code, raw := call(t, http.MethodPut, url, w, `{"clearQuietHours":true}`); code != http.StatusOK {
		t.Fatalf("clear: %d %s", code, raw)
	}
	if _, raw := call(t, http.MethodGet, url, w, ""); strings.Contains(compact(raw), `"quietHours":{`) {
		t.Fatalf("after clearing: %s", raw)
	}
	if code, _ := call(t, http.MethodPut, f.subURL(f.dev, "nobody")+"/preferences", w, `{"clearQuietHours":true}`); code != http.StatusNotFound {
		t.Errorf("unknown subscriber: %d", code)
	}
}

func TestClientQuietHours(t *testing.T) {
	f := clientSetup(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.prod)
	alice := &identity{"alice", idv.Sign(f.secret(t, f.prod), "alice")}
	set := `{"quietHours":{"startMinute":1320,"endMinute":420,"timezone":"Europe/London"}}`
	if code, _, _ := clientCall(t, f, "/rezify.v1.ClientService/SetPreferences", pk, nil, set); code != http.StatusForbidden {
		t.Fatalf("anonymous: %d, want 403", code)
	}
	if code, _, raw := clientCall(t, f, "/rezify.v1.ClientService/SetPreferences", pk, alice, set); code != http.StatusOK {
		t.Fatalf("set: %d %s", code, raw)
	}
	if code, _, raw := clientCall(t, f, "/rezify.v1.ClientService/GetPreferences", pk, alice, `{}`); code != http.StatusOK || !strings.Contains(compact(raw), `"timezone":"Europe/London"`) {
		t.Fatalf("get: %d %s", code, raw)
	}
	if _, raw := call(t, http.MethodGet, f.subURL(f.prod, "alice")+"/preferences", f.key(t, f.prod, auth.ScopeSubscribersRead), ""); !strings.Contains(compact(raw), `"startMinute":1320`) {
		t.Fatalf("server view: %s", raw)
	}
	if code, _, raw := clientCall(t, f, "/rezify.v1.ClientService/SetPreferences", pk, alice, `{"clearQuietHours":true}`); code != http.StatusOK {
		t.Fatalf("clear: %d %s", code, raw)
	}
}

// GetNotification counts the subscribers still held for their quiet hours.
func TestGetNotificationCountsHeld(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeSend, auth.ScopeAnalyticsRead)
	_, r, raw := send(t, f, key, okBody)
	if r.Notification.ID == "" {
		t.Fatalf("send: %s", raw)
	}
	nid := uuid.MustParse(r.Notification.ID)
	rows := []byte(`[{"id":"` + uuid.NewString() + `","due_at":"2030-01-01T07:00:00Z","subscriber_ids":["` + uuid.NewString() + `","` + uuid.NewString() + `"]}]`)
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
		return q.InsertHeldSends(ctx, db.InsertHeldSendsParams{EnvID: f.dev, NotificationID: nid, NotificationCreatedAt: time.Now().UTC(), Seq: 0, Rows: rows})
	}); err != nil {
		t.Fatal(err)
	}
	if _, raw := call(t, http.MethodGet, f.notifURL(f.dev)+"/"+nid.String(), key, ""); !strings.Contains(compact(raw), `"held":"2"`) {
		t.Fatalf("get: %s", raw)
	}
}
