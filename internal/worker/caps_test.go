package worker

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/freqcap"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

// recording wraps a Capper and remembers every call's subscribers.
type recording struct {
	freqcap.Capper
	mu    sync.Mutex
	calls [][]uuid.UUID
}

func (r *recording) Admit(ctx context.Context, k freqcap.Key, c freqcap.Cap, subs []uuid.UUID) ([]uuid.UUID, error) {
	r.mu.Lock()
	r.calls = append(r.calls, slices.Clone(subs))
	r.mu.Unlock()
	return r.Capper.Admit(ctx, k, c, subs)
}

// statusCounts counts a notification's deliveries by status and error class.
func statusCounts(t *testing.T, env, id uuid.UUID) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read only
	if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", env.String()); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, "SELECT status || '/' || COALESCE(error_class, ''), count(*) FROM deliveries WHERE env_id = $1 AND notification_id = $2 GROUP BY 1", env, id)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			t.Fatal(err)
		}
		counts[k] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

var capped = pipeline.Content{Title: "Sale", Workflow: "promo", Category: "marketing", Cap: &pipeline.FrequencyCap{Count: 1, WindowSeconds: 3600}}

// Subscribers at their cap are skipped, each phone recorded skipped / frequency_cap; a
// redelivered batch decides the same way; another category is not affected.
func TestFrequencyCap(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 3, "", "fcm")
	aud := pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext, ps[2].ext}}
	ctx := context.Background()
	o := Options{Store: st, Queue: memqueue.New(), Log: quiet, Caps: freqcap.NewMemory(1000)}
	run := func(c pipeline.Content) (uuid.UUID, []uuid.UUID) {
		t.Helper()
		id, at := notification(t, st, dev, aud, c, "")
		o.Queue = memqueue.New()
		for range 2 { // every batch is delivered twice
			if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
				t.Fatal(err)
			}
		}
		return id, devicesOf(deliveries(t, o.Queue)["fcm"])
	}
	if _, queued := run(capped); len(queued) != 3 {
		t.Fatalf("first capped notification (sent twice) queued %d phones; want all 3", len(queued))
	}
	id, queued := run(capped)
	if len(queued) != 0 {
		t.Fatalf("second capped notification queued %v; want none", queued)
	}
	if c := statusCounts(t, dev, id); c["skipped/frequency_cap"] != 6 { // 3 phones, batch twice
		t.Fatalf("recorded %v; want each phone skipped / frequency_cap", c)
	}
	other := capped
	other.Category = "news"
	if _, queued := run(other); len(queued) != 3 {
		t.Fatalf("another category queued %d; want 3", len(queued))
	}
	uncapped := capped
	uncapped.Cap = nil
	if _, queued := run(uncapped); len(queued) != 3 {
		t.Fatalf("an uncapped workflow of the category queued %d; want 3", len(queued))
	}
	// Critical content is never capped, even if a cap was stored with it.
	crit := capped
	crit.Critical = true
	if _, queued := run(crit); len(queued) != 3 {
		t.Fatalf("critical queued %d; want 3", len(queued))
	}
}

// Only subscribers who could be sent to are counted: not those who opted out, and not
// those without an active device. A subscriber is checked once even when their devices
// span device pages.
func TestCapCountsOnlyReachableSubscribers(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	reachable := people(t, st, dev, 2, "", "fcm", "apns")
	nobody := people(t, st, dev, 1, "") // only a deactivated device
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.UpsertPreferences(ctx, db.UpsertPreferencesParams{EnvID: dev, SubscriberID: reachable[1].id, Categories: []string{"marketing"}, Channels: []string{"push"}, Enabled: []bool{false}})
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recording{Capper: freqcap.NewMemory(1000)}
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{reachable[0].ext, reachable[1].ext, nobody[0].ext}}, capped, "")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Caps: rec})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 1 || !slices.Equal(rec.calls[0], []uuid.UUID{reachable[0].id}) {
		t.Fatalf("cap checked %v; want one call for %v", rec.calls, reachable[0].id)
	}
	if queued := devicesOf(deliveries(t, q)["fcm"]); len(queued) != 1 {
		t.Fatalf("queued %v; want reachable[0]'s phone", queued)
	}
}

func TestCapCheckedOncePerSubscriberAcrossPages(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	var subID uuid.UUID
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		s, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, ExternalID: "many", Attributes: []byte(`{}`)})
		if err != nil {
			return err
		}
		subID = s.ID
		for range devicePage + 10 {
			if _, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: uuid.Must(uuid.NewV7()), EnvID: dev, SubscriberID: &s.ID, Platform: "android", Provider: "fcm", Token: uuid.NewString()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := &recording{Capper: freqcap.NewMemory(1000)}
	id, at := notification(t, st, dev, pipeline.Audience{All: true}, capped, "")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Caps: rec})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Through: subID})); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range rec.calls {
		n += len(c)
	}
	if n != 1 {
		t.Fatalf("subscriber checked %d times in %d calls; want once", n, len(rec.calls))
	}
	if got := len(devicesOf(deliveries(t, q)["fcm"])); got != devicePage+10 {
		t.Fatalf("queued %d devices; want %d", got, devicePage+10)
	}
}

// A cap the capper rejects (a corrupt stored cap) fails the batch permanently rather
// than sending past it or retrying forever.
func TestInvalidStoredCapIsPermanent(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "", "fcm")
	bad := capped
	bad.Cap = &pipeline.FrequencyCap{Count: 0, WindowSeconds: int((time.Hour).Seconds())}
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, bad, "")
	q := memqueue.New()
	err := Handler(Options{Store: st, Queue: q, Log: quiet, Caps: freqcap.NewMemory(10)})(context.Background(), batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true}))
	if err == nil || !queue.IsPermanent(err) {
		t.Fatalf("err = %v; want a permanent error", err)
	}
	if len(deliveries(t, q)["fcm"]) != 0 {
		t.Fatal("sent past an invalid cap")
	}
}

// A subscriber whose phones have no provider worker is not counted: nothing is sent, and
// each phone stays failed / no_provider rather than skipped.
func TestCapIgnoresPhonesNobodySendsFor(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "", "fcm")
	rec := &recording{Capper: freqcap.NewMemory(10)}
	id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, capped, "")
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Caps: rec, Providers: []string{"apns"}})(context.Background(), batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 0 {
		t.Fatalf("cap checked %v; want no call", rec.calls)
	}
	if c := statusCounts(t, dev, id); c["failed/no_provider"] != 1 {
		t.Fatalf("recorded %v; want one failed / no_provider", c)
	}
}

// sqlScan runs one statement in env as the runtime role and scans its single row.
func sqlScan(t *testing.T, env uuid.UUID, query string, args []any, dest ...any) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('rezify.env_id', $1, true)", env.String()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, query, args...).Scan(dest...)
	})
	if err != nil {
		t.Fatal(err)
	}
}
