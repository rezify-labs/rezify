package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

type storedEvent struct {
	Type string
	Body map[string]any
}

func events(t *testing.T, env uuid.UUID) []storedEvent {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	var out []storedEvent
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", env.String()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT type, body FROM webhook_events WHERE env_id = $1 ORDER BY type`, env)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e storedEvent
			var body string
			if err := rows.Scan(&e.Type, &body); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(body), &e.Body); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func subscriber(t *testing.T, st *store.Store, env uuid.UUID, ext string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	var id uuid.UUID
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: ext, Attributes: []byte(`{}`)})
		id = s.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func emit(t *testing.T, st *store.Store, env, notification uuid.UUID, outs []Outcome) {
	t.Helper()
	ctx := context.Background()
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		return EmitDeliveryEvents(ctx, q, env, notification, "fcm", outs)
	}); err != nil {
		t.Fatal(err)
	}
}

// Nothing is written while no enabled endpoint wants the type.
func TestNoEventsWithoutAnEndpoint(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	alice := subscriber(t, st, dev, "alice")
	outs := []Outcome{{DeviceID: uuid.New(), SubscriberID: alice, Status: "sent", ProviderMessageID: "m1"}}
	emit(t, st, dev, uuid.New(), outs)
	s := New(st, ring(t, "1:"+oldKey))
	ep, _, err := s.Create(ctx, dev, "https://hooks.example.com/a", []string{EventDeviceInvalidated}, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	emit(t, st, dev, uuid.New(), outs) // only delivery.sent happened: not wanted
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := q.UpdateWebhookEndpoint(ctx, db.UpdateWebhookEndpointParams{EnvID: dev, ID: ep.ID, Url: ep.Url, Events: Events, Enabled: new(bool)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	emit(t, st, dev, uuid.New(), outs) // a disabled endpoint wants nothing
	if got := events(t, dev); len(got) != 0 {
		t.Fatalf("%d events written; want none", len(got))
	}
}

// One job's outcomes become one event per type: sent, failed (with invalid), and
// invalidated, with external ids and nothing for skipped or replaced outcomes.
func TestDeliveryEvents(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	if _, _, err := New(st, ring(t, "1:"+oldKey)).Create(ctx, dev, "https://hooks.example.com/a", Events, "", "test"); err != nil {
		t.Fatal(err)
	}
	alice, bob := subscriber(t, st, dev, "alice"), subscriber(t, st, dev, "bob")
	n := uuid.New()
	d1, d2, d3, d4, d5 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	emit(t, st, dev, n, []Outcome{
		{DeviceID: d1, SubscriberID: alice, Status: "sent", ProviderMessageID: "m1"},
		{DeviceID: d2, SubscriberID: bob, Status: "failed", Class: "retry_exhausted"},
		{DeviceID: d3, SubscriberID: bob, Status: "invalid"},
		{DeviceID: d4, SubscriberID: alice, Status: "skipped", Class: "preference"},
		{DeviceID: d5, Status: "sent", ProviderMessageID: "m5"}, // anonymous device
	})
	got := events(t, dev)
	if len(got) != 3 {
		t.Fatalf("%d events; want sent, failed and invalidated", len(got))
	}
	byType := map[string]map[string]any{}
	for _, e := range got {
		if !strings.HasPrefix(e.Body["id"].(string), "evt_") || e.Body["type"] != e.Type || e.Body["createdAt"] == nil {
			t.Fatalf("envelope %v", e.Body)
		}
		byType[e.Type] = e.Body["data"].(map[string]any)
	}
	sent := byType[EventDeliverySent]
	if sent["notificationId"] != n.String() || sent["provider"] != "fcm" {
		t.Fatalf("sent %v", sent)
	}
	ds := sent["deliveries"].([]any)
	if len(ds) != 2 || ds[0].(map[string]any)["subscriberId"] != "alice" || ds[0].(map[string]any)["providerMessageId"] != "m1" {
		t.Fatalf("sent deliveries %v", ds)
	}
	if _, has := ds[1].(map[string]any)["subscriberId"]; has {
		t.Fatalf("an anonymous device carries a subscriber: %v", ds[1])
	}
	failed := byType[EventDeliveryFailed]["deliveries"].([]any)
	if len(failed) != 2 || failed[0].(map[string]any)["errorClass"] != "retry_exhausted" || failed[1].(map[string]any)["status"] != "invalid" {
		t.Fatalf("failed deliveries %v", failed)
	}
	inv := byType[EventDeviceInvalidated]["devices"].([]any)
	if len(inv) != 1 || inv[0].(map[string]any)["deviceId"] != d3.String() || inv[0].(map[string]any)["subscriberId"] != "bob" {
		t.Fatalf("invalidated %v", inv)
	}
}

func TestNotificationAcceptedEvent(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	if _, _, err := New(st, ring(t, "1:"+oldKey)).Create(ctx, dev, "https://hooks.example.com/a", []string{EventNotificationAccepted}, "", "test"); err != nil {
		t.Fatal(err)
	}
	n := uuid.New()
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return EmitNotificationAccepted(ctx, q, dev, n, "bulk", "promo", time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	got := events(t, dev)
	if len(got) != 1 || got[0].Type != EventNotificationAccepted {
		t.Fatalf("events %v", got)
	}
	d := got[0].Body["data"].(map[string]any)
	if d["notificationId"] != n.String() || d["lane"] != "bulk" || d["workflow"] != "promo" {
		t.Fatalf("data %v", d)
	}
}

// A job whose items would make one body too large is split into several events, so an
// event can never fail the transaction that records the deliveries.
func TestLargeDeliveryEventsAreSplit(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	if _, _, err := New(st, ring(t, "1:"+oldKey)).Create(ctx, dev, "https://hooks.example.com/a", []string{EventDeliverySent}, "", "test"); err != nil {
		t.Fatal(err)
	}
	long := subscriber(t, st, dev, strings.Repeat("x", 250))
	outs := make([]Outcome, 500)
	for i := range outs {
		outs[i] = Outcome{DeviceID: uuid.New(), SubscriberID: long, Status: "sent", ProviderMessageID: strings.Repeat("m", 2000)}
	}
	emit(t, st, dev, uuid.New(), outs)
	got := events(t, dev)
	total := 0
	for _, e := range got {
		total += len(e.Body["data"].(map[string]any)["deliveries"].([]any))
	}
	if len(got) < 2 || total != 500 {
		t.Fatalf("%d events holding %d deliveries; want several holding all 500", len(got), total)
	}
}

// If writing the events fails, the deliveries in the same transaction are still
// recorded: events are dropped (and reported) rather than taking outcomes with them.
func TestFailedEventsDoNotFailTheTransaction(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	if _, _, err := New(st, ring(t, "1:"+oldKey)).Create(ctx, dev, "https://hooks.example.com/a", Events, "", "test"); err != nil {
		t.Fatal(err)
	}
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx) //nolint:errcheck // test cleanup
	if _, err := owner.Exec(ctx, `ALTER TABLE webhook_events ADD CONSTRAINT test_reject_all CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	defer owner.Exec(ctx, `ALTER TABLE webhook_events DROP CONSTRAINT test_reject_all`) //nolint:errcheck // test cleanup
	var emitErr error
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		emitErr = EmitDeliveryEvents(ctx, q, dev, uuid.New(), "fcm", []Outcome{{DeviceID: uuid.New(), Status: "sent"}})
		// The transaction must still be usable for what the caller does next.
		_, err := q.CountWebhookEndpoints(ctx, dev)
		return err
	}); err != nil {
		t.Fatalf("the transaction failed with the events: %v", err)
	}
	if !errors.Is(emitErr, ErrEventsDropped) {
		t.Fatalf("emit err = %v; want ErrEventsDropped", emitErr)
	}
}
