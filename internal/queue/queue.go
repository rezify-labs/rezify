// Package queue defines the job queue contract that every driver implements.
// Delivery is at-least-once, so handlers must be idempotent.
package queue

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"
)

// Lane separates urgent work from bulk work inside one queue.
type Lane string

// Transactional jobs (OTP, payment) are always fetched before bulk jobs.
const (
	LaneTransactional Lane = "transactional"
	LaneBulk          Lane = "bulk"
)

// Valid reports whether l is a known lane.
func (l Lane) Valid() bool { return l == LaneTransactional || l == LaneBulk }

// Message is a job to enqueue.
type Message struct {
	Queue     string        // logical queue, e.g. "plan" or "deliver.fcm"
	Lane      Lane          // transactional or bulk
	Kind      string        // what the handler should do with Payload
	Payload   []byte        // opaque to the queue
	Delay     time.Duration // 0 means ready now
	UniqueKey string        // optional: rejects duplicates while a job with this key is pending
}

// Validate checks the fields every driver relies on.
func (m Message) Validate() error {
	switch {
	case m.Queue == "":
		return errors.New("queue: message needs a queue name")
	case !m.Lane.Valid():
		return fmt.Errorf("queue: unknown lane %q", m.Lane)
	case m.Kind == "":
		return errors.New("queue: message needs a kind")
	case m.Delay < 0:
		return errors.New("queue: delay cannot be negative")
	}
	return nil
}

// Job is one delivery of a message to a handler.
type Job struct {
	ID      string
	Queue   string
	Lane    Lane
	Kind    string
	Payload []byte
	Attempt int // 1 on the first delivery, +1 on every redelivery
}

// Handler processes a job. nil acks it; see RetryAfter and Permanent for the other outcomes.
type Handler func(ctx context.Context, job Job) error

// ConsumeOptions configures one consumer.
type ConsumeOptions struct {
	Queue             string
	Concurrency       int                             // handlers running at once
	MaxAttempts       int                             // deliveries before dead-lettering
	VisibilityTimeout time.Duration                   // a job held longer than this is redelivered
	Backoff           func(attempt int) time.Duration // delay before the next attempt
}

// Normalize fills unset options with safe defaults.
func (o ConsumeOptions) Normalize() ConsumeOptions {
	if o.Concurrency < 1 {
		o.Concurrency = 1
	}
	if o.MaxAttempts < 1 {
		o.MaxAttempts = 5
	}
	if o.VisibilityTimeout <= 0 {
		o.VisibilityTimeout = 5 * time.Minute
	}
	if o.Backoff == nil {
		o.Backoff = DefaultBackoff
	}
	return o
}

// Driver is a queue backend. Every implementation must pass queuetest.Run.
type Driver interface {
	// Enqueue stores a message and returns its job ID, or ErrDuplicate.
	Enqueue(ctx context.Context, m Message) (string, error)
	// Consume runs h on jobs from o.Queue until ctx is cancelled, then waits for
	// in-flight handlers. Transactional jobs are fetched before bulk jobs.
	Consume(ctx context.Context, o ConsumeOptions, h Handler) error
	// Depth counts the queue's unfinished jobs: ready, delayed or in flight. Producers
	// use it for backpressure (spec 5.3), so it may be approximate but never far behind.
	Depth(ctx context.Context, queue string) (int64, error)
	// DeadLetters lists up to limit jobs that exhausted their attempts.
	DeadLetters(ctx context.Context, queue string, limit int) ([]Job, error)
	// Close releases the driver's resources.
	Close() error
}

// ErrDuplicate means a job with the same UniqueKey is still pending.
var ErrDuplicate = errors.New("queue: a job with this unique key is already pending")

type retryAfterError struct{ d time.Duration }

func (e retryAfterError) Error() string { return "queue: retry after " + e.d.String() }

// RetryAfter asks for redelivery after d, for example when a provider answers 429 with Retry-After.
func RetryAfter(d time.Duration) error { return retryAfterError{d} }

// RetryDelay reports the delay requested with RetryAfter.
func RetryDelay(err error) (time.Duration, bool) {
	var r retryAfterError
	if errors.As(err, &r) {
		return r.d, true
	}
	return 0, false
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks a failure that retrying cannot fix; the job goes to the dead-letter queue.
func Permanent(err error) error { return permanentError{err} }

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// RunHandler runs one delivery the way every driver must: bounded by the visibility
// timeout, so a handler that respects ctx cannot outlive its delivery, and with panics
// turned into errors, so one malformed payload cannot crash every role in the process.
// The error names only the panic's type; its value may contain payload data.
func RunHandler(ctx context.Context, o ConsumeOptions, h Handler, job Job) (err error) {
	jctx, cancel := context.WithTimeout(ctx, o.VisibilityTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("queue: handler panicked (%T)", r)
		}
	}()
	return h(jctx, job)
}

// DefaultBackoff is exponential with full jitter (1s, 2s, 4s... capped at 5m), so retries
// from many workers do not hit a recovering provider at the same moment.
func DefaultBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	ceiling := 5 * time.Minute
	d := time.Second
	for i := 1; i < attempt && d < ceiling; i++ {
		d *= 2
	}
	d = min(d, ceiling)
	return time.Duration(rand.Int64N(int64(d))) + 1 //nolint:gosec // jitter, not security
}
