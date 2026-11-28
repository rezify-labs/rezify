package deliver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/planner"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/apns"
	"github.com/rezify-labs/rezify/internal/provider/fcm"
	"github.com/rezify-labs/rezify/internal/provider/hms"
	"github.com/rezify-labs/rezify/internal/provider/honor"
	"github.com/rezify-labs/rezify/internal/provider/oppo"
	"github.com/rezify-labs/rezify/internal/provider/vivo"
	"github.com/rezify-labs/rezify/internal/provider/xiaomi"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
	"github.com/rezify-labs/rezify/internal/webhooks"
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
	tokens *atomic.Int32
	st     *store.Store
	env    uuid.UUID
	fake   *fakeproviders.FCM
	q      queue.Driver
	o      Options
}

// setup stores an FCM credential for a fresh environment, pointed at a fake FCM.
func setup(t *testing.T, project string, b fakeproviders.Behavior) fixture {
	t.Helper()
	st := storetest.Get(t)
	env, _ := storetest.NewEnvs(t, st)
	fake := fakeproviders.NewFCM("demo-project", b)
	tokens := &atomic.Int32{}
	fh := fake.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			tokens.Add(1)
		}
		fh.ServeHTTP(w, r)
	}))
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
	return fixture{st: st, env: env, fake: fake, q: q, o: o, tokens: tokens}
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
	if ok, _ := m.Claim(ctx, "k", "job-a", time.Hour); !ok {
		t.Fatal("first claim refused")
	}
	if ok, _ := m.Claim(ctx, "k", "job-b", time.Hour); ok {
		t.Fatal("another job claimed a device in flight")
	}
	if ok, _ := m.Claim(ctx, "k", "job-a", time.Hour); !ok {
		t.Fatal("the same job, delivered again, could not take its own claim back")
	}
	_ = m.Release(ctx, "k", "job-b") // not the owner: nothing happens
	if ok, _ := m.Claim(ctx, "k", "job-b", time.Hour); ok {
		t.Fatal("a release by a job that does not own the claim took effect")
	}
	_ = m.Release(ctx, "k", "job-a")
	if ok, _ := m.Claim(ctx, "k", "job-b", time.Millisecond); !ok {
		t.Fatal("claim after release refused")
	}
	time.Sleep(5 * time.Millisecond)
	if ok, _ := m.Claim(ctx, "k", "job-c", time.Hour); !ok {
		t.Fatal("claim after the in-flight time lapsed refused")
	}
	_ = m.Confirm(ctx, "k", time.Hour)
	if ok, _ := m.Claim(ctx, "k", "job-c", time.Hour); ok {
		t.Fatal("a confirmed device was claimed again, even by the job that sent it")
	}
	for i := range 1000 {
		_, _ = m.Claim(ctx, uuid.NewString()+string(rune(i)), "j", time.Hour)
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
	f.o.SendMargin = 10 * time.Millisecond // each delivery below runs for at most 500ms
	drain(pipeline.DeliveryQueue("fcm"), Handler(f.o))
	if n := f.fake.Stats().Accepted.Load(); n != 119 {
		t.Fatalf("FCM accepted %d, want 119 (120 devices, one unregistered)", n)
	}
	if c := f.counts(t, id); c["sent"] != 119 || c["invalid"] != 1 {
		t.Fatalf("recorded %v", c)
	}
}

// leakyDedupe cannot release claims, like Redis failing at the wrong moment.
type leakyDedupe struct{ Deduper }

func (leakyDedupe) Release(context.Context, string, string) error { return errors.New("redis down") }

func consumeOne(t *testing.T, q queue.Driver) queue.Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var got queue.Job
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.DeliveryQueue("fcm")}, func(_ context.Context, j queue.Job) error {
		got = j
		cancel()
		return nil
	})
	if got.Payload == nil {
		t.Fatal("no retry job was queued")
	}
	return got
}

