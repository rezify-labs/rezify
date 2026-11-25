// Package deliver runs the worker role's provider step (spec 5.5): it takes delivery
// jobs from each provider's queue and sends them.
//
// For each job it checks the notification is still deliverable, reads the tokens the
// job may use (active devices still owned by the subscriber the job names, so a phone
// that changed hands never gets the previous user's message), deduplicates per device,
// sends with bounded concurrency, deactivates tokens the provider says are gone, queues
// devices to retry as a new job with a delay, and records every final outcome in one
// statement.
package deliver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Options configures the provider workers. Zero values take the defaults shown.
type Options struct {
	Store     *store.Store
	Queue     queue.Driver
	Log       *slog.Logger
	Keys      *secrets.KeyRing            // opens provider credentials
	Factories map[string]provider.Factory // the providers this worker sends for
	Dedupe    Deduper

	Concurrency     int           // 8 jobs at once per provider
	SendConcurrency int           // 32 sends at once per job
	Visibility      time.Duration // 5m per job
	MaxAttempts     int           // 5 sends per device before giving up
	InFlight        time.Duration // 2m: how long a claimed device waits for its send
	DedupeFor       time.Duration // 24h: how long a sent device is remembered
	SenderTTL       time.Duration // 1m: how long a credential's sender is reused
	Backoff         func(attempt int) time.Duration
}

func (o *Options) defaults() {
	if o.Concurrency < 1 {
		o.Concurrency = 8
	}
	if o.SendConcurrency < 1 {
		o.SendConcurrency = 32
	}
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.Visibility, 5*time.Minute)
	set(&o.InFlight, 2*time.Minute)
	set(&o.DedupeFor, 24*time.Hour)
	set(&o.SenderTTL, time.Minute)
	if o.MaxAttempts < 1 {
		o.MaxAttempts = 5
	}
	if o.Backoff == nil {
		o.Backoff = queue.DefaultBackoff
	}
}

// Run consumes every configured provider's queue until ctx ends.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	w := newWorker(o)
	errs := make(chan error, len(o.Factories))
	for name := range o.Factories {
		go func() {
			errs <- o.Queue.Consume(ctx, queue.ConsumeOptions{
				Queue: pipeline.DeliveryQueue(name), Concurrency: o.Concurrency, VisibilityTimeout: o.Visibility,
			}, w.handle)
		}()
	}
	var first error
	for range o.Factories {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Handler returns the job handler, for tests and custom consumers.
func Handler(o Options) queue.Handler {
	o.defaults()
	return newWorker(o).handle
}

type worker struct {
	o       Options
	mu      sync.Mutex
	senders map[string]cachedSender // env/provider
	warned  atomic.Int64            // unix seconds of the last missing-credential warning
}

type cachedSender struct {
	s       provider.Sender
	missing bool
	until   time.Time
}

func newWorker(o Options) *worker { return &worker{o: o, senders: map[string]cachedSender{}} }

// sender returns the env's sender for a provider, or nil when no credential is stored.
func (w *worker) sender(ctx context.Context, env uuid.UUID, name string) (provider.Sender, error) {
	k := env.String() + "/" + name
	w.mu.Lock()
	c, ok := w.senders[k]
	w.mu.Unlock()
	if ok && time.Now().Before(c.until) {
		return c.s, nil
	}
	cred, err := credentials.New(w.o.Store, w.o.Keys).Load(ctx, env, name)
	c = cachedSender{until: time.Now().Add(w.o.SenderTTL)}
	switch {
	case errors.Is(err, credentials.ErrNotFound):
		c.missing = true
	case err != nil:
		return nil, err
	default:
		if c.s, err = w.o.Factories[name](cred); err != nil {
			return nil, err
		}
	}
	w.mu.Lock()
	w.senders[k] = c
	w.mu.Unlock()
	return c.s, nil
}

// outcome is one device's final result.
type outcome struct {
	d       pipeline.DeliveryDevice
	status  string // sent, invalid, failed
	class   string // for failed
	message string
}

func (w *worker) handle(ctx context.Context, job queue.Job) error {
	j, err := pipeline.DecodeDelivery(job.Payload)
	if err != nil {
		return queue.Permanent(err)
	}
	if w.o.Factories[j.Provider] == nil {
		return queue.Permanent(errors.New("deliver: no sender for this provider"))
	}
	log := w.o.Log.With("notification", j.NotificationID, "env", j.EnvID, "provider", j.Provider, "batch", j.Seq)

	var n db.Notification
	targets := map[uuid.UUID]db.ListDeliveryTargetsRow{}
	err = w.o.Store.InEnv(ctx, j.EnvID, func(q *db.Queries) error {
		var err error
		if n, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: j.EnvID, ID: j.NotificationID, CreatedAt: j.CreatedAt}); err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(j.Devices))
		for i, d := range j.Devices {
			ids[i] = d.ID
		}
		rows, err := q.ListDeliveryTargets(ctx, db.ListDeliveryTargetsParams{EnvID: j.EnvID, DeviceIds: ids})
		for _, r := range rows {
			targets[r.ID] = r
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the notification is gone
	}
	if err != nil {
		return err
	}
	if n.Status == "cancelled" || n.Status == "failed" {
		return nil
	}
	var content pipeline.Content
	if err := json.Unmarshal(n.Content, &content); err != nil {
		return queue.Permanent(err)
	}
	// Only devices still active and still owned by the subscriber the job names.
	devices := make([]pipeline.DeliveryDevice, 0, len(j.Devices))
	for _, d := range j.Devices {
		t, ok := targets[d.ID]
		if ok && t.SubscriberID != nil && *t.SubscriberID == d.SubscriberID {
			devices = append(devices, d)
		}
	}
	if len(devices) == 0 {
		return nil
	}
	s, err := w.sender(ctx, j.EnvID, j.Provider)
	if err != nil {
		return err
	}
	var outcomes []outcome
	var retry []pipeline.DeliveryDevice
	var wait time.Duration
	if s == nil {
		if now := time.Now().Unix(); w.warned.Load()+60 <= now && w.warned.Swap(now)+60 <= now {
			log.Warn("deliver: no credential for this provider; failing its deliveries")
		}
		for _, d := range devices {
			outcomes = append(outcomes, outcome{d: d, status: "failed", class: "no_credential"})
		}
	} else {
		outcomes, retry, wait = w.send(ctx, log, j, n, content, s, devices, targets)
	}

	if len(retry) > 0 {
		next := j.Attempt + 1
		if next >= w.o.MaxAttempts {
			for _, d := range retry {
				outcomes = append(outcomes, outcome{d: d, status: "failed", class: "retry_exhausted"})
			}
		} else {
			r := j
			r.Devices, r.Attempt = retry, next
			delay := max(wait, w.o.Backoff(next))
			payload, _ := json.Marshal(r)
			if _, err := w.o.Queue.Enqueue(ctx, queue.Message{
				Queue: job.Queue, Lane: job.Lane, Kind: pipeline.KindDeliver, Payload: payload, Delay: delay,
			}); err != nil {
				return err // the whole job is retried; devices already sent are deduplicated
			}
		}
	}
	w.record(ctx, log, j, outcomes)
	return nil
}

