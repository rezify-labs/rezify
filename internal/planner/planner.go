// Package planner runs the planner role (spec 5.3): it turns an accepted notification
// into batch jobs of at most 1,000 subscribers each.
//
// Each delivery of a plan job claims the notification with a lease under its own token,
// so a notification is never fanned out twice even though plan jobs can arrive twice.
// Planning is resumable: progress is saved after every batch, and the end of each batch
// is saved before the batch is queued, so a resumed planner queues the same range.
//
// A planner never waits inside a job. When the batch queue is too deep (backpressure),
// when its delivery nears its deadline, or when anything fails, it releases the lease
// at once. A failed delivery is retried by the queue; a paused one is picked up again by
// the scheduler, which re-queues every notification whose planning has stalled, so
// waiting costs neither a planner slot nor one of the job's attempts.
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

	BatchSize     int   // 1000 subscribers per batch
	MaxBatchDepth int64 // 10,000: pause while the batch queue holds more
	// MaxDeliveryDepth pauses while the provider queues together hold more delivery
	// jobs (20,000, up to 10M devices), so a slow provider holds back new broadcasts
	// instead of filling Redis.
	MaxDeliveryDepth int64
	Lease            time.Duration // 2m: how long a silent planner keeps a notification
	PauseBefore      time.Duration // 30s: pause this long before the delivery's deadline
	Concurrency      int           // 4 plan jobs at once
	Visibility       time.Duration // 10m: how long one delivery of a plan job may run
}

func (o *Options) defaults() {
	if o.BatchSize < 1 {
		o.BatchSize = 1000
	}
	if o.MaxBatchDepth < 1 {
		o.MaxBatchDepth = 10_000
	}
	if o.MaxDeliveryDepth < 1 {
		o.MaxDeliveryDepth = 20_000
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
}

// Run consumes plan jobs until ctx ends.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	return o.Queue.Consume(ctx, queue.ConsumeOptions{
		Queue: pipeline.QueuePlan, Concurrency: o.Concurrency, VisibilityTimeout: o.Visibility,
	}, Handler(o))
}

// errStop ends planning for now without failing the job: the lease was lost to another
// planner, or this one paused and the scheduler will hand the notification back.
var errStop = errors.New("planner: stopped")

// Handler plans one notification per job.
func Handler(o Options) queue.Handler {
	o.defaults()
	return func(ctx context.Context, job queue.Job) error {
		j, err := pipeline.DecodePlan(job.Payload)
		if err != nil {
			return queue.Permanent(err)
		}
		p := &run{o: o, j: j, token: uuid.New()}
		err = p.plan(ctx)
		switch {
		case errors.Is(err, errStop):
			return nil
		case err != nil && p.claimed:
			p.release(ctx) // let the retry, on any planner, resume at once
		}
		return err
	}
}

type run struct {
	o       Options
	j       pipeline.PlanJob
	token   uuid.UUID // this delivery's claim
	claimed bool
	lane    queue.Lane
	seq     int
	cursor  uuid.UUID
	upper   *uuid.UUID
	pending *uuid.UUID // the end of the batch being queued, saved before it is queued
}

func (p *run) log() *slog.Logger {
	return p.o.Log.With("notification", p.j.NotificationID, "env", p.j.EnvID)
}

