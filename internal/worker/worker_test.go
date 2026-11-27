package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

var quiet = slog.New(slog.DiscardHandler)

type sub struct {
	id      uuid.UUID
	ext     string
	devices []uuid.UUID
}

// people creates n subscribers in env with the given locale, each with one device per
// provider listed (fcm, apns, ...), plus one deactivated fcm device each.
func people(t *testing.T, st *store.Store, env uuid.UUID, n int, locale string, providers ...string) []sub {
	t.Helper()
	ctx := context.Background()
	platform := map[string]string{"fcm": "android", "apns": "ios", "webpush": "web", "hms": "android"}
	var out []sub
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		for range n {
			var loc *string
			if locale != "" {
				loc = &locale
			}
			s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: "x-" + uuid.NewString(), Locale: loc, Attributes: []byte(`{}`)})
			if err != nil {
				return err
			}
			p := sub{id: s.ID, ext: s.ExternalID}
			for _, prov := range append(providers, "fcm-dead") {
				name := prov
				if prov == "fcm-dead" {
					name = "fcm"
				}
				d, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: env, SubscriberID: &s.ID, Platform: platform[name], Provider: name, Token: uuid.NewString()})
				if err != nil {
					return err
				}
				if prov == "fcm-dead" {
					if _, err := q.DeactivateDevice(ctx, db.DeactivateDeviceParams{EnvID: env, Provider: "fcm", Token: d.Token}); err != nil {
						return err
					}
					continue
				}
				p.devices = append(p.devices, d.ID)
			}
			out = append(out, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func notification(t *testing.T, st *store.Store, env uuid.UUID, aud pipeline.Audience, c pipeline.Content, status string) (uuid.UUID, time.Time) {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	a, _ := json.Marshal(aud)
	cj, _ := json.Marshal(c)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		if err := q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: env, Lane: "transactional", Audience: a, Content: cj, CreatedAt: at}); err != nil {
			return err
		}
		if status == "failed" {
			planner := uuid.New()
			if _, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: planner, LeaseSeconds: 60, EnvID: env, ID: id, CreatedAt: at}); err != nil {
				return err
			}
			return q.FailPlanning(ctx, db.FailPlanningParams{EnvID: env, ID: id, CreatedAt: at, Planner: planner})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id, at
}

func batchJob(t *testing.T, b pipeline.BatchJob) queue.Job {
	t.Helper()
	p, _ := json.Marshal(b)
	return queue.Job{Queue: pipeline.QueueBatch, Lane: queue.LaneBulk, Kind: pipeline.KindBatch, Payload: p, Attempt: 1}
}

func deliveries(t *testing.T, q queue.Driver) map[string][]pipeline.DeliveryJob {
	t.Helper()
	return deliveriesIn(t, q, queue.LaneTransactional)
}

// deliveriesIn reads the queued delivery jobs, each of which must be in lane.
func deliveriesIn(t *testing.T, q queue.Driver, lane queue.Lane) map[string][]pipeline.DeliveryJob {
	t.Helper()
	out := map[string][]pipeline.DeliveryJob{}
	var mu sync.Mutex
	for _, prov := range pipeline.Providers {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.DeliveryQueue(prov), Concurrency: 4}, func(_ context.Context, j queue.Job) error {
			d, err := pipeline.DecodeDelivery(j.Payload)
			if err != nil {
				t.Error(err)
			}
			if j.Lane != lane {
				t.Errorf("delivery job in lane %s, want the notification's", j.Lane)
			}
			mu.Lock()
			out[prov] = append(out[prov], d)
			mu.Unlock()
			return nil
		})
		cancel()
		slices.SortFunc(out[prov], func(a, b pipeline.DeliveryJob) int { return a.Chunk - b.Chunk })
	}
	return out
}