// The review's lost-device case: a send to retry whose claim cannot be released must
// still be sent by the retry, which inherits the claim's owner.
func TestRetryTakesBackClaimsItsPredecessorKept(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{FailureRate: 1})
	ds := f.devices(t, 3)
	id, at := f.notification(t, "")
	o := f.o
	o.Dedupe = leakyDedupe{NewMemoryDeduper(100)}
	first := job(t, id, at, f.env, ds, 0)
	first.ID = "job-1"
	if err := Handler(o)(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	retry := consumeOne(t, f.q)
	healthy := setup(t, "demo-project", fakeproviders.Behavior{}) // the provider recovers
	o.Factories = healthy.o.Factories
	if err := Handler(o)(context.Background(), retry); err != nil {
		t.Fatal(err)
	}
	if n := healthy.fake.Stats().Accepted.Load(); n != 3 {
		t.Fatalf("after the provider recovered %d of 3 devices were sent; the rest were lost behind unreleased claims", n)
	}
}

// Near its deadline a job starts no new send: the remaining devices go to a retry job,
// unclaimed, and are sent from there.
func TestJobNearItsDeadlineHandsDevicesOn(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 4)
	id, at := f.notification(t, "")
	o := f.o
	o.SendMargin = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := Handler(o)(ctx, job(t, id, at, f.env, ds, 0)); err != nil {
		t.Fatal(err)
	}
	if n := f.fake.Stats().Accepted.Load(); n != 0 {
		t.Fatalf("%d sends started inside the deadline margin", n)
	}
	retry := consumeOne(t, f.q)
	if err := Handler(f.o)(context.Background(), retry); err != nil {
		t.Fatal(err)
	}
	if n := f.fake.Stats().Accepted.Load(); n != 4 {
		t.Fatalf("the handed-on devices: %d of 4 sent", n)
	}
}

// The access token outlives the credential check: re-reading an unchanged credential
// keeps its sender, so tokens are not minted every minute.
func TestUnchangedCredentialKeepsItsToken(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.o.SenderTTL = 20 * time.Millisecond
	ds := f.devices(t, 3)
	h := Handler(f.o)
	for i := range 3 {
		id, at := f.notification(t, "")
		if err := h(context.Background(), job(t, id, at, f.env, ds[i:i+1], 0)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if n := f.tokens.Load(); n != 1 {
		t.Fatalf("%d token requests across 3 credential checks, want 1", n)
	}
}

// halfSender accepts one token and asks to retry the rest.
type halfSender struct{ ok string }

func (h halfSender) Send(_ context.Context, t provider.Target, _ pipeline.Message) provider.Result {
	if t.Token == h.ok {
		return provider.Result{Class: provider.Sent, MessageID: "m"}
	}
	return provider.Result{Class: provider.Retryable}
}

type noEnqueue struct{ queue.Driver }

func (noEnqueue) Enqueue(context.Context, queue.Message) (string, error) {
	return "", errors.New("redis down")
}

// Outcomes are recorded before the retry is queued: if queueing fails and the job runs
// again, the devices already sent are deduplicated away and would never be recorded.
func TestSentDevicesAreRecordedEvenIfTheRetryCannotBeQueued(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 2)
	id, at := f.notification(t, "")
	o := f.o
	o.Queue = noEnqueue{f.q}
	o.Factories = map[string]provider.Factory{"fcm": func([]byte) (provider.Sender, error) { return halfSender{ok: ds[0].token}, nil }}
	if err := Handler(o)(context.Background(), job(t, id, at, f.env, ds, 0)); err == nil {
		t.Fatal("the job reported success although its retry could not be queued")
	}
	if c := f.counts(t, id); c["sent"] != 1 {
		t.Fatalf("recorded %v, want the sent device", c)
	}
}

// answerSender gives the same answer for every send.
type answerSender struct{ r provider.Result }

func (a answerSender) Send(context.Context, provider.Target, pipeline.Message) provider.Result {
	return a.r
}

// xiaomiFirst registers a phone with a MiPush and an FCM identity under one installation.
func (f fixture) xiaomiFirst(t *testing.T) (sub, xiaomi, fcmID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	inst := "inst-" + uuid.NewString()
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		sub = s.ID
		x, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "android", Provider: "xiaomi", Token: "mi-" + uuid.NewString(), InstallationID: &inst})
		if err != nil {
			return err
		}
		g, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "android", Provider: "fcm", Token: "fcm-" + uuid.NewString(), InstallationID: &inst})
		xiaomi, fcmID = x.ID, g.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return sub, xiaomi, fcmID
}