func (p *run) plan(ctx context.Context) error {
	var n db.Notification
	err := p.o.Store.InEnv(ctx, p.j.EnvID, func(q *db.Queries) error {
		var err error
		n, err = q.ClaimForPlanning(ctx, db.ClaimForPlanningParams{
			Planner: p.token, LeaseSeconds: p.o.Lease.Seconds(), EnvID: p.j.EnvID, ID: p.j.NotificationID, CreatedAt: p.j.CreatedAt,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Planned already, failed, cancelled, or another delivery holds a live lease. If
		// that delivery dies, its lease lapses and the scheduler hands the notification back.
		p.log().Debug("planner: nothing to claim")
		return errStop
	}
	if err != nil {
		return err
	}
	p.claimed = true
	var aud pipeline.Audience
	if err := json.Unmarshal(n.Audience, &aud); err != nil {
		p.fail(ctx)
		return queue.Permanent(err)
	}
	p.lane, p.seq, p.upper, p.pending = queue.Lane(n.Lane), int(n.PlanSeq), n.PlanUpper, n.PlanPending
	if n.PlanCursor != nil {
		p.cursor = *n.PlanCursor
	}
	if !aud.All {
		// One batch, never held back: lists are small, and they carry one-time codes.
		if p.seq == 0 {
			if err := p.emit(ctx, pipeline.BatchJob{List: true}); err != nil {
				return err
			}
			if err := p.save(ctx); err != nil {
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
		if err := p.mayContinue(ctx); err != nil {
			return err
		}
		if p.pending == nil { // write ahead: a resumed planner reuses this exact range
			through, err := p.boundary(ctx)
			if err != nil {
				return err
			}
			p.pending = &through
			if err := p.save(ctx); err != nil {
				return err
			}
		}
		if err := p.emit(ctx, pipeline.BatchJob{After: p.cursor, Through: *p.pending}); err != nil {
			return err
		}
		p.cursor, p.pending = *p.pending, nil
		if err := p.save(ctx); err != nil {
			return err
		}
	}
	return p.finish(ctx)
}

// mayContinue pauses planning when the batch queue is too deep or this delivery is near
// its deadline. Pausing releases the lease; the scheduler re-queues the notification.
func (p *run) mayContinue(ctx context.Context) error {
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < p.o.PauseBefore {
		p.log().Info("planner: pausing before the job's deadline", "batches", p.seq)
		p.release(ctx)
		return errStop
	}
	depth, err := p.o.Queue.Depth(ctx, pipeline.QueueBatch)
	if err != nil {
		return err
	}
	if depth >= p.o.MaxBatchDepth {
		p.log().Info("planner: pausing, the batch queue is full", "depth", depth, "batches", p.seq)
		p.release(ctx)
		return errStop
	}
	var deliveries int64
	for _, prov := range pipeline.Providers {
		d, err := p.o.Queue.Depth(ctx, pipeline.DeliveryQueue(prov))
		if err != nil {
			return err
		}
		deliveries += d
	}
	if deliveries >= p.o.MaxDeliveryDepth {
		p.log().Info("planner: pausing, the provider queues are full", "depth", deliveries, "batches", p.seq)
		p.release(ctx)
		return errStop
	}
	return nil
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
	return nil
}

// save records progress and renews the lease; losing the lease stops this delivery.
func (p *run) save(ctx context.Context) error {
	cursor := p.cursor
	var n int64
	err := p.o.Store.InEnv(ctx, p.j.EnvID, func(q *db.Queries) error {
		var err error
		n, err = q.SavePlanProgress(ctx, db.SavePlanProgressParams{
			PlanCursor: &cursor, PlanUpper: p.upper, PlanPending: p.pending, PlanSeq: int32(p.seq), //nolint:gosec // batch numbers stay small
			LeaseSeconds: p.o.Lease.Seconds(), EnvID: p.j.EnvID, ID: p.j.NotificationID, CreatedAt: p.j.CreatedAt, Planner: p.token,
		})
		return err
	})
	if err == nil && n == 0 {
		p.claimed = false
		p.log().Warn("planner: lease lost to another planner")
		return errStop
	}
	return err
}

func (p *run) finish(ctx context.Context) error {
	var n int64
	err := p.o.Store.InEnv(ctx, p.j.EnvID, func(q *db.Queries) error {
		var err error
		n, err = q.FinishPlanning(ctx, db.FinishPlanningParams{EnvID: p.j.EnvID, ID: p.j.NotificationID, CreatedAt: p.j.CreatedAt, Planner: p.token})
		return err
	})
	if err == nil && n == 0 {
		p.claimed = false
		return errStop
	}
	if err == nil {
		p.log().Info("planner: planned", "batches", p.seq)
	}
	return err
}

// release lets the lease lapse now, so another delivery may resume at once.
func (p *run) release(ctx context.Context) {
	bg := context.WithoutCancel(ctx)
	if err := p.o.Store.InEnv(bg, p.j.EnvID, func(q *db.Queries) error {
		return q.PausePlanning(bg, db.PausePlanningParams{EnvID: p.j.EnvID, ID: p.j.NotificationID, CreatedAt: p.j.CreatedAt, Planner: p.token})
	}); err != nil {
		p.log().Warn("planner: could not release the lease; it lapses by itself", "err", err)
	}
	p.claimed = false
}

// fail marks a notification that can never be planned.
func (p *run) fail(ctx context.Context) {
	bg := context.WithoutCancel(ctx)
	if err := p.o.Store.InEnv(bg, p.j.EnvID, func(q *db.Queries) error {
		return q.FailPlanning(bg, db.FailPlanningParams{EnvID: p.j.EnvID, ID: p.j.NotificationID, CreatedAt: p.j.CreatedAt, Planner: p.token})
	}); err != nil {
		p.log().Warn("planner: could not mark the notification failed", "err", err)
	}
	p.claimed = false
	p.log().Error("planner: notification cannot be planned")
}
