// Package pipeline names the delivery pipeline's queues and the jobs that travel on them
// (spec 5), so the api, scheduler, planner and worker roles agree on them.
package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/queue"
)

// Plan jobs ask the planner to resolve a notification's audience into batches.
const (
	QueuePlan = "plan"
	KindPlan  = "plan.notification"
)

// PlanJob identifies a notification to plan. CreatedAt locates its partition.
type PlanJob struct {
	NotificationID uuid.UUID `json:"notification_id"`
	EnvID          uuid.UUID `json:"env_id"`
	CreatedAt      time.Time `json:"created_at"`
}

// EnqueuePlan queues j. A plan job already pending for the notification counts as
// success: the API and the outbox sweeper may both try, and one job is enough.
func EnqueuePlan(ctx context.Context, q queue.Driver, j PlanJob, lane queue.Lane) error {
	payload, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = q.Enqueue(ctx, queue.Message{
		Queue: QueuePlan, Lane: lane, Kind: KindPlan, Payload: payload,
		UniqueKey: "plan:" + j.NotificationID.String(),
	})
	if errors.Is(err, queue.ErrDuplicate) {
		return nil
	}
	return err
}

// DecodePlan reads a plan job's payload.
func DecodePlan(payload []byte) (PlanJob, error) {
	var j PlanJob
	if err := json.Unmarshal(payload, &j); err != nil {
		return PlanJob{}, err
	}
	if j.NotificationID == uuid.Nil || j.EnvID == uuid.Nil || j.CreatedAt.IsZero() {
		return PlanJob{}, errors.New("pipeline: incomplete plan job")
	}
	return j, nil
}

// Batch jobs ask a worker to deliver a notification to one slice of its audience.
const (
	QueueBatch = "batch"
	KindBatch  = "deliver.batch"
)

// BatchJob is one slice of a notification's audience: the subscribers with ids in
// (After, Through], or, when List is set, the notification's own list of external ids.
type BatchJob struct {
	NotificationID uuid.UUID `json:"notification_id"`
	EnvID          uuid.UUID `json:"env_id"`
	CreatedAt      time.Time `json:"created_at"`
	Seq            int       `json:"seq"`
	List           bool      `json:"list,omitempty"`
	After          uuid.UUID `json:"after"`
	Through        uuid.UUID `json:"through"`
	// Held, when set, names a held_sends row: subscribers whose quiet hours have ended.
	Held uuid.UUID `json:"held,omitempty"`
}

// Outboxed is the job an outbox row stands for: a plan job, or a list's single batch.
type Outboxed struct {
	plan  *PlanJob
	batch *BatchJob
}

// OutboxJob is the job of an outbox row of kind "plan" or "batch".
func OutboxJob(id, env uuid.UUID, createdAt time.Time, kind string) Outboxed {
	if kind == "batch" {
		return Outboxed{batch: &BatchJob{NotificationID: id, EnvID: env, CreatedAt: createdAt, Seq: 0, List: true}}
	}
	return Outboxed{plan: &PlanJob{NotificationID: id, EnvID: env, CreatedAt: createdAt}}
}

// NotificationID is the notification the job is for.
func (o Outboxed) NotificationID() uuid.UUID {
	if o.batch != nil {
		return o.batch.NotificationID
	}
	return o.plan.NotificationID
}

// Enqueue queues the job. A list's batch carries the key the planner would have given
// it, so queueing it twice (the API, then the sweeper) is absorbed like any batch
// delivered twice: by the provider workers' per-device dedupe.
func (o Outboxed) Enqueue(ctx context.Context, q queue.Driver, lane queue.Lane) error {
	if o.batch != nil {
		return EnqueueBatch(ctx, q, *o.batch, lane)
	}
	return EnqueuePlan(ctx, q, *o.plan, lane)
}

// EnqueueBatch queues j. A batch already pending under the same number counts as
// success: a planner that resumes after a crash may queue its last batch again.
func EnqueueBatch(ctx context.Context, q queue.Driver, j BatchJob, lane queue.Lane) error {
	payload, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = q.Enqueue(ctx, queue.Message{
		Queue: QueueBatch, Lane: lane, Kind: KindBatch, Payload: payload,
		UniqueKey: batchKey(j),
	})
	if errors.Is(err, queue.ErrDuplicate) {
		return nil
	}
	return err
}

// batchKey keeps a batch unique while pending; a held batch is its own job, which may
// share its original batch's seq.
func batchKey(j BatchJob) string {
	if j.Held != uuid.Nil {
		return "held:" + j.Held.String()
	}
	return "batch:" + j.NotificationID.String() + ":" + strconv.Itoa(j.Seq)
}

// DecodeBatch reads a batch job's payload.
func DecodeBatch(payload []byte) (BatchJob, error) {
	var j BatchJob
	if err := json.Unmarshal(payload, &j); err != nil {
		return BatchJob{}, err
	}
	if j.NotificationID == uuid.Nil || j.EnvID == uuid.Nil || j.CreatedAt.IsZero() || j.Seq < 0 ||
		!j.List && j.Held == uuid.Nil && j.Through == uuid.Nil {
		return BatchJob{}, errors.New("pipeline: incomplete batch job")
	}
	return j, nil
}

