// Package deliver runs the worker role's provider step (spec 5.5): it takes delivery
// jobs from each provider's queue and sends them.
//
// For each job it checks the notification is still deliverable, reads the tokens the
// job may use (active devices still owned by the subscriber the job names, so a phone
// that changed hands never gets the previous user's message), deduplicates per device,
// sends with bounded concurrency, deactivates tokens the provider says are gone, records
// every final outcome in one statement, and queues devices to retry as a new job with a
// delay. A device is never dropped: one that could not be sent is either retried or
// recorded as failed.
package deliver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/webhooks"
)

// Options configures the provider workers. Zero values take the defaults shown.
type Options struct {
	Store     *store.Store
	Queue     queue.Driver
	Log       *slog.Logger
	Keys      *secrets.KeyRing            // opens provider credentials
	Factories map[string]provider.Factory // the providers this worker sends for
	Dedupe    Deduper

	// Concurrency is jobs at once per provider. A transactional job is one device, so
	// many must run at once; ProviderSends bounds the sends they add up to.
	Concurrency     int           // 64 jobs at once per provider
	SendConcurrency int           // 32 sends at once per job
	ProviderSends   int           // 8 × SendConcurrency sends at once per provider, across jobs
	Visibility      time.Duration // 5m per job
	SendMargin      time.Duration // 30s: no new send starts this close to the job's deadline
	MaxAttempts     int           // 5 sends per device before giving up
	InFlight        time.Duration // 2m: how long a claimed device waits for its send
	DedupeFor       time.Duration // 24h: how long a sent device is remembered
	SenderTTL       time.Duration // 1m: how often a credential is checked for changes
	Backoff         func(attempt int) time.Duration
}

func (o *Options) defaults() {
	if o.Concurrency < 1 {
		o.Concurrency = 64
	}
	if o.SendConcurrency < 1 {
		o.SendConcurrency = 32
	}
	if o.ProviderSends < 1 {
		o.ProviderSends = 8 * o.SendConcurrency
	}
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&o.Visibility, 5*time.Minute)
	set(&o.SendMargin, 30*time.Second)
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
	sends   map[string]chan struct{} // per provider, across jobs
	loads   singleflight.Group
	mu      sync.Mutex
	senders map[string]cachedSender // env/provider
	warned  map[uuid.UUID]time.Time // last missing-credential warning per environment
}

// cachedSender keeps a sender, and its access token, for as long as its credential is
// unchanged; the credential is re-read every SenderTTL and compared by hash.
type cachedSender struct {
	s       provider.Sender
	sum     [32]byte
	missing bool
	checked time.Time
}

func newWorker(o Options) *worker {
	sends := map[string]chan struct{}{}
	for name := range o.Factories {
		sends[name] = make(chan struct{}, o.ProviderSends)
	}
	return &worker{o: o, sends: sends, senders: map[string]cachedSender{}, warned: map[uuid.UUID]time.Time{}}
}

// sender returns the env's sender for a provider, or nil when no credential is stored.
func (w *worker) sender(ctx context.Context, env uuid.UUID, name string) (provider.Sender, error) {
	k := env.String() + "/" + name
	w.mu.Lock()
	c, ok := w.senders[k]
	w.mu.Unlock()
	if ok && time.Since(c.checked) < w.o.SenderTTL {
		return c.s, nil
	}
	v, err, _ := w.loads.Do(k, func() (any, error) {
		cred, err := credentials.New(w.o.Store, w.o.Keys).Load(ctx, env, name)
		next := cachedSender{checked: time.Now()}
		switch {
		case errors.Is(err, credentials.ErrNotFound):
			next.missing = true
		case err != nil:
			return nil, err
		default:
			next.sum = sha256.Sum256(cred)
			if ok && !c.missing && c.sum == next.sum {
				next.s = c.s // unchanged: keep the sender and its cached access token
			} else if next.s, err = w.o.Factories[name](cred); err != nil {
				return nil, err
			}
		}
		w.mu.Lock()
		w.senders[k] = next
		w.mu.Unlock()
		return next.s, nil
	})
	if err != nil {
		return nil, err
	}
	s, _ := v.(provider.Sender)
	return s, nil
}

