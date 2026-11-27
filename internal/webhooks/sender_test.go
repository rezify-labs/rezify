package webhooks

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// receiver records what it is sent and answers with status.
type receiver struct {
	srv    *httptest.Server
	status atomic.Int32
	mu     sync.Mutex
	got    []receivedRequest
}

type receivedRequest struct {
	id, sig string
	body    []byte
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.status.Store(200)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, receivedRequest{id: req.Header.Get("Rezify-Event-Id"), sig: req.Header.Get("Rezify-Signature"), body: b})
		r.mu.Unlock()
		w.WriteHeader(int(r.status.Load()))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) requests() []receivedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedRequest(nil), r.got...)
}

type senderFixture struct {
	st       *store.Store
	env      uuid.UUID
	svc      *Service
	endpoint db.WebhookEndpoint
	secret   string
	rec      *receiver
	opts     SenderOptions
}

func newSenderFixture(t *testing.T) senderFixture {
	t.Helper()
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	rec := newReceiver(t)
	keys := ring(t, "1:"+oldKey)
	svc := New(st, keys)
	ep, secret, err := svc.Create(context.Background(), dev, rec.srv.URL+"/hook", Events, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	return senderFixture{st: st, env: dev, svc: svc, endpoint: ep, secret: secret, rec: rec,
		opts: SenderOptions{Store: st, Keys: keys, Guard: &egress.Guard{AllowPrivate: true}, Log: quietLog}}
}

// event writes one event as the emitters do and returns its id and job.
func (f senderFixture) event(t *testing.T, at time.Time) (uuid.UUID, queue.Job) {
	t.Helper()
	ctx := context.Background()
	var p pending
	if err := p.add(EventNotificationAccepted, at, acceptedData{NotificationID: uuid.NewString(), Lane: "bulk"}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error { return p.write(ctx, q, f.env, at) }); err != nil {
		t.Fatal(err)
	}
	return p.ids[0], jobFor(t, Job{EventID: p.ids[0], EnvID: f.env, EndpointID: f.endpoint.ID}, 1)
}

func jobFor(t *testing.T, j Job, attempt int) queue.Job {
	t.Helper()
	b, err := j.marshal()
	if err != nil {
		t.Fatal(err)
	}
	return queue.Job{Queue: QueueWebhooks, Lane: queue.LaneBulk, Kind: KindWebhook, Payload: b, Attempt: attempt}
}

func endpointRow(t *testing.T, f senderFixture) db.WebhookEndpoint {
	t.Helper()
	var ep db.WebhookEndpoint
	if err := f.st.InEnv(context.Background(), f.env, func(q *db.Queries) error {
		var err error
		ep, err = q.GetWebhookEndpoint(context.Background(), db.GetWebhookEndpointParams{EnvID: f.env, ID: f.endpoint.ID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ep
}

// A delivered event carries its id and a signature the receiver can verify with the
// documented recipe, over exactly the stored body; during an overlap with both secrets.
func TestSendSignsTheStoredBody(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	id, job := f.event(t, time.Now())
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatal(err)
	}
	newSecret, err := f.svc.Rotate(ctx, f.env, f.endpoint.ID, time.Hour, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatal(err)
	}
	got := f.rec.requests()
	if len(got) != 2 {
		t.Fatalf("%d requests; want 2", len(got))
	}
	for i, r := range got {
		if r.id != "evt_"+id.String() {
			t.Errorf("request %d: event id %q", i, r.id)
		}
		if err := Verify([]byte(f.secret), r.sig, r.body, time.Now()); err != nil {
			t.Errorf("request %d: the first secret does not verify: %v", i, err)
		}
	}
	if err := Verify([]byte(newSecret), got[1].sig, got[1].body, time.Now()); err != nil {
		t.Errorf("during the overlap, the new secret does not verify: %v", err)
	}
	if string(got[0].body) != string(got[1].body) {
		t.Error("the same event was sent with different bytes")
	}
}

// A failure retries with growing delays and marks the endpoint failing; a success
// clears that; an event older than 24 hours dead-letters instead.
func TestFailuresRetryUntilTheEventIsADayOld(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	f.rec.status.Store(500)
	_, job := f.event(t, time.Now())
	var last, first time.Duration
	for attempt := 1; attempt <= 4; attempt++ {
		job.Attempt = attempt
		err := SenderHandler(f.opts)(ctx, job)
		d, ok := queue.RetryDelay(err)
		if !ok || d <= 0 || d > time.Hour+time.Hour/5 {
			t.Fatalf("attempt %d: err %v; want a retry", attempt, err)
		}
		if attempt > 1 && d <= last/2 {
			t.Fatalf("attempt %d: delay %v after %v; want it to grow", attempt, d, last)
		}
		if attempt == 1 {
			first = d
		}
		last = d
	}
	if last < 4*first { // 240 s ± 20 % against 30 s ± 20 %
		t.Fatalf("the 4th delay %v is not well above the 1st %v", last, first)
	}
	if endpointRow(t, f).FailingSince == nil {
		t.Fatal("a failing endpoint has no failing_since")
	}
	f.rec.status.Store(204)
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatal(err)
	}
	if endpointRow(t, f).FailingSince != nil {
		t.Fatal("a success did not clear failing_since")
	}
	f.rec.status.Store(503)
	_, old := f.event(t, time.Now().Add(-25*time.Hour))
	if err := SenderHandler(f.opts)(ctx, old); !queue.IsPermanent(err) {
		t.Fatalf("a day-old event: err %v; want it dead-lettered", err)
	}
}

// An endpoint failing for over 3 days is disabled (and audited); jobs for a disabled or
// deleted endpoint, or a missing event, are dropped without a request.
func TestLongFailingEndpointsAreDisabled(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	f.rec.status.Store(500)
	_, job := f.event(t, time.Now())
	_ = SenderHandler(f.opts)(ctx, job)
	sqlExec(t, f.env, `UPDATE webhook_endpoints SET failing_since = now() - interval '73 hours' WHERE id = $1`, f.endpoint.ID)
	_ = SenderHandler(f.opts)(ctx, job)
	ep := endpointRow(t, f)
	if ep.Enabled || ep.DisabledReason == nil || *ep.DisabledReason != "failing" {
		t.Fatalf("after 3 days of failures: enabled %v, reason %v", ep.Enabled, ep.DisabledReason)
	}
	var audited int64
	sqlCountOwner(t, `SELECT count(*) FROM audit_log WHERE action = 'webhook_endpoint.disabled' AND target = $1`, "webhook_endpoint:"+f.endpoint.ID.String(), &audited)
	if audited != 1 {
		t.Fatalf("%d audit rows; want 1", audited)
	}
	before := len(f.rec.requests())
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatalf("a disabled endpoint's job: %v; want it dropped", err)
	}
	missing := jobFor(t, Job{EventID: uuid.New(), EnvID: f.env, EndpointID: f.endpoint.ID}, 1)
	if err := SenderHandler(f.opts)(ctx, missing); err != nil {
		t.Fatalf("a missing event: %v; want it dropped", err)
	}
	if len(f.rec.requests()) != before {
		t.Fatal("a dropped job sent a request")
	}
}

// A plain-http URL saved while private addresses were allowed is not sent once they
// are not.
func TestSchemeIsCheckedAtSendTime(t *testing.T) {
	f := newSenderFixture(t)
	_, job := f.event(t, time.Now())
	f.opts.Guard = &egress.Guard{}
	if err := SenderHandler(f.opts)(context.Background(), job); !queue.IsPermanent(err) {
		t.Fatalf("err %v; want a permanent refusal", err)
	}
	if len(f.rec.requests()) != 0 {
		t.Fatal("sent over plain http")
	}
}

// The dispatcher queues one job per subscribed, enabled endpoint and marks the event
// dispatched; a queue failure gives the events back.
func TestDispatch(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	other, _, err := f.svc.Create(ctx, f.env, "https://hooks.example.com/sent-only", []string{EventDeliverySent}, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	_ = other
	id, _ := f.event(t, time.Now()) // notification.accepted: only the first endpoint wants it
	q := memqueue.New()
	if n, err := Dispatch(ctx, f.st, q, f.env, 100); err != nil || n != 1 {
		t.Fatalf("Dispatch = %d, %v; want 1 job", n, err)
	}
	if n, _ := Dispatch(ctx, f.st, q, f.env, 100); n != 0 {
		t.Fatalf("a dispatched event was queued again (%d)", n)
	}
	if d, _ := q.Depth(ctx, QueueWebhooks); d != 1 {
		t.Fatalf("queue depth %d; want 1", d)
	}
	_ = id
	f.event(t, time.Now())
	if _, err := Dispatch(ctx, f.st, failingQueue{q}, f.env, 100); err == nil {
		t.Fatal("no error while the queue is down")
	}
	if n, _ := Dispatch(ctx, f.st, q, f.env, 100); n != 1 {
		t.Fatalf("after a failed enqueue: %d; want the event dispatched now", n)
	}
}

type failingQueue struct{ queue.Driver }

func (failingQueue) Enqueue(context.Context, queue.Message) (string, error) {
	return "", io.ErrUnexpectedEOF
}

var quietLog = slog.New(slog.DiscardHandler)

func sqlExec(t *testing.T, env uuid.UUID, query string, args ...any) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", env.String()); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func sqlCountOwner(t *testing.T, query string, arg any, n *int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	if err := conn.QueryRow(ctx, query, arg).Scan(n); err != nil {
		t.Fatal(err)
	}
}

// The review's crash: events claimed but never queued (the process died between the
// two) are claimed again once their lease is old, rather than lost.
func TestClaimedButUnqueuedEventsAreRedispatched(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	f.event(t, time.Now())
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		_, err := q.ClaimUndispatchedEvents(ctx, db.ClaimUndispatchedEventsParams{EnvID: f.env, MaxRows: 10, LeaseSeconds: 300})
		return err // claimed, then "crashed": nothing queued, nothing marked queued
	}); err != nil {
		t.Fatal(err)
	}
	q := memqueue.New()
	if n, _ := Dispatch(ctx, f.st, q, f.env, 100); n != 0 {
		t.Fatalf("a fresh claim was taken again (%d)", n)
	}
	sqlExec(t, f.env, `UPDATE webhook_events SET dispatched_at = now() - interval '6 minutes'`)
	if n, err := Dispatch(ctx, f.st, q, f.env, 100); err != nil || n != 1 {
		t.Fatalf("after the lease: Dispatch = %d, %v; want the event queued", n, err)
	}
	if n, _ := Dispatch(ctx, f.st, q, f.env, 100); n != 0 {
		t.Fatalf("a queued event was queued again (%d)", n)
	}
	sqlExec(t, f.env, `UPDATE webhook_events SET dispatched_at = now() - interval '6 minutes'`)
	if n, _ := Dispatch(ctx, f.st, q, f.env, 100); n != 0 {
		t.Fatalf("a queued event was claimed again after its lease (%d)", n)
	}
}

