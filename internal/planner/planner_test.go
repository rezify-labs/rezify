package planner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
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

func subscribers(t *testing.T, st *store.Store, env uuid.UUID, n int) []uuid.UUID {
	t.Helper()
	ctx := context.Background()
	ids := make([]uuid.UUID, 0, n)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		for i := range n {
			s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: "u" + uuid.NewString()[:8] + string(rune('a'+i%26)), Attributes: []byte(`{}`),
			})
			if err != nil {
				return err
			}
			ids = append(ids, s.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func notification(t *testing.T, st *store.Store, env uuid.UUID, aud pipeline.Audience) pipeline.PlanJob {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	a, _ := json.Marshal(aud)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: env, Lane: "bulk", Audience: a, Content: []byte(`{"title":"x"}`), CreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	return pipeline.PlanJob{NotificationID: id, EnvID: env, CreatedAt: at}
}

func jobFor(t *testing.T, j pipeline.PlanJob) queue.Job {
	t.Helper()
	b, _ := json.Marshal(j)
	return queue.Job{ID: "j", Queue: pipeline.QueuePlan, Lane: queue.LaneBulk, Kind: pipeline.KindPlan, Payload: b, Attempt: 1}
}

func status(t *testing.T, st *store.Store, j pipeline.PlanJob) db.Notification {
	t.Helper()
	ctx := context.Background()
	var n db.Notification
	if err := st.InEnv(ctx, j.EnvID, func(q *db.Queries) error {
		var err error
		n, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: j.EnvID, ID: j.NotificationID, CreatedAt: j.CreatedAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func batches(t *testing.T, q queue.Driver) []pipeline.BatchJob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	var got []pipeline.BatchJob
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.QueueBatch, Concurrency: 8}, func(_ context.Context, j queue.Job) error {
		b, err := pipeline.DecodeBatch(j.Payload)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		return nil
	})
	slices.SortFunc(got, func(a, b pipeline.BatchJob) int { return a.Seq - b.Seq })
	return got
}

// covers checks that batches partition exactly ids: in order, no gaps, no overlap, and
// none larger than size.
func covers(t *testing.T, bs []pipeline.BatchJob, ids []uuid.UUID, size int) {
	t.Helper()
	sorted := slices.Clone(ids)
	slices.SortFunc(sorted, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	i := 0
	for k, b := range bs {
		if b.Seq != k {
			t.Fatalf("batch %d has number %d", k, b.Seq)
		}
		n := 0
		for i < len(sorted) && bytes.Compare(sorted[i][:], b.After[:]) > 0 && bytes.Compare(sorted[i][:], b.Through[:]) <= 0 {
			i++
			n++
		}
		if n == 0 || n > size {
			t.Fatalf("batch %d holds %d subscribers, want 1..%d", k, n, size)
		}
		if k > 0 && b.After != bs[k-1].Through {
			t.Fatalf("batch %d starts after %v, previous ended at %v", k, b.After, bs[k-1].Through)
		}
	}
	if i != len(sorted) {
		t.Fatalf("batches cover %d of %d subscribers", i, len(sorted))
	}
}

func opts(st *store.Store, q queue.Driver) Options {
	return Options{Store: st, Queue: q, Log: quiet, BatchSize: 100}
}

func TestPlanAllInBatches(t *testing.T) {
	st := storetest.Get(t)
	dev, prod := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	subscribers(t, st, prod, 30) // another environment's subscribers stay out
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	bs := batches(t, q)
	if len(bs) != 3 {
		t.Fatalf("%d batches for 250 subscribers in batches of 100, want 3", len(bs))
	}
	covers(t, bs, ids, 100)
	if n := status(t, st, j); n.Status != "planned" || n.PlanSeq != 3 || n.PlannedAt == nil {
		t.Fatalf("after planning: status %s, seq %d", n.Status, n.PlanSeq)
	}
	// A second plan job for the same notification does nothing.
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if bs := batches(t, q); len(bs) != 0 {
		t.Fatalf("a second plan job queued %d more batches", len(bs))
	}
}

func TestPlanList(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{Subscribers: []string{"a", "b"}})
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	bs := batches(t, q)
	if len(bs) != 1 || !bs[0].List || bs[0].Seq != 0 {
		t.Fatalf("batches = %+v, want one list batch", bs)
	}
	if n := status(t, st, j); n.Status != "planned" || n.PlanSeq != 1 {
		t.Fatalf("status %s seq %d", n.Status, n.PlanSeq)
	}
}

func TestPlanEmptyEnvironment(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if bs := batches(t, q); len(bs) != 0 {
		t.Fatalf("%d batches for nobody", len(bs))
	}
	if n := status(t, st, j); n.Status != "planned" {
		t.Fatalf("status %s", n.Status)
	}
}

// Two plan jobs for one notification at the same moment: only one fans out.
func TestConcurrentPlanJobsFanOutOnce(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := opts(st, q) // each with its own planner id
			if err := Handler(o)(context.Background(), jobFor(t, j)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	bs := batches(t, q)
	covers(t, bs, ids, 100)
}

// flaky fails every enqueue after the first n.
type flaky struct {
	queue.Driver
	left atomic.Int32
}

func (f *flaky) Enqueue(ctx context.Context, m queue.Message) (string, error) {
	if f.left.Add(-1) < 0 {
		return "", errors.New("redis down")
	}
	return f.Driver.Enqueue(ctx, m)
}

// A planner that fails part-way resumes where it stopped: its own redelivery straight
// away, and another planner once the lease has expired.
func TestPlanningResumes(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	q := memqueue.New()
	f := &flaky{Driver: q}
	f.left.Store(1)
	j := notification(t, st, dev, pipeline.Audience{All: true})
	first := opts(st, f)
	first.ID, first.Lease = uuid.New(), 300*time.Millisecond
	if err := Handler(first)(context.Background(), jobFor(t, j)); err == nil {
		t.Fatal("planning with the queue down reported success")
	}
	if n := status(t, st, j); n.Status != "planning" || n.PlanSeq != 1 {
		t.Fatalf("after the failure: status %s seq %d, want planning with one batch done", n.Status, n.PlanSeq)
	}
	other := opts(st, q)
	if err := Handler(other)(context.Background(), jobFor(t, j)); err != nil || status(t, st, j).Status != "planning" {
		t.Fatalf("another planner took a notification whose lease is live: %v", err)
	}
	time.Sleep(400 * time.Millisecond) // the first planner's lease lapses
	if err := Handler(other)(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	covers(t, batches(t, q), ids, 100)
	if n := status(t, st, j); n.Status != "planned" || n.PlanSeq != 3 {
		t.Fatalf("status %s seq %d", n.Status, n.PlanSeq)
	}
}

func TestBackpressureHandsTheJobBack(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	subscribers(t, st, dev, 250)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	o := opts(st, q)
	o.MaxBatchDepth, o.PauseBefore = 1, 200*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	err := Handler(o)(ctx, jobFor(t, j))
	if d, ok := queue.RetryDelay(err); !ok || d <= 0 {
		t.Fatalf("planning into a full batch queue: %v, want RetryAfter", err)
	}
	if bs := batches(t, q); len(bs) != 1 {
		t.Fatalf("%d batches queued past the limit of 1, want 1", len(bs))
	}
	// The lease was let go: any planner resumes at once and finishes.
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if n := status(t, st, j); n.Status != "planned" || n.PlanSeq != 3 {
		t.Fatalf("status %s seq %d", n.Status, n.PlanSeq)
	}
}

func TestMalformedJobIsPermanent(t *testing.T) {
	err := Handler(Options{Log: quiet})(context.Background(), queue.Job{Payload: []byte(`{}`)})
	if !queue.IsPermanent(err) {
		t.Fatalf("err = %v, want permanent", err)
	}
}

// A list notification whose batch was queued before its planner died is finished by the
// next planner without queueing the batch again (the first may already be delivered).
func TestResumedListIsNotQueuedTwice(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	j := notification(t, st, dev, pipeline.Audience{Subscribers: []string{"a"}})
	dead := uuid.New()
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		if _, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: dead, LeaseSeconds: 0.01, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt}); err != nil {
			return err
		}
		nilID := uuid.Nil
		_, err := q.SavePlanProgress(ctx, db.SavePlanProgressParams{PlanCursor: &nilID, PlanSeq: 1, LeaseSeconds: 0.01, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt, Planner: dead})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	q := memqueue.New()
	if err := Handler(opts(st, q))(ctx, jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if bs := batches(t, q); len(bs) != 0 {
		t.Fatalf("resumed list queued %d batches again", len(bs))
	}
	if n := status(t, st, j); n.Status != "planned" {
		t.Fatalf("status %s", n.Status)
	}
}

// The audience is fixed when planning starts (spec 5.3): subscribers who join while a
// planner is part-way through are not added.
func TestAudienceIsFixedWhenPlanningStarts(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	q := memqueue.New()
	f := &flaky{Driver: q}
	f.left.Store(1)
	j := notification(t, st, dev, pipeline.Audience{All: true})
	first := opts(st, f)
	first.Lease = 50 * time.Millisecond
	_ = Handler(first)(context.Background(), jobFor(t, j)) // one batch, then the queue fails
	subscribers(t, st, dev, 150)                           // joined during planning
	time.Sleep(100 * time.Millisecond)
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	bs := batches(t, q)
	covers(t, bs, ids, 100)
	last := slices.MaxFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	if got := bs[len(bs)-1].Through; got != last {
		t.Fatalf("planning ran past the audience fixed at its start: last batch ends at %v, want %v", got, last)
	}
}
