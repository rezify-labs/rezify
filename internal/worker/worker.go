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
// Not yet: preferences, quiet hours and frequency caps (spec 5.4 steps 1-3) arrive with
// their tables.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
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
}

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
		if n.Status == "cancelled" || n.Status == "failed" {
			return nil
		}
		subs, err = load(ctx, q, b, n)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		log.Warn("worker: batch for a notification that does not exist")
		return nil
	}
	if err != nil || len(subs) == 0 {
		return err
	}
	var content pipeline.Content
	if err := json.Unmarshal(n.Content, &content); err != nil {
		log.Error("worker: notification content cannot be read")
		return queue.Permanent(err)
	}
	ids := make([]uuid.UUID, len(subs))
	keys := make(map[uuid.UUID]string, len(subs))
	for i, s := range subs {
		ids[i] = s.id
		keys[s.id] = content.MessageKey(s.locale)
	}
	// Preferences (spec 5.4 step 1): one query for the batch. Their devices are still
	// read, so each phone is recorded as skipped and the counts add up.
	optedOut := map[uuid.UUID]bool{}
	if content.Category != "" && !content.Critical {
		var out []uuid.UUID
		if err := o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
			var err error
			out, err = q.ListOptedOut(ctx, db.ListOptedOutParams{EnvID: b.EnvID, Category: content.Category, SubscriberIds: ids})
			return err
		}); err != nil {
			return err
		}
		for _, id := range out {
			optedOut[id] = true
		}
	}
	// Devices are read a page at a time without their tokens, and each provider's chunk
	// is queued as soon as it is full, so memory stays bounded however many devices a
	// subscriber has. A retry after a failure may find the devices changed and cut
	// different chunks; their keys follow their contents, so nothing is dropped.
	out := &chunker{o: o, b: b, lane: queue.Lane(n.Lane), buf: map[string][]pipeline.DeliveryDevice{}, next: map[string]int{}, unsent: map[string][]unsent{}, optedOut: optedOut}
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
	return nil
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
	// optedOut are subscribers who opted out of the notification's category.
	optedOut map[uuid.UUID]bool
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
		if c.optedOut[sub] {
			best := ids[0]
			if len(usable) > 0 {
				best = usable[0]
			}
			if err := c.record(ctx, best.Provider, unsent{d: pipeline.DeliveryDevice{ID: best.ID, SubscriberID: sub}, status: "skipped", class: "preference"}); err != nil {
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

// recordUnsent records phones nobody sends to: failed (no_provider) when no worker
// sends for their providers, skipped (preference) when the subscriber opted out. A batch
// delivered twice records them twice; that is a count, not a send.
func (c *chunker) recordUnsent(ctx context.Context) error {
	for provider, devs := range c.unsent {
		if len(devs) == 0 {
			continue
		}
		p := db.InsertDeliveriesParams{EnvID: c.b.EnvID, NotificationID: c.b.NotificationID, Batch: int32(c.b.Seq), Provider: provider} //nolint:gosec // small
		for _, u := range devs {
			p.Ids = append(p.Ids, uuid.Must(uuid.NewV7()))
			p.SubscriberIds = append(p.SubscriberIds, u.d.SubscriberID)
			p.DeviceIds = append(p.DeviceIds, u.d.ID)
			p.Statuses = append(p.Statuses, u.status)
			p.ErrorClasses = append(p.ErrorClasses, u.class)
			p.ProviderMessageIds = append(p.ProviderMessageIds, "")
			p.Attempts = append(p.Attempts, 0)
		}
		if err := c.o.Store.InEnv(ctx, c.b.EnvID, func(q *db.Queries) error { return q.InsertDeliveries(ctx, p) }); err != nil {
			return err
		}
		c.unsent[provider] = nil
	}
	return nil
}

// load resolves a batch's subscribers: the notification's list, or an id range.
func load(ctx context.Context, q *db.Queries, b pipeline.BatchJob, n db.Notification) ([]subscriber, error) {
	var out []subscriber
	add := func(id uuid.UUID, locale *string) {
		s := subscriber{id: id}
		if locale != nil {
			s.locale = *locale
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
			add(r.ID, r.Locale)
		}
		return out, err
	}
	rows, err := q.ListSubscribersInRange(ctx, db.ListSubscribersInRangeParams{EnvID: b.EnvID, After: b.After, Through: b.Through})
	for _, r := range rows {
		add(r.ID, r.Locale)
	}
	return out, err
}