func devicesOf(js []pipeline.DeliveryJob) []uuid.UUID {
	var out []uuid.UUID
	for _, j := range js {
		for _, d := range j.Devices {
			out = append(out, d.ID)
		}
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

func want(people []sub, provider int) []uuid.UUID {
	var out []uuid.UUID
	for _, p := range people {
		out = append(out, p.devices[provider])
	}
	slices.SortFunc(out, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

var content = pipeline.Content{Title: "Hello", Body: "default", Localized: map[string]pipeline.Variant{"bn": {Title: "Bangla"}}}

func TestRangeBatchByProviderAndLocale(t *testing.T) {
	st := storetest.Get(t)
	dev, prod := storetest.NewEnvs(t, st)
	bangla := people(t, st, dev, 3, "bn-BD", "fcm", "apns")
	english := people(t, st, dev, 2, "", "fcm", "apns")
	people(t, st, prod, 2, "", "fcm") // another environment
	all := append(slices.Clone(bangla), english...)
	ids := make([]uuid.UUID, 0, len(all))
	for _, p := range all {
		ids = append(ids, p.id)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	id, at := notification(t, st, dev, pipeline.Audience{All: true}, content, "")
	q := memqueue.New()
	b := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Seq: 4, After: uuid.Nil, Through: ids[len(ids)-1]}
	if err := Handler(Options{Store: st, Queue: q, Log: quiet})(context.Background(), batchJob(t, b)); err != nil {
		t.Fatal(err)
	}
	got := deliveries(t, q)
	if !slices.Equal(devicesOf(got["fcm"]), want(all, 0)) || !slices.Equal(devicesOf(got["apns"]), want(all, 1)) {
		t.Fatalf("fcm %d devices, apns %d; want each active device once, no inactive ones, nothing from another environment",
			len(devicesOf(got["fcm"])), len(devicesOf(got["apns"])))
	}
	if len(got["webpush"]) != 0 || len(got["hms"]) != 0 {
		t.Fatal("jobs for providers nobody uses")
	}
	isBangla := map[uuid.UUID]bool{}
	for _, p := range bangla {
		isBangla[p.id] = true
	}
	for _, j := range got["fcm"] {
		if j.Seq != 4 {
			t.Fatalf("delivery job for batch %d, want 4", j.Seq)
		}
		for _, d := range j.Devices {
			if isBangla[d.SubscriberID] && d.Message != "bn" || !isBangla[d.SubscriberID] && d.Message != "" {
				t.Fatalf("subscriber got message key %q for its locale", d.Message)
			}
		}
	}
}

func TestListBatchSkipsUnknownIDs(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 3, "", "webpush")
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext, ps[2].ext, "nobody"}}, content, "")
	q := memqueue.New()
	b := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true}
	if err := Handler(Options{Store: st, Queue: q, Log: quiet})(context.Background(), batchJob(t, b)); err != nil {
		t.Fatal(err)
	}
	if got := devicesOf(deliveries(t, q)["webpush"]); !slices.Equal(got, want([]sub{ps[0], ps[2]}, 0)) {
		t.Fatalf("list batch delivered to %d devices, want the 2 listed subscribers'", len(got))
	}
}

// Chunks are fixed in size and order, so a batch delivered twice queues each chunk once.
func TestChunksAndRedelivery(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 7, "", "hms")
	ids := make([]uuid.UUID, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.id)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	id, at := notification(t, st, dev, pipeline.Audience{All: true}, content, "")
	q := memqueue.New()
	h := Handler(Options{Store: st, Queue: q, Log: quiet, ChunkSize: 3})
	b := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Through: ids[len(ids)-1]}
	for range 2 {
		if err := h(context.Background(), batchJob(t, b)); err != nil {
			t.Fatal(err)
		}
	}
	js := deliveries(t, q)["hms"]
	if len(js) != 3 || len(js[0].Devices) != 3 || len(js[2].Devices) != 1 {
		t.Fatalf("%d chunks; want 3 of sizes 3, 3, 1, each queued once", len(js))
	}
	if !slices.Equal(devicesOf(js), want(ps, 0)) {
		t.Fatal("chunks do not cover every device exactly once")
	}
}

func TestNothingForMissingNotification(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	q := memqueue.New()
	b := pipeline.BatchJob{NotificationID: uuid.Must(uuid.NewV7()), EnvID: dev, CreatedAt: time.Now().UTC().Truncate(time.Millisecond), Through: uuid.New()}
	if err := Handler(Options{Store: st, Queue: q, Log: quiet})(context.Background(), batchJob(t, b)); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Depth(context.Background(), pipeline.DeliveryQueue("fcm")); n != 0 {
		t.Fatal("delivery jobs for a notification that does not exist")
	}
}

func TestMalformedBatchIsPermanent(t *testing.T) {
	if err := Handler(Options{Log: quiet})(context.Background(), queue.Job{Payload: []byte(`{}`)}); !queue.IsPermanent(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestNothingForFailedNotification(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 2, "", "fcm")
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, content, "failed")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet})(context.Background(), batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Depth(context.Background(), pipeline.DeliveryQueue("fcm")); n != 0 {
		t.Fatal("delivery jobs for a failed notification")
	}
}

