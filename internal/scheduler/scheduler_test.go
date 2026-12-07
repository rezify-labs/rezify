package scheduler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
	"github.com/rezify-labs/rezify/internal/webhooks"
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
		return q.InsertOutbox(ctx, db.InsertOutboxParams{NotificationID: id, EnvID: env, Lane: "transactional", NotificationCreatedAt: at, Kind: "plan"})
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

// A list notification's outbox row holds its batch, which the API planned itself: the
// sweeper queues that batch, not a plan job.
func TestSweepQueuesBatchRowsAsBatches(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	q := memqueue.New()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	if err := st.InEnv(ctx, dev, func(qq *db.Queries) error {
		if err := qq.InsertPlannedNotification(ctx, db.InsertPlannedNotificationParams{
			ID: id, EnvID: dev, Lane: "transactional", Audience: []byte(`{"external_ids":["u1"]}`), Content: []byte(`{"title":"x"}`), CreatedAt: at,
		}); err != nil {
			return err
		}
		return qq.InsertOutbox(ctx, db.InsertOutboxParams{NotificationID: id, EnvID: dev, Lane: "transactional", NotificationCreatedAt: at, Kind: "batch"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Sweep(ctx, Options{Store: st, Queue: q, Log: quiet, OutboxGrace: time.Nanosecond}); err != nil {
		t.Fatal(err)
	}
	if got := drain(t, q); got[id] != "" {
		t.Fatal("a plan job was queued for a list notification") // other tests' rows may be swept too
	}
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	var batches []pipeline.BatchJob
	var lane queue.Lane
	_ = q.Consume(cctx, queue.ConsumeOptions{Queue: pipeline.QueueBatch, Concurrency: 1}, func(_ context.Context, j queue.Job) error {
		b, err := pipeline.DecodeBatch(j.Payload)
		if err == nil {
			batches, lane = append(batches, b), j.Lane
		}
		return err
	})
	if len(batches) != 1 || batches[0].NotificationID != id || !batches[0].List || batches[0].Seq != 0 || lane != queue.LaneTransactional {
		t.Fatalf("batches %+v in lane %q", batches, lane)
	}
	if outboxHas(t, st, id) {
		t.Fatal("the row was kept after its batch was queued")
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
	q := memqueue.New()
	var logs [2]syncLog
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = Run(ctx, Options{Store: st, Queue: q, Log: slog.New(slog.NewTextHandler(&logs[i], nil)), SweepEvery: 20 * time.Millisecond, RetryLeadEvery: 20 * time.Millisecond})
		}()
	}
	time.Sleep(300 * time.Millisecond)
	cancel()
	wg.Wait()
	leaders := 0
	for i := range logs {
		if strings.Contains(logs[i].String(), "scheduler: leading") {
			leaders++
		}
	}
	if leaders != 1 {
		t.Fatalf("%d of 2 schedulers led at once, want 1", leaders)
	}
}

type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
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
	// Leadership was released on shutdown, so another instance need not wait for expiry.
	probe := st.NewLease(LeaseName, time.Minute)
	if ok, _ := probe.Acquire(context.Background()); !ok {
		t.Fatal("leadership was not released when Run returned")
	}
	_ = probe.Release(context.Background())

}

func TestMaintainPrunesOldIdempotencyKeys(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	svc := storetest.NewService(t, st)
	ctx := context.Background()
	claim := func(key string) {
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
			_, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{EnvID: dev, ServiceID: svc, IdempotencyKey: key, NotificationID: uuid.Must(uuid.NewV7())})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim("k1")
	held := func() bool {
		var err error
		_ = st.InEnv(ctx, dev, func(q *db.Queries) error {
			_, err = q.GetIdempotentNotificationID(ctx, db.GetIdempotentNotificationIDParams{EnvID: dev, ServiceID: svc, IdempotencyKey: "k1"})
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

// The hourly maintenance drops notification months past retention, and keeps the rest.
func TestMaintainDropsOldNotificationMonths(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	first := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	part := func(back int) string { return "notifications_" + first.AddDate(0, -back, 0).Format("2006_01") }
	for _, back := range []int{14, 13} {
		m := first.AddDate(0, -back, 0)
		if _, err := owner.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+pgx.Identifier{part(back)}.Sanitize()+
			` PARTITION OF notifications FOR VALUES FROM ('`+m.Format("2006-01-02")+` 00:00:00+00') TO ('`+
			m.AddDate(0, 1, 0).Format("2006-01-02")+` 00:00:00+00')`); err != nil {
			t.Fatal(err)
		}
	}
	if err := Maintain(ctx, Options{Store: st, Log: quiet}); err != nil {
		t.Fatal(err)
	}
	exists := func(name string) bool {
		var ok bool
		_ = owner.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+name).Scan(&ok)
		return ok
	}
	if exists(part(14)) {
		t.Errorf("%s survived 13-month retention", part(14))
	}
	if !exists(part(13)) || !exists(part(0)) {
		t.Error("retention dropped a month it keeps")
	}
}

func TestMaintainDeletesExpiredSessions(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	member := uuid.Must(uuid.NewV7())
	if _, err := owner.Exec(ctx, `INSERT INTO members (id, email, password_hash) VALUES ($1, $2, repeat('x', 40))`, member, "s-"+member.String()+"@example.com"); err != nil {
		t.Fatal(err)
	}
	session := func(expires string) uuid.UUID {
		id := uuid.Must(uuid.NewV7())
		if _, err := owner.Exec(ctx, `INSERT INTO member_sessions (id, member_id, token_hash, csrf_hash, expires_at)
			VALUES ($1::uuid, $2::uuid, sha256(convert_to($1::uuid::text, 'UTF8')), sha256(convert_to($1::uuid::text || 'c', 'UTF8')), now() + $3::interval)`, id, member, expires); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old, recent := session("-2 days"), session("-1 hour")
	if err := Maintain(ctx, Options{Store: st, Log: quiet}); err != nil {
		t.Fatal(err)
	}
	left := map[uuid.UUID]bool{}
	rows, _ := owner.Query(ctx, `SELECT id FROM member_sessions WHERE member_id = $1`, member)
	for rows.Next() {
		var id uuid.UUID
		_ = rows.Scan(&id)
		left[id] = true
	}
	if left[old] || !left[recent] {
		t.Fatalf("expired two days ago kept %v, an hour ago kept %v", left[old], left[recent])
	}
}

func notificationStatus(t *testing.T, st *store.Store, env, id uuid.UUID) string {
	t.Helper()
	ctx := context.Background()
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	var n db.Notification
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		n, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: env, ID: id, CreatedAt: at})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n.Status
}

// Notifications nobody is planning are handed back; one a planner holds is left alone;
// those older than the give-up age are marked failed instead of retried for ever.
func TestSweepStalled(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	idle := accept(t, st, dev) // accepted, its plan job lost
	held := accept(t, st, dev)
	sec, nsec := held.Time().UnixTime()
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{Planner: uuid.New(), LeaseSeconds: 60, EnvID: dev, ID: held,
			CreatedAt: time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	q := memqueue.New()
	o := Options{Store: st, Queue: q, Log: quiet, PlanGrace: time.Nanosecond}
	if _, err := SweepStalled(ctx, o); err != nil {
		t.Fatal(err)
	}
	got := drain(t, q)
	if _, ok := got[idle]; !ok {
		t.Fatal("an accepted notification without a plan job was not handed back")
	}
	if _, ok := got[held]; ok {
		t.Fatal("a notification a planner holds was handed to another")
	}
	o.GiveUpAfter = time.Nanosecond
	if _, err := SweepStalled(ctx, o); err != nil {
		t.Fatal(err)
	}
	if s := notificationStatus(t, st, dev, idle); s != "failed" {
		t.Fatalf("an abandoned notification is %s, want failed", s)
	}
	if s := notificationStatus(t, st, dev, held); s != "planning" {
		t.Fatalf("a held notification is %s; giving up must wait for its lease", s)
	}
}

// holdOne writes a held_sends row due at due, as the batch worker does.
func holdOne(t *testing.T, st *store.Store, env uuid.UUID, due time.Time) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id, nid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	rows := []byte(`[{"id":"` + id.String() + `","due_at":"` + due.UTC().Format(time.RFC3339) + `","subscriber_ids":["` + uuid.NewString() + `"]}]`)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		return q.InsertHeldSends(ctx, db.InsertHeldSendsParams{EnvID: env, NotificationID: nid, NotificationCreatedAt: time.Now().UTC(), Seq: 3, Rows: rows})
	}); err != nil {
		t.Fatal(err)
	}
	// A sweep takes every environment's rows: none may be left for the next test.
	t.Cleanup(func() {
		_ = st.InEnv(ctx, env, func(q *db.Queries) error {
			return q.DeleteHeldSend(ctx, db.DeleteHeldSendParams{EnvID: env, ID: id})
		})
	})
	return id
}

func drainHeld(t *testing.T, q queue.Driver) map[uuid.UUID]queue.Lane {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	got := map[uuid.UUID]queue.Lane{}
	_ = q.Consume(ctx, queue.ConsumeOptions{Queue: pipeline.QueueBatch, Concurrency: 4}, func(_ context.Context, j queue.Job) error {
		b, err := pipeline.DecodeBatch(j.Payload)
		if err != nil {
			t.Error(err)
		}
		if b.Seq != 3 {
			t.Errorf("held batch seq %d; want the original batch's", b.Seq)
		}
		mu.Lock()
		got[b.Held] = j.Lane
		mu.Unlock()
		return nil
	})
	return got
}

// Due rows are queued once as bulk held batches; rows not yet due wait; a row claimed
// long ago and still present (its job was lost) is queued again; a row whose job could
// not be queued is given back at once.
func TestSweepHeld(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	due := holdOne(t, st, dev, time.Now().Add(-time.Minute))
	later := holdOne(t, st, dev, time.Now().Add(time.Hour))
	q := memqueue.New()
	o := Options{Store: st, Queue: q, Log: quiet}
	// Sweeps cover every environment, and other tests (or an earlier run in this
	// process) leave rows behind: check this test's rows, never the totals.
	if _, err := SweepHeld(ctx, o); err != nil {
		t.Fatal(err)
	}
	got := drainHeld(t, q)
	if got[due] != queue.LaneBulk || got[later] != "" {
		t.Fatalf("queued %v; want %v on the bulk lane, not %v", got, due, later)
	}
	if _, err := SweepHeld(ctx, o); err != nil {
		t.Fatal(err)
	}
	if got := drainHeld(t, q); got[due] != "" {
		t.Fatal("a claimed row was queued again at once")
	}
	o.HeldStale = time.Millisecond
	time.Sleep(5 * time.Millisecond)
	if n, _ := SweepHeld(ctx, o); n < 1 {
		t.Fatalf("a stale claim was not queued again (%d)", n)
	}
	if got := drainHeld(t, q); got[due] != queue.LaneBulk || got[later] != "" {
		t.Fatalf("stale sweep queued %v; want %v again and never %v", got, due, later)
	}

	down := holdOne(t, st, dev, time.Now().Add(-time.Minute))
	o.HeldStale = 0
	o.Queue = downQueue{}
	if _, err := SweepHeld(ctx, o); err == nil {
		t.Fatal("no error while the queue is down")
	}
	o.Queue = memqueue.New()
	if n, _ := SweepHeld(ctx, o); n < 1 || drainHeld(t, o.Queue)[down] != queue.LaneBulk {
		t.Fatal("a row whose job failed to queue waited for the stale timeout")
	}
}

// Maintenance drops held sends two days past due (they could never be sent) and keeps
// the rest.
func TestMaintainDropsAbandonedHeldSends(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	old := holdOne(t, st, dev, time.Now().Add(-72*time.Hour))
	recent := holdOne(t, st, dev, time.Now().Add(-time.Hour))
	if err := Maintain(ctx, Options{Store: st, Queue: memqueue.New(), Log: quiet}); err != nil {
		t.Fatal(err)
	}
	left := map[uuid.UUID]bool{}
	for _, id := range []uuid.UUID{old, recent} {
		_ = st.InEnv(ctx, dev, func(q *db.Queries) error {
			_, err := q.GetHeldSend(ctx, db.GetHeldSendParams{EnvID: dev, ID: id})
			left[id] = err == nil
			return nil
		})
	}
	if left[old] || !left[recent] {
		t.Fatalf("left %v; want only the recent row", left)
	}
}

// webhookEndpoint registers an endpoint wanting every event in env.
func webhookEndpoint(t *testing.T, st *store.Store, env uuid.UUID) {
	t.Helper()
	keys, err := secrets.ParseKeyRing("1:" + secrets.GenerateKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := webhooks.New(st, keys).Create(context.Background(), env, "https://hooks.example.com/a", webhooks.Events, "", "test"); err != nil {
		t.Fatal(err)
	}
}

func acceptedEvent(t *testing.T, st *store.Store, env uuid.UUID, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		return webhooks.EmitNotificationAccepted(ctx, q, env, uuid.New(), "bulk", "", at)
	}); err != nil {
		t.Fatal(err)
	}
}