// Outcome is one device's final result.
type Outcome struct {
	Device  pipeline.DeliveryDevice
	Status  string // sent, invalid, failed, or replaced (another identity of the phone was tried)
	Class   string // why it failed
	Message string // the provider's message id, when sent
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
	//   - A device no longer active, with other identities, goes straight to its next
	//     one: its token may have been found gone by an earlier delivery of this job.
	//   - A device now owned by someone else is not handed on: its phone changed hands,
	//     and the phone's other identities belong to the new user too.
	//   - A handed-on identity that cannot be used is the end of the phone's chain: it
	//     is recorded as failed, so the phone does not go uncounted.
	devices := make([]pipeline.DeliveryDevice, 0, len(j.Devices))
	var skipped []pipeline.DeliveryDevice
	var lost []Outcome
	for _, d := range j.Devices {
		t, ok := targets[d.ID]
		switch {
		case ok && t.SubscriberID != nil && *t.SubscriberID == d.SubscriberID:
			devices = append(devices, d)
		case !ok && len(d.Fallback) > 0:
			skipped = append(skipped, d)
		case d.HandedOn:
			lost = append(lost, Outcome{Device: d, Status: "failed", Class: "no_identity"})
		}
	}
	if len(devices) == 0 {
		w.record(ctx, log, j, lost)
		return w.fallBack(ctx, j, job.Lane, skipped)
	}
	s, err := w.sender(ctx, j.EnvID, j.Provider)
	if err != nil {
		return err
	}
	outcomes := lost
	var retry, deferred []pipeline.DeliveryDevice
	var wait time.Duration
	var handedKeys []string // identities handing their phone on: confirmed once it is handed on
	if s == nil {
		w.warnMissing(log, j.EnvID)
		for _, d := range devices {
			outcomes = append(outcomes, Outcome{Device: d, Status: "failed", Class: "no_credential"})
		}
	} else {
		owner := j.Owner
		if owner == "" {
			owner = job.ID
		}
		if owner == "" {
			owner = uuid.NewString()
		}
		j.Owner = owner // retries inherit it
		var sent []Outcome
		msg, err := w.messages(ctx, log, j.EnvID, content, devices)
		if err != nil {
			return err
		}
		sent, retry, deferred, wait, handedKeys = w.send(ctx, log, j, n, msg, s, owner, devices, targets)
		outcomes = append(outcomes, sent...)
	}
	// Deferred devices were never sent to: they keep their attempt, up to a bound, so a
	// slow provider filling every job slot cannot spend their attempts on waiting.
	if len(deferred) > 0 && j.Deferrals >= maxDeferrals {
		retry, deferred = append(retry, deferred...), nil
	}

	next := j.Attempt + 1
	if len(retry) > 0 && next >= w.o.MaxAttempts {
		for _, d := range retry {
			outcomes = append(outcomes, Outcome{Device: d, Status: "failed", Class: "retry_exhausted"})
		}
		retry = nil
	}
	// An identity that could not deliver hands the phone to its next identity; its row
	// says replaced (or invalid, when its token is gone), not failed.
	handOn := skipped
	for i, o := range outcomes {
		if o.Status != "sent" && len(o.Device.Fallback) > 0 {
			if o.Status == "failed" {
				outcomes[i].Status = "replaced"
			}
			handOn = append(handOn, o.Device)
		}
	}
	// Outcomes first: the sends have happened, and if queueing the retry fails the job
	// is delivered again, finds these devices confirmed, and would never record them.
	w.record(ctx, log, j, outcomes)
	if err := w.fallBack(ctx, j, job.Lane, handOn); err != nil {
		return err // the job runs again; identities handed on were not confirmed, so they are handed on again
	}
	// Handed on: a later delivery of this job must not send to these identities again.
	for _, key := range handedKeys {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = w.o.Dedupe.Confirm(cctx, key, w.o.DedupeFor)
		cancel()
	}
	if len(deferred) > 0 {
		d := j
		d.Devices, d.Deferrals = deferred, j.Deferrals+1
		if err := pipeline.EnqueueDeliveryAfter(context.WithoutCancel(ctx), w.o.Queue, d, job.Lane, w.o.Backoff(1)); err != nil {
			return err // the whole job runs again; devices already done are deduplicated
		}
	}
	if len(retry) > 0 {
		r := j
		r.Devices, r.Attempt, r.Deferrals = retry, next, 0
		if err := pipeline.EnqueueDeliveryAfter(context.WithoutCancel(ctx), w.o.Queue, r, job.Lane, max(wait, w.o.Backoff(next))); err != nil {
			return err // the whole job runs again; devices already done are deduplicated
		}
	}
	return nil
}

