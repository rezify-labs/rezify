// Package planner runs the planner role (spec 5.3): it turns an accepted notification
// into batch jobs of at most 1,000 subscribers each.
//
// Planning is claimed with a lease, so a notification is never fanned out twice even
// though plan jobs can arrive twice, and it is resumable: progress is saved after every
// batch, so a planner that dies is replaced and the next one carries on from there.
// While the batch queue is deeper than a limit, the planner waits (backpressure), so
// one huge send cannot fill Redis.
package planner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Options configures the planner. Zero values take the defaults shown.
type Options struct {
	Store *store.Store
	Queue queue.Driver
	Log   *slog.Logger

	ID            uuid.UUID     // this planner; random if zero
	BatchSize     int           // 1000 subscribers per batch
	MaxBatchDepth int64         // 10,000: wait while the batch queue holds more
	Lease         time.Duration // 2m: how long a silent planner keeps a notification
	PauseBefore   time.Duration // 30s: hand the job back this long before its deadline
	Concurrency   int           // 4 plan jobs at once
	Visibility    time.Duration // 10m: how long one delivery of a plan job may run
	MaxAttempts   int           // 50: backpressure pauses count as attempts
}

func (o *Options) defaults() {
	if o.ID == uuid.Nil {
		o.ID = uuid.New()
	}
	if o.BatchSize < 1 {
		o.BatchSize = 1000
	}
	if o.MaxBatchDepth < 1 {
		o.MaxBatchDepth = 10_000
	}
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.Lease, 2*time.Minute)
	set(&o.PauseBefore, 30*time.Second)
	set(&o.Visibility, 10*time.Minute)
	if o.Concurrency < 1 {
		o.Concurrency = 4
	}
	if o.MaxAttempts < 1 {
		o.MaxAttempts = 50
	}
}

// Run consumes plan jobs until ctx ends.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	return o.Queue.Consume(ctx, queue.ConsumeOptions{
		Queue: pipeline.QueuePlan, Concurrency: o.Concurrency, MaxAttempts: o.MaxAttempts, VisibilityTimeout: o.Visibility,
	}, Handler(o))
}

// errLeaseLost ends planning quietly: another planner holds the notification now.
var errLeaseLost = errors.New("planner: lease lost")

// Handler plans one notification per job.
func Handler(o Options) queue.Handler {
	o.defaults()
	return func(ctx context.Context, job queue.Job) error {
		j, err := pipeline.DecodePlan(job.Payload)
		if err != nil {
			return queue.Permanent(err)
		}
		err = plan(ctx, o, j, job.Lane)
		if errors.Is(err, errLeaseLost) {
			return nil
		}
		return err
	}
}

