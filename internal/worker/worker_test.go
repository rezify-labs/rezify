package worker

import (
	"bytes"
	"context"
	"encoding/json"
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
	out := map[string][]pipeline.DeliveryJob{}
	var mu sync.Mutex
	for _, prov := range pipeline.Providers {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.DeliveryQueue(prov), Concurrency: 4}, func(_ context.Context, j queue.Job) error {
			d, err := pipeline.DecodeDelivery(j.Payload)
			if err != nil {
				t.Error(err)
			}
			if j.Lane != queue.LaneTransactional {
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
			m := j.Messages[d.Message]
			if isBangla[d.SubscriberID] && m.Title != "Bangla" || !isBangla[d.SubscriberID] && m.Title != "Hello" {
				t.Fatalf("subscriber got %q for its locale", m.Title)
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
