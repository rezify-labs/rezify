// Package worker runs the worker role's batch step (spec 5.4): it takes one batch of a
// notification's audience, loads its subscribers and their active devices with one query
// each, resolves the message for each subscriber's locale, and queues delivery jobs on
// each provider's own queue in chunks. Provider workers (1.7) send them.
//
// Batches arrive at least once, and a resumed planner can queue a batch twice. Delivery
// jobs are keyed by the devices they hold, so a repeat never drops a device; it may send
// one twice, which the provider workers' per-device dedupe (spec 5.5) absorbs.
//
// A phone with several push identities (one installation id) is sent once, through its
// best identity that has a provider worker, with up to three others as fallback (step 5).
//
// Preferences (step 1), quiet hours (step 2) and frequency caps (step 3) are applied
// here, and in-app inbox items are written before any push is queued. A bulk send to subscribers in their quiet hours is written to held_sends; the
// scheduler queues it again as a held batch once they end.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rezify-labs/rezify/internal/freqcap"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/quiethours"
	"github.com/rezify-labs/rezify/internal/realtime"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/webhooks"
)

// Options configures the batch worker. Zero values take the defaults shown.
type Options struct {
	Store *store.Store
	Queue queue.Driver
	Log   *slog.Logger

	Concurrency int           // 32 batches at once: a list's batch is a few queries
	Visibility  time.Duration // 5m per batch
	ChunkSize   int           // pipeline.MaxDevicesPerDelivery devices per delivery job
	// Providers that have provider workers. nil means all of them, which only tests
	// should rely on: serve names the providers it runs workers for. Devices of other providers are
	// recorded as failed (no_provider) instead of being queued where nothing would ever
	// take them, filling Redis and holding back the planner.
	Providers []string
	// Caps counts capped sends. nil means a counter in this process, which only tests
	// should rely on: serve passes one shared by every worker.
	Caps freqcap.Capper
	Now  func() time.Time // time.Now: decides quiet hours
	// Bus tells connected apps about new inbox items. nil tells nobody.
	Bus realtime.Bus
}