// Events of every environment are dispatched; maintenance deletes those past retention.
func TestSweepEventsAndRetention(t *testing.T) {
	st := storetest.Get(t)
	dev, prod := storetest.NewEnvs(t, st)
	ctx := context.Background()
	for _, env := range []uuid.UUID{dev, prod} {
		webhookEndpoint(t, st, env)
		acceptedEvent(t, st, env, time.Now())
	}
	acceptedEvent(t, st, dev, time.Now().Add(-31*24*time.Hour))
	q := memqueue.New()
	o := Options{Store: st, Queue: q, Log: quiet}
	if n, err := SweepEvents(ctx, o); err != nil || n < 3 {
		t.Fatalf("SweepEvents = %d, %v; want both environments' events", n, err)
	}
	if err := Maintain(ctx, o); err != nil {
		t.Fatal(err)
	}
	var left int64
	if err := st.InEnv(ctx, dev, func(qq *db.Queries) error {
		n, err := qq.DeleteOldWebhookEvents(ctx, db.DeleteOldWebhookEventsParams{EnvID: dev, Before: time.Now().Add(-30 * 24 * time.Hour), MaxRows: 10})
		left = n
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d events past retention survived maintenance", left)
	}
}

// Maintenance keeps a week of webhook log partitions ahead and drops days past retention.
func TestMaintainWebhookLogPartitions(t *testing.T) {
	st := storetest.Get(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx) //nolint:errcheck // test cleanup
	old := "webhook_deliveries_" + time.Now().UTC().AddDate(0, 0, -40).Format("2006_01_02")
	from := time.Now().UTC().AddDate(0, 0, -40).Truncate(24 * time.Hour)
	if _, err := owner.Exec(ctx, `CREATE TABLE `+old+` PARTITION OF webhook_deliveries FOR VALUES FROM ('`+from.Format(time.RFC3339)+`') TO ('`+from.Add(24*time.Hour).Format(time.RFC3339)+`')`); err != nil {
		t.Fatal(err)
	}
	ahead := "webhook_deliveries_" + time.Now().UTC().AddDate(0, 0, store.PartitionDaysAhead).Format("2006_01_02")
	if _, err := owner.Exec(ctx, `DROP TABLE IF EXISTS `+ahead); err != nil {
		t.Fatal(err)
	}
	if err := Maintain(ctx, Options{Store: st, Queue: memqueue.New(), Log: quiet}); err != nil {
		t.Fatal(err)
	}
	var oldExists, aheadExists bool
	_ = owner.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL`, old, ahead).Scan(&oldExists, &aheadExists)
	if oldExists || !aheadExists {
		t.Fatalf("old partition kept %v, partition a week ahead made %v", oldExists, aheadExists)
	}
}

// Held sends nobody decided on within 24 hours expire, and are never planned.
func TestPendingApprovalsExpire(t *testing.T) {
	st := storetest.Get(t)
	_, prod := storetest.NewEnvs(t, st)
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	if err := st.InEnv(ctx, prod, func(q *db.Queries) error {
		if err := q.InsertPendingNotification(ctx, db.InsertPendingNotificationParams{ID: id, EnvID: prod, Lane: "bulk", Audience: []byte(`{"all":true}`), Content: []byte(`{"title":"x"}`), CreatedAt: at}); err != nil {
			return err
		}
		return q.InsertApproval(ctx, db.InsertApprovalParams{NotificationID: id, EnvID: prod, NotificationCreatedAt: at, RequestedBy: uuid.New()})
	}); err != nil {
		t.Fatal(err)
	}
	o := Options{Store: st, Queue: memqueue.New(), Log: quiet}
	if _, err := SweepStalled(ctx, o); err != nil {
		t.Fatal(err)
	}
	if s := notificationStatus(t, st, prod, id); s != "pending_approval" {
		t.Fatalf("a fresh held send became %q", s)
	}
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", prod.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE notification_approvals SET created_at = now() - interval '25 hours' WHERE notification_id = $1`, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := SweepStalled(ctx, o); err != nil {
		t.Fatal(err)
	}
	if s := notificationStatus(t, st, prod, id); s != "expired" {
		t.Fatalf("a day-old held send is %q; want expired", s)
	}
	if n := len(drain(t, o.Queue)); n != 0 {
		t.Fatalf("%d plan jobs for an expired send", n)
	}
}

// The hourly maintenance deletes the counts of notifications past retention, by the time
// inside their UUIDv7 ids, and keeps the rest.
func TestMaintainDeletesOldNotificationStats(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	idAt := func(at time.Time) uuid.UUID {
		id := uuid.Must(uuid.NewV7())
		f := uuidV7Floor(at)
		copy(id[:6], f[:6])
		return id
	}
	old, kept := idAt(time.Now().AddDate(0, -15, 0)), idAt(time.Now().AddDate(0, -12, 0))
	for _, id := range []uuid.UUID{old, kept} {
		p := db.InsertDeliveriesParams{EnvID: dev, NotificationID: id, Batch: 1, Provider: "fcm",
			Ids: []uuid.UUID{uuid.Must(uuid.NewV7())}, SubscriberIds: []uuid.UUID{uuid.New()}, DeviceIds: []uuid.UUID{uuid.New()},
			Statuses: []string{"sent"}, ErrorClasses: []string{""}, ProviderMessageIds: []string{""}, Attempts: []int32{1}}
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error { return q.InsertDeliveries(ctx, p) }); err != nil {
			t.Fatal(err)
		}
	}
	if err := Maintain(ctx, Options{Store: st, Log: quiet}); err != nil {
		t.Fatal(err)
	}
	var left []db.NotificationStatsForRow
	_ = st.InEnv(ctx, dev, func(q *db.Queries) (err error) {
		left, err = q.NotificationStatsFor(ctx, db.NotificationStatsForParams{EnvID: dev, Ids: []uuid.UUID{old, kept}})
		return err
	})
	if len(left) != 1 || left[0].NotificationID != kept {
		t.Fatalf("left %+v; want only the 12-month-old notification's counts", left)
	}
}

