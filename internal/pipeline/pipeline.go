// Package pipeline names the delivery pipeline's queues and the jobs that travel on them
// (spec 5), so the api, scheduler, planner and worker roles agree on them.
package pipeline

import (
	"context"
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
		UniqueKey: "batch:" + j.NotificationID.String() + ":" + strconv.Itoa(j.Seq),
	})
	if errors.Is(err, queue.ErrDuplicate) {
		return nil
	}
	return err
}

// DecodeBatch reads a batch job's payload.
func DecodeBatch(payload []byte) (BatchJob, error) {
	var j BatchJob
	if err := json.Unmarshal(payload, &j); err != nil {
		return BatchJob{}, err
	}
	if j.NotificationID == uuid.Nil || j.EnvID == uuid.Nil || j.CreatedAt.IsZero() || j.Seq < 0 ||
		!j.List && j.Through == uuid.Nil {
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

// Providers that have a delivery queue.
var Providers = []string{"fcm", "apns", "webpush", "hms"}

// DeliveryQueue names a provider's queue.
func DeliveryQueue(provider string) string { return "deliver." + provider }

// DeliveryJob is up to MaxDevicesPerDelivery devices of one provider from one batch. It
// carries device ids, not push tokens: the provider worker reads the token when it
// sends, so tokens stay out of the queue and a device deactivated meanwhile is skipped.
type DeliveryJob struct {
	NotificationID uuid.UUID          `json:"notification_id"`
	EnvID          uuid.UUID          `json:"env_id"`
	CreatedAt      time.Time          `json:"created_at"`
	Seq            int                `json:"seq"`   // the batch
	Chunk          int                `json:"chunk"` // within the batch and provider
	Provider       string             `json:"provider"`
	Messages       map[string]Message `json:"messages"` // by locale key ("" is the default)
	Devices        []DeliveryDevice   `json:"devices"`
}

// DeliveryDevice is one device and the locale key of the message it receives.
type DeliveryDevice struct {
	ID           uuid.UUID `json:"id"`
	SubscriberID uuid.UUID `json:"subscriber_id"`
	Message      string    `json:"message"`
}

// EnqueueDelivery queues j. A job already pending for the same batch, provider and chunk
// counts as success: a batch delivered twice produces the same chunks.
func EnqueueDelivery(ctx context.Context, q queue.Driver, j DeliveryJob, lane queue.Lane) error {
	payload, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = q.Enqueue(ctx, queue.Message{
		Queue: DeliveryQueue(j.Provider), Lane: lane, Kind: KindDeliver, Payload: payload,
		UniqueKey: "deliver:" + j.NotificationID.String() + ":" + strconv.Itoa(j.Seq) + ":" + j.Provider + ":" + strconv.Itoa(j.Chunk),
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
		if _, ok := j.Messages[d.Message]; !ok {
			return DeliveryJob{}, errors.New("pipeline: delivery job names a missing message")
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

// Content is a notification's message as stored (spec 5.1). Workflows and templates
// will add another source of content; inline content stays.
type Content struct {
	Title     string             `json:"title,omitempty"`
	Body      string             `json:"body,omitempty"`
	Data      map[string]string  `json:"data,omitempty"`
	ImageURL  string             `json:"image_url,omitempty"`
	Localized map[string]Variant `json:"localized,omitempty"`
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