func (o *Options) defaults() {
	if o.Concurrency < 1 {
		o.Concurrency = 32
	}
	if o.Visibility <= 0 {
		o.Visibility = 5 * time.Minute
	}
	if o.ChunkSize < 1 || o.ChunkSize > pipeline.MaxDevicesPerDelivery {
		o.ChunkSize = pipeline.MaxDevicesPerDelivery
	}
	if o.Providers == nil {
		o.Providers = pipeline.Providers
	}
	if o.Caps == nil {
		o.Caps = freqcap.NewMemory(100_000)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Run consumes batch jobs until ctx ends.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	return o.Queue.Consume(ctx, queue.ConsumeOptions{
		Queue: pipeline.QueueBatch, Concurrency: o.Concurrency, VisibilityTimeout: o.Visibility,
	}, Handler(o))
}

// Handler expands one batch job into delivery jobs.
func Handler(o Options) queue.Handler {
	o.defaults()
	return func(ctx context.Context, job queue.Job) error {
		b, err := pipeline.DecodeBatch(job.Payload)
		if err != nil {
			return queue.Permanent(err)
		}
		return expand(ctx, o, b)
	}
}

type subscriber struct {
	id     uuid.UUID
	locale string
	// quiet hours, when set, and the timezone they are in
	quiet    *quiethours.Window
	timezone string
}

// errHeldGone: a held batch whose row was already sent and deleted.
var errHeldGone = errors.New("worker: held send already done")

// devicePage bounds how many device rows one query returns.
const devicePage = 2000

func expand(ctx context.Context, o Options, b pipeline.BatchJob) error {
	log := o.Log.With("notification", b.NotificationID, "env", b.EnvID, "batch", b.Seq)
	var n db.Notification
	var subs []subscriber
	err := o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
		var err error
		if n, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: b.EnvID, ID: b.NotificationID, CreatedAt: b.CreatedAt}); err != nil {
			return err
		}
		var held []uuid.UUID
		if b.Held != uuid.Nil {
			h, err := q.GetHeldSend(ctx, db.GetHeldSendParams{EnvID: b.EnvID, ID: b.Held})
			if errors.Is(err, pgx.ErrNoRows) {
				return errHeldGone
			}
			if err != nil {
				return err
			}
			if h.NotificationID != b.NotificationID {
				return queue.Permanent(errors.New("worker: held send of another notification"))
			}
			held = h.SubscriberIds
		}
		if n.Status == "cancelled" || n.Status == "failed" {
			return nil // no subscribers: a held batch's row is then deleted (doneHeld)
		}
		if b.Held != uuid.Nil {
			subs, err = loadHeld(ctx, q, b.EnvID, held)
			return err
		}
		subs, err = load(ctx, q, b, n)
		return err
	})
	if errors.Is(err, errHeldGone) {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		log.Warn("worker: batch for a notification that does not exist")
		return o.doneHeld(ctx, b) // a held row of a dropped notification is never sendable
	}
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return o.doneHeld(ctx, b)
	}
	var content pipeline.Content
	if err := json.Unmarshal(n.Content, &content); err != nil {
		log.Error("worker: notification content cannot be read")
		return queue.Permanent(err)
	}
	// Frequency cap (spec 5.4 step 3): decided per device page for the subscribers first
	// seen in it, so only those who can be sent to are counted; one call per batch in
	// practice. A cap stored with critical content is ignored, as critical ignores caps.
	// Validated before anything is held, so a cap that can never be enforced fails the
	// batch rather than leaving held rows that fail on every release.
	var fc *capCheck
	if content.Cap != nil && content.Category != "" && !content.Critical {
		cp := freqcap.Cap{Count: content.Cap.Count, Window: time.Duration(content.Cap.WindowSeconds) * time.Second}
		if !cp.Valid() {
			log.Error("worker: notification has an invalid frequency cap", "count", cp.Count, "window", cp.Window)
			return queue.Permanent(errors.New("worker: invalid frequency cap"))
		}
		fc = &capCheck{caps: o.Caps, providers: o.Providers, cap: cp, key: freqcap.Key{Env: b.EnvID, Category: content.Category, Notification: b.NotificationID}, seen: map[uuid.UUID]bool{}}
	}
	// Preferences (spec 5.4 step 1): one query for the batch. Their devices are still
	// read, so each phone is recorded as skipped and the counts add up.
	optedOut := map[uuid.UUID]bool{}
	if content.Category != "" && !content.Critical {
		var out []uuid.UUID
		if err := o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
			var err error
			out, err = q.ListOptedOut(ctx, db.ListOptedOutParams{EnvID: b.EnvID, Category: content.Category, SubscriberIds: idsOf(subs)})
			return err
		}); err != nil {
			return err
		}
		for _, id := range out {
			optedOut[id] = true
		}
	}
	// The in-app inbox first, so a tap on the push never opens an inbox without the item.
	// It is silent: quiet hours and frequency caps do not apply. A held batch's items were
	// written with the original batch.
	if content.Inbox && b.Held == uuid.Nil {
		if err := o.toInbox(ctx, b, subs, optedOut); err != nil {
			return err
		}
	}
	// Quiet hours (step 2): bulk sends only, and not again for a held batch.
	if b.Held == uuid.Nil && n.Lane == string(queue.LaneBulk) && !content.Critical {
		if subs, err = o.hold(ctx, b, subs); err != nil || len(subs) == 0 {
			return err
		}
	}
	ids := make([]uuid.UUID, len(subs))
	keys := make(map[uuid.UUID]string, len(subs))
	for i, s := range subs {
		ids[i] = s.id
		keys[s.id] = content.MessageKey(s.locale)
	}
	// Devices are read a page at a time without their tokens, and each provider's chunk
	// is queued as soon as it is full, so memory stays bounded however many devices a
	// subscriber has. A retry after a failure may find the devices changed and cut
	// different chunks; their keys follow their contents, so nothing is dropped.
	out := &chunker{o: o, b: b, lane: queue.Lane(n.Lane), buf: map[string][]pipeline.DeliveryDevice{}, next: map[string]int{}, unsent: map[string][]unsent{}, optedOut: optedOut, capped: map[uuid.UUID]bool{}}
	afterSub, afterID := uuid.Nil, uuid.Nil
	devices := 0
	var current []db.ListActiveDeviceRefsPageRow // the subscriber being read
	for {
		var page []db.ListActiveDeviceRefsPageRow
		if err := o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
			var err error
			page, err = q.ListActiveDeviceRefsPage(ctx, db.ListActiveDeviceRefsPageParams{
				EnvID: b.EnvID, SubscriberIds: ids, AfterSubscriber: afterSub, AfterID: afterID, PageSize: devicePage,
			})
			return err
		}); err != nil {
			return err
		}
		if fc != nil {
			if err := fc.check(ctx, page, optedOut, out.capped); err != nil {
				return err
			}
		}
		// A subscriber's devices are contiguous in this order; they are routed together
		// once all are read, since one phone's identities may straddle a page boundary.
		for _, d := range page {
			if d.SubscriberID == nil || !slices.Contains(pipeline.Providers, d.Provider) {
				continue
			}
			if len(current) > 0 && *current[0].SubscriberID != *d.SubscriberID {
				if err := out.route(ctx, current, keys); err != nil {
					return err
				}
				current = current[:0]
			}
			current = append(current, d)
			devices++
		}
		if len(page) < devicePage {
			break
		}
		last := page[len(page)-1]
		afterSub, afterID = *last.SubscriberID, last.ID
	}
	if err := out.route(ctx, current, keys); err != nil {
		return err
	}
	if err := out.flush(ctx); err != nil {
		return err
	}
	if err := out.recordUnsent(ctx); err != nil {
		return err
	}
	log.Debug("worker: batch expanded", "subscribers", len(subs), "devices", devices, "jobs", out.jobs)
	return o.doneHeld(ctx, b)
}