func TestUUIDV7Floor(t *testing.T) {
	at := time.Now()
	id := uuid.Must(uuid.NewV7())
	if f := uuidV7Floor(at.Add(time.Second)); bytes.Compare(id[:], f[:]) >= 0 {
		t.Fatalf("an id made now (%s) is not below the floor a second later (%s)", id, f)
	}
	if f := uuidV7Floor(at.Add(-time.Second)); bytes.Compare(id[:], f[:]) <= 0 {
		t.Fatalf("an id made now (%s) is not above the floor a second earlier (%s)", id, f)
	}
}

// Maintenance deletes anonymous devices not seen for 180 days; recent anonymous devices
// (the SDKs register again every 30 days) and identified devices stay.
func TestMaintainDeletesStaleAnonymousDevices(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	inEnv := func(f func(tx pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", dev.String()); err != nil {
				return err
			}
			return f(tx)
		}); err != nil {
			t.Fatal(err)
		}
	}
	sub := uuid.Must(uuid.NewV7())
	inEnv(func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO subscribers (id, env_id, external_id) VALUES ($1, $2, 'u')`, sub, dev); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO devices (id, env_id, subscriber_id, platform, provider, token, last_seen_at) VALUES
			(gen_random_uuid(), $1, NULL, 'android', 'fcm', 'stale', now() - interval '181 days'),
			(gen_random_uuid(), $1, NULL, 'android', 'fcm', 'recent', now() - interval '179 days'),
			(gen_random_uuid(), $1, $2, 'android', 'fcm', 'known', now() - interval '400 days')`, dev, sub)
		return err
	})
	if err := Maintain(ctx, Options{Store: st, Queue: memqueue.New(), Log: quiet}); err != nil {
		t.Fatal(err)
	}
	var left string
	inEnv(func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT string_agg(token, ',' ORDER BY token) FROM devices WHERE env_id = $1`, dev).Scan(&left)
	})
	if left != "known,recent" {
		t.Fatalf("devices left: %q, want known,recent", left)
	}
}