func xiaomiJob(t *testing.T, id uuid.UUID, at time.Time, env, sub, xiaomi, fcmID uuid.UUID) queue.Job {
	t.Helper()
	j := pipeline.DeliveryJob{NotificationID: id, EnvID: env, CreatedAt: at, Provider: "xiaomi", Devices: []pipeline.DeliveryDevice{
		{ID: xiaomi, SubscriberID: sub, Fallback: []pipeline.Identity{{ID: fcmID, Provider: "fcm"}}},
	}}
	b, _ := json.Marshal(j)
	return queue.Job{ID: "x-1", Queue: pipeline.DeliveryQueue("xiaomi"), Lane: queue.LaneBulk, Kind: pipeline.KindDeliver, Payload: b, Attempt: 1}
}

func (f fixture) runFCM(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	o := f.o
	o.SendMargin = 10 * time.Millisecond
	_ = f.q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.DeliveryQueue("fcm")}, Handler(o))
}

// When a phone's preferred identity cannot deliver, the phone is reached through the
// next one, and the counts show one delivery, not a failure.
func TestFallbackToTheNextIdentity(t *testing.T) {
	for name, answer := range map[string]provider.Result{
		"token gone":         {Class: provider.Invalid},
		"credential refused": {Class: provider.Credential},
		"message bad for it": {Class: provider.BadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, "demo-project", fakeproviders.Behavior{})
			f.o.Factories["xiaomi"] = func([]byte) (provider.Sender, error) { return answerSender{answer}, nil }
			if err := credentials.New(f.st, keys).Save(context.Background(), f.env, "xiaomi", []byte("x"), "test", "test"); err != nil {
				t.Fatal(err)
			}
			sub, xiaomi, fcmID := f.xiaomiFirst(t)
			id, at := f.notification(t, "")
			if err := Handler(f.o)(context.Background(), xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
				t.Fatal(err)
			}
			f.runFCM(t)
			if n := f.fake.Stats().Accepted.Load(); n != 1 {
				t.Fatalf("FCM sent %d, want the phone reached through its fallback", n)
			}
			c := f.counts(t, id)
			if c["sent"] != 1 || c["failed"] != 0 {
				t.Fatalf("counts %v; the phone was reached, so nothing failed", c)
			}
		})
	}
}

// A preferred identity already found gone (deactivated by an earlier delivery of the
// job) passes the phone on rather than dropping it.
func TestInactivePrimaryHandsOn(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.o.Factories["xiaomi"] = func([]byte) (provider.Sender, error) { return answerSender{provider.Result{Class: provider.Sent}}, nil }
	sub, xiaomi, fcmID := f.xiaomiFirst(t)
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		return q.DeactivateDeviceByID(ctx, db.DeactivateDeviceByIDParams{EnvID: f.env, ID: xiaomi, Token: func() string {
			var tok string
			rows, _ := q.ListDeliveryTargets(ctx, db.ListDeliveryTargetsParams{EnvID: f.env, DeviceIds: []uuid.UUID{xiaomi}})
			if len(rows) > 0 {
				tok = rows[0].Token
			}
			return tok
		}()})
	}); err != nil {
		t.Fatal(err)
	}
	id, at := f.notification(t, "")
	if err := Handler(f.o)(ctx, xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
		t.Fatal(err)
	}
	f.runFCM(t)
	if n := f.fake.Stats().Accepted.Load(); n != 1 {
		t.Fatalf("FCM sent %d; the phone was dropped with its first identity", n)
	}
}

// countingSender gives one answer and counts sends.
type countingSender struct {
	r provider.Result
	n *atomic.Int32
}