func idsOf(subs []subscriber) []uuid.UUID {
	ids := make([]uuid.UUID, len(subs))
	for i, s := range subs {
		ids[i] = s.id
	}
	return ids
}

// toInbox writes the batch's inbox items in one statement.
func (o Options) toInbox(ctx context.Context, b pipeline.BatchJob, subs []subscriber, optedOut map[uuid.UUID]bool) error {
	ids := slices.DeleteFunc(idsOf(subs), func(id uuid.UUID) bool { return optedOut[id] })
	if len(ids) == 0 {
		return nil
	}
	insert := func() error {
		return o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
			return q.InsertInboxItems(ctx, db.InsertInboxItemsParams{EnvID: b.EnvID, NotificationID: b.NotificationID, CreatedAt: b.CreatedAt, SubscriberIds: ids})
		})
	}
	err := insert()
	if err == nil {
		o.announce(ctx, b, ids)
	}
	if !noInboxPartition(err) {
		return err
	}
	// The scheduler has not run for months. The push matters more than the item: it goes
	// on even when the month cannot be made.
	if err := o.Store.Admin(ctx, func(q *db.Queries) error {
		_, err := q.EnsureInboxPartitions(ctx, store.PartitionMonthsAhead)
		return err
	}); err != nil {
		o.Log.Error("worker: inbox partitions could not be made", "err", err)
	}
	if err = insert(); noInboxPartition(err) {
		o.Log.Error("worker: no inbox partition; items are not written", "notification", b.NotificationID, "created_at", b.CreatedAt)
		return nil
	}
	if err == nil {
		o.announce(ctx, b, ids)
	}
	return err
}

var announceLogged atomic.Int64 // a broadcast is many batches

// announce is only a hint, so a failure does not fail the batch.
func (o Options) announce(ctx context.Context, b pipeline.BatchJob, ids []uuid.UUID) {
	if o.Bus == nil {
		return
	}
	if err := o.Bus.Publish(ctx, b.EnvID, ids); err != nil && time.Now().Unix()-announceLogged.Load() >= 10 {
		announceLogged.Store(time.Now().Unix())
		o.Log.Warn("worker: new inbox items not announced", "notification", b.NotificationID, "err", err)
	}
}

// noInboxPartition reports an insert outside every partition: a check violation that
// names no constraint.
func noInboxPartition(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23514" && pg.TableName == "inbox_items" && pg.ConstraintName == ""
}

