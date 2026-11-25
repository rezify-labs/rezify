// Package scheduler runs the scheduler role (spec 4, 5.1, 8): background work that must
// happen once per install, on whichever instance holds leadership. For now that is the
// outbox sweeper, which queues plan jobs the API could not, and upkeep: notification
// partitions ahead of time, and expired idempotency keys.
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// LockKey is the advisory lock that elects the leader. Positive, as Store.Alive requires.
const LockKey int64 = 0x72657a6966790001 // "rezify" + 1

// Options configures the scheduler. Zero values take the defaults shown.
type Options struct {
	Store *store.Store
	Queue queue.Driver
	Log   *slog.Logger

	SweepEvery     time.Duration // 2s: how often the outbox is swept
	OutboxGrace    time.Duration // 10s: how long the API has to queue a plan job itself
	MaintainEvery  time.Duration // 1h: partitions and idempotency keys
	IdempotencyTTL time.Duration // 24h: how long idempotency keys are honoured
	RetryLeadEvery time.Duration // 5s: how often a follower tries to become leader
	Now            func() time.Time
}

func (o *Options) defaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.SweepEvery, 2*time.Second)
	set(&o.OutboxGrace, 10*time.Second)
	set(&o.MaintainEvery, time.Hour)
	set(&o.IdempotencyTTL, 24*time.Hour)
	set(&o.RetryLeadEvery, 5*time.Second)
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Run takes part in leader election until ctx ends; while leader it does the work.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	for {
		lead, ok, err := o.Store.TryLead(ctx, LockKey)
		if err != nil && ctx.Err() == nil {
			o.Log.Warn("scheduler: leader election failed", "err", err)
		}
		if ok {
			o.Log.Info("scheduler: leading")
			leadUntilLost(ctx, o, lead)
			lead.Release(context.WithoutCancel(ctx))
			o.Log.Info("scheduler: no longer leading")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(o.RetryLeadEvery):
		}
	}
}

// leadUntilLost does the leader's work until ctx ends or leadership is lost.
func leadUntilLost(ctx context.Context, o Options, lead *store.Leadership) {
	sweep := time.NewTicker(o.SweepEvery)
	defer sweep.Stop()
	maintain := time.NewTicker(o.MaintainEvery)
	defer maintain.Stop()
	work := func(f func(context.Context, Options) error, name string) bool {
		if !lead.Alive(ctx) {
			return false
		}
		if err := f(ctx, o); err != nil && ctx.Err() == nil {
			o.Log.Warn("scheduler: "+name+" failed", "err", err)
		}
		return true
	}
	if !work(Maintain, "maintenance") {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			if !work(func(ctx context.Context, o Options) error { _, err := Sweep(ctx, o); return err }, "outbox sweep") {
				return
			}
		case <-maintain.C:
			if !work(Maintain, "maintenance") {
				return
			}
		}
	}
}

const sweepBatch = 500

// Sweep queues the plan job of every outbox row older than the grace and removes the
// row, returning how many it queued. It stops at the first queue error and leaves the
// remaining rows for the next sweep.
func Sweep(ctx context.Context, o Options) (int, error) {
	o.defaults()
	total := 0
	for {
		n, more, err := sweepOnce(ctx, o)
		total += n
		if err != nil || !more {
			return total, err
		}
	}
}

func sweepOnce(ctx context.Context, o Options) (int, bool, error) {
	n, more := 0, false
	err := o.Store.Admin(ctx, func(q *db.Queries) error {
		rows, err := q.ListStaleOutbox(ctx, db.ListStaleOutboxParams{OlderThanSeconds: o.OutboxGrace.Seconds(), Limit: sweepBatch})
		if err != nil {
			return err
		}
		more = len(rows) == sweepBatch
		for _, r := range rows {
			job := pipeline.PlanJob{NotificationID: r.NotificationID, EnvID: r.EnvID, CreatedAt: r.NotificationCreatedAt}
			if err := pipeline.EnqueuePlan(ctx, o.Queue, job, queue.Lane(r.Lane)); err != nil {
				more = false
				if n > 0 {
					return nil // commit the rows already queued; the rest wait
				}
				return err
			}
			if err := q.DeleteOutbox(ctx, r.NotificationID); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	if n > 0 {
		o.Log.Info("scheduler: queued plan jobs from the outbox", "count", n)
	}
	return n, more, nil
}

// Maintain keeps notification partitions ahead of time and prunes idempotency keys
// older than the TTL.
func Maintain(ctx context.Context, o Options) error {
	o.defaults()
	var envs []uuid.UUID
	err := o.Store.Admin(ctx, func(q *db.Queries) error {
		if _, err := q.EnsureNotificationPartitions(ctx, store.PartitionMonthsAhead); err != nil {
			return err
		}
		var err error
		envs, err = q.ListEnvironmentIDs(ctx)
		return err
	})
	if err != nil {
		return err
	}
	before := o.Now().Add(-o.IdempotencyTTL)
	var errs []error
	for _, env := range envs {
		errs = append(errs, o.Store.InEnv(ctx, env, func(q *db.Queries) error {
			_, err := q.PruneIdempotencyKeys(ctx, db.PruneIdempotencyKeysParams{EnvID: env, Before: before})
			return err
		}))
	}
	return errors.Join(errs...)
}