func (c countingSender) Send(context.Context, provider.Target, pipeline.Message) provider.Result {
	c.n.Add(1)
	return c.r
}

func (f fixture) withXiaomi(t *testing.T, r provider.Result) *atomic.Int32 {
	t.Helper()
	n := &atomic.Int32{}
	f.o.Factories["xiaomi"] = func([]byte) (provider.Sender, error) { return countingSender{r, n}, nil }
	if err := credentials.New(f.st, keys).Save(context.Background(), f.env, "xiaomi", []byte("x"), "test", "test"); err != nil {
		t.Fatal(err)
	}
	return n
}

// A phone handed on to an identity that is no longer usable, with none left, is
// recorded as failed: it must not vanish from the counts.
func TestHandedOnToAGoneIdentityIsCounted(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.withXiaomi(t, provider.Result{Class: provider.BadRequest})
	sub, xiaomi, fcmID := f.xiaomiFirst(t)
	id, at := f.notification(t, "")
	if err := Handler(f.o)(context.Background(), xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_ = f.st.InEnv(ctx, f.env, func(q *db.Queries) error { // the FCM identity goes away meanwhile
		rows, _ := q.ListDeliveryTargets(ctx, db.ListDeliveryTargetsParams{EnvID: f.env, DeviceIds: []uuid.UUID{fcmID}})
		return q.DeactivateDeviceByID(ctx, db.DeactivateDeviceByIDParams{EnvID: f.env, ID: fcmID, Token: rows[0].Token})
	})
	f.runFCM(t)
	if c := f.counts(t, id); c["failed"] != 1 {
		t.Fatalf("counts %v; a phone reached by no identity must count as failed", c)
	}
}

// A retryable answer hands the phone on at once when it has another identity, instead
// of retrying the first for hours.
func TestRetryableHandsOnAtOnce(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.withXiaomi(t, provider.Result{Class: provider.Retryable, RetryAfter: time.Hour})
	sub, xiaomi, fcmID := f.xiaomiFirst(t)
	id, at := f.notification(t, "")
	if err := Handler(f.o)(context.Background(), xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
		t.Fatal(err)
	}
	f.runFCM(t)
	if n := f.fake.Stats().Accepted.Load(); n != 1 {
		t.Fatalf("FCM sent %d; the phone waited on its rate-limited identity", n)
	}
	if n, _ := f.q.Depth(context.Background(), pipeline.DeliveryQueue("xiaomi")); n != 0 {
		t.Fatal("a retry was queued for the identity that handed the phone on")
	}
}

// Once a phone is handed on, a later delivery of the same job does not send to the
// identity that failed again.
func TestHandedOnIdentityIsNotSentAgain(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	sends := f.withXiaomi(t, provider.Result{Class: provider.BadRequest})
	sub, xiaomi, fcmID := f.xiaomiFirst(t)
	id, at := f.notification(t, "")
	h := Handler(f.o)
	for range 2 {
		if err := h(context.Background(), xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
			t.Fatal(err)
		}
	}
	if n := sends.Load(); n != 1 {
		t.Fatalf("the failed identity was sent to %d times, want once", n)
	}
}

// A first identity now owned by someone else means the phone changed hands: its other
// identity is not given the previous user's message.
func TestPhoneThatChangedHandsIsNotHandedOn(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	f.withXiaomi(t, provider.Result{Class: provider.Sent})
	sub, xiaomi, fcmID := f.xiaomiFirst(t)
	ctx := context.Background()
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s2, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		rows, _ := q.ListDeliveryTargets(ctx, db.ListDeliveryTargetsParams{EnvID: f.env, DeviceIds: []uuid.UUID{xiaomi}})
		_, err = q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s2.ID, Platform: "android", Provider: "xiaomi", Token: rows[0].Token})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id, at := f.notification(t, "")
	if err := Handler(f.o)(ctx, xiaomiJob(t, id, at, f.env, sub, xiaomi, fcmID)); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.q.Depth(ctx, pipeline.DeliveryQueue("fcm")); n != 0 {
		t.Fatal("a phone that changed hands was handed on")
	}
}