// doneHeld deletes a held batch's row once its subscribers are queued. If this fails
// the row is released again later and sent twice, which the per-device dedupe absorbs.
func (o Options) doneHeld(ctx context.Context, b pipeline.BatchJob) error {
	if b.Held == uuid.Nil {
		return nil
	}
	return o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
		return q.DeleteHeldSend(ctx, db.DeleteHeldSendParams{EnvID: b.EnvID, ID: b.Held})
	})
}

// heldRow is one held_sends row as InsertHeldSends reads it.
type heldRow struct {
	ID            uuid.UUID   `json:"id"`
	DueAt         time.Time   `json:"due_at"`
	SubscriberIDs []uuid.UUID `json:"subscriber_ids"`
}

// hold writes the subscribers now in their quiet hours to held_sends, one row per due
// minute, in one statement, and returns the others. A redelivered batch holds them
// once: the rows are unique per notification, batch and due minute.
func (o Options) hold(ctx context.Context, b pipeline.BatchJob, subs []subscriber) ([]subscriber, error) {
	now := o.Now()
	byDue := map[time.Time][]uuid.UUID{}
	var order []time.Time
	keep := subs[:0:0]
	for _, s := range subs {
		if s.quiet == nil {
			keep = append(keep, s)
			continue
		}
		due, held := quiethours.Due(*s.quiet, quiethours.Location(s.timezone), now)
		if !held {
			keep = append(keep, s)
			continue
		}
		if _, ok := byDue[due]; !ok {
			order = append(order, due)
		}
		byDue[due] = append(byDue[due], s.id)
	}
	if len(order) == 0 {
		return keep, nil
	}
	rows := make([]heldRow, 0, len(order))
	for _, due := range order {
		rows = append(rows, heldRow{ID: uuid.Must(uuid.NewV7()), DueAt: due, SubscriberIDs: byDue[due]})
	}
	js, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	if err := o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
		return q.InsertHeldSends(ctx, db.InsertHeldSendsParams{
			EnvID: b.EnvID, NotificationID: b.NotificationID, NotificationCreatedAt: b.CreatedAt, Seq: int32(b.Seq), Rows: js, //nolint:gosec // small
		})
	}); err != nil {
		return nil, err
	}
	return keep, nil
}

// chunker collects devices per provider and queues a delivery job whenever a provider's
// chunk is full.
type chunker struct {
	o      Options
	b      pipeline.BatchJob
	lane   queue.Lane
	buf    map[string][]pipeline.DeliveryDevice
	next   map[string]int
	unsent map[string][]unsent // phones recorded rather than sent: no worker, or opted out
	jobs   int
	// optedOut are subscribers who opted out of the notification's category; capped
	// those at its frequency cap.
	optedOut, capped map[uuid.UUID]bool
}

// capCheck asks the capper about each subscriber once per batch.
type capCheck struct {
	caps      freqcap.Capper
	providers []string // with a provider worker: other phones are never sent, so not counted
	cap       freqcap.Cap
	key       freqcap.Key
	seen      map[uuid.UUID]bool
}

// check decides the page's subscribers not yet decided, in one call, and marks those at
// the cap. Opted-out subscribers are not counted: nothing is sent to them.
func (f *capCheck) check(ctx context.Context, page []db.ListActiveDeviceRefsPageRow, optedOut, capped map[uuid.UUID]bool) error {
	var subs []uuid.UUID
	for _, d := range page {
		if d.SubscriberID == nil || !slices.Contains(f.providers, d.Provider) {
			continue
		}
		s := *d.SubscriberID
		if f.seen[s] || optedOut[s] {
			continue
		}
		f.seen[s] = true
		subs = append(subs, s)
	}
	// A page (devicePage rows) fits one call; chunking keeps that true if either changes.
	for part := range slices.Chunk(subs, freqcap.MaxSubscribers) {
		refused, err := f.caps.Admit(ctx, f.key, f.cap, part)
		if err != nil {
			return err
		}
		for _, s := range refused {
			capped[s] = true
		}
	}
	return nil
}

// unsent is a phone recorded without a send, and why.
type unsent struct {
	d             pipeline.DeliveryDevice
	status, class string
}

func (c *chunker) record(ctx context.Context, provider string, u unsent) error {
	c.unsent[provider] = append(c.unsent[provider], u)
	if len(c.unsent[provider]) >= c.o.ChunkSize {
		return c.recordUnsent(ctx)
	}
	return nil
}

