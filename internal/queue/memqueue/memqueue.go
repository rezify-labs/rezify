// Package memqueue is an in-process queue.Driver for tests and single-node development.
// It keeps everything in memory and loses all jobs on restart.
package memqueue

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/rezify-labs/rezify/internal/queue"
)

// Default limits keep a misused memory driver from growing until the process is OOM-killed.
const (
	DefaultMaxQueued = 100_000 // ready + in-flight jobs per queue
	DefaultMaxDead   = 10_000  // dead letters kept per queue; the oldest are dropped
)

var (
	errClosed = errors.New("memqueue: driver is closed")
	// ErrFull means the queue already holds its maximum number of jobs.
	ErrFull = errors.New("memqueue: queue is full")
)

type entry struct {
	job     queue.Job
	unique  string
	readyAt time.Time
	seq     uint64
}

type held struct {
	e        entry
	deadline time.Time
}

type state struct {
	ready []entry // a linear scan is fine for a test-sized driver
	held  map[string]*held
	dead  []queue.Job
}

// Driver implements queue.Driver in memory.
type Driver struct {
	mu        sync.Mutex
	queues    map[string]*state
	unique    map[string]bool
	seq       uint64
	nextID    uint64
	closed    bool
	maxQueued int
	maxDead   int
}

// New returns an empty driver with the default limits.
func New() *Driver { return NewWithLimits(DefaultMaxQueued, DefaultMaxDead) }

// NewWithLimits returns an empty driver that holds at most maxQueued jobs and maxDead
// dead letters per queue.
func NewWithLimits(maxQueued, maxDead int) *Driver {
	return &Driver{
		queues:    map[string]*state{},
		unique:    map[string]bool{},
		maxQueued: max(maxQueued, 1),
		maxDead:   max(maxDead, 1),
	}
}

func (d *Driver) state(q string) *state {
	s, ok := d.queues[q]
	if !ok {
		s = &state{held: map[string]*held{}}
		d.queues[q] = s
	}
	return s
}

func (d *Driver) push(q string, e entry) {
	d.seq++
	e.seq = d.seq
	s := d.state(q)
	s.ready = append(s.ready, e)
}

func uniqueKey(q, key string) string { return q + "\x00" + key }

func (d *Driver) release(q, key string) {
	if key != "" {
		delete(d.unique, uniqueKey(q, key))
	}
}

// bury dead-letters a job, keeps only the newest maxDead and frees its unique key.
func (d *Driver) bury(q string, s *state, e entry) {
	s.dead = append(s.dead, e.job)
	if len(s.dead) > d.maxDead {
		s.dead = append([]queue.Job(nil), s.dead[len(s.dead)-d.maxDead:]...)
	}
	d.release(q, e.unique)
}

// Enqueue implements queue.Driver.
func (d *Driver) Enqueue(_ context.Context, m queue.Message) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return "", errClosed
	}
	s := d.state(m.Queue)
	if len(s.ready)+len(s.held) >= d.maxQueued {
		return "", ErrFull
	}
	if m.UniqueKey != "" {
		k := uniqueKey(m.Queue, m.UniqueKey)
		if d.unique[k] {
			return "", queue.ErrDuplicate
		}
		d.unique[k] = true
	}
	d.nextID++
	id := strconv.FormatUint(d.nextID, 10)
	d.push(m.Queue, entry{
		job:     queue.Job{ID: id, Queue: m.Queue, Lane: m.Lane, Kind: m.Kind, Payload: bytes.Clone(m.Payload)},
		unique:  m.UniqueKey,
		readyAt: time.Now().Add(m.Delay),
	})
	return id, nil
}

// take returns the next ready job: transactional before bulk, then oldest first.
// The handler gets its own copy of the payload, so changing it cannot corrupt a redelivery.
func (d *Driver) take(o queue.ConsumeOptions) (queue.Job, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state(o.Queue)
	now := time.Now()
	for id, h := range s.held {
		if !now.After(h.deadline) {
			continue
		}
		// The holder is dead or stuck. Out of attempts, the job is dead-lettered instead
		// of being handed to yet another worker, so a poison job cannot fill every slot.
		delete(s.held, id)
		if h.e.job.Attempt >= o.MaxAttempts {
			d.bury(o.Queue, s, h.e)
			continue
		}
		h.e.readyAt = now
		d.push(o.Queue, h.e)
	}
	best := -1
	for i, e := range s.ready {
		if e.readyAt.After(now) {
			continue
		}
		if best == -1 || before(e, s.ready[best]) {
			best = i
		}
	}
	if best == -1 {
		return queue.Job{}, false
	}
	e := s.ready[best]
	s.ready = append(s.ready[:best], s.ready[best+1:]...)
	e.job.Attempt++
	s.held[e.job.ID] = &held{e: e, deadline: now.Add(o.VisibilityTimeout)}
	job := e.job
	job.Payload = bytes.Clone(e.job.Payload)
	return job, true
}

func before(a, b entry) bool {
	if a.job.Lane != b.job.Lane {
		return a.job.Lane == queue.LaneTransactional
	}
	return a.seq < b.seq
}

// settle records a handler result. A result for an attempt that was already
// redelivered is stale and ignored, so a hung worker cannot ack someone else's delivery.
func (d *Driver) settle(o queue.ConsumeOptions, job queue.Job, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state(o.Queue)
	h, ok := s.held[job.ID]
	if !ok || h.e.job.Attempt != job.Attempt {
		return
	}
	delete(s.held, job.ID)
	switch {
	case err == nil:
		d.release(o.Queue, h.e.unique)
	case queue.IsPermanent(err) || job.Attempt >= o.MaxAttempts:
		d.bury(o.Queue, s, h.e)
	default:
		delay, ok := queue.RetryDelay(err)
		if !ok {
			delay = o.Backoff(job.Attempt)
		}
		h.e.readyAt = time.Now().Add(delay)
		d.push(o.Queue, h.e)
	}
}

// Consume implements queue.Driver.
func (d *Driver) Consume(ctx context.Context, o queue.ConsumeOptions, h queue.Handler) error {
	o = o.Normalize()
	if o.Queue == "" {
		return errors.New("memqueue: ConsumeOptions.Queue is required")
	}
	slots := make(chan struct{}, o.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	idle := time.NewTicker(5 * time.Millisecond)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case slots <- struct{}{}:
		}
		// select picks at random when both cases are ready; never start a job once cancelled.
		if ctx.Err() != nil {
			<-slots
			return nil
		}
		job, ok := d.take(o)
		if !ok {
			<-slots
			select {
			case <-ctx.Done():
				return nil
			case <-idle.C:
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			err := queue.RunHandler(ctx, o, h, job)
			if err != nil && ctx.Err() != nil {
				return // shutting down: leave the job for redelivery
			}
			d.settle(o, job, err)
		}()
	}
}

// Depth implements queue.Driver.
func (d *Driver) Depth(_ context.Context, q string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.queues[q]
	if !ok {
		return 0, nil
	}
	return int64(len(s.ready) + len(s.held)), nil
}

// DeadLetters implements queue.Driver. It returns copies; unknown queues are not created.
func (d *Driver) DeadLetters(_ context.Context, q string, limit int) ([]queue.Job, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.queues[q]
	if !ok {
		return nil, nil
	}
	dead := s.dead
	if limit > 0 && len(dead) > limit {
		dead = dead[:limit]
	}
	out := make([]queue.Job, len(dead))
	for i, j := range dead {
		j.Payload = bytes.Clone(j.Payload)
		out[i] = j
	}
	return out, nil
}

// Close implements queue.Driver. Later Enqueue calls fail.
func (d *Driver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return nil
}