// Delivery jobs ask a provider worker (spec 5.5) to send to a chunk of devices. Each
// provider has its own queue (bulkhead): a slow provider cannot hold up the others.
const (
	KindDeliver = "deliver.devices"
	// MaxDevicesPerDelivery bounds one delivery job.
	MaxDevicesPerDelivery = 500
)

// Providers that have a delivery queue, in routing order: when a phone has several
// identities (one installation), the first of these that can be sent to is used and the
// rest are fallback. A vendor's own service comes before FCM, because on its phones it
// is the one the system keeps alive; on a phone without it, FCM is the only identity.
// UnifiedPush also comes before FCM: a phone has it only because its user chose a push
// server over Google's.
var Providers = []string{"apns", "hms", "xiaomi", "oppo", "vivo", "honor", "unifiedpush", "fcm", "webpush"}

// DeliveryQueue names a provider's queue.
func DeliveryQueue(provider string) string { return "deliver." + provider }

// DeliveryJob is up to MaxDevicesPerDelivery devices of one provider from one batch.
// It names devices and message keys only: no push tokens (they stay out of the queue)
// and no message text (the provider worker reads it from the notification once per job,
// which keeps jobs to a few dozen kilobytes however many locales a notification has).
//
// Rules for the provider worker (1.7), which sends what this job names:
//   - read each token inside InEnv(EnvID) with id, subscriber_id and active all
//     matching: a device row that has since moved to another subscriber (a logout and
//     login on the same phone) must not receive this subscriber's message;
//   - check the notification is still deliverable (not cancelled or failed);
//   - deduplicate per notification and device before sending (spec 5.5): a batch
//     delivered twice queues its chunks again once the first ones are acknowledged.
type DeliveryJob struct {
	NotificationID uuid.UUID        `json:"notification_id"`
	EnvID          uuid.UUID        `json:"env_id"`
	CreatedAt      time.Time        `json:"created_at"`
	Seq            int              `json:"seq"`   // the batch
	Chunk          int              `json:"chunk"` // within the batch and provider, for logs
	Provider       string           `json:"provider"`
	Devices        []DeliveryDevice `json:"devices"`
	// Attempt counts sends of these devices: 0 for the batch's job, then 1, 2, ... for
	// the jobs the provider worker queues for devices whose send must be retried.
	Attempt int `json:"attempt,omitempty"`
	// Deferrals counts how often these devices were put off without being sent to (the
	// job's deadline came first); they keep their attempt meanwhile.
	Deferrals int `json:"deferrals,omitempty"`
	// Owner is the queue job that first claimed these devices; retries inherit it, so a
	// retry can take back a claim its predecessor could not release.
	Owner string `json:"owner,omitempty"`
}

// DeliveryDevice is one device and the key of the message it receives (Content.For).
// Fallback lists the phone's other identities, in routing order: if this one cannot
// deliver, the provider worker sends through the next.
type DeliveryDevice struct {
	ID           uuid.UUID  `json:"id"`
	SubscriberID uuid.UUID  `json:"subscriber_id"`
	Message      string     `json:"message"`
	Fallback     []Identity `json:"fallback,omitempty"`
	// HandedOn marks an identity tried because an earlier one of the same phone could
	// not deliver; if it cannot be used either and none is left, the phone is recorded
	// as failed rather than left uncounted.
	HandedOn bool `json:"handed_on,omitempty"`
}

// MaxFallback bounds how many other identities travel with a phone.
const MaxFallback = 3

// Identity is one push identity of a phone: a device row and its provider.
type Identity struct {
	ID       uuid.UUID `json:"id"`
	Provider string    `json:"provider"`
}

// Rank orders providers for routing; lower is preferred. Unknown providers come last.
func Rank(provider string) int {
	if i := slices.Index(Providers, provider); i >= 0 {
		return i
	}
	return len(Providers)
}

