package worker

import (
	"context"
	"encoding/json"
	"slices"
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

// bulk inserts a notification on the bulk lane, as notification does for transactional.
func bulk(t *testing.T, st *store.Store, env uuid.UUID, aud pipeline.Audience, c pipeline.Content, lane string) (uuid.UUID, time.Time) {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	a, _ := json.Marshal(aud)
	cj, _ := json.Marshal(c)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: env, Lane: lane, Audience: a, Content: cj, CreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	return id, at
}

// quiet gives a subscriber quiet hours from 22:00 to 07:00 in tz.
func setQuiet(t *testing.T, st *store.Store, env, sub uuid.UUID, tz string) {
	t.Helper()
	ctx := context.Background()
	s, e := int16(22*60), int16(7*60)
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		return q.SetQuietHours(ctx, db.SetQuietHoursParams{EnvID: env, ID: sub, QuietStart: &s, QuietEnd: &e, Timezone: &tz})
	}); err != nil {
		t.Fatal(err)
	}
}

func heldRows(t *testing.T, st *store.Store, env, notification uuid.UUID) (n int64) {
	t.Helper()
	ctx := context.Background()
	if err := st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		n, err = q.CountHeld(ctx, db.CountHeldParams{EnvID: env, NotificationID: notification})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

var inline = pipeline.Content{Title: "Weekly deals"}

// quietDay is midnight UTC two days ahead. The worker takes its clock from the test, but
// the database releases held rows by its own now(), so the tests' days must stay future:
// a fixed date made them fail once it passed.
var quietDay = time.Now().UTC().Truncate(24 * time.Hour).AddDate(0, 0, 2)

// At 23:00 in Dhaka (17:00 UTC), a subscriber quiet 22:00-07:00 Dhaka time is held until
// 07:00 Dhaka (01:00 UTC); one in London (17:00 there) is sent now, as is one without
// quiet hours. A redelivered batch holds them once. Transactional sends are never held.
func TestQuietHoursHoldBulkSends(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 3, "", "fcm")
	setQuiet(t, st, dev, ps[0].id, "Asia/Dhaka")
	setQuiet(t, st, dev, ps[1].id, "Europe/London")
	now := quietDay.Add(17 * time.Hour)
	aud := pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext, ps[2].ext}}
	ctx := context.Background()

	id, at := bulk(t, st, dev, aud, inline, "bulk")
	q := memqueue.New()
	o := Options{Store: st, Queue: q, Log: quiet, Now: func() time.Time { return now }}
	for range 2 {
		if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
			t.Fatal(err)
		}
	}
	queued := devicesOf(deliveriesIn(t, q, queue.LaneBulk)["fcm"])
	if slices.Contains(queued, ps[0].devices[0]) || !slices.Contains(queued, ps[1].devices[0]) || !slices.Contains(queued, ps[2].devices[0]) {
		t.Fatalf("queued %v; want ps[1] and ps[2] now", queued)
	}
	if n := heldRows(t, st, dev, id); n != 1 {
		t.Fatalf("held %d subscribers; want 1 (once, though the batch came twice)", n)
	}
	var due time.Time
	_ = st.InEnv(ctx, dev, func(qq *db.Queries) error {
		rows, err := qq.ReleaseDueHeldSends(ctx, db.ReleaseDueHeldSendsParams{EnvID: dev, StaleSeconds: 600, MaxRows: 10})
		if len(rows) != 0 {
			t.Errorf("a row not yet due was released: %v", rows)
		}
		return err
	})
	sqlScan(t, dev, `SELECT due_at FROM held_sends WHERE notification_id = $1`, []any{id}, &due)
	if want := quietDay.Add(25 * time.Hour); !due.Equal(want) {
		t.Fatalf("due %v; want %v (07:00 in Dhaka)", due, want)
	}

	tid, tat := bulk(t, st, dev, aud, inline, "transactional")
	q2 := memqueue.New()
	o.Queue = q2
	if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: tid, EnvID: dev, CreatedAt: tat, List: true})); err != nil {
		t.Fatal(err)
	}
	if n := len(devicesOf(deliveries(t, q2)["fcm"])); n != 3 || heldRows(t, st, dev, tid) != 0 {
		t.Fatalf("transactional: queued %d, held %d; want 3 and 0", n, heldRows(t, st, dev, tid))
	}
}