// fallBack queues each device's next identity on that identity's provider queue, with
// the identities after it as its own fallback.
func (w *worker) fallBack(ctx context.Context, j pipeline.DeliveryJob, lane queue.Lane, devs []pipeline.DeliveryDevice) error {
	byProvider := map[string][]pipeline.DeliveryDevice{}
	for _, d := range devs {
		next := d.Fallback[0]
		byProvider[next.Provider] = append(byProvider[next.Provider], pipeline.DeliveryDevice{
			ID: next.ID, SubscriberID: d.SubscriberID, Message: d.Message, Fallback: d.Fallback[1:], HandedOn: true,
		})
	}
	bg := context.WithoutCancel(ctx)
	provs := make([]string, 0, len(byProvider)) // every provider named, not only known ones
	for p := range byProvider {
		provs = append(provs, p)
	}
	slices.Sort(provs)
	for _, prov := range provs {
		list := byProvider[prov]
		for chunk := 0; chunk*pipeline.MaxDevicesPerDelivery < len(list); chunk++ {
			part := list[chunk*pipeline.MaxDevicesPerDelivery : min((chunk+1)*pipeline.MaxDevicesPerDelivery, len(list))]
			if err := pipeline.EnqueueDelivery(bg, w.o.Queue, pipeline.DeliveryJob{
				NotificationID: j.NotificationID, EnvID: j.EnvID, CreatedAt: j.CreatedAt, Seq: j.Seq, Chunk: chunk,
				Provider: prov, Devices: part,
			}, lane); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *worker) warnMissing(log *slog.Logger, env uuid.UUID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.warned[env]) >= time.Minute {
		w.warned[env] = time.Now()
		log.Warn("deliver: no credential for this provider; failing its deliveries")
	}
}

// maxDeferrals bounds how often a job's devices may be put off without an attempt.
const maxDeferrals = 10

// send sends to every device, at most SendConcurrency at once. Devices it cannot start
// before the job's deadline, or cannot claim while the deduper is unavailable, are
// returned as deferred, unclaimed: they were never sent to.
func (w *worker) send(ctx context.Context, log *slog.Logger, j pipeline.DeliveryJob, n db.Notification, msg func(pipeline.DeliveryDevice) (pipeline.Message, error),
	s provider.Sender, owner string, devices []pipeline.DeliveryDevice, targets map[uuid.UUID]db.ListDeliveryTargetsRow,
) ([]Outcome, []pipeline.DeliveryDevice, []pipeline.DeliveryDevice, time.Duration, []string) {
	var mu sync.Mutex
	var outcomes []Outcome
	var retry, deferred []pipeline.DeliveryDevice
	var wait time.Duration
	var handedKeys []string
	credentialRefused, refusals := "", 0
	badRequests, badDetail := 0, "" // a provider refusing most of a job's messages is a setup problem
	renderFailed, renderDetail := 0, ""
	sem := make(chan struct{}, w.o.SendConcurrency)
	var wg sync.WaitGroup
	bg := context.WithoutCancel(ctx) // dedupe updates must land even after the job's deadline
	short := func() (context.Context, context.CancelFunc) { return context.WithTimeout(bg, 2*time.Second) }
	for i, d := range devices {
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) < w.o.SendMargin || ctx.Err() != nil {
			mu.Lock()
			deferred = append(deferred, devices[i:]...) // too late to start: not claimed, sent next time
			mu.Unlock()
			break
		}
		key := j.NotificationID.String() + ":" + d.ID.String()
		cctx, cancel := short()
		claimed, err := w.o.Dedupe.Claim(cctx, key, owner, w.o.InFlight)
		cancel()
		if err != nil {
			mu.Lock()
			deferred = append(deferred, d) // dedupe unavailable: try later rather than risk a duplicate
			mu.Unlock()
			continue
		}
		if !claimed {
			continue // sent already, or being sent by another job
		}
		// Rendered before taking a send slot, so template work never holds the provider's
		// bulkhead. A message that does not render never will: the phone is not handed
		// on to its other identities, which would fail the same way.
		m, merr := msg(d)
		if merr != nil {
			renderFailed++
			if renderDetail == "" {
				renderDetail = merr.Error()
			}
			nd := d
			nd.Fallback = nil
			cctx, cancel := short()
			_ = w.o.Dedupe.Confirm(cctx, key, w.o.DedupeFor)
			cancel()
			mu.Lock()
			outcomes = append(outcomes, Outcome{Device: nd, Status: "failed", Class: "bad_request"})
			mu.Unlock()
			continue
		}
		sem <- struct{}{}
		providerSends := w.sends[j.Provider]
		providerSends <- struct{}{} // every send ends within the client's timeout
		wg.Add(1)
		go func() {
			defer func() { <-providerSends; <-sem; wg.Done() }()
			o := Outcome{Device: d}
			r, panicked := sendOne(ctx, s, targets[d.ID], n.Lane == "transactional", j.NotificationID.String(), m)
			switch {
			case panicked:
				o.Status, o.Class = "failed", "internal"
			case r.Class == provider.Sent:
				o.Status, o.Message = "sent", truncate(r.MessageID, 512)
			case r.Class == provider.Invalid:
				o.Status = "invalid"
				w.deactivate(bg, log, j.EnvID, d.ID, targets[d.ID].Token)
			case r.Class == provider.Retryable && len(d.Fallback) > 0:
				// Another identity can deliver now rather than after retries spread over
				// hours (a vendor's quota used up, a 5xx spell): hand the phone on.
				o.Status = "failed"
			case r.Class == provider.Retryable:
				rctx, cancel := short()
				_ = w.o.Dedupe.Release(rctx, key, owner) // if this fails, the claim lapses before the retry is due
				cancel()
				mu.Lock()
				retry = append(retry, d)
				wait = max(wait, r.RetryAfter)
				mu.Unlock()
				return
			default:
				o.Status, o.Class = "failed", r.Class.String()
				mu.Lock()
				switch r.Class { //nolint:exhaustive // only these two are reported
				case provider.Credential:
					credentialRefused = r.Detail
					refusals++
				case provider.BadRequest:
					badRequests++
					badDetail = r.Detail
				}
				mu.Unlock()
			}
			// An identity handing the phone on is confirmed only once the phone is handed
			// on: if that fails, the job's next delivery (same owner) claims it again.
			if o.Status == "sent" || len(d.Fallback) == 0 {
				cctx, cancel := short()
				_ = w.o.Dedupe.Confirm(cctx, key, w.o.DedupeFor)
				cancel()
			} else {
				mu.Lock()
				handedKeys = append(handedKeys, key)
				mu.Unlock()
			}
			mu.Lock()
			outcomes = append(outcomes, o)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if renderFailed > 0 {
		var content pipeline.Content
		_ = json.Unmarshal(n.Content, &content)
		log.Warn("deliver: the notification's template did not render for some subscribers; they were not sent to",
			"failed", renderFailed, "devices", len(devices), "workflow", content.Workflow, "template_version", content.TemplateVersion, "detail", renderDetail)
	}
	// A web push subscription made with another key is refused alone, and anyone can
	// register one: only most of a job refused points at the environment's credential.
	if refusals > 0 && refusals*2 >= len(devices) {
		log.Error("deliver: the provider refused this environment's credential", "detail", credentialRefused)
	}
	// One bad request is a bad message or token; most of a job's sends refused usually
	// means a setting, such as an APNs credential's sandbox flag not matching the app.
	if badRequests > 0 && badRequests*2 >= len(devices) {
		log.Warn("deliver: the provider refused most of a job's messages; check this environment's provider settings",
			"refused", badRequests, "devices", len(devices), "detail", badDetail)
	}
	return outcomes, retry, deferred, wait, handedKeys
}

// messages returns each device's message. Templated content (it reads the subscriber)
// is rendered here, for each subscriber, after reading the job's subscribers in one
// query; anything else is resolved by locale, as stored.
func (w *worker) messages(ctx context.Context, log *slog.Logger, env uuid.UUID, c pipeline.Content, devices []pipeline.DeliveryDevice) (func(pipeline.DeliveryDevice) (pipeline.Message, error), error) {
	r, err := pipeline.NewRenderer(c)
	if err != nil {
		log.Warn("deliver: a notification's template does not parse", "err", err)
		return func(pipeline.DeliveryDevice) (pipeline.Message, error) { return pipeline.Message{}, err }, nil
	}
	if !c.Templated {
		return func(d pipeline.DeliveryDevice) (pipeline.Message, error) { return r.Message(d.Message, nil) }, nil
	}
	ids := make([]uuid.UUID, 0, len(devices))
	seen := make(map[uuid.UUID]bool, len(devices))
	for _, d := range devices {
		if !seen[d.SubscriberID] {
			seen[d.SubscriberID] = true
			ids = append(ids, d.SubscriberID)
		}
	}
	var rows []db.ListSubscribersForRenderRow
	if err := w.o.Store.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListSubscribersForRender(ctx, db.ListSubscribersForRenderParams{EnvID: env, Ids: ids})
		return err
	}); err != nil {
		return nil, err
	}
	subs := make(map[uuid.UUID]map[string]any, len(rows))
	for _, row := range rows {
		attrs := map[string]any{}
		_ = json.Unmarshal(row.Attributes, &attrs) // stored as a JSON object by the subscriber API
		attrs["external_id"] = row.ExternalID
		subs[row.ID] = attrs
	}
	// A subscriber's phones share one render. Called from one goroutine only.
	type rendered struct {
		m   pipeline.Message
		err error
	}
	cache := map[string]rendered{}
	return func(d pipeline.DeliveryDevice) (pipeline.Message, error) {
		k := d.SubscriberID.String() + "/" + d.Message
		if c, ok := cache[k]; ok {
			return c.m, c.err
		}
		m, err := r.Message(d.Message, subs[d.SubscriberID])
		cache[k] = rendered{m, err}
		return m, err
	}, nil
}

