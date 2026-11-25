package deliver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/planner"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/fcm"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
	batchworker "github.com/rezify-labs/rezify/internal/worker"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

var (
	quiet = slog.New(slog.DiscardHandler)
	keys  = func() *secrets.KeyRing {
		r, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
		if err != nil {
			panic(err)
		}
		return r
	}()
)

func serviceAccount(t *testing.T, project string) []byte {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	b, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": project, "private_key_id": "k",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "s@" + project + ".iam.gserviceaccount.com",
	})
	return b
}

type fixture struct {
	st   *store.Store
	env  uuid.UUID
	fake *fakeproviders.FCM
	q    queue.Driver
	o    Options
}

// setup stores an FCM credential for a fresh environment, pointed at a fake FCM.
func setup(t *testing.T, project string, b fakeproviders.Behavior) fixture {
	t.Helper()
	st := storetest.Get(t)
	env, _ := storetest.NewEnvs(t, st)
	fake := fakeproviders.NewFCM("demo-project", b)
	srv := httptest.NewServer(fake.Handler())
	t.Cleanup(srv.Close)
	if project != "" {
		if err := credentials.New(st, keys).Save(context.Background(), env, "fcm", serviceAccount(t, project), "test", "test"); err != nil {
			t.Fatal(err)
		}
	}
	q := memqueue.New()
	o := Options{
		Store: st, Queue: q, Log: quiet, Keys: keys, Dedupe: NewMemoryDeduper(10_000),
		Factories: map[string]provider.Factory{"fcm": fcm.New(fcm.Options{Endpoint: srv.URL, TokenURL: srv.URL + "/token"})},
		Backoff:   func(int) time.Duration { return time.Millisecond },
	}
	return fixture{st: st, env: env, fake: fake, q: q, o: o}
}

type device struct {
	sub   uuid.UUID
	id    uuid.UUID
	token string
}

func (f fixture) devices(t *testing.T, n int) []device {
	t.Helper()
	ctx := context.Background()
	var out []device
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		for range n {
			s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
			if err != nil {
				return err
			}
			tok := "tok-" + uuid.NewString()
			d, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "android", Provider: "fcm", Token: tok})
			if err != nil {
				return err
			}
			out = append(out, device{sub: s.ID, id: d.ID, token: tok})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f fixture) notification(t *testing.T, status string) (uuid.UUID, time.Time) {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		if err := q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: f.env, Lane: "bulk", Audience: []byte(`{"all":true}`),
			Content: []byte(`{"title":"Hello","localized":{"bn":{"title":"Bangla"}}}`), CreatedAt: at}); err != nil {
			return err
		}
		if status == "failed" {
			p := uuid.New()
			if _, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: p, LeaseSeconds: 60, EnvID: f.env, ID: id, CreatedAt: at}); err != nil {
				return err
			}
			return q.FailPlanning(ctx, db.FailPlanningParams{EnvID: f.env, ID: id, CreatedAt: at, Planner: p})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id, at
}

func job(t *testing.T, id uuid.UUID, at time.Time, env uuid.UUID, ds []device, attempt int) queue.Job {
	t.Helper()
	j := pipeline.DeliveryJob{NotificationID: id, EnvID: env, CreatedAt: at, Provider: "fcm", Attempt: attempt}
	for _, d := range ds {
		j.Devices = append(j.Devices, pipeline.DeliveryDevice{ID: d.id, SubscriberID: d.sub})
	}
	b, _ := json.Marshal(j)
	return queue.Job{Queue: pipeline.DeliveryQueue("fcm"), Lane: queue.LaneBulk, Kind: pipeline.KindDeliver, Payload: b, Attempt: 1}
}

func (f fixture) counts(t *testing.T, id uuid.UUID) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	out := map[string]int64{}
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		rows, err := q.CountDeliveries(ctx, db.CountDeliveriesParams{EnvID: f.env, NotificationID: id})
		for _, r := range rows {
			out[r.Status] = r.N
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f fixture) active(t *testing.T, d device) bool {
	t.Helper()
	ctx := context.Background()
	var on bool
	_ = f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		r, err := q.GetDeviceByToken(ctx, db.GetDeviceByTokenParams{EnvID: f.env, Provider: "fcm", Token: d.token})
		on = r.Active
		return err
	})
	return on
}

func TestSendsRecordsAndDeduplicates(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 5)
	f.fake.MarkUnregistered(ds[4].token)
	id, at := f.notification(t, "")
	f.o.InFlight = 20 * time.Millisecond // so only the confirmed record can stop a resend
	h := Handler(f.o)
	for range 2 { // the same job twice, after the in-flight claims lapsed: the second sends nothing
		if err := h(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := f.fake.Stats().Accepted.Load(); n != 4 {
		t.Fatalf("FCM accepted %d sends, want 4 (one per valid device, none twice)", n)
	}
	if c := f.counts(t, id); c["sent"] != 4 || c["invalid"] != 1 {
		t.Fatalf("recorded %v", c)
	}
	if f.active(t, ds[4]) || !f.active(t, ds[0]) {
		t.Fatal("the unregistered token must be deactivated, and only it")
	}
}

// A device that moved to another subscriber (logout, login) must not get the job's
// message, which was meant for the previous one.
func TestDeviceThatChangedHandsIsSkipped(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 2)
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		_, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &ds[1].sub, Platform: "android", Provider: "fcm", Token: ds[0].token})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id, at := f.notification(t, "")
	if err := Handler(f.o)(ctx, job(t, id, at, f.env, ds[:1], 0)); err != nil {
		t.Fatal(err)
	}
	if n := f.fake.Stats().Accepted.Load(); n != 0 {
		t.Fatalf("a phone that changed hands got %d messages meant for its previous user", n)
	}
}