func plan(ctx context.Context, o Options, j pipeline.PlanJob, lane queue.Lane) error {
	var n db.Notification
	err := o.Store.InEnv(ctx, j.EnvID, func(q *db.Queries) error {
		var err error
		n, err = q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{
			Planner: o.ID, LeaseSeconds: o.Lease.Seconds(), EnvID: j.EnvID, ID: j.NotificationID, CreatedAt: j.CreatedAt,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // planned already, cancelled, or another planner is at work
	}
	if err != nil {
		return err
	}
	var aud pipeline.Audience
	if err := json.Unmarshal(n.Audience, &aud); err != nil {
		return queue.Permanent(err)
	}
	p := &run{o: o, j: j, lane: queue.Lane(n.Lane), seq: int(n.PlanSeq), upper: n.PlanUpper}
	if n.PlanCursor != nil {
		p.cursor = *n.PlanCursor
	}
	if !aud.All {
		if p.seq == 0 {
			if err := p.emit(ctx, pipeline.BatchJob{List: true}); err != nil {
				return err
			}
		}
		return p.finish(ctx)
	}
	if p.upper == nil {
		last, err := p.lastSubscriber(ctx)
		if err != nil {
			return err
		}
		if last == uuid.Nil {
			return p.finish(ctx) // nobody to send to
		}
		p.upper = &last
		if err := p.save(ctx); err != nil {
			return err
		}
	}
	for bytes.Compare(p.cursor[:], p.upper[:]) < 0 {
		if err := p.backpressure(ctx); err != nil {
			return err
		}
		through, err := p.boundary(ctx)
		if err != nil {
			return err
		}
		if err := p.emit(ctx, pipeline.BatchJob{After: p.cursor, Through: through}); err != nil {
			return err
		}
		p.cursor = through
		if err := p.save(ctx); err != nil {
			return err
		}
	}
	return p.finish(ctx)
}

type run struct {
	o      Options
	j      pipeline.PlanJob
	lane   queue.Lane
	seq    int
	cursor uuid.UUID
	upper  *uuid.UUID
}

func (p *run) lastSubscriber(ctx context.Context) (uuid.UUID, error) {
	var last uuid.UUID
	err := p.o.Store.InEnv(ctx, p.j.EnvID, func(q *db.Queries) error {
		var err error
		last, err = q.LastSubscriberID(ctx, p.j.EnvID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	return last, err
}

// boundary is where the next batch ends: BatchSize subscribers on, or the upper bound.
func (p *run) boundary(ctx context.Context) (uuid.UUID, error) {
	var b uuid.UUID
	err := p.o.Store.InEnv(ctx, p.j.EnvID, func(q *db.Queries) error {
		var err error
		b, err = q.BatchBoundary(ctx, db.BatchBoundaryParams{EnvID: p.j.EnvID, After: p.cursor, SizeMinusOne: int32(p.o.BatchSize - 1)}) //nolint:gosec // small
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && bytes.Compare(b[:], p.upper[:]) > 0 {
		return *p.upper, nil
	}
	return b, err
}

// emit queues the next batch under the next number.
func (p *run) emit(ctx context.Context, b pipeline.BatchJob) error {
	b.NotificationID, b.EnvID, b.CreatedAt, b.Seq = p.j.NotificationID, p.j.EnvID, p.j.CreatedAt, p.seq
	if err := pipeline.EnqueueBatch(ctx, p.o.Queue, b, p.lane); err != nil {
		return err
	}
	p.seq++
	if b.List {
		return p.save(ctx)
	}
	return nil
}

// pause lets the lease lapse and hands the job back to the queue for later.
func (p *run) pause(ctx context.Context) error {
	env, id, at := p.params()
	bg := context.WithoutCancel(ctx)
	if err := p.o.Store.InEnv(bg, env, func(q *db.Queries) error {
		return q.PausePlanning(bg, db.PausePlanningParams{EnvID: env, ID: id, CreatedAt: at, Planner: p.o.ID})
	}); err != nil {
		return err // the lease lapses by itself; the queue retries the job
	}
	return queue.RetryAfter(5 * time.Second)
}

func (p *run) params() (uuid.UUID, uuid.UUID, time.Time) {
	return p.j.EnvID, p.j.NotificationID, p.j.CreatedAt
}

// save records progress and renews the lease.
func (p *run) save(ctx context.Context) error {
	env, id, at := p.params()
	cursor := p.cursor
	var n int64
	err := p.o.Store.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		n, err = q.SavePlanProgress(ctx, db.SavePlanProgressParams{
			PlanCursor: &cursor, PlanUpper: p.upper, PlanSeq: int32(p.seq), LeaseSeconds: p.o.Lease.Seconds(), //nolint:gosec // batch numbers stay small
			EnvID: env, ID: id, CreatedAt: at, Planner: p.o.ID,
		})
		return err
	})
	if err == nil && n == 0 {
		return errLeaseLost
	}
	return err
}

func (p *run) finish(ctx context.Context) error {
	env, id, at := p.params()
	var n int64
	err := p.o.Store.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		n, err = q.FinishPlanning(ctx, db.FinishPlanningParams{EnvID: env, ID: id, CreatedAt: at, Planner: p.o.ID})
		return err
	})
	if err == nil && n == 0 {
		return errLeaseLost
	}
	if err == nil {
		p.o.Log.Info("planner: planned", "batches", p.seq)
	}
	return err
}

// backpressure waits while the batch queue is too deep, renewing the lease. Near the
// job's deadline it lets the lease lapse and hands the job back to the queue.
func (p *run) backpressure(ctx context.Context) error {
	for {
		depth, err := p.o.Queue.Depth(ctx, pipeline.QueueBatch)
		if err != nil {
			return err
		}
		if depth < p.o.MaxBatchDepth {
			return nil
		}
		wait := time.Second
		if dl, ok := ctx.Deadline(); ok {
			left := time.Until(dl) - p.o.PauseBefore
			if left <= 0 {
				return p.pause(ctx)
			}
			wait = min(wait, left) // wake in time to hand the job back
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if err := p.save(ctx); err != nil {
			return err
		}
	}
}
