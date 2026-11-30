package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/store/storetest"
)

func inboxOf(t *testing.T, st *store.Store, env, sub uuid.UUID) []db.ListInboxItemsRow {
	t.Helper()
	var rows []db.ListInboxItemsRow
	if err := st.InEnv(context.Background(), env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListInboxItems(context.Background(), db.ListInboxItemsParams{EnvID: env, SubscriberID: sub, BeforeAt: time.Now().Add(time.Minute), BeforeID: uuid.Max, N: 10})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// Every subscriber of the batch gets one item, with or without a device and however
// often the batch arrives; opted-out subscribers get none unless it is critical.
func TestInboxItemsAreWrittenOncePerSubscriber(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	ps := append(people(t, st, dev, 2, "", "fcm"), people(t, st, dev, 1, "")...) // the last has no active device
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.UpsertPreferences(ctx, db.UpsertPreferencesParams{EnvID: dev, SubscriberID: ps[1].id, Categories: []string{"orders"}, Channels: []string{"push"}, Enabled: []bool{false}})
	}); err != nil {
		t.Fatal(err)
	}
	aud := pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext, ps[2].ext}}
	run := func(c pipeline.Content) uuid.UUID {
		id, at := notification(t, st, dev, aud, c, "")
		for range 2 {
			if err := Handler(Options{Store: st, Queue: memqueue.New(), Log: quiet})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	id := run(pipeline.Content{Title: "x", Category: "orders", Inbox: true})
	for i, want := range []int{1, 0, 1} {
		rows := inboxOf(t, st, dev, ps[i].id)
		if len(rows) != want || want == 1 && rows[0].NotificationID != id {
			t.Errorf("subscriber %d has %v, want %d items", i, rows, want)
		}
	}
	run(pipeline.Content{Title: "x", Category: "orders", Critical: true, Inbox: true})
	if n := len(inboxOf(t, st, dev, ps[1].id)); n != 1 {
		t.Errorf("opted out, critical: %d items, want 1", n)
	}
	run(pipeline.Content{Title: "x"})
	if n := len(inboxOf(t, st, dev, ps[0].id)); n != 2 {
		t.Errorf("without inbox: %d items, want the 2 before", n)
	}
}

// Quiet hours hold the push, not the item; the release adds no second one.
func TestInboxItemsAreNotHeldByQuietHours(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	ps := people(t, st, dev, 1, "", "fcm")
	s, e, tz := int16(0), int16(1439), "UTC"
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.SetQuietHours(ctx, db.SetQuietHoursParams{EnvID: dev, ID: ps[0].id, QuietStart: &s, QuietEnd: &e, Timezone: &tz})
	}); err != nil {
		t.Fatal(err)
	}
	id := uuid.Must(uuid.NewV7())
	sec, nsec := id.Time().UnixTime()
	at := time.Unix(sec, nsec).UTC().Truncate(time.Millisecond)
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: dev, Lane: "bulk", Audience: []byte(`{"subscribers":["` + ps[0].ext + `"]}`), Content: []byte(`{"title":"x","inbox":true}`), CreatedAt: at})
	}); err != nil {
		t.Fatal(err)
	}
	q := memqueue.New()
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := Handler(Options{Store: st, Queue: q, Log: quiet, Now: func() time.Time { return noon }})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true})); err != nil {
		t.Fatal(err)
	}
	if d, _ := q.Depth(ctx, pipeline.DeliveryQueue("fcm")); d != 0 {
		t.Errorf("%d pushes queued during quiet hours", d)
	}
	if n := len(inboxOf(t, st, dev, ps[0].id)); n != 1 {
		t.Errorf("%d items during quiet hours, want 1", n)
	}
}

// Without a partition for the notification's month the items are lost, not the pushes.
func TestAMissingInboxPartitionDoesNotStopThePush(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	ps := people(t, st, dev, 1, "", "fcm")
	owner, err := pgx.Connect(ctx, storetest.OwnerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx) //nolint:errcheck // test cleanup
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	if _, err := owner.Exec(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS notifications_%s PARTITION OF notifications FOR VALUES FROM ('%s') TO ('%s')`,
		month.Format("2006_01"), month.Format(time.RFC3339), month.AddDate(0, 1, 0).Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	id := uuid.Must(uuid.NewV7())
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.InsertNotification(ctx, db.InsertNotificationParams{ID: id, EnvID: dev, Lane: "transactional", Audience: []byte(`{"subscribers":["` + ps[0].ext + `"]}`), Content: []byte(`{"title":"x","inbox":true}`), CreatedAt: month})
	}); err != nil {
		t.Fatal(err)
	}
	q := memqueue.New()
	if err := Handler(Options{Store: st, Queue: q, Log: quiet})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: month, List: true})); err != nil {
		t.Fatal(err)
	}
	if d, _ := q.Depth(ctx, pipeline.DeliveryQueue("fcm")); d != 1 {
		t.Errorf("%d pushes queued, want 1", d)
	}
}

// Connected apps hear of exactly the subscribers who got an item; a bus that fails does not
// fail the batch.
func TestInboxItemsAreAnnounced(t *testing.T) {
	st := storetest.Get(t)
	dev, _ := storetest.NewEnvs(t, st)
	ctx := context.Background()
	ps := people(t, st, dev, 2, "", "fcm")
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		return q.UpsertPreferences(ctx, db.UpsertPreferencesParams{EnvID: dev, SubscriberID: ps[1].id, Categories: []string{"orders"}, Channels: []string{"push"}, Enabled: []bool{false}})
	}); err != nil {
		t.Fatal(err)
	}
	b := &recordingBus{st: st, t: t}
	run := func(c pipeline.Content) error {
		id, at := notification(t, st, dev, pipeline.Audience{Subscribers: []string{ps[0].ext, ps[1].ext}}, c, "")
		return Handler(Options{Store: st, Queue: memqueue.New(), Log: quiet, Bus: b})(ctx, batchJob(t, pipeline.BatchJob{NotificationID: id, EnvID: dev, CreatedAt: at, List: true}))
	}
	for _, c := range []pipeline.Content{{Title: "x"}, {Title: "x", Category: "orders", Inbox: true}} {
		if err := run(c); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.got) != 1 || len(b.got[0]) != 1 || b.got[0][0] != ps[0].id {
		t.Errorf("announced %v", b.got)
	}
	b.err = errors.New("down")
	if err := run(pipeline.Content{Title: "x", Inbox: true}); err != nil {
		t.Errorf("a bus failure failed the batch: %v", err)
	}
}

type recordingBus struct {
	st  *store.Store
	t   *testing.T
	got [][]uuid.UUID
	err error
}

func (b *recordingBus) Publish(_ context.Context, env uuid.UUID, subs []uuid.UUID) error {
	b.got = append(b.got, subs)
	for _, s := range subs { // committed before it is announced
		if len(inboxOf(b.t, b.st, env, s)) == 0 {
			b.t.Error("announced before the item can be read")
		}
	}
	return b.err
}

func (b *recordingBus) Listen(context.Context, func(uuid.UUID, []uuid.UUID), func()) error {
	return nil
}
