// Package worker runs the worker role's batch step (spec 5.4): it takes one batch of a
// notification's audience, loads its subscribers and their active devices with one query
// each, resolves the message for each subscriber's locale, and queues delivery jobs on
// each provider's own queue in chunks. Provider workers (1.7) send them.
//
// Batches arrive at least once, and a resumed planner can queue a batch twice. Delivery
// jobs are keyed by the devices they hold, so a repeat never drops a device; it may send
// one twice, which the provider workers' per-device dedupe (spec 5.5) absorbs.
//
// Not yet: preferences, quiet hours and frequency caps (spec 5.4 steps 1-3) arrive with
// their tables, and so does routing a phone with several push identities (FCM and HMS)
// to its primary one (step 5); until then each identity is sent to.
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

	Concurrency int           // 8 batches at once
	Visibility  time.Duration // 5m per batch
	ChunkSize   int           // pipeline.MaxDevicesPerDelivery devices per delivery job
}

func (o *Options) defaults() {
	if o.Concurrency < 1 {
		o.Concurrency = 8
	}
	if o.Visibility <= 0 {
		o.Visibility = 5 * time.Minute
	}
	if o.ChunkSize < 1 || o.ChunkSize > pipeline.MaxDevicesPerDelivery {
		o.ChunkSize = pipeline.MaxDevicesPerDelivery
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
	// Devices are read a page at a time without their tokens, and each provider's chunk
	// is queued as soon as it is full, so memory stays bounded however many devices a
	// subscriber has. A retry after a failure may find the devices changed and cut
	// different chunks; their keys follow their contents, so nothing is dropped.
	out := &chunker{o: o, b: b, lane: queue.Lane(n.Lane), buf: map[string][]pipeline.DeliveryDevice{}, next: map[string]int{}}
	afterSub, afterID := uuid.Nil, uuid.Nil
	devices := 0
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
		for _, d := range page {
			if d.SubscriberID == nil || !slices.Contains(pipeline.Providers, d.Provider) {
				continue
			}
			devices++
			if err := out.add(ctx, d.Provider, pipeline.DeliveryDevice{ID: d.ID, SubscriberID: *d.SubscriberID, Message: keys[*d.SubscriberID]}); err != nil {
				return err
			}
		}
		if len(page) < devicePage {
			break
		}
		last := page[len(page)-1]
		afterSub, afterID = *last.SubscriberID, last.ID
	}
	if err := out.flush(ctx); err != nil {
		return err
	}
	log.Debug("worker: batch expanded", "subscribers", len(subs), "devices", devices, "jobs", out.jobs)
	return nil
}

// chunker collects devices per provider and queues a delivery job whenever a provider's
// chunk is full.
type chunker struct {
	o    Options
	b    pipeline.BatchJob
	lane queue.Lane
	buf  map[string][]pipeline.DeliveryDevice
	next map[string]int
	jobs int
}

func (c *chunker) add(ctx context.Context, provider string, d pipeline.DeliveryDevice) error {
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