// Dispatch stops at its budget of jobs, so one sweep never holds the scheduler for long.
func TestDispatchHonoursItsBudget(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	if _, _, err := f.svc.Create(ctx, f.env, "https://hooks.example.com/second", Events, "", "test"); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		f.event(t, time.Now())
	}
	q := memqueue.New()
	// The budget counts jobs, and each event makes two (one per endpoint).
	if n, err := Dispatch(ctx, f.st, q, f.env, 10); err != nil || n > 10 || n == 0 {
		t.Fatalf("Dispatch with a budget of 10 jobs = %d, %v", n, err)
	}
	for range 10 {
		_, _ = Dispatch(ctx, f.st, q, f.env, 10)
	}
	if d, _ := q.Depth(ctx, QueueWebhooks); d != 60 {
		t.Fatalf("queued %d of 60 jobs over several sweeps", d)
	}
}

// One endpoint gets at most MaxInFlightPerEndpoint requests at once; the rest wait
// without being counted as failures.
func TestSlowEndpointGetsBoundedConcurrency(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	var cur, peak atomic.Int32
	release := make(chan struct{})
	f.rec.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n := cur.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		<-release
		cur.Add(-1)
	})
	h := SenderHandler(f.opts)
	var wg sync.WaitGroup
	var busy atomic.Int32
	for range MaxInFlightPerEndpoint + 6 {
		_, job := f.event(t, time.Now())
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := queue.RetryDelay(h(ctx, job)); ok {
				busy.Add(1)
			}
		}()
	}
	time.Sleep(slotWait + 500*time.Millisecond) // longer than a job waits for a slot
	close(release)
	wg.Wait()
	if peak.Load() > MaxInFlightPerEndpoint || busy.Load() < 6 {
		t.Fatalf("peak %d in flight, %d deferred; want at most %d and the rest deferred", peak.Load(), busy.Load(), MaxInFlightPerEndpoint)
	}
	if endpointRow(t, f).FailingSince != nil {
		t.Fatal("deferring busy requests marked the endpoint failing")
	}
}