// An iPhone is sent to through APNs, end to end in the provider worker.
func TestDeliversThroughAPNs(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	fakeAPNs := fakeproviders.NewAPNs(fakeproviders.Behavior{})
	srv := httptest.NewUnstartedServer(fakeAPNs.Handler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	f.o.Factories["apns"] = apns.New(apns.Options{Endpoint: srv.URL, Client: srv.Client()})
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(ec)
	cred, _ := json.Marshal(map[string]any{"key_id": "ABC123DEFG", "team_id": "TEAM123456", "bundle_id": "com.example.app",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	ctx := context.Background()
	if err := credentials.New(f.st, keys).Save(ctx, f.env, "apns", cred, "test", "test"); err != nil {
		t.Fatal(err)
	}
	var d device
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		tok := strings.Repeat("ab", 32)
		row, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "ios", Provider: "apns", Token: tok})
		d = device{sub: s.ID, id: row.ID, token: tok}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id, at := f.notification(t, "")
	j := pipeline.DeliveryJob{NotificationID: id, EnvID: f.env, CreatedAt: at, Provider: "apns", Devices: []pipeline.DeliveryDevice{{ID: d.id, SubscriberID: d.sub}}}
	b, _ := json.Marshal(j)
	if err := Handler(f.o)(ctx, queue.Job{ID: "a", Queue: pipeline.DeliveryQueue("apns"), Lane: queue.LaneBulk, Payload: b}); err != nil {
		t.Fatal(err)
	}
	if n := fakeAPNs.Stats().Accepted.Load(); n != 1 {
		t.Fatalf("APNs accepted %d", n)
	}
	if c := f.counts(t, id); c["sent"] != 1 {
		t.Fatalf("recorded %v", c)
	}
}

// A Huawei phone is sent to through HMS, end to end in the provider worker.
func TestDeliversThroughHMS(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	fakeHMS := fakeproviders.NewHMS("10001", "10001", "hms-secret", fakeproviders.Behavior{})
	srv := httptest.NewServer(fakeHMS.Handler())
	defer srv.Close()
	f.o.Factories["hms"] = hms.New(hms.Options{Endpoint: srv.URL, TokenURL: srv.URL + "/oauth2/v3/token"})
	ctx := context.Background()
	cred := []byte(`{"client_id":"10001","client_secret":"hms-secret"}`)
	if err := credentials.New(f.st, keys).Save(ctx, f.env, "hms", cred, "test", "test"); err != nil {
		t.Fatal(err)
	}
	var d device
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		row, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "android", Provider: "hms", Token: "hms-token-1"})
		d = device{sub: s.ID, id: row.ID, token: "hms-token-1"}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id, at := f.notification(t, "")
	j := pipeline.DeliveryJob{NotificationID: id, EnvID: f.env, CreatedAt: at, Provider: "hms", Devices: []pipeline.DeliveryDevice{{ID: d.id, SubscriberID: d.sub}}}
	b, _ := json.Marshal(j)
	if err := Handler(f.o)(ctx, queue.Job{ID: "a", Queue: pipeline.DeliveryQueue("hms"), Lane: queue.LaneBulk, Payload: b}); err != nil {
		t.Fatal(err)
	}
	if n := fakeHMS.Stats().Accepted.Load(); n != 1 {
		t.Fatalf("HMS accepted %d", n)
	}
	if c := f.counts(t, id); c["sent"] != 1 {
		t.Fatalf("recorded %v", c)
	}
}