// A held batch sends its subscribers (quiet hours are not checked again) and deletes its
// row; a row already gone is nothing to do; a cancelled notification's row is dropped.
func TestHeldBatchIsReleased(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 2, "", "fcm")
	setQuiet(t, st, dev, ps[0].id, "Asia/Dhaka")
	setQuiet(t, st, dev, ps[1].id, "Asia/Dhaka")
	now := quietDay.Add(17 * time.Hour)
	ctx := context.Background()
	id, at := bulk(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext}}, inline, "bulk")
	o := Options{Store: st, Queue: memqueue.New(), Log: quiet, Now: func() time.Time { return now }}
	if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	if n := len(deliveriesIn(t, o.Queue, queue.LaneBulk)["fcm"]); n != 0 {
		t.Fatalf("%d jobs queued during quiet hours", n)
	}
	var row uuid.UUID
	sqlScan(t, dev, `SELECT id FROM held_sends WHERE notification_id = $1`, []any{id}, &row)
	q := memqueue.New()
	o.Queue = q
	held := pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, Held: row}
	if err := Handler(o)(ctx, batchJob(t, held)); err != nil {
		t.Fatal(err)
	}
	if got := devicesOf(deliveriesIn(t, q, queue.LaneBulk)["fcm"]); len(got) != 2 {
		t.Fatalf("released batch queued %v; want both phones", got)
	}
	if n := heldRows(t, st, dev, id); n != 0 {
		t.Fatalf("%d still held after release", n)
	}
	if err := Handler(o)(ctx, batchJob(t, held)); err != nil {
		t.Fatalf("a row already released and deleted: %v", err)
	}

	cid, cat := bulk(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, inline, "bulk")
	if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: cid, EnvID: dev, CreatedAt: cat, List: true})); err != nil {
		t.Fatal(err)
	}
	var crow uuid.UUID
	sqlScan(t, dev, `SELECT id FROM held_sends WHERE notification_id = $1`, []any{cid}, &crow)
	sqlScan(t, dev, `UPDATE notifications SET status = 'cancelled' WHERE id = $1 RETURNING id`, []any{cid}, new(uuid.UUID))
	q3 := memqueue.New()
	o.Queue = q3
	if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: cid, EnvID: dev, CreatedAt: cat, Held: crow})); err != nil {
		t.Fatal(err)
	}
	if len(deliveriesIn(t, q3, queue.LaneBulk)["fcm"]) != 0 || heldRows(t, st, dev, cid) != 0 {
		t.Fatal("a cancelled notification's held send was sent or kept")
	}
}

// A held batch must belong to its notification: a row of another one is not sent.
func TestHeldBatchMustMatchItsNotification(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 1, "", "fcm")
	setQuiet(t, st, dev, ps[0].id, "Asia/Dhaka")
	now := quietDay.Add(17 * time.Hour)
	ctx := context.Background()
	id, at := bulk(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, inline, "bulk")
	other, oat := bulk(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext}}, inline, "bulk")
	o := Options{Store: st, Queue: memqueue.New(), Log: quiet, Now: func() time.Time { return now }}
	if err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	var row uuid.UUID
	sqlScan(t, dev, `SELECT id FROM held_sends WHERE notification_id = $1`, []any{id}, &row)
	err := Handler(o)(ctx, batchJob(t, pipeline.BatchJob{NotificationID: other, EnvID: dev, CreatedAt: oat, Held: row}))
	if err == nil || len(deliveriesIn(t, o.Queue, queue.LaneBulk)["fcm"]) != 0 {
		t.Fatalf("a held row of another notification: err %v", err)
	}
}

// The review's case: attempt 1 holds A (quiet from 21:00) but fails before B is queued;
// the retry, after 22:00, finds B quiet too, due the same minute as A. Both must end up
// held, not B dropped by the row A already has.
func TestRetryAddsToAnExistingHeldRow(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ps := people(t, st, dev, 2, "", "fcm")
	ctx := context.Background()
	tz := "Asia/Dhaka"
	for i, start := range []int16{21 * 60, 22 * 60} {
		e := int16(7 * 60)
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
			return q.SetQuietHours(ctx, db.SetQuietHoursParams{EnvID: dev, ID: ps[i].id, QuietStart: &start, QuietEnd: &e, Timezone: &tz})
		}); err != nil {
			t.Fatal(err)
		}
	}
	id, at := bulk(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext}}, inline, "bulk")
	job := batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})
	first := quietDay.Add(15*time.Hour + 59*time.Minute + 50*time.Second) // 21:59:50 in Dhaka
	o := Options{Store: st, Queue: &failAfter{Driver: memqueue.New()}, Log: quiet, Now: func() time.Time { return first }}
	if err := Handler(o)(ctx, job); err == nil {
		t.Fatal("attempt 1 should fail to queue B")
	}
	o.Queue = memqueue.New()
	o.Now = func() time.Time { return first.Add(20 * time.Second) }
	if err := Handler(o)(ctx, job); err != nil {
		t.Fatal(err)
	}
	if n := heldRows(t, st, dev, id); n != 2 {
		t.Fatalf("held %d after the retry; want both subscribers", n)
	}
}

// A held row whose notification is gone (dropped with its month) is deleted, not
// released again every 10 minutes.
func TestHeldRowOfAMissingNotificationIsDeleted(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	row, nid := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	rows := []byte(`[{"id":"` + row.String() + `","due_at":"2026-11-27T01:00:00Z","subscriber_ids":["` + uuid.NewString() + `"]}]`)
	at := time.Now().UTC().Truncate(time.Millisecond)
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.InsertHeldSends(ctx, db.InsertHeldSendsParams{EnvID: dev, NotificationID: nid, NotificationCreatedAt: at, Seq: 0, Rows: rows})
	}); err != nil {
		t.Fatal(err)
	}
	if err := Handler(Options{Store: st, Queue: memqueue.New(), Log: quiet})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: nid, EnvID: dev, CreatedAt: at, Held: row})); err != nil {
		t.Fatal(err)
	}
	if n := heldRows(t, st, dev, nid); n != 0 {
		t.Fatal("the row of a missing notification was kept")
	}
}