// Failing "for 3 days" means failing without a success in between and without an idle
// gap longer than the retry window: a first failure after a long quiet spell restarts
// the clock instead of disabling the endpoint.
func TestQuietSpellRestartsTheFailingClock(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	f.rec.status.Store(500)
	sqlExec(t, f.env, `UPDATE webhook_endpoints SET failing_since = now() - interval '5 days', last_failure_at = now() - interval '2 days' WHERE id = $1`, f.endpoint.ID)
	_, job := f.event(t, time.Now())
	_ = SenderHandler(f.opts)(ctx, job)
	ep := endpointRow(t, f)
	if !ep.Enabled || ep.FailingSince == nil || time.Since(*ep.FailingSince) > time.Minute {
		t.Fatalf("enabled %v, failing since %v; want enabled with the clock restarted", ep.Enabled, ep.FailingSince)
	}
}

// A secret Rezify cannot open (its master key is gone) is Rezify's fault, not the
// endpoint's: the endpoint is not marked failing.
func TestUnopenableSecretDoesNotBlameTheEndpoint(t *testing.T) {
	f := newSenderFixture(t)
	f.opts.Keys = ring(t, "2:"+newKey) // the key the secret was sealed with is not configured
	_, job := f.event(t, time.Now())
	if _, ok := queue.RetryDelay(SenderHandler(f.opts)(context.Background(), job)); !ok {
		t.Fatal("want a retry")
	}
	if endpointRow(t, f).FailingSince != nil {
		t.Fatal("the endpoint was blamed for Rezify's own key problem")
	}
}

