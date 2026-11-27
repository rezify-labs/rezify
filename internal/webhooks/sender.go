package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// The webhooks queue holds one job per event and endpoint.
const (
	QueueWebhooks = "webhooks"
	KindWebhook   = "webhook.send"
)

const (
	// RetryFor is how long an event is retried before it is dead-lettered.
	RetryFor = 24 * time.Hour
	// DisableAfter is how long an endpoint may keep failing before it is disabled.
	DisableAfter = 72 * time.Hour
	baseDelay    = 30 * time.Second
	maxDelay     = time.Hour
	dispatchRows = 500
	// dispatchLease is how long a claimed event may stay unqueued before it is
	// claimed again.
	dispatchLease = 5 * time.Minute
	// MaxInFlightPerEndpoint bounds one endpoint's requests at once in a process, so a
	// slow endpoint cannot take every sender slot from the others.
	MaxInFlightPerEndpoint = 8
	slotWait               = time.Second // how long a job waits for one of its endpoint's slots
)

// Job asks the sender to post one event to one endpoint.
type Job struct {
	EventID    uuid.UUID `json:"event_id"`
	EnvID      uuid.UUID `json:"env_id"`
	EndpointID uuid.UUID `json:"endpoint_id"`
	Replay     bool      `json:"replay,omitempty"` // asked for through ReplayWebhookEvent
}

func (j Job) marshal() ([]byte, error) { return json.Marshal(j) }

func decodeJob(b []byte) (Job, error) {
	var j Job
	if err := json.Unmarshal(b, &j); err != nil {
		return j, err
	}
	if j.EventID == uuid.Nil || j.EnvID == uuid.Nil || j.EndpointID == uuid.Nil {
		return j, errors.New("webhooks: incomplete job")
	}
	return j, nil
}

// Dispatch queues a job per subscribed, enabled endpoint for env's events that are
// not queued yet, up to about budget jobs, and returns how many it queued. An event is
// claimed (a lease), its jobs are queued, then it is marked queued; one whose claim was
// never followed through (a crash between the two) is claimed again after
// dispatchLease. A job queued twice is absorbed by its unique key while pending, and by
// receivers deduplicating on the event id.
func Dispatch(ctx context.Context, st *store.Store, q queue.Driver, env uuid.UUID, budget int) (int, error) {
	total := 0
	for total < budget {
		var evs []db.ClaimUndispatchedEventsRow
		var eps []db.ListEnabledEndpointEventsRow
		var rows int
		if err := st.InEnv(ctx, env, func(qq *db.Queries) error {
			var err error
			if eps, err = qq.ListEnabledEndpointEvents(ctx, env); err != nil {
				return err
			}
			// The budget counts jobs: an event makes up to one per endpoint.
			rows = min(dispatchRows, max((budget-total)/max(len(eps), 1), 1))
			evs, err = qq.ClaimUndispatchedEvents(ctx, db.ClaimUndispatchedEventsParams{
				EnvID: env, MaxRows: int32(rows), LeaseSeconds: dispatchLease.Seconds(), //nolint:gosec // small
			})
			return err
		}); err != nil {
			return total, err
		}
		if len(evs) == 0 {
			return total, nil
		}
		done := make([]uuid.UUID, 0, len(evs))
		var qerr error
		for _, e := range evs {
			for _, ep := range eps {
				if qerr != nil || !containsString(ep.Events, e.Type) {
					continue
				}
				b, _ := Job{EventID: e.ID, EnvID: env, EndpointID: ep.ID}.marshal()
				_, err := q.Enqueue(ctx, queue.Message{
					Queue: QueueWebhooks, Lane: queue.LaneBulk, Kind: KindWebhook, Payload: b,
					UniqueKey: "webhook:" + e.ID.String() + ":" + ep.ID.String(),
				})
				if err != nil && !errors.Is(err, queue.ErrDuplicate) {
					qerr = err
					continue
				}
				total++
			}
			if qerr != nil {
				break
			}
			done = append(done, e.ID)
		}
		// Mark what was queued; give back the rest at once (or, if that fails, they
		// return after the lease).
		bctx := context.WithoutCancel(ctx)
		back := make([]uuid.UUID, 0, len(evs)-len(done))
		for _, e := range evs[len(done):] {
			back = append(back, e.ID)
		}
		if err := st.InEnv(bctx, env, func(qq *db.Queries) error {
			if err := qq.MarkEventsQueued(bctx, db.MarkEventsQueuedParams{EnvID: env, Ids: done}); err != nil {
				return err
			}
			if len(back) == 0 {
				return nil
			}
			return qq.UndispatchEvents(bctx, db.UndispatchEventsParams{EnvID: env, Ids: back})
		}); err != nil {
			return total, errors.Join(qerr, err)
		}
		if qerr != nil {
			return total, qerr
		}
		if len(evs) < rows {
			return total, nil
		}
	}
	return total, nil
}