// A phone of each Chinese OEM is sent to through its vendor's push service, end to end
// in the provider worker.
func TestDeliversThroughEveryOEM(t *testing.T) {
	type oem struct {
		handler http.Handler
		stats   *fakeproviders.Stats
		factory func(url string) provider.Factory
		cred    string
	}
	xm := fakeproviders.NewXiaomi("xm-secret", "com.example.app", fakeproviders.Behavior{})
	op := fakeproviders.NewOPPO("op-key", "op-secret", fakeproviders.Behavior{})
	vv := fakeproviders.NewVivo("10004", "vv-key", "vv-secret", fakeproviders.Behavior{})
	ho := fakeproviders.NewHonor("10005", "20005", "ho-secret", fakeproviders.Behavior{})
	for name, o := range map[string]oem{
		"xiaomi": {xm.Handler(), xm.Stats(), func(u string) provider.Factory { return xiaomi.New(xiaomi.Options{Endpoint: u}) },
			`{"app_secret":"xm-secret","package_name":"com.example.app","region":"global"}`},
		"oppo": {op.Handler(), op.Stats(), func(u string) provider.Factory { return oppo.New(oppo.Options{Endpoint: u}) },
			`{"app_key":"op-key","master_secret":"op-secret","region":"global","channel_id":"general"}`},
		"vivo": {vv.Handler(), vv.Stats(), func(u string) provider.Factory { return vivo.New(vivo.Options{Endpoint: u}) },
			`{"app_id":"10004","app_key":"vv-key","app_secret":"vv-secret"}`},
		"honor": {ho.Handler(), ho.Stats(), func(u string) provider.Factory {
			return honor.New(honor.Options{Endpoint: u, TokenURL: u + "/auth/token"})
		}, `{"app_id":"10005","client_id":"20005","client_secret":"ho-secret"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, "demo-project", fakeproviders.Behavior{})
			srv := httptest.NewServer(o.handler)
			defer srv.Close()
			f.o.Factories[name] = o.factory(srv.URL)
			ctx := context.Background()
			if err := credentials.New(f.st, keys).Save(ctx, f.env, name, []byte(o.cred), "test", "test"); err != nil {
				t.Fatal(err)
			}
			var d device
			if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
				s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, ExternalID: uuid.NewString(), Attributes: []byte(`{}`)})
				if err != nil {
					return err
				}
				row, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: f.env, SubscriberID: &s.ID, Platform: "android", Provider: name, Token: name + "-token-1"})
				d = device{sub: s.ID, id: row.ID}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			id, at := f.notification(t, "")
			j := pipeline.DeliveryJob{NotificationID: id, EnvID: f.env, CreatedAt: at, Provider: name, Devices: []pipeline.DeliveryDevice{{ID: d.id, SubscriberID: d.sub}}}
			b, _ := json.Marshal(j)
			if err := Handler(f.o)(ctx, queue.Job{ID: "a", Queue: pipeline.DeliveryQueue(name), Lane: queue.LaneBulk, Payload: b}); err != nil {
				t.Fatal(err)
			}
			if n := o.stats.Accepted.Load(); n != 1 {
				t.Fatalf("%s accepted %d", name, n)
			}
			if c := f.counts(t, id); c["sent"] != 1 {
				t.Fatalf("recorded %v", c)
			}
		})
	}
}

// peakSender records the most sends in flight at once.
type peakSender struct {
	mu        sync.Mutex
	now, peak int
}

func (p *peakSender) Send(context.Context, provider.Target, pipeline.Message) provider.Result {
	p.mu.Lock()
	p.now++
	p.peak = max(p.peak, p.now)
	p.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	p.mu.Lock()
	p.now--
	p.mu.Unlock()
	return provider.Result{Class: provider.Sent, MessageID: "m"}
}

// Jobs run many at once, for transactional sends of one device each, but the sends of a
// provider across every job are bounded, so a broadcast's jobs cannot multiply them.
func TestSendsAcrossJobsAreBoundedPerProvider(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	p := &peakSender{}
	f.o.Factories["fcm"] = func([]byte) (provider.Sender, error) { return p, nil }
	f.o.SendConcurrency, f.o.ProviderSends = 8, 5
	h := Handler(f.o)
	var wg sync.WaitGroup
	for range 4 {
		ds := f.devices(t, 8)
		id, at := f.notification(t, "")
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if p.peak > 5 || p.peak < 2 {
		t.Fatalf("peak %d sends in flight, want at most ProviderSends (5) and several", p.peak)
	}
}

func TestDefaultsSuitTransactionalSends(t *testing.T) {
	o := Options{}
	o.defaults()
	if o.Concurrency < 64 || o.ProviderSends != 8*o.SendConcurrency {
		t.Fatalf("concurrency %d, provider sends %d", o.Concurrency, o.ProviderSends)
	}
}

// Devices not started before the job's deadline were never sent to: their job keeps
// its attempt, so a slow provider cannot spend a device's attempts on deferrals alone.
// Deferrals are bounded; past the bound they count as attempts again.
func TestDeferredDevicesKeepTheirAttempt(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	ds := f.devices(t, 2)
	id, at := f.notification(t, "")
	o := f.o
	o.SendMargin = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := Handler(o)(ctx, job(t, id, at, f.env, ds, 3)); err != nil {
		t.Fatal(err)
	}
	j, err := pipeline.DecodeDelivery(consumeOne(t, f.q).Payload)
	if err != nil {
		t.Fatal(err)
	}
	if j.Attempt != 3 || j.Deferrals != 1 || len(j.Devices) != 2 {
		t.Fatalf("deferred job: attempt %d, deferrals %d, %d devices; want 3, 1, 2", j.Attempt, j.Deferrals, len(j.Devices))
	}
	j.Deferrals = maxDeferrals
	b, _ := json.Marshal(j)
	if err := Handler(o)(ctx, queue.Job{Queue: pipeline.DeliveryQueue("fcm"), Lane: queue.LaneBulk, Payload: b}); err != nil {
		t.Fatal(err)
	}
	j2, err := pipeline.DecodeDelivery(consumeOne(t, f.q).Payload)
	if err != nil {
		t.Fatal(err)
	}
	if j2.Attempt != 4 {
		t.Fatalf("past the deferral bound: attempt %d, want 4", j2.Attempt)
	}
}

// Record writes the job's webhook events with its outcomes, in one transaction.
func TestRecordEmitsWebhookEvents(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := webhooks.New(st, keys).Create(ctx, dev, "https://hooks.example.com/a", webhooks.Events, "", "test"); err != nil {
		t.Fatal(err)
	}
	outs := []Outcome{
		{Device: pipeline.DeliveryDevice{ID: uuid.New()}, Status: "sent", Message: "m1"},
		{Device: pipeline.DeliveryDevice{ID: uuid.New()}, Status: "invalid"},
	}
	if err := Record(ctx, st, dev, uuid.New(), 0, "fcm", 1, outs); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, storetest.URL(t)) // webhook_events forces RLS, even for its owner
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	var types []string
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", dev.String()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT type FROM webhook_events ORDER BY type`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			types = append(types, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(types, ",") != "delivery.failed,delivery.sent,device.invalidated" {
		t.Fatalf("events %v", types)
	}
}

// captureSender records the messages it is given.
type captureSender struct {
	mu   sync.Mutex
	data []map[string]string
}

func (c *captureSender) Send(_ context.Context, _ provider.Target, m pipeline.Message) provider.Result {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data = append(c.data, m.Data)
	return provider.Result{Class: provider.Sent}
}

// Every push carries its notification's id, for the SDKs' open reports, without
// changing the message other devices of the job share.
func TestPushCarriesNotificationID(t *testing.T) {
	f := setup(t, "demo-project", fakeproviders.Behavior{})
	c := &captureSender{}
	f.o.Factories["fcm"] = func([]byte) (provider.Sender, error) { return c, nil }
	ds := f.devices(t, 3)
	id, at := f.notification(t, "")
	if err := Handler(f.o)(context.Background(), job(t, id, at, f.env, ds, 0)); err != nil {
		t.Fatal(err)
	}
	if len(c.data) != 3 {
		t.Fatalf("sent %d messages, want 3", len(c.data))
	}
	for _, d := range c.data {
		if d[DataNotificationID] != id.String() {
			t.Fatalf("data %v lacks %s=%s", d, DataNotificationID, id)
		}
	}
	c.data[0]["x"] = "changed"
	if c.data[1]["x"] != "" {
		t.Fatal("devices share one data map")
	}
}