// sendOne sends one message, turning a panic in a sender into a failed outcome rather
// than a crash of every role in the process.
func sendOne(ctx context.Context, s provider.Sender, t db.ListDeliveryTargetsRow, transactional bool, collapse string, m pipeline.Message) (r provider.Result, panicked bool) {
	defer func() {
		if v := recover(); v != nil {
			r, panicked = provider.Result{Detail: fmt.Sprintf("sender panicked (%T)", v)}, true
		}
	}()
	return s.Send(ctx, provider.Target{Token: t.Token, Platform: t.Platform, Transactional: transactional, CollapseID: collapse}, withNotificationID(m, collapse)), false
}

// DataNotificationID is the data key that tells the app which notification it holds, so
// the SDK can report the open. Senders refuse data keys starting with "rezify_".
const DataNotificationID = "rezify_nid"

// withNotificationID copies the data, never changing the shared rendered message.
func withNotificationID(m pipeline.Message, id string) pipeline.Message {
	data := make(map[string]string, len(m.Data)+1)
	maps.Copy(data, m.Data)
	data[DataNotificationID] = id
	m.Data = data
	return m
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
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
func (w *worker) record(ctx context.Context, log *slog.Logger, j pipeline.DeliveryJob, outs []Outcome) {
	err := Record(context.WithoutCancel(ctx), w.o.Store, j.EnvID, j.NotificationID, j.Seq, j.Provider, j.Attempt+1, outs)
	switch {
	case errors.Is(err, webhooks.ErrEventsDropped):
		log.Error("deliver: outcomes recorded, but their webhook events could not be written", "count", len(outs), "err", err)
	case err != nil:
		log.Error("deliver: could not record outcomes", "count", len(outs), "err", err)
	}
}

// Record writes outcomes for one notification, batch and provider in one statement.
func Record(ctx context.Context, st *store.Store, env, notification uuid.UUID, batch int, prov string, attempt int, outs []Outcome) error {
	if len(outs) == 0 {
		return nil
	}
	p := db.InsertDeliveriesParams{EnvID: env, NotificationID: notification, Batch: int32(batch), Provider: prov} //nolint:gosec // batch numbers stay small
	events := make([]webhooks.Outcome, 0, len(outs))
	for _, o := range outs {
		events = append(events, webhooks.Outcome{DeviceID: o.Device.ID, SubscriberID: o.Device.SubscriberID, Status: o.Status, Class: o.Class, ProviderMessageID: o.Message})
		p.Ids = append(p.Ids, uuid.Must(uuid.NewV7()))
		p.SubscriberIds = append(p.SubscriberIds, o.Device.SubscriberID)
		p.DeviceIds = append(p.DeviceIds, o.Device.ID)
		p.Statuses = append(p.Statuses, o.Status)
		p.ErrorClasses = append(p.ErrorClasses, o.Class)
		p.ProviderMessageIds = append(p.ProviderMessageIds, o.Message)
		p.Attempts = append(p.Attempts, int32(attempt)) //nolint:gosec // small
	}
	// The job's webhook events are written with its outcomes. If they cannot be, they
	// are dropped (ErrEventsDropped) and the outcomes still commit.
	var dropped error
	err := st.InEnv(ctx, env, func(q *db.Queries) error {
		if err := q.InsertDeliveries(ctx, p); err != nil {
			return err
		}
		if err := webhooks.EmitDeliveryEvents(ctx, q, env, notification, prov, events); errors.Is(err, webhooks.ErrEventsDropped) {
			dropped = err
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return dropped
}

// testPlatforms is the platform a test send names for each provider.
var testPlatforms = map[string]string{
	"fcm": "android", "apns": "ios", "webpush": "web", "hms": "android", "xiaomi": "android",
	"oppo": "android", "vivo": "android", "honor": "android", "unifiedpush": "web",
}

// TestSend sends one fixed message to one token with an environment's stored credential,
// through the same provider code as every send. It returns the provider's answer; the
// token is never logged or stored.
func TestSend(ctx context.Context, st *store.Store, keys *secrets.KeyRing, factories map[string]provider.Factory, env uuid.UUID, name, token string) (provider.Result, error) {
	f, ok := factories[name]
	if !ok {
		return provider.Result{}, fmt.Errorf("deliver: no provider %q in this build", name)
	}
	cred, err := credentials.New(st, keys).Load(ctx, env, name)
	if err != nil {
		return provider.Result{}, err
	}
	s, err := f(cred)
	if err != nil {
		return provider.Result{}, err
	}
	return s.Send(ctx, provider.Target{Token: token, Platform: testPlatforms[name], Transactional: true},
		pipeline.Message{Title: "Rezify test", Body: "Your push setup works."}), nil
}
