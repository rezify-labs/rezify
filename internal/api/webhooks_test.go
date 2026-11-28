package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
	"github.com/rezify-labs/rezify/internal/webhooks"
)

type dnsMap map[string]string

func (d dnsMap) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := d[host]; ok {
		return []netip.Addr{netip.MustParseAddr(a)}, nil
	}
	return nil, errors.New("no such host")
}

func webhookFixture(t *testing.T) fixture {
	t.Helper()
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	return setupWith(t, api.Options{
		Queue:        webhookQueue,
		WebhookKeys:  keys,
		WebhookGuard: &egress.Guard{Resolver: dnsMap{"hooks.example.com": "93.184.216.34", "inside.example.com": "10.0.0.7"}},
	})
}

type endpointJSON struct {
	ID, URL, Description, DisabledReason string
	Events                               []string
	Enabled                              bool
	PreviousSecretExpiresAt              string
}

func TestWebhookEndpoints(t *testing.T) {
	f := webhookFixture(t)
	key := f.key(t, f.dev, auth.ScopeWebhooksWrite)
	other := f.key(t, f.dev, auth.ScopeSend, auth.ScopeTemplatesWrite, auth.ScopeSubscribersWrite)
	base := f.envURL(f.dev, "/webhooks")
	body := `{"url":"https://hooks.example.com/rezify","events":["delivery.sent","delivery.failed"],"description":"orders"}`
	if code, _ := call(t, http.MethodPost, base, other, body); code != http.StatusForbidden {
		t.Fatalf("without webhooks:write: %d", code)
	}
	for _, bad := range []string{
		`{"url":"http://hooks.example.com/","events":["delivery.sent"]}`,
		`{"url":"https://inside.example.com/","events":["delivery.sent"]}`,
		`{"url":"https://169.254.169.254/","events":["delivery.sent"]}`,
		`{"url":"https://hooks.example.com/","events":[]}`,
		`{"url":"https://hooks.example.com/","events":["delivery.clicked"]}`,
		`{"url":"https://hooks.example.com/","events":["delivery.sent"],"description":"` + strings.Repeat("d", 201) + `"}`,
	} {
		if code, raw := call(t, http.MethodPost, base, key, bad); code != http.StatusBadRequest {
			t.Errorf("%.90s: %d %s", bad, code, raw)
		}
	}
	code, raw := call(t, http.MethodPost, base, key, body)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, raw)
	}
	var created struct {
		Endpoint endpointJSON
		Secret   string
	}
	_ = json.Unmarshal([]byte(raw), &created)
	if !strings.HasPrefix(created.Secret, "rzf_whsec_") || created.Endpoint.ID == "" || !created.Endpoint.Enabled {
		t.Fatalf("create: %s", raw)
	}
	one := base + "/" + created.Endpoint.ID
	if code, raw := call(t, http.MethodGet, one, key, ""); code != http.StatusOK || strings.Contains(raw, created.Secret) || strings.Contains(raw, "secret\"") {
		t.Fatalf("get shows the secret or fails: %d %s", code, raw)
	}
	if code, raw := call(t, http.MethodGet, base, key, ""); code != http.StatusOK || strings.Count(raw, `"id"`) != 1 || strings.Contains(raw, created.Secret) {
		t.Fatalf("list: %d %s", code, raw)
	}

	// Update replaces fields; disabling records the owner; the URL is checked again.
	upd := `{"url":"https://hooks.example.com/v2","events":["notification.accepted"],"description":"","enabled":false}`
	if code, raw := call(t, http.MethodPut, one, key, upd); code != http.StatusOK || !strings.Contains(raw, `"disabledReason":"owner"`) || !strings.Contains(raw, "/v2") {
		t.Fatalf("update: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodPut, one, key, `{"url":"https://inside.example.com/","events":["delivery.sent"],"enabled":true}`); code != http.StatusBadRequest {
		t.Fatalf("update to a private URL: %d", code)
	}
	if code, raw := call(t, http.MethodPut, one, key, `{"url":"https://hooks.example.com/v2","events":["delivery.sent"],"enabled":true}`); code != http.StatusOK || strings.Contains(raw, "disabledReason\":\"owner") {
		t.Fatalf("re-enable: %d %s", code, raw)
	}
	// Leaving enabled out keeps it as it is, rather than disabling the endpoint; the
	// audit log keeps the URL without its query, which may hold a receiver's token.
	if code, raw := call(t, http.MethodPut, one, key, `{"url":"https://hooks.example.com/v2?token=s3cr3t","events":["delivery.sent"]}`); code != http.StatusOK || !strings.Contains(compact(raw), `"enabled":true`) {
		t.Fatalf("update without enabled: %d %s", code, raw)
	}
	owner, err := pgx.Connect(context.Background(), storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background()) //nolint:errcheck // test cleanup
	var leaked int64
	if err := owner.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE meta::text LIKE '%s3cr3t%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("an endpoint URL's query reached the audit log: %d rows, %v", leaked, err)
	}

	// Rotation returns a new secret once and reports the overlap.
	code, raw = call(t, http.MethodPost, one+"/rotate-secret", key, `{"overlapSeconds":3600}`)
	if code != http.StatusOK || !strings.Contains(raw, "rzf_whsec_") || strings.Contains(raw, created.Secret) {
		t.Fatalf("rotate: %d %s", code, raw)
	}
	if _, raw := call(t, http.MethodGet, one, key, ""); !strings.Contains(compact(raw), `"previousSecretExpiresAt":"`) {
		t.Fatalf("get after rotation lacks the overlap: %s", raw)
	}
	for _, bad := range []string{`{"overlapSeconds":-1}`, `{"overlapSeconds":604801}`} {
		if code, _ := call(t, http.MethodPost, one+"/rotate-secret", key, bad); code != http.StatusBadRequest {
			t.Errorf("rotate %s: %d", bad, code)
		}
	}

	// Another environment's key sees nothing, and unknown ids are 404 without echoing.
	prodKey := f.key(t, f.prod, auth.ScopeWebhooksWrite)
	if code, _ := call(t, http.MethodGet, f.envURL(f.prod, "/webhooks/"+created.Endpoint.ID), prodKey, ""); code != http.StatusNotFound {
		t.Fatalf("another environment: %d", code)
	}
	if code, raw := call(t, http.MethodGet, base+"/0191d3a4-0000-7000-8000-000000000000", key, ""); code != http.StatusNotFound || strings.Contains(raw, "0191d3a4") {
		t.Fatalf("unknown id: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodGet, base+"/not-a-uuid", key, ""); code != http.StatusNotFound {
		t.Fatalf("malformed id: %d", code)
	}

	if code, _ := call(t, http.MethodDelete, one, key, ""); code != http.StatusOK {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := call(t, http.MethodGet, one, key, ""); code != http.StatusNotFound {
		t.Fatalf("after delete: %d", code)
	}
	if code, _ := call(t, http.MethodDelete, one, key, ""); code != http.StatusNotFound {
		t.Fatalf("delete twice: %d", code)
	}
}

// Without master keys, endpoints cannot be created: their secrets could not be sealed.
func TestWebhooksNeedMasterKeys(t *testing.T) {
	f := setup(t)
	key := f.key(t, f.dev, auth.ScopeWebhooksWrite)
	code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/webhooks"), key, `{"url":"https://hooks.example.com/","events":["delivery.sent"]}`)
	if code != http.StatusBadRequest || !strings.Contains(raw, "REZIFY_MASTER_KEYS") {
		t.Fatalf("without keys: %d %s", code, raw)
	}
}

// Sending a notification writes notification.accepted in the same transaction, when an
// endpoint wants it; an environment without endpoints gets no event rows.
func TestSendEmitsNotificationAccepted(t *testing.T) {
	f := webhookFixture(t)
	key := f.key(t, f.dev, auth.ScopeWebhooksWrite, auth.ScopeSend)
	countEvents := func() int64 {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, storetest.URL(t)) // webhook_events forces RLS, even for its owner
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx) //nolint:errcheck // test cleanup
		var n int64
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", f.dev.String()); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT count(*) FROM webhook_events WHERE type = 'notification.accepted'`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if code, _, raw := send(t, f, key, okBody); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, raw)
	}
	if n := countEvents(); n != 0 {
		t.Fatalf("%d events without an endpoint", n)
	}
	if code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/webhooks"), key, `{"url":"https://hooks.example.com/a","events":["notification.accepted"]}`); code != http.StatusOK {
		t.Fatalf("create: %d %s", code, raw)
	}
	if code, _, raw := send(t, f, key, okBody); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, raw)
	}
	if n := countEvents(); n != 1 {
		t.Fatalf("%d accepted events; want 1", n)
	}
}

