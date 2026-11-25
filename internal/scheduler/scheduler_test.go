package scheduler

import (
	"context"
	"errors"
	"log/slog"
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

// accept stores a notification and its outbox row the way the API does, without queueing.
func accept(t *testing.T, st *store.Store, env uuid.UUID) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		if err := q.InsertNotification(ctx, db.InsertNotificationParams{
			ID: id, EnvID: env, Lane: "transactional", Audience: []byte(`{"all":true}`), Content: []byte(`{"title":"x"}`), CreatedAt: at,
		}); err != nil {
			return err
		}
		return q.InsertOutbox(ctx, db.InsertOutboxParams{NotificationID: id, EnvID: env, Lane: "transactional", NotificationCreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func drain(t *testing.T, q queue.Driver) map[uuid.UUID]queue.Lane {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	got := map[uuid.UUID]queue.Lane{}
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.QueuePlan, Concurrency: 4}, func(_ context.Context, j queue.Job) error {
		p, err := pipeline.DecodePlan(j.Payload)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		got[p.NotificationID] = j.Lane
		mu.Unlock()
		return nil
	})
	return got
}

func outboxHas(t *testing.T, st *store.Store, id uuid.UUID) bool {
	t.Helper()
	ctx := context.Background()
	found := false
	_ = st.Admin(ctx, func(q *db.Queries) error {
		rows, err := q.ListStaleOutbox(ctx, db.ListStaleOutboxParams{OlderThanSeconds: 0, Limit: 100_000})
		for _, r := range rows {
			found = found || r.NotificationID == id
		}
		return err
	})
	return found
}

func TestSweepQueuesStaleRowsOnly(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	q := memqueue.New()
	stale := accept(t, st, dev)
	time.Sleep(300 * time.Millisecond)
	fresh := accept(t, st, dev)
	o := Options{Store: st, Queue: q, Log: quiet, OutboxGrace: 200 * time.Millisecond}
	if _, err := Sweep(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	got := drain(t, q)
	if got[stale] != queue.LaneTransactional || got[fresh] != "" {
		t.Fatalf("queued %v; want only the stale notification, in its lane", got)
	}
	if outboxHas(t, st, stale) || !outboxHas(t, st, fresh) {
		t.Fatal("the stale row must be removed and the fresh one kept for the API")
	}
}

type downQueue struct{ queue.Driver }

func (downQueue) Enqueue(context.Context, queue.Message) (string, error) {
	return "", errors.New("redis down")
}

func TestSweepKeepsRowsWhileTheQueueIsDown(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	id := accept(t, st, dev)
	o := Options{Store: st, Queue: downQueue{memqueue.New()}, Log: quiet, OutboxGrace: time.Nanosecond}
	if _, err := Sweep(context.Background(), o); err == nil {
		t.Fatal("sweep with the queue down reported success")
	}
	if !outboxHas(t, st, id) {
		t.Fatal("the row was removed although its job was never queued")
	}
}

func TestOnlyOneLeader(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	a, ok, err := st.TryLead(ctx, LockKey)
	if err != nil || !ok {
		t.Fatalf("first TryLead = %v, %v", ok, err)
	}
	if !a.Alive(ctx) {
		t.Fatal("a fresh leader is not alive")
	}
	if _, ok, _ := st.TryLead(ctx, LockKey); ok {
		t.Fatal("a second instance became leader")
	}
	a.Release(ctx)
	b, ok, err := st.TryLead(ctx, LockKey)
	if err != nil || !ok {
		t.Fatalf("TryLead after release = %v, %v", ok, err)
	}
	b.Release(ctx)
}

// The end-to-end promise of spec 5.1: a notification accepted while the queue was down
// is queued by the scheduler once the queue is back.
func TestRunQueuesWhatTheAPICouldNot(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	id := accept(t, st, dev) // as if the API's enqueue had failed
	q := memqueue.New()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{Store: st, Queue: q, Log: quiet, SweepEvery: 20 * time.Millisecond, OutboxGrace: time.Nanosecond, RetryLeadEvery: 20 * time.Millisecond})
	}()
	deadline := time.Now().Add(5 * time.Second)
	for outboxHas(t, st, id) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, ok := drain(t, q)[id]; !ok {
		t.Fatal("the scheduler never queued the plan job")
	}
	// Leadership was released on shutdown.
	l, ok, _ := st.TryLead(context.Background(), LockKey)
	if !ok {
		t.Fatal("leadership was not released when Run returned")
	}
	l.Release(context.Background())
}

func TestMaintainPrunesOldIdempotencyKeys(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	claim := func(key string) {
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
			_, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{EnvID: dev, IdempotencyKey: key, NotificationID: uuid.Must(uuid.NewV7())})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim("k1")
	held := func() bool {
		var err error
		_ = st.InEnv(ctx, dev, func(q *db.Queries) error {
			_, err = q.GetIdempotentNotificationID(ctx, db.GetIdempotentNotificationIDParams{EnvID: dev, IdempotencyKey: "k1"})
			return nil
		})
		return err == nil
	}
	if err := Maintain(ctx, Options{Store: st, Log: quiet}); err != nil || !held() {
		t.Fatalf("a fresh key was pruned: %v", err)
	}
	if err := Maintain(ctx, Options{Store: st, Log: quiet, Now: func() time.Time { return time.Now().Add(25 * time.Hour) }}); err != nil || held() {
		t.Fatalf("a key older than 24h was kept: %v", err)
	}
}