func logRows(t *testing.T, f senderFixture) []db.ListWebhookDeliveriesRow {
	t.Helper()
	ctx := context.Background()
	var rows []db.ListWebhookDeliveriesRow
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListWebhookDeliveries(ctx, db.ListWebhookDeliveriesParams{
			EnvID: f.env, EndpointID: f.endpoint.ID, Since: time.Now().Add(-time.Hour),
			BeforeTs: time.Now().Add(time.Hour), BeforeID: uuid.Max, MaxRows: 100,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// Every attempt is logged: delivered with its status, failed with its status or reason;
// a busy deferral is not an attempt.
func TestAttemptsAreLogged(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	id, job := f.event(t, time.Now())
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatal(err)
	}
	f.rec.status.Store(503)
	job.Attempt = 2
	_ = SenderHandler(f.opts)(ctx, job)
	rows := logRows(t, f)
	if len(rows) != 2 {
		t.Fatalf("%d log rows; want 2", len(rows))
	}
	failed, ok := rows[0], rows[1] // newest first
	if ok.Outcome != "delivered" || ok.StatusCode == nil || *ok.StatusCode != 200 || ok.Attempt != 1 || ok.EventID != id || ok.EventType != EventNotificationAccepted {
		t.Fatalf("delivered row %+v", ok)
	}
	if failed.Outcome != "failed" || failed.StatusCode == nil || *failed.StatusCode != 503 || failed.Reason != "status 503" || failed.Attempt != 2 {
		t.Fatalf("failed row %+v", failed)
	}
}

// Without today's log partition the attempt's row is lost, but the send is not failed
// (and so not repeated).
func TestMissingLogPartitionDoesNotFailTheSend(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx) //nolint:errcheck // test cleanup
	today := "webhook_deliveries_" + time.Now().UTC().Format("2006_01_02")
	if _, err := owner.Exec(ctx, `DROP TABLE `+today); err != nil {
		t.Fatal(err)
	}
	defer owner.Exec(ctx, `SELECT rezify_ensure_webhook_delivery_partitions(7)`) //nolint:errcheck // test cleanup
	_, job := f.event(t, time.Now())
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatalf("send failed because its log row could not be written: %v", err)
	}
	if len(f.rec.requests()) != 1 {
		t.Fatal("not sent")
	}
}

