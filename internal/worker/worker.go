// Package worker runs the worker role's batch step (spec 5.4): it takes one batch of a
// notification's audience, loads its subscribers and their active devices with one query
// each, resolves the message for each subscriber's locale, and queues delivery jobs on
// each provider's own queue in chunks. Provider workers (1.7) send them.
//
// Batches arrive at least once, and a resumed planner can queue a batch twice; the same
// batch always produces the same chunks under the same unique keys, and provider workers
// deduplicate per device (spec 5.5).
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

func expand(ctx context.Context, o Options, b pipeline.BatchJob) error {
	log := o.Log.With("notification", b.NotificationID, "env", b.EnvID, "batch", b.Seq)
	var n db.Notification
	var subs []subscriber
	var devices []db.Device
	err := o.Store.InEnv(ctx, b.EnvID, func(q *db.Queries) error {
		var err error
		if n, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: b.EnvID, ID: b.NotificationID, CreatedAt: b.CreatedAt}); err != nil {
			return err
		}
		if n.Status == "cancelled" || n.Status == "failed" {
			return nil
		}
		if subs, err = load(ctx, q, b, n); err != nil {
			return err
		}
		if len(subs) == 0 {
			return nil
		}
		ids := make([]uuid.UUID, len(subs))
		for i, s := range subs {
			ids[i] = s.id
		}
		devices, err = q.ListActiveDevicesForSubscribers(ctx, db.ListActiveDevicesForSubscribersParams{EnvID: b.EnvID, SubscriberIds: ids})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		log.Warn("worker: batch for a notification that does not exist")
		return nil
	}
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		return nil
	}
	var content pipeline.Content
	if err := json.Unmarshal(n.Content, &content); err != nil {
		log.Error("worker: notification content cannot be read")
		return queue.Permanent(err)
	}
	locales := make(map[uuid.UUID]string, len(subs))
	for _, s := range subs {
		locales[s.id] = s.locale
	}
	// Devices come ordered by subscriber and id, so a batch delivered twice produces the
	// same chunks under the same unique keys.
	byProvider := map[string][]pipeline.DeliveryDevice{}
	messages := map[string]map[string]pipeline.Message{}
	for _, d := range devices {
		if d.SubscriberID == nil || !slices.Contains(pipeline.Providers, d.Provider) {
			continue
		}
		key := content.MessageKey(locales[*d.SubscriberID])
		byProvider[d.Provider] = append(byProvider[d.Provider], pipeline.DeliveryDevice{ID: d.ID, SubscriberID: *d.SubscriberID, Message: key})
		if messages[d.Provider] == nil {
			messages[d.Provider] = map[string]pipeline.Message{}
		}
		messages[d.Provider][key] = content.For(key)
	}
	jobs := 0
	for _, provider := range pipeline.Providers {
		devs := byProvider[provider]
		for chunk := 0; chunk*o.ChunkSize < len(devs); chunk++ {
			part := devs[chunk*o.ChunkSize : min((chunk+1)*o.ChunkSize, len(devs))]
			used := map[string]pipeline.Message{}
			for _, d := range part {
				used[d.Message] = messages[provider][d.Message]
			}
			if err := pipeline.EnqueueDelivery(ctx, o.Queue, pipeline.DeliveryJob{
				NotificationID: b.NotificationID, EnvID: b.EnvID, CreatedAt: b.CreatedAt, Seq: b.Seq, Chunk: chunk,
				Provider: provider, Messages: used, Devices: part,
			}, queue.Lane(n.Lane)); err != nil {
				return err // the batch is retried; chunks already queued are not queued twice
			}
			jobs++
		}
	}
	log.Debug("worker: batch expanded", "subscribers", len(subs), "devices", len(devices), "jobs", jobs)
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
	if b.List {
		var aud pipeline.Audience
		if err := json.Unmarshal(n.Audience, &aud); err != nil {
			return nil, queue.Permanent(err)
		}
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
