package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func opensFixture(t *testing.T, o api.Options) fixture {
	t.Helper()
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	o.Queue = webhookQueue
	o.WebhookKeys = keys
	o.WebhookGuard = &egress.Guard{Resolver: dnsMap{"hooks.example.com": "93.184.216.34"}}
	return clientSetup(t, o)
}

func reportOpened(t *testing.T, f fixture, pk, tok, id string) (int, http.Header, string) {
	t.Helper()
	return clientCall(t, f, "/v1/client/opens", pk, nil, `{"provider":"PROVIDER_FCM","token":"`+tok+`","notificationId":"`+id+`"}`)
}

// envCount runs a count in env as the runtime role; the tables force RLS.
func envCount(t *testing.T, env uuid.UUID, query string) int64 {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	var n int64
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", env.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, query).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// oldNotification stores a notification created 31 days ago, creating last month's
// partition when the test database does not have it yet.
func oldNotification(t *testing.T, f fixture, env uuid.UUID) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	at := time.Now().UTC().AddDate(0, 0, -31)
	month := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx) //nolint:errcheck // test cleanup
	if _, err := owner.Exec(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notifications_%s PARTITION OF notifications FOR VALUES FROM ('%s') TO ('%s')`,
		month.Format("2006_01"), month.Format(time.RFC3339), month.AddDate(0, 1, 0).Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	ms := uint64(at.UnixMilli()) //nolint:gosec // positive
	for i := range 6 {
		id[i] = byte(ms >> (40 - 8*i))
	}
	at = time.UnixMilli(at.UnixMilli()).UTC()
	if err := f.st.InEnv(ctx, env, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: env, Lane: "bulk", Audience: []byte(`{"all":true}`), Content: []byte(`{"title":"x"}`), CreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReportOpened(t *testing.T) {
	f := opensFixture(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.dev)
	key := f.key(t, f.dev, auth.ScopeSend, auth.ScopeWebhooksWrite)
	opens := func() int64 { return envCount(t, f.dev, `SELECT count(*) FROM delivery_opens`) }
	events := func() int64 {
		return envCount(t, f.dev, `SELECT count(*) FROM webhook_events WHERE type = 'delivery.opened'`)
	}
	want200 := func(what, tok, id string) {
		t.Helper()
		if code, _, body := reportOpened(t, f, pk, tok, id); code != http.StatusOK || body != "{}" {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}

	tok := token()
	if code, body := register(t, f, pk, nil, tok); code != 200 {
		t.Fatalf("register: %d %s", code, body)
	}
	code, sent, raw := send(t, f, key, okBody)
	if code != http.StatusOK {
		t.Fatalf("send: %d %s", code, raw)
	}
	nid := sent.Notification.ID

	// Without an endpoint that wants it, the open is recorded but no event is written.
	want200("first open", tok, nid)
	if n := opens(); n != 1 {
		t.Fatalf("%d opens after the first report; want 1", n)
	}
	if n := events(); n != 0 {
		t.Fatalf("%d delivery.opened events without an endpoint", n)
	}

	// Every case below answers exactly like a recorded open and records nothing.
	if code, raw := call(t, http.MethodPost, f.envURL(f.dev, "/webhooks"), key, `{"url":"https://hooks.example.com/o","events":["delivery.opened"]}`); code != http.StatusOK {
		t.Fatalf("create endpoint: %d %s", code, raw)
	}
	want200("second open on the same device", tok, nid)
	want200("unknown token", token(), nid)
	want200("unknown notification", tok, uuid.Must(uuid.NewV7()).String())
	want200("not a v7 id", tok, uuid.NewString())
	want200("31-day-old notification", tok, oldNotification(t, f, f.dev).String())
	other := token()
	register(t, f, pk, nil, other)
	if code, body := deactivate(t, f, pk, nil, other); code != 200 {
		t.Fatalf("deactivate: %d %s", code, body)
	}
	want200("inactive device", other, nid)
	prodPK := storetest.PublicKey(t, f.st, f.prod)
	if code, _, body := reportOpened(t, f, prodPK, tok, nid); code != http.StatusOK || body != "{}" {
		t.Fatalf("another environment: %d %s", code, body)
	}
	if n := opens(); n != 1 {
		t.Fatalf("%d opens; only the first report may be recorded", n)
	}
	if n := events(); n != 0 {
		t.Fatalf("%d events for reports that recorded nothing", n)
	}

	// A second device's open is recorded once, and now the endpoint gets the event.
	tok2 := token()
	register(t, f, pk, nil, tok2)
	want200("second device", tok2, nid)
	want200("second device again", tok2, nid)
	if n := opens(); n != 2 {
		t.Fatalf("%d opens; want 2", n)
	}
	if n := events(); n != 1 {
		t.Fatalf("%d delivery.opened events; want 1", n)
	}

	code, raw = call(t, http.MethodGet, f.notifURL(f.dev)+"/"+nid, key, "")
	var got struct {
		Deliveries struct {
			Opened string `json:"opened"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal([]byte(raw), &got); code != http.StatusOK || err != nil || got.Deliveries.Opened != "2" {
		t.Fatalf("GetNotification: %d %s", code, raw)
	}
	// The list counts the same opens.
	code, raw = call(t, http.MethodGet, f.envURL(f.dev, "/notifications"), key, "")
	var list struct {
		Notifications []struct {
			ID         string
			Deliveries struct {
				Opened string `json:"opened"`
			} `json:"deliveries"`
		} `json:"notifications"`
	}
	if err := json.Unmarshal([]byte(raw), &list); code != http.StatusOK || err != nil {
		t.Fatalf("ListNotifications: %d %s", code, raw)
	}
	for _, n := range list.Notifications {
		if n.ID == nid && n.Deliveries.Opened != "2" {
			t.Fatalf("listed opens: %s", raw)
		}
	}
}

