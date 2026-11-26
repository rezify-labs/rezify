// Package scheduler runs the scheduler role (spec 4, 5.1, 8): background work that must
// happen once per install, on whichever instance holds leadership:
//   - the outbox sweeper queues the jobs the API could not: plan jobs, and lists' batches;
//   - the stalled-plan sweeper re-queues notifications nobody is planning (a planner
//     paused for backpressure, died, or its job was dead-lettered), and gives up on
//     those it could not plan for a week;
//   - upkeep keeps notification and delivery partitions ahead, drops delivery days past
//     retention, and prunes expired idempotency keys.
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

// LeaseName is the leader lease the scheduler instances compete for.
const LeaseName = "scheduler"

// Options configures the scheduler. Zero values take the defaults shown.
type Options struct {
	Store *store.Store
	Queue queue.Driver
	Log   *slog.Logger

	SweepEvery         time.Duration // 2s: how often the outbox is swept
	OutboxGrace        time.Duration // 10s: how long the API has to queue a plan job itself
	MaintainEvery      time.Duration // 1h: partitions and idempotency keys
	IdempotencyTTL     time.Duration // 24h: how long idempotency keys are honoured
	RetryLeadEvery     time.Duration // 5s: how often a follower tries to become leader
	LeaseTTL           time.Duration // 15s: how long leadership outlives a silent leader
	StalledEvery       time.Duration // 30s: how often stalled plans are looked for
	PlanGrace          time.Duration // 1m: how old an unplanned notification must be to count as stalled
	GiveUpAfter        time.Duration // 7 days: an unplanned notification older than this is marked failed
	DeliveryRetention  time.Duration // 30 days of delivery rows are kept
	NotificationMonths int           // 13: months of notifications kept, besides the current one
	Now                func() time.Time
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
	set(&o.LeaseTTL, 15*time.Second)
	set(&o.StalledEvery, 30*time.Second)
	set(&o.PlanGrace, time.Minute)
	set(&o.GiveUpAfter, 7*24*time.Hour)
	set(&o.DeliveryRetention, 30*24*time.Hour)
	if o.NotificationMonths <= 0 {
		o.NotificationMonths = 13
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Run takes part in leader election until ctx ends; while leader it does the work.
// Leadership is a lease renewed before every task, so a leader that stalls longer than
// the TTL is replaced; the tasks are idempotent, so a brief overlap does no harm.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	lease := o.Store.NewLease(LeaseName, o.LeaseTTL)
	for {
		ok, err := lease.Acquire(ctx)
		if err != nil && ctx.Err() == nil {
			o.Log.Warn("scheduler: leader election failed", "err", err)
		}
		if ok {
			o.Log.Info("scheduler: leading")
			leadUntilLost(ctx, o, lease)
			if err := lease.Release(context.WithoutCancel(ctx)); err != nil {
				o.Log.Warn("scheduler: releasing leadership failed; it expires by itself", "err", err)
			}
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
func leadUntilLost(ctx context.Context, o Options, lease *store.Lease) {
	sweep := time.NewTicker(o.SweepEvery)
	defer sweep.Stop()
	maintain := time.NewTicker(o.MaintainEvery)
	defer maintain.Stop()
	stalled := time.NewTicker(o.StalledEvery)
	defer stalled.Stop()
	work := func(f func(context.Context, Options) error, name string) bool {
		if held, err := lease.Acquire(ctx); err != nil || !held { // renew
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
		case <-stalled.C:
			if !work(func(ctx context.Context, o Options) error { _, err := SweepStalled(ctx, o); return err }, "stalled-plan sweep") {
				return
			}
		}
	}
}

const sweepBatch = 500

// Sweep queues the job of every outbox row older than the grace (a plan job, or a list's
// batch) and removes the row, returning how many it queued. It stops at the first queue error and leaves the
// remaining rows for the next sweep. No transaction stays open while the queue is
// called: rows are read, queued, then deleted one by one. A row queued twice (two
// sweepers during a leader change, or a delete that failed) is harmless: the planner
// claims each notification once, and the provider workers send each device once.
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
	var rows []db.Outbox
	if err := o.Store.Admin(ctx, func(q *db.Queries) error {
		var err error
		rows, err = q.ListStaleOutbox(ctx, db.ListStaleOutboxParams{OlderThanSeconds: o.OutboxGrace.Seconds(), Limit: sweepBatch})
		return err
	}); err != nil {
		return 0, false, err
	}
	n := 0
	defer func() {
		if n > 0 {
			o.Log.Info("scheduler: queued jobs from the outbox", "count", n)
		}
	}()
	for _, r := range rows {
		job := pipeline.OutboxJob(r.NotificationID, r.EnvID, r.NotificationCreatedAt, r.Kind)
		if err := job.Enqueue(ctx, o.Queue, queue.Lane(r.Lane)); err != nil {
			return n, false, err // the rest wait for the next sweep
		}
		if err := o.Store.Admin(ctx, func(q *db.Queries) error { return q.DeleteOutbox(ctx, r.NotificationID) }); err != nil {
			return n, false, err
		}
		n++
	}
	return n, len(rows) == sweepBatch, nil
}

// Maintain keeps notification and delivery partitions ahead of time, drops those past
// retention, deletes dashboard sessions expired a day ago, and prunes idempotency keys
// older than the TTL.
func Maintain(ctx context.Context, o Options) error {
	o.defaults()
	// Each step in its own transaction: a step that times out on a lock (dropping a day
	// waits for readers of deliveries) must not undo or skip the others.
	step := func(f func(q *db.Queries) error) error { return o.Store.Admin(ctx, f) }
	errs := []error{
		step(func(q *db.Queries) error {
			_, err := q.EnsureNotificationPartitions(ctx, store.PartitionMonthsAhead)
			return err
		}),
		step(func(q *db.Queries) error {
			_, err := q.EnsureDeliveryPartitions(ctx, store.PartitionDaysAhead)
			return err
		}),
		step(func(q *db.Queries) error {
			_, err := q.DropOldDeliveryPartitions(ctx, int32(o.DeliveryRetention.Hours()/24)) //nolint:gosec // days
			return err
		}),
		step(func(q *db.Queries) error {
			_, err := q.DropOldNotificationPartitions(ctx, int32(o.NotificationMonths)) //nolint:gosec // months
			return err
		}),
		step(func(q *db.Queries) error {
			_, err := q.DeleteOldSessions(ctx) // at most 1,000 an hour; enough for dashboard sign-ins
			return err
		}),
	}
	var envs []uuid.UUID
	if err := step(func(q *db.Queries) error {
		var err error
		envs, err = q.ListEnvironmentIDs(ctx)
		return err
	}); err != nil {
		return errors.Join(append(errs, err)...)
	}
	before := o.Now().Add(-o.IdempotencyTTL)
	for _, env := range envs {
		errs = append(errs, o.Store.InEnv(ctx, env, func(q *db.Queries) error {
			_, err := q.PruneIdempotencyKeys(ctx, db.PruneIdempotencyKeysParams{EnvID: env, Before: before})
			return err
		}))
	}
	return errors.Join(errs...)
}

const stalledBatch = 500

// SweepStalled re-queues the plan job of every notification that should be planning but
// is not, and marks failed those older than GiveUpAfter. It returns how many it queued.
// Re-queueing a notification whose job is still pending is harmless: plan jobs are
// unique while pending, and planning is claimed.
func SweepStalled(ctx context.Context, o Options) (int, error) {
	o.defaults()
	var envs []uuid.UUID
	if err := o.Store.Admin(ctx, func(q *db.Queries) error {
		var err error
		envs, err = q.ListEnvironmentIDs(ctx)
		return err
	}); err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, env := range envs {
		var rows []db.ListStalledPlansRow
		var failed int64
		if err := o.Store.InEnv(ctx, env, func(q *db.Queries) error {
			var err error
			if failed, err = q.FailAbandonedPlans(ctx, db.FailAbandonedPlansParams{EnvID: env, GiveUpSeconds: o.GiveUpAfter.Seconds()}); err != nil {
				return err
			}
			rows, err = q.ListStalledPlans(ctx, db.ListStalledPlansParams{
				EnvID: env, GraceSeconds: o.PlanGrace.Seconds(), GiveUpSeconds: o.GiveUpAfter.Seconds(), MaxRows: stalledBatch,
			})
			return err
		}); err != nil {
			errs = append(errs, err)
			continue
		}
		if failed > 0 {
			o.Log.Error("scheduler: gave up on notifications that could not be planned", "env", env, "count", failed)
		}
		for _, r := range rows {
			job := pipeline.PlanJob{NotificationID: r.ID, EnvID: env, CreatedAt: r.CreatedAt}
			if err := pipeline.EnqueuePlan(ctx, o.Queue, job, queue.Lane(r.Lane)); err != nil {
				return total, errors.Join(append(errs, err)...) // the queue is down: try again next sweep
			}
			total++
		}
	}
	if total > 0 {
		o.Log.Info("scheduler: re-queued stalled plans", "count", total)
	}
	return total, errors.Join(errs...)
}
