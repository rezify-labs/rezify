package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/store/db"
)

// ErrEventsDropped reports that a transaction's events could not be written and were
// rolled back to a savepoint: the rest of the transaction is intact and may commit.
var ErrEventsDropped = errors.New("webhooks: events dropped")

// guarded runs f inside a savepoint. If f fails, its writes are undone and
// ErrEventsDropped is returned, so the caller's own writes still commit. Only if the
// savepoint itself cannot be rolled back is the transaction lost.
func guarded(ctx context.Context, q *db.Queries, f func() error) error {
	if err := q.SavepointEvents(ctx); err != nil {
		return err
	}
	if err := f(); err != nil {
		if rerr := q.RollbackToSavepointEvents(ctx); rerr != nil {
			return errors.Join(err, rerr)
		}
		return fmt.Errorf("%w: %w", ErrEventsDropped, err)
	}
	return q.ReleaseSavepointEvents(ctx)
}

// Outcome is one device's final result in a delivery job, as deliveries records it.
type Outcome struct {
	DeviceID, SubscriberID uuid.UUID // SubscriberID is uuid.Nil for an anonymous device
	Status                 string    // sent, failed, invalid, replaced, skipped
	Class                  string    // error class, if any
	ProviderMessageID      string
}

// envelope is an event's body, the exact bytes sent and signed.
type envelope struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"createdAt"`
	Data      any       `json:"data"`
}

type deliveryData struct {
	NotificationID string         `json:"notificationId"`
	Provider       string         `json:"provider"`
	Deliveries     []deliveryItem `json:"deliveries"`
}

type deliveryItem struct {
	DeviceID          string `json:"deviceId"`
	SubscriberID      string `json:"subscriberId,omitempty"`
	ProviderMessageID string `json:"providerMessageId,omitempty"`
	Status            string `json:"status,omitempty"`
	ErrorClass        string `json:"errorClass,omitempty"`
}

type invalidatedData struct {
	Provider string         `json:"provider"`
	Devices  []deliveryItem `json:"devices"`
}

type acceptedData struct {
	NotificationID string `json:"notificationId"`
	Lane           string `json:"lane"`
	Workflow       string `json:"workflow,omitempty"`
}

// wanted reports which of types an environment's enabled endpoints want.
func wanted(ctx context.Context, q *db.Queries, env uuid.UUID) (map[string]bool, error) {
	ts, err := q.WantedEventTypes(ctx, env)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ts))
	for _, t := range ts {
		out[t] = true
	}
	return out, nil
}

// Bodies are kept well under the table's 512 KB check: a body that would pass maxBody
// is split, because a failed event insert would fail the deliveries' transaction too.
const (
	maxBody      = 384 << 10
	maxMessageID = 1024 // provider message ids are short; a longer one is cut
)

type pending struct {
	types, bodies []string
	ids           []uuid.UUID
}

func (p *pending) add(typ string, at time.Time, data any) error {
	id := uuid.Must(uuid.NewV7())
	b, err := json.Marshal(envelope{ID: "evt_" + id.String(), Type: typ, CreatedAt: at.UTC(), Data: data})
	if err != nil {
		return err
	}
	p.ids, p.types, p.bodies = append(p.ids, id), append(p.types, typ), append(p.bodies, string(b))
	return nil
}

// addSplit adds items as one event, or, if the body would be too large, as halves.
func (p *pending) addSplit(typ string, at time.Time, items []deliveryItem, wrap func([]deliveryItem) any) error {
	data := wrap(items)
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if len(b) <= maxBody || len(items) == 1 {
		return p.add(typ, at, data)
	}
	half := len(items) / 2
	if err := p.addSplit(typ, at, items[:half], wrap); err != nil {
		return err
	}
	return p.addSplit(typ, at, items[half:], wrap)
}

func (p *pending) write(ctx context.Context, q *db.Queries, env uuid.UUID, at time.Time) error {
	if len(p.ids) == 0 {
		return nil
	}
	return q.InsertWebhookEvents(ctx, db.InsertWebhookEventsParams{Ids: p.ids, EnvID: env, Types: p.types, Bodies: p.bodies, CreatedAt: at})
}

// EmitDeliveryEvents writes a delivery job's events in the caller's transaction: one
// delivery.sent, one delivery.failed (failed and invalid outcomes) and one
// device.invalidated, each only when an enabled endpoint wants it and it has items.
// Skipped and replaced outcomes are not events.
func EmitDeliveryEvents(ctx context.Context, q *db.Queries, env, notification uuid.UUID, provider string, outs []Outcome) error {
	if len(outs) == 0 {
		return nil
	}
	return guarded(ctx, q, func() error { return emitDelivery(ctx, q, env, notification, provider, outs) })
}

func emitDelivery(ctx context.Context, q *db.Queries, env, notification uuid.UUID, provider string, outs []Outcome) error {
	want, err := wanted(ctx, q, env)
	if err != nil || (!want[EventDeliverySent] && !want[EventDeliveryFailed] && !want[EventDeviceInvalidated]) {
		return err
	}
	var subs []uuid.UUID
	for _, o := range outs {
		if o.SubscriberID != uuid.Nil && !slices.Contains(subs, o.SubscriberID) {
			subs = append(subs, o.SubscriberID)
		}
	}
	ext := map[uuid.UUID]string{}
	if len(subs) > 0 {
		rows, err := q.ListExternalIDs(ctx, db.ListExternalIDsParams{EnvID: env, Ids: subs})
		if err != nil {
			return err
		}
		for _, r := range rows {
			ext[r.ID] = r.ExternalID
		}
	}
	var sent, failed, inv []deliveryItem
	for _, o := range outs {
		item := deliveryItem{DeviceID: o.DeviceID.String(), SubscriberID: ext[o.SubscriberID]}
		switch o.Status {
		case "sent":
			item.ProviderMessageID = o.ProviderMessageID
			if len(item.ProviderMessageID) > maxMessageID {
				item.ProviderMessageID = item.ProviderMessageID[:maxMessageID]
			}
			sent = append(sent, item)
		case "failed", "invalid":
			if o.Status == "invalid" {
				inv = append(inv, item)
			}
			item.Status, item.ErrorClass = o.Status, o.Class
			failed = append(failed, item)
		}
	}
	n := notification.String()
	delivery := func(items []deliveryItem) any {
		return deliveryData{NotificationID: n, Provider: provider, Deliveries: items}
	}
	devices := func(items []deliveryItem) any { return invalidatedData{Provider: provider, Devices: items} }
	at := time.Now()
	var p pending
	for _, e := range []struct {
		typ   string
		items []deliveryItem
		wrap  func([]deliveryItem) any
	}{
		{EventDeliverySent, sent, delivery},
		{EventDeliveryFailed, failed, delivery},
		{EventDeviceInvalidated, inv, devices},
	} {
		if want[e.typ] && len(e.items) > 0 {
			if err := p.addSplit(e.typ, at, e.items, e.wrap); err != nil {
				return err
			}
		}
	}
	return p.write(ctx, q, env, at)
}

// EmitNotificationAccepted writes notification.accepted in the caller's transaction,
// when an enabled endpoint wants it.
func EmitNotificationAccepted(ctx context.Context, q *db.Queries, env, notification uuid.UUID, lane, workflow string, at time.Time) error {
	return guarded(ctx, q, func() error { return emitAccepted(ctx, q, env, notification, lane, workflow, at) })
}

func emitAccepted(ctx context.Context, q *db.Queries, env, notification uuid.UUID, lane, workflow string, at time.Time) error {
	want, err := wanted(ctx, q, env)
	if err != nil || !want[EventNotificationAccepted] {
		return err
	}
	var p pending
	if err := p.add(EventNotificationAccepted, at, acceptedData{NotificationID: notification.String(), Lane: lane, Workflow: workflow}); err != nil {
		return err
	}
	return p.write(ctx, q, env, at)
}

type openedData struct {
	NotificationID string    `json:"notificationId"`
	DeviceID       string    `json:"deviceId"`
	SubscriberID   string    `json:"subscriberId,omitempty"` // the external id
	OpenedAt       time.Time `json:"openedAt"`
}

// EmitDeliveryOpened writes delivery.opened in the caller's transaction, when an enabled
// endpoint wants it. subscriber is the external id, empty for an anonymous device.
func EmitDeliveryOpened(ctx context.Context, q *db.Queries, env, notification, device uuid.UUID, subscriber string, at time.Time) error {
	return guarded(ctx, q, func() error {
		want, err := wanted(ctx, q, env)
		if err != nil || !want[EventDeliveryOpened] {
			return err
		}
		var p pending
		if err := p.add(EventDeliveryOpened, at, openedData{NotificationID: notification.String(), DeviceID: device.String(), SubscriberID: subscriber, OpenedAt: at}); err != nil {
			return err
		}
		return p.write(ctx, q, env, at)
	})
}