// A status outside 100-599 (Go accepts any three digits) is still logged, without the
// code, rather than dropped by the column's check; a replay is marked as one.
func TestOddStatusesAndReplaysAreLogged(t *testing.T) {
	f := newSenderFixture(t)
	ctx := context.Background()
	f.rec.status.Store(299) // 2xx: delivered
	_, job := f.event(t, time.Now())
	if err := SenderHandler(f.opts)(ctx, job); err != nil {
		t.Fatal(err)
	}
	if got := badStatusRow(t, f, 999); got.Reason != "status 999" || got.StatusCode != nil || got.Outcome != "failed" {
		t.Fatalf("a 999 answer was logged as %+v", got)
	}
	rows := logRows(t, f)
	for _, r := range rows {
		if r.Replay {
			t.Fatalf("an ordinary send was logged as a replay: %+v", r)
		}
	}
	id, _ := f.event(t, time.Now())
	rj := jobFor(t, Job{EventID: id, EnvID: f.env, EndpointID: f.endpoint.ID, Replay: true}, 1)
	if err := SenderHandler(f.opts)(ctx, rj); err != nil {
		t.Fatal(err)
	}
	if rows := logRows(t, f); !rows[0].Replay {
		t.Fatalf("a replay was not marked: %+v", rows[0])
	}
}

// badStatusRow sends one event to a raw TCP receiver answering with status and returns
// the logged row.
func badStatusRow(t *testing.T, f senderFixture, status int) db.ListWebhookDeliveriesRow {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() //nolint:errcheck // test cleanup
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close() //nolint:errcheck // test cleanup
				buf := make([]byte, 64<<10)
				_, _ = c.Read(buf)
				_, _ = fmt.Fprintf(c, "HTTP/1.1 %d Odd\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status)
			}()
		}
	}()
	ctx := context.Background()
	ep, _, err := f.svc.Create(ctx, f.env, "http://"+ln.Addr().String()+"/odd", Events, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := f.event(t, time.Now())
	_ = SenderHandler(f.opts)(ctx, jobFor(t, Job{EventID: id, EnvID: f.env, EndpointID: ep.ID}, 1))
	var rows []db.ListWebhookDeliveriesRow
	if err := f.st.InEnv(ctx, f.env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListWebhookDeliveries(ctx, db.ListWebhookDeliveriesParams{
			EnvID: f.env, EndpointID: ep.ID, Since: time.Now().Add(-time.Hour), BeforeTs: time.Now().Add(time.Hour), BeforeID: uuid.Max, MaxRows: 10,
		})
		return err
	}); err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v; want the attempt logged", len(rows), err)
	}
	return rows[0]
}

// EnqueueReplay queues a job marked as a replay, once while pending.
func TestEnqueueReplay(t *testing.T) {
	ctx := context.Background()
	q := memqueue.New()
	env, ep, ev := uuid.New(), uuid.New(), uuid.New()
	for range 2 {
		if err := EnqueueReplay(ctx, q, env, ep, ev); err != nil {
			t.Fatal(err)
		}
	}
	var jobs []Job
	cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_ = q.Consume(cctx, queue.ConsumeOptions{Queue: QueueWebhooks}, func(_ context.Context, j queue.Job) error {
		d, err := decodeJob(j.Payload)
		jobs = append(jobs, d)
		return err
	})
	if len(jobs) != 1 || !jobs[0].Replay || jobs[0].EventID != ev || jobs[0].EndpointID != ep {
		t.Fatalf("jobs %+v; want one replay of the event", jobs)
	}
}