func TestReportOpenedValidation(t *testing.T) {
	f := opensFixture(t, api.Options{})
	pk := storetest.PublicKey(t, f.st, f.dev)
	for _, body := range []string{
		`{"provider":"PROVIDER_FCM","token":"` + token() + `","notificationId":"not-a-uuid"}`,
		`{"provider":"PROVIDER_FCM","token":"` + token() + `"}`,
		`{"token":"` + token() + `","notificationId":"` + uuid.NewString() + `"}`,
		`{"provider":"PROVIDER_FCM","notificationId":"` + uuid.NewString() + `"}`,
	} {
		if code, _, raw := clientCall(t, f, "/v1/client/opens", pk, nil, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, code, raw)
		}
	}
	if code, _, _ := reportOpened(t, f, "", token(), uuid.NewString()); code != http.StatusUnauthorized {
		t.Errorf("without a public key: %d", code)
	}
}

func TestReportOpenedIsLimitedPerDevice(t *testing.T) {
	f := opensFixture(t, api.Options{Limiter: ratelimit.NewMemory(1000), PerDevice: slow(1)})
	pk := storetest.PublicKey(t, f.st, f.dev)
	tok := token()
	id := uuid.Must(uuid.NewV7()).String()
	if code, _, raw := reportOpened(t, f, pk, tok, id); code != http.StatusOK {
		t.Fatalf("first report: %d %s", code, raw)
	}
	wantTooMany(t, func() (int, http.Header, string) { return reportOpened(t, f, pk, tok, id) })
	if code, _, _ := reportOpened(t, f, pk, token(), id); code != http.StatusOK {
		t.Fatal("another device limited by the first device's reports")
	}
}

// Maintenance deletes opens older than 90 days and keeps the rest.
func TestOldOpensAreDeleted(t *testing.T) {
	f := opensFixture(t, api.Options{})
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", f.dev.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO delivery_opens (env_id, notification_id, device_id, opened_at)
			VALUES ($1, gen_random_uuid(), gen_random_uuid(), now() - interval '91 days'),
			       ($1, gen_random_uuid(), gen_random_uuid(), now() - interval '89 days')`, f.dev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var deleted int64
	if err := f.st.InEnv(ctx, f.dev, func(q *db.Queries) (err error) {
		deleted, err = q.DeleteOldOpens(ctx, f.dev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if left := envCount(t, f.dev, `SELECT count(*) FROM delivery_opens`); deleted != 1 || left != 1 {
		t.Fatalf("deleted %d, %d left; want 1 and 1", deleted, left)
	}
}
