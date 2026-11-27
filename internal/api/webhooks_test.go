package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store/storetest"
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
		`{"url":"https://hooks.example.com/","events":["delivery.opened"]}`,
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