// failAfter fails every enqueue after the first n.
type failAfter struct {
	queue.Driver
	mu   sync.Mutex
	left int
}

func (f *failAfter) Enqueue(ctx context.Context, m queue.Message) (string, error) {
	f.mu.Lock()
	f.left--
	ok := f.left >= 0
	f.mu.Unlock()
	if !ok {
		return "", errors.New("redis down")
	}
	return f.Driver.Enqueue(ctx, m)
}

// The review's lost-device case: a batch fails part-way, a device near the start is
// deactivated before the retry, and every chunk shifts. No active device may be lost.
func TestRetryAfterDevicesChangeLosesNothing(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 7, "", "hms")
	ids := make([]uuid.UUID, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.id)
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	id, at := notification(t, st, dev, pipeline.Audience{All: true}, content, "")
	q := memqueue.New()
	b := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Through: ids[len(ids)-1]}
	o := Options{Store: st, Queue: &failAfter{Driver: q, left: 2}, Log: quiet, ChunkSize: 3}
	if err := Handler(o)(context.Background(), batchJob(t, b)); err == nil {
		t.Fatal("the batch reported success with the queue failing")
	}
	// The first subscriber (in device order) loses its device before the retry.
	first := slices.IndexFunc(ps, func(p sub) bool { return p.id == ids[0] })
	ctx := context.Background()
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		d, err := q.ListActiveDevicesForSubscribers(ctx, db.ListActiveDevicesForSubscribersParams{EnvID: dev, SubscriberIds: []uuid.UUID{ps[first].id}})
		if err != nil {
			return err
		}
		_, err = q.DeactivateDevice(ctx, db.DeactivateDeviceParams{EnvID: dev, Provider: "hms", Token: d[0].Token})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	o.Queue = q
	if err := Handler(o)(context.Background(), batchJob(t, b)); err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for _, d := range devicesOf(deliveries(t, q)["hms"]) {
		got[d] = true
	}
	for i, p := range ps {
		if i != first && !got[p.devices[0]] {
			t.Fatalf("subscriber %d's active device was never queued", i)
		}
	}
}

func TestBatchMustMatchTheAudience(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "", "fcm")
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, content, "")
	range_ := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Through: ps[0].id}
	if err := Handler(Options{Store: st, Queue: memqueue.New(), Log: quiet})(context.Background(), batchJob(t, range_)); !queue.IsPermanent(err) {
		t.Fatalf("a range batch for a list notification: %v, want permanent", err)
	}
}

// One subscriber with more devices than a page: every device is queued, in full chunks.
func TestDevicesAreReadInPages(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	var subID uuid.UUID
	var want []uuid.UUID
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, ExternalID: "many", Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		subID = s.ID
		for range devicePage + 100 {
			d, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, SubscriberID: &s.ID, Platform: "android", Provider: "fcm", Token: uuid.NewString()})
			if err != nil {
				return err
			}
			want = append(want, d.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id, at := notification(t, st, dev, pipeline.Audience{All: true}, content, "")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Through: subID})); err != nil {
		t.Fatal(err)
	}
	js := deliveries(t, q)["fcm"]
	slices.SortFunc(want, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	if !slices.Equal(devicesOf(js), want) {
		t.Fatalf("%d of %d devices queued", len(devicesOf(js)), len(want))
	}
	if len(js) != 5 {
		t.Fatalf("%d jobs for %d devices, want 5 (four of 500, one of 100)", len(js), len(want))
	}
}

// Devices of providers without workers are recorded as failed, not queued for nobody.
func TestDevicesWithoutAProviderWorkerAreRecorded(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 2, "", "fcm", "apns")
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext}}, content, "")
	q := memqueue.New()
	h := Handler(Options{Store: st, Queue: q, Log: quiet, Providers: []string{"fcm"}})
	if err := h(context.Background(), batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Depth(context.Background(), pipeline.DeliveryQueue("apns")); n != 0 {
		t.Fatal("apns jobs queued with no apns worker")
	}
	if n, _ := q.Depth(context.Background(), pipeline.DeliveryQueue("fcm")); n != 1 {
		t.Fatalf("%d fcm jobs, want 1", n)
	}
	ctx := context.Background()
	var failed int64
	_ = st.InEnv(ctx, dev, func(qq *db.Queries) error {
		rows, err := qq.CountDeliveries(ctx, db.CountDeliveriesParams{EnvID: dev, NotificationID: id})
		for _, r := range rows {
			if r.Status == "failed" {
				failed = r.N
			}
		}
		return err
	})
	if failed != 2 {
		t.Fatalf("%d apns devices recorded as failed, want 2", failed)
	}
}