// deliveryKey names a job by what it contains, not by its position: if a retried batch
// finds its devices changed and its chunks shifted, the new chunks get new keys and are
// queued, rather than dropped as "duplicates" of chunks that held other devices. A
// duplicate send is absorbed by the provider worker's per-device dedupe; a lost one is not.
func deliveryKey(j DeliveryJob) string {
	ids := make([]string, len(j.Devices))
	for i, d := range j.Devices {
		ids[i] = d.ID.String()
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	// The attempt is part of the key: a retry of every device of a job must not be
	// mistaken for that job, which is still pending while it queues the retry.
	return "deliver:" + j.NotificationID.String() + ":" + strconv.Itoa(j.Seq) + ":" + j.Provider + ":" +
		strconv.Itoa(j.Attempt) + deferrals(j.Deferrals) + ":" + hex.EncodeToString(sum[:16])
}

// deferrals keeps the keys of jobs never deferred as they were.
func deferrals(n int) string {
	if n == 0 {
		return ""
	}
	return "d" + strconv.Itoa(n)
}

// EnqueueDelivery queues j. A job already pending with the same devices counts as
// success.
func EnqueueDelivery(ctx context.Context, q queue.Driver, j DeliveryJob, lane queue.Lane) error {
	return EnqueueDeliveryAfter(ctx, q, j, lane, 0)
}

// EnqueueDeliveryAfter queues j to run after delay: the provider worker's retries.
func EnqueueDeliveryAfter(ctx context.Context, q queue.Driver, j DeliveryJob, lane queue.Lane, delay time.Duration) error {
	payload, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = q.Enqueue(ctx, queue.Message{
		Queue: DeliveryQueue(j.Provider), Lane: lane, Kind: KindDeliver, Payload: payload, UniqueKey: deliveryKey(j), Delay: delay,
	})
	if errors.Is(err, queue.ErrDuplicate) {
		return nil
	}
	return err
}

// DecodeDelivery reads a delivery job's payload.
func DecodeDelivery(payload []byte) (DeliveryJob, error) {
	var j DeliveryJob
	if err := json.Unmarshal(payload, &j); err != nil {
		return DeliveryJob{}, err
	}
	if j.NotificationID == uuid.Nil || j.EnvID == uuid.Nil || j.CreatedAt.IsZero() || len(j.Devices) == 0 ||
		len(j.Devices) > MaxDevicesPerDelivery || !slices.Contains(Providers, j.Provider) {
		return DeliveryJob{}, errors.New("pipeline: incomplete delivery job")
	}
	for _, d := range j.Devices {
		if len(d.Fallback) > MaxFallback {
			return DeliveryJob{}, errors.New("pipeline: too many fallback identities")
		}
		for _, f := range d.Fallback {
			if !slices.Contains(Providers, f.Provider) || f.ID == uuid.Nil {
				return DeliveryJob{}, errors.New("pipeline: a fallback identity names an unknown provider")
			}
		}
	}
	return j, nil
}

// MessageKey is the Localized key Content.For uses for locale: the exact locale, its
// language, or "" for the defaults. Devices sharing a key share one message.
func (c Content) MessageKey(locale string) string {
	if _, ok := c.Localized[locale]; ok && locale != "" {
		return locale
	}
	if lang, _, cut := strings.Cut(locale, "-"); cut {
		if _, ok := c.Localized[lang]; ok {
			return lang
		}
	}
	return ""
}

// Content is a notification's message as stored (spec 5.1): inline, or from a workflow,
// whose details are copied in when the notification is accepted.
type Content struct {
	Title     string             `json:"title,omitempty"`
	Body      string             `json:"body,omitempty"`
	Data      map[string]string  `json:"data,omitempty"`
	ImageURL  string             `json:"image_url,omitempty"`
	Localized map[string]Variant `json:"localized,omitempty"`

	Workflow        string `json:"workflow,omitempty"`
	Category        string `json:"category,omitempty"`
	Critical        bool   `json:"critical,omitempty"`
	TemplateVersion int    `json:"template_version,omitempty"`
	// Inbox: each recipient also gets an in-app inbox item.
	Inbox bool `json:"inbox,omitempty"`
	// Cap is the workflow's frequency cap when the notification was accepted.
	Cap *FrequencyCap `json:"cap,omitempty"`
	// Templated: the text fields are template source that reads the subscriber, so the
	// provider worker renders them per subscriber with Payload (see Renderer).
	Templated bool            `json:"templated,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// FrequencyCap allows Count sends of a category to one subscriber in any WindowSeconds.
type FrequencyCap struct {
	Count         int `json:"count"`
	WindowSeconds int `json:"window_seconds"`
}

// Variant is a locale's version of the title, body and image.
type Variant struct {
	Title    string `json:"title,omitempty"`
	Body     string `json:"body,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
}

// Message is what one subscriber receives: the content resolved for a locale.
type Message struct {
	Title    string            `json:"title,omitempty"`
	Body     string            `json:"body,omitempty"`
	Data     map[string]string `json:"data,omitempty"`
	ImageURL string            `json:"image_url,omitempty"`
}

// For resolves c for locale: the exact locale (bn-BD), then its language (bn), then the
// defaults. A variant's empty fields fall back to the defaults.
func (c Content) For(locale string) Message {
	m := Message{Title: c.Title, Body: c.Body, Data: c.Data, ImageURL: c.ImageURL}
	v, ok := c.Localized[locale]
	if !ok {
		if lang, _, cut := strings.Cut(locale, "-"); cut {
			v, ok = c.Localized[lang]
		}
	}
	if !ok {
		return m
	}
	if v.Title != "" {
		m.Title = v.Title
	}
	if v.Body != "" {
		m.Body = v.Body
	}
	if v.ImageURL != "" {
		m.ImageURL = v.ImageURL
	}
	return m
}

// Audience is who a notification goes to, as stored.
type Audience struct {
	Subscribers []string `json:"subscribers,omitempty"` // external ids
	All         bool     `json:"all,omitempty"`
}
