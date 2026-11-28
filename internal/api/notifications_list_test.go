package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Notifications page newest first; an estimate counts who an audience reaches now
// (spec: dashboard v1, 2.3c).
func TestListNotificationsAndEstimate(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeSend, auth.ScopeSubscribersWrite)
	for _, id := range []string{"a", "b", "c"} {
		call(t, http.MethodPut, f.envURL(f.dev, "/subscribers/"+id), key, `{}`)
	}
	call(t, http.MethodPost, f.envURL(f.dev, "/devices"), key, `{"subscriberExternalId":"a","platform":"PLATFORM_ANDROID","provider":"PROVIDER_FCM","token":"t-a1"}`)
	call(t, http.MethodPost, f.envURL(f.dev, "/devices"), key, `{"subscriberExternalId":"a","platform":"PLATFORM_WEB","provider":"PROVIDER_FCM","token":"t-a2"}`)

	var ids []string
	for i := range 5 {
		code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/notifications"), key, fmt.Sprintf(`{"audience":{"subscribers":{"externalIds":["a","b"]}},"content":{"title":"n%d"}}`, i))
		if code != http.StatusOK {
			t.Fatalf("send: %d %s", code, raw)
		}
		var r struct{ Notification struct{ ID string } }
		_ = json.Unmarshal([]byte(raw), &r)
		ids = append(ids, r.Notification.ID)
	}
	type page struct {
		Notifications []struct {
			ID, Title     string
			AudienceCount int
		}
		Next string `json:"nextPageToken"`
	}
	var got []string
	for tok, first := "", true; first || tok != ""; first = false {
		code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/notifications?pageSize=2&pageToken="+url.QueryEscape(tok)), key, "")
		if code != http.StatusOK {
			t.Fatalf("list: %d %s", code, raw)
		}
		var p page
		_ = json.Unmarshal([]byte(raw), &p)
		for _, n := range p.Notifications {
			if n.AudienceCount != 2 || n.Title == "" {
				t.Errorf("summary: %+v", n)
			}
			got = append(got, n.ID)
		}
		tok = p.Next
	}
	if len(got) != 5 || got[0] != ids[4] || got[4] != ids[0] {
		t.Fatalf("newest first over pages: %v, sent %v", got, ids)
	}
	if code, _ := call(t, http.MethodGet, f.envURL(f.dev, "/notifications?pageToken=bad"), key, ""); code != http.StatusBadRequest {
		t.Errorf("a bad token: %d", code)
	}

	est := func(body string) string {
		t.Helper()
		code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/notifications:estimate"), key, body)
		if code != http.StatusOK {
			t.Fatalf("estimate %s: %d %s", body, code, raw)
		}
		return raw
	}
	if raw := est(`{"audience":{"subscribers":{"externalIds":["a","b","nobody"]}}}`); !strings.Contains(raw, `"subscribers":"2"`) || !strings.Contains(raw, `"devices":"2"`) {
		t.Errorf("list estimate: %s", raw)
	}
	if raw := est(`{"audience":{"all":true}}`); !strings.Contains(raw, `"subscribers":"3"`) || strings.Contains(raw, `"more":true`) {
		t.Errorf("all estimate: %s", raw)
	}
	if code, _ := call(t, http.MethodPost, f.envURL(f.dev, "/notifications:estimate"), key, `{"audience":{}}`); code != http.StatusBadRequest {
		t.Errorf("no audience: %d", code)
	}
	// Another environment's notifications never show.
	other := f.key(t, f.prod, auth.ScopeSend)
	if code, raw := call(t, http.MethodGet, f.envURL(f.prod, "/notifications"), other, ""); code != http.StatusOK || strings.Contains(raw, ids[0]) {
		t.Errorf("another environment: %d %s", code, raw)
	}
}

// The list carries each notification's outcomes, summed over the jobs that recorded them,
// so the dashboard shows them without opening every notification.
func TestListNotificationsCountsOutcomes(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeSend)
	send := func(title string) uuid.UUID {
		t.Helper()
		code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/notifications"), key, `{"audience":{"subscribers":{"externalIds":["a"]}},"content":{"title":"`+title+`"}}`)
		if code != http.StatusOK {
			t.Fatalf("send: %d %s", code, raw)
		}
		var r struct{ Notification struct{ ID string } }
		_ = json.Unmarshal([]byte(raw), &r)
		return uuid.MustParse(r.Notification.ID)
	}
	quiet, busy := send("quiet"), send("busy")
	record := func(statuses ...string) {
		t.Helper()
		n := len(statuses)
		p := db.InsertDeliveriesParams{EnvID: f.dev, NotificationID: busy, Batch: 1, Provider: "fcm", Statuses: statuses}
		for range n {
			p.Ids = append(p.Ids, uuid.Must(uuid.NewV7()))
			p.SubscriberIds = append(p.SubscriberIds, uuid.New())
			p.DeviceIds = append(p.DeviceIds, uuid.New())
			p.ErrorClasses = append(p.ErrorClasses, "")
			p.ProviderMessageIds = append(p.ProviderMessageIds, "")
			p.Attempts = append(p.Attempts, 1)
		}
		ctx := context.Background()
		if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error { return q.InsertDeliveries(ctx, p) }); err != nil {
			t.Fatal(err)
		}
	}
	record("sent", "sent", "invalid")
	record("sent", "failed", "skipped", "skipped")

	code, raw := call(t, http.MethodGet, f.envURL(f.dev, "/notifications"), key, "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %s", code, raw)
	}
	type counts struct{ Sent, Invalid, Failed, Skipped, Held, Opened string }
	var p struct {
		Notifications []struct {
			ID         string
			Deliveries *counts
		}
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	got := map[string]counts{}
	for _, n := range p.Notifications {
		if n.Deliveries == nil {
			t.Fatalf("summary without deliveries: %s", raw)
		}
		got[n.ID] = *n.Deliveries
	}
	if c := got[busy.String()]; c != (counts{Sent: "3", Invalid: "1", Failed: "1", Skipped: "2", Held: "0", Opened: "0"}) {
		t.Errorf("busy: %+v", c)
	}
	if c := got[quiet.String()]; c != (counts{"0", "0", "0", "0", "0", "0"}) {
		t.Errorf("quiet: %+v", c)
	}
}