// send sends to every device, at most SendConcurrency at once.
func (w *worker) send(ctx context.Context, log *slog.Logger, j pipeline.DeliveryJob, n db.Notification, content pipeline.Content,
	s provider.Sender, devices []pipeline.DeliveryDevice, targets map[uuid.UUID]db.ListDeliveryTargetsRow,
) ([]outcome, []pipeline.DeliveryDevice, time.Duration) {
	var mu sync.Mutex
	var outcomes []outcome
	var retry []pipeline.DeliveryDevice
	var wait time.Duration
	sem := make(chan struct{}, w.o.SendConcurrency)
	var wg sync.WaitGroup
	for _, d := range devices {
		key := j.NotificationID.String() + ":" + d.ID.String()
		claimed, err := w.o.Dedupe.Claim(ctx, key, w.o.InFlight)
		if err != nil {
			mu.Lock()
			retry = append(retry, d) // dedupe unavailable: try later rather than risk a duplicate
			mu.Unlock()
			continue
		}
		if !claimed {
			continue // sent already, or being sent by another job
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			t := targets[d.ID]
			r := s.Send(ctx, provider.Target{Token: t.Token, Platform: t.Platform, Transactional: n.Lane == "transactional"}, content.For(d.Message))
			o := outcome{d: d}
			switch r.Class {
			case provider.Sent:
				o.status, o.message = "sent", r.MessageID
			case provider.Invalid:
				o.status = "invalid"
				w.deactivate(ctx, log, j.EnvID, d.ID, t.Token)
			case provider.Retryable:
				_ = w.o.Dedupe.Release(ctx, key)
				mu.Lock()
				retry = append(retry, d)
				wait = max(wait, r.RetryAfter)
				mu.Unlock()
				return
			default:
				o.status, o.class = "failed", r.Class.String()
				if r.Class == provider.Credential {
					log.Error("deliver: the provider refused this environment's credential", "detail", r.Detail)
				}
			}
			_ = w.o.Dedupe.Confirm(ctx, key, w.o.DedupeFor)
			mu.Lock()
			outcomes = append(outcomes, o)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return outcomes, retry, wait
}

func (w *worker) deactivate(ctx context.Context, log *slog.Logger, env, id uuid.UUID, token string) {
	if err := w.o.Store.InEnv(ctx, env, func(q *db.Queries) error {
		return q.DeactivateDeviceByID(ctx, db.DeactivateDeviceByIDParams{EnvID: env, ID: id, Token: token})
	}); err != nil {
		log.Warn("deliver: could not deactivate a token the provider rejected", "err", err)
	}
}

// record writes every final outcome of a job in one statement. The sends have happened
// by now, so a failure here is logged rather than retried: a retry would only be
// deduplicated away, and must not send again.
func (w *worker) record(ctx context.Context, log *slog.Logger, j pipeline.DeliveryJob, outs []outcome) {
	if len(outs) == 0 {
		return
	}
	p := db.InsertDeliveriesParams{EnvID: j.EnvID, NotificationID: j.NotificationID, Batch: int32(j.Seq), Provider: j.Provider} //nolint:gosec // batch numbers stay small
	for _, o := range outs {
		p.Ids = append(p.Ids, uuid.Must(uuid.NewV7()))
		p.SubscriberIds = append(p.SubscriberIds, o.d.SubscriberID)
		p.DeviceIds = append(p.DeviceIds, o.d.ID)
		p.Statuses = append(p.Statuses, o.status)
		p.ErrorClasses = append(p.ErrorClasses, o.class)
		p.ProviderMessageIds = append(p.ProviderMessageIds, o.message)
		p.Attempts = append(p.Attempts, int32(j.Attempt+1)) //nolint:gosec // small
	}
	bg := context.WithoutCancel(ctx)
	if err := w.o.Store.InEnv(bg, j.EnvID, func(q *db.Queries) error { return q.InsertDeliveries(bg, p) }); err != nil {
		log.Error("deliver: could not record outcomes", "count", len(outs), "err", err)
	}
}