// phone registers one subscriber's identities under one installation id.
func phone(t *testing.T, st *store.Store, env, sub uuid.UUID, installation string, providers ...string) map[string]uuid.UUID {
	t.Helper()
	ctx := context.Background()
	out := map[string]uuid.UUID{}
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		for _, p := range providers {
			platform := "android"
			if p == "apns" {
				platform = "ios"
			}
			var inst *string
			if installation != "" {
				inst = &installation
			}
			d, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: env, SubscriberID: &sub, Platform: platform, Provider: p, Token: uuid.NewString(), InstallationID: inst})
			if err != nil {
				return err
			}
			out[p] = d.ID
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOnePhoneOneIdentity(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "") // a subscriber with no devices of its own yet
	sub := ps[0].id
	xiaomiPhone := phone(t, st, dev, sub, "inst-1", "fcm", "xiaomi")
	otherPhone := phone(t, st, dev, sub, "", "fcm") // no installation id: a phone of its own
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, content, "")
	b := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true}

	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Providers: []string{"fcm", "xiaomi"}})(context.Background(), batchJob(t, b)); err != nil {
		t.Fatal(err)
	}
	got := deliveries(t, q)
	if len(devicesOf(got["xiaomi"])) != 1 || got["xiaomi"][0].Devices[0].ID != xiaomiPhone["xiaomi"] {
		t.Fatalf("the Xiaomi phone must go through MiPush: %+v", got["xiaomi"])
	}
	if f := got["xiaomi"][0].Devices[0].Fallback; len(f) != 1 || f[0].ID != xiaomiPhone["fcm"] || f[0].Provider != "fcm" {
		t.Fatalf("its FCM identity must be the fallback: %+v", f)
	}
	if fcm := devicesOf(got["fcm"]); len(fcm) != 1 || fcm[0] != otherPhone["fcm"] {
		t.Fatalf("fcm jobs %v; want only the other phone, not the Xiaomi phone a second time", fcm)
	}

	// With no MiPush worker the same phone goes through FCM, once.
	q = memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Providers: []string{"fcm"}})(context.Background(), batchJob(t, b)); err != nil {
		t.Fatal(err)
	}
	got = deliveries(t, q)
	if fcm := devicesOf(got["fcm"]); len(fcm) != 2 || !slices.Contains(fcm, xiaomiPhone["fcm"]) {
		t.Fatalf("fcm jobs %v; want both phones once each", fcm)
	}
}

// One phone's identities can fall on both sides of a page of devices; it is still
// routed once.
func TestPhoneAcrossAPageBoundary(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "")
	sub := ps[0].id
	first := phone(t, st, dev, sub, "split", "fcm")
	ctx := context.Background()
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		for range devicePage {
			if _, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, SubscriberID: &sub, Platform: "web", Provider: "webpush", Token: uuid.NewString()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	last := phone(t, st, dev, sub, "split", "xiaomi")
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, content, "")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Providers: []string{"fcm", "xiaomi"}})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	got := deliveries(t, q)
	if x := devicesOf(got["xiaomi"]); len(x) != 1 || x[0] != last["xiaomi"] {
		t.Fatalf("xiaomi %v", x)
	}
	if slices.Contains(devicesOf(got["fcm"]), first["fcm"]) {
		t.Fatal("the phone split across pages was sent twice")
	}
}

// Between identities of one provider on one phone (a token refreshed), the one seen
// most recently is used, not the oldest.
func TestNewestIdentityOfAProviderWins(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "")
	sub := ps[0].id
	ctx := context.Background()
	inst := "refresh"
	register := func(token string) uuid.UUID { // its own transaction: now() is per transaction
		var id uuid.UUID
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
			d, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, SubscriberID: &sub, Platform: "android", Provider: "fcm", Token: token, InstallationID: &inst})
			id = d.ID
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldID := register("old")
	time.Sleep(20 * time.Millisecond)
	newID := register("new") // a newer id and seen more recently: id order alone would pick old
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, content, "")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Providers: []string{"fcm"}})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	got := deliveries(t, q)["fcm"]
	if len(got) != 1 || got[0].Devices[0].ID != newID || got[0].Devices[0].Fallback[0].ID != oldID {
		t.Fatalf("want the most recently seen token first: %+v", got)
	}
}
