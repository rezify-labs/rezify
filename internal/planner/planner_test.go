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
	"github.com/rezify-labs/rezify/internal/scheduler"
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
	if n := status(t, st, j); n.Status != "planned" || n.PlanSeq != 3 || n.PlannedAt == nil || n.PlanPending != nil {
		t.Fatalf("after planning: status %s, seq %d, pending %v", n.Status, n.PlanSeq, n.PlanPending)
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

// Deliveries in one process share nothing: each claims under its own token, so four
// concurrent deliveries of plan jobs for one notification fan out once.
func TestConcurrentDeliveriesFanOutOnce(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	h := Handler(opts(st, q)) // one process
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h(context.Background(), jobFor(t, j)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	covers(t, batches(t, q), ids, 100)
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

// The review's lost-notification case: a planner that fails part-way must not keep its
// lease, or the queue's retry, landing on another planner, would find nothing to claim,
// be acknowledged, and leave the notification half-planned for good.
func TestFailedDeliveryLetsTheRetryResumeAnywhere(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	q := memqueue.New()
	f := &flaky{Driver: q}
	f.left.Store(1)
	j := notification(t, st, dev, pipeline.Audience{All: true})
	if err := Handler(opts(st, f))(context.Background(), jobFor(t, j)); err == nil {
		t.Fatal("planning with the queue down reported success")
	}
	if n := status(t, st, j); n.Status != "planning" || n.PlanSeq != 1 {
		t.Fatalf("after the failure: status %s seq %d, want planning with one batch done", n.Status, n.PlanSeq)
	}
	// The queue retries at once, on another planner process.
	if err := Handler(opts(st, q))(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	covers(t, batches(t, q), ids, 100)
	if n := status(t, st, j); n.Status != "planned" || n.PlanSeq != 3 {
		t.Fatalf("status %s seq %d", n.Status, n.PlanSeq)
	}
}

// Backpressure pauses without holding a planner slot or spending an attempt: the job is
// acknowledged with the lease released, and the scheduler's stalled-plan sweep hands
// the notification back later.
func TestBackpressurePausesAndTheSchedulerResumes(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	o := opts(st, q)
	o.MaxBatchDepth = 1
	start := time.Now()
	if err := Handler(o)(context.Background(), jobFor(t, j)); err != nil {
		t.Fatalf("pausing for backpressure: %v, want the job acknowledged", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("the planner waited %v inside the job, holding a slot", time.Since(start))
	}
	n := status(t, st, j)
	if n.Status != "planning" || n.PlannerUntil == nil || n.PlannerUntil.After(time.Now()) {
		t.Fatalf("after pausing: status %s, lease until %v; want planning with the lease released", n.Status, n.PlannerUntil)
	}
	first := batches(t, q) // the worker drains the batch queue
	if len(first) != 1 {
		t.Fatalf("%d batches queued past the limit of 1", len(first))
	}
	o.MaxBatchDepth = 10_000
	o.PauseBefore = 50 * time.Millisecond // each delivery below runs for at most 300ms
	resumed := 0
	for n.Status != "planned" && resumed < 5 { // the scheduler's sweep, then a planner
		if _, err := scheduler.SweepStalled(context.Background(), scheduler.Options{Store: st, Queue: q, Log: quiet, PlanGrace: time.Nanosecond}); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.QueuePlan}, Handler(o))
		cancel()
		n = status(t, st, j)
		resumed++
	}
	covers(t, append(first, batches(t, q)...), ids, 100)
}

func TestPausesBeforeTheDeadline(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	subscribers(t, st, dev, 250)
	q := memqueue.New()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	o := opts(st, q)
	o.PauseBefore = time.Hour // every delivery is already too close to its deadline
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := Handler(o)(ctx, jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if n := status(t, st, j); n.Status != "planning" || n.PlannerUntil.After(time.Now()) {
		t.Fatalf("status %s, lease until %v; want paused with the lease released", n.Status, n.PlannerUntil)
	}
}

// A resumed planner queues exactly the range its predecessor had chosen, not a new one
// worked out from subscribers that may have changed since.
func TestResumeReusesThePendingRange(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ids := subscribers(t, st, dev, 250)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	ctx := context.Background()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	dead, upper, pending := uuid.New(), ids[len(ids)-1], ids[41] // not where a batch of 100 would end
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		if _, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: dead, LeaseSeconds: 0.01, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt}); err != nil {
			return err
		}
		nilID := uuid.Nil
		_, err := q.SavePlanProgress(ctx, db.SavePlanProgressParams{PlanCursor: &nilID, PlanUpper: &upper, PlanPending: &pending, LeaseSeconds: 0.01, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt, Planner: dead})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	q := memqueue.New()
	if err := Handler(opts(st, q))(ctx, jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	bs := batches(t, q)
	if len(bs) == 0 || bs[0].Through != pending {
		t.Fatalf("first batch after resuming ends at %v, want the saved %v", bs[0].Through, pending)
	}
	covers(t, bs, ids, 100)
}

func TestUnreadableAudienceFailsTheNotification(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: dev, Lane: "bulk", Audience: []byte(`{"all":"yes"}`), Content: []byte(`{"title":"x"}`), CreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	j := pipeline.PlanJob{NotificationID: id, EnvID: dev, CreatedAt: at}
	if err := Handler(opts(st, memqueue.New()))(ctx, jobFor(t, j)); !queue.IsPermanent(err) {
		t.Fatalf("err = %v, want permanent", err)
	}
	if n := status(t, st, j); n.Status != "failed" {
		t.Fatalf("status %s, want failed: an unplannable notification must not look in progress", n.Status)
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
	_ = Handler(opts(st, f))(context.Background(), jobFor(t, j)) // one batch, then the queue fails
	subscribers(t, st, dev, 150)                                 // joined during planning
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

func TestMalformedJobIsPermanent(t *testing.T) {
	err := Handler(Options{Log: quiet})(context.Background(), queue.Job{Payload: []byte(`{}`)})
	if !queue.IsPermanent(err) {
		t.Fatalf("err = %v, want permanent", err)
	}
}

// A notification another delivery holds under a live lease is left alone: no batches,
// and its holder keeps it.
func TestLiveLeaseIsNotTakenOver(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	subscribers(t, st, dev, 50)
	ctx := context.Background()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	holder := uuid.New()
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: holder, LeaseSeconds: 60, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	q := memqueue.New()
	if err := Handler(opts(st, q))(ctx, jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if bs := batches(t, q); len(bs) != 0 {
		t.Fatalf("a held notification was fanned out by another delivery: %d batches", len(bs))
	}
	if n := status(t, st, j); n.PlannerID == nil || *n.PlannerID != holder {
		t.Fatalf("the lease moved to %v", n.PlannerID)
	}
}

// A slow delivery whose lease lapsed cannot write over the delivery that took over, even
// in the same process: every delivery claims under its own token.
func TestStaleDeliveryCannotWriteAfterTakeover(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	subscribers(t, st, dev, 250) // several batches, so the new delivery pauses mid-way
	ctx := context.Background()
	j := notification(t, st, dev, pipeline.Audience{All: true})
	slow := uuid.Nil // the token a buggy shared-token planner would also use
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: slow, LeaseSeconds: 0.01, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	o := opts(st, memqueue.New())
	o.MaxBatchDepth = 1 // the new delivery queues one batch and pauses, still owning the row
	if err := Handler(o)(ctx, jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	var n int64
	nilID := uuid.Nil
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		var err error
		n, err = q.SavePlanProgress(ctx, db.SavePlanProgressParams{PlanCursor: &nilID, LeaseSeconds: 60, EnvID: dev, ID: j.NotificationID, CreatedAt: j.CreatedAt, Planner: slow})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the stale delivery overwrote the progress of the delivery that took over")
	}
}

// A slow provider holds back new broadcasts: full provider queues pause planning too.
func TestFullProviderQueuesPausePlanning(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	subscribers(t, st, dev, 250)
	q := memqueue.New()
	if _, err := q.Enqueue(context.Background(), queue.Message{Queue: pipeline.DeliveryQueue("apns"), Lane: queue.LaneBulk, Kind: pipeline.KindDeliver}); err != nil {
		t.Fatal(err)
	}
	j := notification(t, st, dev, pipeline.Audience{All: true})
	o := opts(st, q)
	o.MaxDeliveryDepth = 1
	if err := Handler(o)(context.Background(), jobFor(t, j)); err != nil {
		t.Fatal(err)
	}
	if n := status(t, st, j); n.Status != "planning" || n.PlanSeq != 0 {
		t.Fatalf("status %s seq %d; want paused before any batch", n.Status, n.PlanSeq)
	}
}