func (c *chunker) add(ctx context.Context, provider string, d pipeline.DeliveryDevice) error {
	if !slices.Contains(c.o.Providers, provider) {
		return c.record(ctx, provider, unsent{d: d, status: "failed", class: "no_provider"})
	}
	c.buf[provider] = append(c.buf[provider], d)
	if len(c.buf[provider]) < c.o.ChunkSize {
		return nil
	}
	return c.send(ctx, provider)
}

func (c *chunker) flush(ctx context.Context) error {
	for _, p := range pipeline.Providers {
		if len(c.buf[p]) > 0 {
			if err := c.send(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *chunker) send(ctx context.Context, provider string) error {
	err := pipeline.EnqueueDelivery(ctx, c.o.Queue, pipeline.DeliveryJob{
		NotificationID: c.b.NotificationID, EnvID: c.b.EnvID, CreatedAt: c.b.CreatedAt, Seq: c.b.Seq,
		Chunk: c.next[provider], Provider: provider, Devices: c.buf[provider],
	}, c.lane)
	if err != nil {
		return err // the batch is retried; chunks already queued are not queued twice while pending
	}
	c.next[provider]++
	c.buf[provider] = nil
	c.jobs++
	return nil
}

// route sends one subscriber's devices: each phone (its devices sharing an
// installation id; a device without one is a phone of its own) through its best identity
// that has a worker, with its other such identities as fallback. A phone with no
// identity anyone sends for is recorded once, as no_provider.
func (c *chunker) route(ctx context.Context, devs []db.ListActiveDeviceRefsPageRow, keys map[uuid.UUID]string) error {
	if len(devs) == 0 {
		return nil
	}
	var order []string
	phones := map[string][]db.ListActiveDeviceRefsPageRow{}
	for _, d := range devs {
		k := "device:" + d.ID.String()
		if d.InstallationID != nil {
			k = "installation:" + *d.InstallationID
		}
		if _, ok := phones[k]; !ok {
			order = append(order, k)
		}
		phones[k] = append(phones[k], d)
	}
	for _, k := range order {
		ids := phones[k]
		// Best provider first; between identities of one provider (a refreshed token),
		// the one seen most recently.
		slices.SortStableFunc(ids, func(a, b db.ListActiveDeviceRefsPageRow) int {
			if r := pipeline.Rank(a.Provider) - pipeline.Rank(b.Provider); r != 0 {
				return r
			}
			return b.LastSeenAt.Compare(a.LastSeenAt)
		})
		var usable []db.ListActiveDeviceRefsPageRow
		for _, d := range ids {
			if slices.Contains(c.o.Providers, d.Provider) {
				usable = append(usable, d)
			}
		}
		sub := *ids[0].SubscriberID
		if class := c.skipClass(sub); class != "" {
			best := ids[0]
			if len(usable) > 0 {
				best = usable[0]
			}
			if err := c.record(ctx, best.Provider, unsent{d: pipeline.DeliveryDevice{ID: best.ID, SubscriberID: sub}, status: "skipped", class: class}); err != nil {
				return err
			}
			continue
		}
		if len(usable) == 0 {
			if err := c.add(ctx, ids[0].Provider, pipeline.DeliveryDevice{ID: ids[0].ID, SubscriberID: sub, Message: keys[sub]}); err != nil {
				return err
			}
			continue
		}
		d := pipeline.DeliveryDevice{ID: usable[0].ID, SubscriberID: sub, Message: keys[sub]}
		for _, f := range usable[1:min(len(usable), pipeline.MaxFallback+1)] {
			d.Fallback = append(d.Fallback, pipeline.Identity{ID: f.ID, Provider: f.Provider})
		}
		if err := c.add(ctx, usable[0].Provider, d); err != nil {
			return err
		}
	}
	return nil
}

// skipClass is why a subscriber is not sent to on purpose, or "".
func (c *chunker) skipClass(sub uuid.UUID) string {
	switch {
	case c.optedOut[sub]:
		return "preference"
	case c.capped[sub]:
		return "frequency_cap"
	}
	return ""
}

// recordUnsent records phones nobody sends to: failed (no_provider) when no worker
// sends for their providers, skipped (preference, frequency_cap) on purpose. A batch
// delivered twice records them twice; that is a count, not a send.
func (c *chunker) recordUnsent(ctx context.Context) error {
	for provider, devs := range c.unsent {
		if len(devs) == 0 {
			continue
		}
		p := db.InsertDeliveriesParams{EnvID: c.b.EnvID, NotificationID: c.b.NotificationID, Batch: int32(c.b.Seq), Provider: provider} //nolint:gosec // small
		events := make([]webhooks.Outcome, 0, len(devs))
		for _, u := range devs {
			events = append(events, webhooks.Outcome{DeviceID: u.d.ID, SubscriberID: u.d.SubscriberID, Status: u.status, Class: u.class})
			p.Ids = append(p.Ids, uuid.Must(uuid.NewV7()))
			p.SubscriberIds = append(p.SubscriberIds, u.d.SubscriberID)
			p.DeviceIds = append(p.DeviceIds, u.d.ID)
			p.Statuses = append(p.Statuses, u.status)
			p.ErrorClasses = append(p.ErrorClasses, u.class)
			p.ProviderMessageIds = append(p.ProviderMessageIds, "")
			p.Attempts = append(p.Attempts, 0)
		}
		if err := c.o.Store.InEnv(ctx, c.b.EnvID, func(q *db.Queries) error {
			if err := q.InsertDeliveries(ctx, p); err != nil {
				return err
			}
			if err := webhooks.EmitDeliveryEvents(ctx, q, c.b.EnvID, c.b.NotificationID, provider, events); errors.Is(err, webhooks.ErrEventsDropped) {
				c.o.Log.Error("worker: webhook events could not be written; the outcomes are recorded", "err", err)
			} else if err != nil {
				return err
			}
			return nil
		}); err != nil {
			return err
		}
		c.unsent[provider] = nil
	}
	return nil
}

// loadHeld resolves a held batch's subscribers.
func loadHeld(ctx context.Context, q *db.Queries, env uuid.UUID, ids []uuid.UUID) ([]subscriber, error) {
	rows, err := q.ListSubscribersByIDs(ctx, db.ListSubscribersByIDsParams{EnvID: env, Ids: ids})
	out := make([]subscriber, 0, len(rows))
	for _, r := range rows {
		s := subscriber{id: r.ID}
		if r.Locale != nil {
			s.locale = *r.Locale
		}
		out = append(out, s)
	}
	return out, err
}

// load resolves a batch's subscribers: the notification's list, or an id range.
func load(ctx context.Context, q *db.Queries, b pipeline.BatchJob, n db.Notification) ([]subscriber, error) {
	var out []subscriber
	add := func(id uuid.UUID, locale, tz *string, qs, qe *int16) {
		s := subscriber{id: id}
		if locale != nil {
			s.locale = *locale
		}
		if tz != nil {
			s.timezone = *tz
		}
		if qs != nil && qe != nil {
			if w := (quiethours.Window{Start: int(*qs), End: int(*qe)}); w.Valid() {
				s.quiet = &w
			}
		}
		out = append(out, s)
	}
	var aud pipeline.Audience
	if err := json.Unmarshal(n.Audience, &aud); err != nil {
		return nil, queue.Permanent(err)
	}
	// The stored audience decides what kind of batch this can be, not the payload: a
	// range batch for a list notification would reach everyone in the range.
	if b.List == aud.All {
		return nil, queue.Permanent(errors.New("worker: batch does not match the notification's audience"))
	}
	if b.List {
		rows, err := q.ListSubscribersByExternalIDs(ctx, db.ListSubscribersByExternalIDsParams{EnvID: b.EnvID, ExternalIds: aud.Subscribers})
		for _, r := range rows {
			add(r.ID, r.Locale, r.Timezone, r.QuietStart, r.QuietEnd)
		}
		return out, err
	}
	rows, err := q.ListSubscribersInRange(ctx, db.ListSubscribersInRangeParams{EnvID: b.EnvID, After: b.After, Through: b.Through})
	for _, r := range rows {
		add(r.ID, r.Locale, r.Timezone, r.QuietStart, r.QuietEnd)
	}
	return out, err
}