var webhookQueue = memqueue.New()

// createEndpoint registers an endpoint through the API and returns its id.
func createEndpoint(t *testing.T, f fixture, key string) uuid.UUID {
	t.Helper()
	code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/webhooks"), key, `{"url":"https://hooks.example.com/a","events":["notification.accepted","delivery.sent"]}`)
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, raw)
	}
	var r struct{ Endpoint struct{ ID string } }
	_ = json.Unmarshal([]byte(raw), &r)
	return uuid.MustParse(r.Endpoint.ID)
}

// The delivery log comes newest first in keyset pages, filtered to failures on request,
// and only for the caller's environment.
func TestListWebhookDeliveries(t *testing.T) {
	f := webhookFixture(t)
	key := f.key(t, f.dev, auth.ScopeWebhooksWrite)
	ep := createEndpoint(t, f, key)
	ctx := context.Background()
	for i := range 5 {
		outcome, code := "delivered", int32(200)
		if i%2 == 1 {
			outcome, code = "failed", 503
		}
		if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) error {
			return q.InsertWebhookDelivery(ctx, db.InsertWebhookDeliveryParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: f.dev, EndpointID: ep, EventID: uuid.Must(uuid.NewV7()), EventType: "delivery.sent",
				Attempt: int32(i + 1), Outcome: outcome, StatusCode: &code, DurationMs: 12,
			})
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	base := f.envURL(f.dev, "/webhooks/"+ep.String()+"/deliveries")
	type page struct {
		Deliveries []struct {
			EventID string
			Attempt int
			Outcome string
		}
		NextPageToken string
	}
	get := func(q string) page {
		t.Helper()
		code, raw := call(t, http.MethodGet, base+q, key, "")
		if code != http.StatusOK {
			t.Fatalf("list %s: %d %s", q, code, raw)
		}
		var p page
		_ = json.Unmarshal([]byte(raw), &p)
		return p
	}
	var attempts []int
	token := ""
	for range 5 {
		p := get("?pageSize=2&pageToken=" + token)
		for _, d := range p.Deliveries {
			attempts = append(attempts, d.Attempt)
			if !strings.HasPrefix(d.EventID, "evt_") {
				t.Fatalf("event id %q", d.EventID)
			}
		}
		if token = p.NextPageToken; token == "" {
			break
		}
	}
	if fmt.Sprint(attempts) != "[5 4 3 2 1]" {
		t.Fatalf("attempts across pages %v; want newest first, each once", attempts)
	}
	if p := get("?failedOnly=true"); len(p.Deliveries) != 2 || p.Deliveries[0].Outcome != "failed" {
		t.Fatalf("failed only: %+v", p)
	}
	for _, bad := range []string{"?pageSize=101", "?pageToken=not-a-token", "?pageToken=MTIzOm5vdC1hLXV1aWQ"} { // the last decodes, but its id is not a uuid
		if code, _ := call(t, http.MethodGet, base+bad, key, ""); code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, code)
		}
	}
	prodKey := f.key(t, f.prod, auth.ScopeWebhooksWrite)
	if code, _ := call(t, http.MethodGet, f.envURL(f.prod, "/webhooks/"+ep.String()+"/deliveries"), prodKey, ""); code != http.StatusNotFound {
		t.Fatalf("another environment: %d", code)
	}
}