func TestNothingSentForAFailedNotification(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 2)
	id, at := f.notification(t, "failed")
	if err := Handler(f.o)(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
		t.Fatal(err)
	}
	if n := f.fake.Stats().Accepted.Load(); n != 0 {
		t.Fatalf("%d sends for a failed notification", n)
	}
}

func TestWithoutACredentialDeliveriesFail(t *testing.T) {
	f := setup(t, "", fakeproviders.Behavior{})
	ds := f.devices(t, 3)
	id, at := f.notification(t, "")
	if err := Handler(f.o)(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
		t.Fatal(err)
	}
	if c := f.counts(t, id); c["failed"] != 3 {
		t.Fatalf("recorded %v, want 3 failed", c)
	}
}

func TestRefusedCredentialFails(t *testing.T) {
	f := setup(t, "other-project", fakeproviders.Behavior{}) // the fake only knows demo-project
	ds := f.devices(t, 2)
	id, at := f.notification(t, "")
	if err := Handler(f.o)(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
		t.Fatal(err)
	}
	if c := f.counts(t, id); c["failed"] != 2 {
		t.Fatalf("recorded %v", c)
	}
}

// Retryable answers queue the devices again as a new job, later, until attempts run out.
func TestRetriesThenGivesUp(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{FailureRate: 1})
	f.o.MaxAttempts = 3
	ds := f.devices(t, 2)
	id, at := f.notification(t, "")
	h := Handler(f.o)
	next := job(t, id, at, f.env, ds, 0)
	for attempt := 0; attempt < 3; attempt++ {
		if err := h(context.Background(), next); err != nil {
			t.Fatal(err)
		}
		if attempt == 2 {
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		var got []queue.Job
		_ = f.q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.DeliveryQueue("fcm")}, func(_ context.Context, j queue.Job) error {
			got = append(got, j)
			cancel()
			return nil
		})
		if len(got) != 1 {
			t.Fatalf("attempt %d: %d retry jobs queued, want 1", attempt, len(got))
		}
		r, _ := pipeline.DecodeDelivery(got[0].Payload)
		if r.Attempt != attempt+1 || len(r.Devices) != 2 {
			t.Fatalf("retry job: attempt %d with %d devices", r.Attempt, len(r.Devices))
		}
		next = got[0]
	}
	if c := f.counts(t, id); c["failed"] != 2 {
		t.Fatalf("after the last attempt recorded %v, want 2 failed (retries exhausted)", c)
	}
	if n, _ := f.q.Depth(context.Background(), pipeline.DeliveryQueue("fcm")); n != 0 {
		t.Fatal("a job was queued after the last attempt")
	}
}

func TestMemoryDeduper(t *testing.T) {
	m := NewMemoryDeduper(100)
	ctx := context.Background()
	if ok, _ := m.Claim(ctx, "k", time.Hour); !ok {
		t.Fatal("first claim refused")
	}
	if ok, _ := m.Claim(ctx, "k", time.Hour); ok {
		t.Fatal("second claim allowed while the first is in flight")
	}
	_ = m.Release(ctx, "k")
	if ok, _ := m.Claim(ctx, "k", time.Millisecond); !ok {
		t.Fatal("claim after release refused")
	}
	time.Sleep(5 * time.Millisecond)
	if ok, _ := m.Claim(ctx, "k", time.Hour); !ok {
		t.Fatal("claim after the in-flight time lapsed refused")
	}
	for i := range 1000 {
		_, _ = m.Claim(ctx, uuid.NewString()+string(rune(i)), time.Hour)
	}
	if len(m.keys) > 100 {
		t.Fatalf("%d keys held, max 100", len(m.keys))
	}
}

// The whole pipeline after the API: a notification to everyone is planned, expanded
// and delivered, each device once, with every outcome recorded.
func TestPlannedNotificationIsDelivered(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 120)
	f.fake.MarkUnregistered(ds[7].token)
	id, at := f.notification(t, "")
	ctx := context.Background()
	drain := func(queueName string, h queue.Handler) {
		c, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_ = f.q.Consume(c, queue.ConsumeOptions{Queue: queueName, Concurrency: 4}, h)
	}
	if err := pipeline.EnqueuePlan(ctx, f.q, pipeline.PlanJob{NotificationID: id, EnvID: f.env, CreatedAt: at}, queue.LaneBulk); err != nil {
		t.Fatal(err)
	}
	drain(pipeline.QueuePlan, planner.Handler(planner.Options{Store: f.st, Queue: f.q, Log: quiet, BatchSize: 50, PauseBefore: 10 * time.Millisecond}))
	drain(pipeline.QueueBatch, batchworker.Handler(batchworker.Options{Store: f.st, Queue: f.q, Log: quiet, ChunkSize: 20}))
	drain(pipeline.DeliveryQueue("fcm"), Handler(f.o))
	if n := f.fake.Stats().Accepted.Load(); n != 119 {
		t.Fatalf("FCM accepted %d, want 119 (120 devices, one unregistered)", n)
	}
	if c := f.counts(t, id); c["sent"] != 119 || c["invalid"] != 1 {
		t.Fatalf("recorded %v", c)
	}
}