func containsString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// SenderOptions configures the webhook sender. Zero values take the defaults shown.
type SenderOptions struct {
	Store       *store.Store
	Queue       queue.Driver
	Keys        *secrets.KeyRing
	Guard       *egress.Guard
	Log         *slog.Logger
	Concurrency int // 64 requests at once
	Now         func() time.Time
}

func (o *SenderOptions) defaults() {
	if o.Concurrency < 1 {
		o.Concurrency = 64
	}
	if o.Guard == nil {
		o.Guard = &egress.Guard{}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// RunSender consumes the webhooks queue until ctx ends.
func RunSender(ctx context.Context, o SenderOptions) error {
	o.defaults()
	return o.Queue.Consume(ctx, queue.ConsumeOptions{
		Queue: QueueWebhooks, Concurrency: o.Concurrency, VisibilityTimeout: time.Minute,
		// The handler stops once an event is RetryFor old; deferrals of a busy endpoint
		// also count as attempts, so the queue's own limit must not cut in first.
		MaxAttempts: 100_000,
	}, SenderHandler(o))
}

// backoff is min(30s × 2^(attempt−1), 1h) with ±20% jitter.
func backoff(attempt int) time.Duration {
	d := maxDelay
	if attempt < 8 {
		d = min(baseDelay<<max(attempt-1, 0), maxDelay)
	}
	j := float64(d) * (0.8 + 0.4*rand.Float64()) //nolint:gosec // jitter, not security
	return time.Duration(j)
}

// SenderHandler posts one event to one endpoint.
func SenderHandler(o SenderOptions) queue.Handler {
	o.defaults()
	svc := New(o.Store, o.Keys)
	var inflight sync.Map // endpoint id → chan struct{} of MaxInFlightPerEndpoint slots
	return func(ctx context.Context, job queue.Job) error {
		j, err := decodeJob(job.Payload)
		if err != nil {
			return queue.Permanent(err)
		}
		log := o.Log.With("env", j.EnvID, "endpoint", j.EndpointID, "event", j.EventID)
		var ep db.WebhookEndpoint
		var ev db.GetWebhookEventRow
		err = o.Store.InEnv(ctx, j.EnvID, func(q *db.Queries) error {
			var err error
			if ep, err = q.GetWebhookEndpoint(ctx, db.GetWebhookEndpointParams{EnvID: j.EnvID, ID: j.EndpointID}); err != nil {
				return err
			}
			ev, err = q.GetWebhookEvent(ctx, db.GetWebhookEventParams{EnvID: j.EnvID, ID: j.EventID})
			return err
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // the endpoint was deleted, or the event is past retention
		}
		if err != nil {
			return err
		}
		if !ep.Enabled {
			return nil
		}
		// A free slot is waited for briefly, which a responsive endpoint frees at once;
		// a slow one's job is deferred instead of holding a sender slot.
		c, _ := inflight.LoadOrStore(j.EndpointID, make(chan struct{}, MaxInFlightPerEndpoint))
		slots := c.(chan struct{}) //nolint:forcetypeassert // only this type is stored
		wait := time.NewTimer(slotWait)
		select {
		case slots <- struct{}{}:
			wait.Stop()
		case <-wait.C:
			return queue.RetryAfter(5*time.Second + time.Duration(rand.Int64N(int64(5*time.Second)))) //nolint:gosec // jitter
		case <-ctx.Done():
			wait.Stop()
			return ctx.Err()
		}
		defer func() { <-slots }()
		// An http URL saved while private addresses were allowed is never sent once
		// they are not.
		if u, err := url.Parse(ep.Url); err != nil || (u.Scheme != "https" && !o.Guard.AllowPrivate) {
			log.Warn("webhooks: endpoint URL is not allowed any more")
			return queue.Permanent(errors.New("webhooks: endpoint URL not allowed"))
		}
		keys, err := svc.Secrets(ctx, j.EnvID, j.EndpointID)
		if err != nil {
			return err
		}
		if len(keys) == 0 {
			// Rezify's fault (a master key removed too early), not the endpoint's: it is
			// not marked failing.
			log.Error("webhooks: no secret of the endpoint opens; check REZIFY_MASTER_KEYS or rotate its secret")
			if o.Now().Sub(ev.CreatedAt) >= RetryFor {
				return queue.Permanent(errors.New("webhooks: no usable secret for 24 hours"))
			}
			return queue.RetryAfter(backoff(job.Attempt))
		}
		body := []byte(ev.Body)
		start := time.Now()
		res, err := o.Guard.Post(ctx, ep.Url, map[string]string{
			"Rezify-Event-Id":  "evt_" + j.EventID.String(),
			"Rezify-Signature": Sign(keys, o.Now(), body),
		}, body)
		a := attempt{n: job.Attempt, took: time.Since(start)}
		if err == nil && res.Status >= 100 && res.Status <= 599 {
			code := int32(res.Status) //nolint:gosec // an HTTP status
			a.status = &code          // anything else (Go accepts any three digits) stays in the reason only
		}
		if err == nil && res.Status >= 200 && res.Status < 300 {
			a.outcome = "delivered"
			return o.Store.InEnv(ctx, j.EnvID, func(q *db.Queries) error {
				if err := q.MarkEndpointHealthy(ctx, db.MarkEndpointHealthyParams{EnvID: j.EnvID, ID: j.EndpointID}); err != nil {
					return err
				}
				o.logAttempt(ctx, q, j, ev, a)
				return nil
			})
		}
		if err == nil {
			err = statusError(res.Status)
		}
		a.outcome, a.reason = "failed", reason(err)
		return o.failed(ctx, j, ev, a, err)
	}
}

// failed records a failed attempt: the endpoint is marked failing, disabled once it has
// failed for DisableAfter, and the event is retried until it is RetryFor old.
func (o SenderOptions) failed(ctx context.Context, j Job, ev db.GetWebhookEventRow, a attempt, cause error) error {
	attempt := a.n
	disabled := false
	if err := o.Store.InEnv(ctx, j.EnvID, func(q *db.Queries) error {
		if err := q.MarkEndpointFailing(ctx, db.MarkEndpointFailingParams{EnvID: j.EnvID, ID: j.EndpointID}); err != nil {
			return err
		}
		o.logAttempt(ctx, q, j, ev, a)
		n, err := q.DisableFailingEndpoint(ctx, db.DisableFailingEndpointParams{EnvID: j.EnvID, ID: j.EndpointID, AfterSeconds: DisableAfter.Seconds()})
		if err != nil || n == 0 {
			return err
		}
		disabled = true
		m, _ := json.Marshal(map[string]any{"reason": "failing", "after_hours": int(DisableAfter.Hours())})
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: uuid.Must(uuid.NewV7()), ActorType: "system", ActorID: "webhooks", Action: "webhook_endpoint.disabled",
			Target: "webhook_endpoint:" + j.EndpointID.String(), EnvID: &j.EnvID, Meta: m,
		})
	}); err != nil {
		return err
	}
	log := o.Log.With("env", j.EnvID, "endpoint", j.EndpointID, "event", j.EventID, "attempt", attempt, "reason", reason(cause))
	if disabled {
		log.Error("webhooks: disabled an endpoint that failed for 3 days")
		return nil
	}
	if o.Now().Sub(ev.CreatedAt) >= RetryFor {
		log.Warn("webhooks: gave up on an event after 24 hours")
		return queue.Permanent(errors.New("webhooks: gave up after 24 hours: " + reason(cause)))
	}
	if attempt == 1 {
		log.Warn("webhooks: delivery failed; retrying")
	} else {
		log.Debug("webhooks: delivery failed; retrying")
	}
	return queue.RetryAfter(backoff(attempt))
}

// attempt is one request's result, for the delivery log.
type attempt struct {
	n       int
	outcome string // delivered or failed
	status  *int32
	reason  string
	took    time.Duration
}

// logAttempt writes the attempt to the delivery log in the caller's transaction, inside
// a savepoint: a log row that cannot be written (a missing partition) is lost, and the
// send it describes is not failed or repeated for it.
func (o SenderOptions) logAttempt(ctx context.Context, q *db.Queries, j Job, ev db.GetWebhookEventRow, a attempt) {
	err := guarded(ctx, q, func() error {
		return q.InsertWebhookDelivery(ctx, db.InsertWebhookDeliveryParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: j.EnvID, EndpointID: j.EndpointID, EventID: j.EventID, EventType: ev.Type,
			Attempt: int32(max(a.n, 1)), Outcome: a.outcome, StatusCode: a.status, Reason: a.reason, //nolint:gosec // small
			DurationMs: int32(min(a.took.Milliseconds(), 1<<30)), //nolint:gosec // bounded
			Replay:     j.Replay,
		})
	})
	if err != nil {
		o.Log.Warn("webhooks: an attempt could not be logged", "env", j.EnvID, "endpoint", j.EndpointID, "err", err)
	}
}

// reason describes a failure without the URL, whose query can hold a token.
func reason(err error) string {
	var se statusError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("status %d", int(se))
	case errors.Is(err, egress.ErrBlocked):
		return "address not allowed"
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return "timeout"
	}
	return "connection failed"
}

// statusError is a non-2xx answer.
type statusError int

func (s statusError) Error() string { return fmt.Sprintf("webhooks: endpoint answered %d", int(s)) }

// EnqueueReplay queues one event for one endpoint again. A replay already pending is
// not queued twice.
func EnqueueReplay(ctx context.Context, q queue.Driver, env, endpoint, event uuid.UUID) error {
	b, err := Job{EventID: event, EnvID: env, EndpointID: endpoint, Replay: true}.marshal()
	if err != nil {
		return err
	}
	_, err = q.Enqueue(ctx, queue.Message{
		Queue: QueueWebhooks, Lane: queue.LaneBulk, Kind: KindWebhook, Payload: b,
		UniqueKey: "webhook-replay:" + event.String() + ":" + endpoint.String(),
	})
	if errors.Is(err, queue.ErrDuplicate) {
		return nil
	}
	return err
}