// Replay queues the kept event for the endpoint; unknown events are 404 and a disabled
// endpoint is refused.
func TestReplayWebhookEvent(t *testing.T) {
	f := webhookFixture(t)
	key := f.key(t, f.dev, auth.ScopeWebhooksWrite, auth.ScopeSend)
	ep := createEndpoint(t, f, key)
	if code, _, raw := send(t, f, key, okBody); code != http.StatusOK {
		t.Fatalf("send: %d %s", code, raw)
	}
	var ev uuid.UUID
	if err := f.st.InEnv(context.Background(), f.dev, func(q *db.Queries) error {
		rows, err := q.ClaimUndispatchedEvents(context.Background(), db.ClaimUndispatchedEventsParams{EnvID: f.dev, MaxRows: 10, LeaseSeconds: 300})
		if len(rows) > 0 {
			ev = rows[0].ID
		}
		return err
	}); err != nil || ev == uuid.Nil {
		t.Fatalf("no event: %v", err)
	}
	replay := f.envURL(f.dev, "/webhooks/"+ep.String()+"/replay")
	before, _ := webhookQueue.Depth(context.Background(), webhooks.QueueWebhooks)
	for _, id := range []string{"evt_" + ev.String(), ev.String()} {
		if code, raw := call(t, http.MethodPost, replay, key, `{"eventId":"`+id+`"}`); code != http.StatusOK {
			t.Fatalf("replay %s: %d %s", id, code, raw)
		}
	}
	if after, _ := webhookQueue.Depth(context.Background(), webhooks.QueueWebhooks); after != before+1 {
		t.Fatalf("queue grew by %d; want one job (the second replay is pending already)", after-before)
	}
	for _, id := range []string{uuid.NewString(), "evt_nope", ""} {
		if code, _ := call(t, http.MethodPost, replay, key, `{"eventId":"`+id+`"}`); code != http.StatusNotFound {
			t.Errorf("replay %q: %d", id, code)
		}
	}
	// An endpoint not subscribed to the event's type is not sent it.
	if code, _ := call(t, http.MethodPut, f.envURL(f.dev, "/webhooks/"+ep.String()), key, `{"url":"https://hooks.example.com/a","events":["delivery.sent"]}`); code != http.StatusOK {
		t.Fatal("narrow the subscription")
	}
	if code, raw := call(t, http.MethodPost, replay, key, `{"eventId":"`+ev.String()+`"}`); code != http.StatusBadRequest {
		t.Fatalf("replay of a type the endpoint does not want: %d %s", code, raw)
	}
	if code, _ := call(t, http.MethodPut, f.envURL(f.dev, "/webhooks/"+ep.String()), key, `{"url":"https://hooks.example.com/a","events":["notification.accepted"],"enabled":false}`); code != http.StatusOK {
		t.Fatal("disable")
	}
	if code, raw := call(t, http.MethodPost, replay, key, `{"eventId":"`+ev.String()+`"}`); code != http.StatusBadRequest {
		t.Fatalf("replay to a disabled endpoint: %d %s", code, raw)
	}
}
