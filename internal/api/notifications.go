package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Limits on a notification (spec 5.1). A variant is what one device receives; providers
// cap payloads at about 4 KB, and the rest is left for their envelope.
const (
	maxAudienceIDs   = 1000
	maxAudienceBytes = 60_000 // the stored audience is capped at 64 KiB
	maxLocaleLen     = 35
	maxVariantBytes  = 3500
	maxLocales       = 50
	maxDataKeys      = 30
	maxDataKeyLen    = 64
	maxImageURLLen   = 1024
	maxIdempotencyLn = 255
	enqueueTimeout   = 2 * time.Second
	outboxTimeout    = 2 * time.Second
)

// Keys a message's data cannot use: FCM reserves the first three, and the APNs payload
// carries the alert in "aps" and Rezify's own fields (the image) in "rezify".
var reservedDataKeys = map[string]bool{"from": true, "notification": true, "message_type": true, "aps": true, "rezify": true}

type notifications struct {
	st     *store.Store
	q      queue.Driver // nil: the scheduler's outbox sweeper queues every plan job
	log    *slog.Logger
	queued throttle
}

// createdAt is the time inside a UUIDv7, which is the notification's created_at and so
// names its partition.
func createdAt(id uuid.UUID) (time.Time, bool) {
	if id.Version() != 7 {
		return time.Time{}, false
	}
	ms := int64(binary.BigEndian.Uint64(append([]byte{0, 0}, id[:6]...))) //nolint:gosec // 48 bits fit
	return time.UnixMilli(ms).UTC(), true
}

func validImageURL(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && len(s) <= maxImageURLLen && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func validText(s string) bool { return utf8.ValidString(s) && !hasNUL(s) }

// content checks a request's content and returns it as stored.
func content(c *rezifyv1.Content) (pipeline.Content, error) {
	out := pipeline.Content{Title: c.GetTitle(), Body: c.GetBody(), ImageURL: c.GetImageUrl(), Data: c.GetData()}
	if out.Title == "" && out.Body == "" {
		return out, invalid("content needs a title or a body")
	}
	if !validText(out.Title) || !validText(out.Body) {
		return out, invalid("title and body must be text without NUL characters")
	}
	if !validImageURL(out.ImageURL) {
		return out, invalid("image_url must be an https URL of at most 1024 characters")
	}
	if len(out.Data) > maxDataKeys {
		return out, invalid("data can have at most 30 keys")
	}
	for k, v := range out.Data {
		if k == "" || len(k) > maxDataKeyLen || reservedDataKeys[k] || strings.HasPrefix(k, "google.") || strings.HasPrefix(k, "gcm.") || !validText(k) || !validText(v) {
			return out, invalid("data keys must be 1 to 64 characters, not reserved (from, notification, message_type, aps, rezify, google.*, gcm.*), and data must not contain NUL characters")
		}
	}
	if len(c.GetLocalized()) > maxLocales {
		return out, invalid("content can have at most 50 locales")
	}
	locales := []string{""}
	for loc, v := range c.GetLocalized() {
		if len(loc) > maxLocaleLen || !localeRE.MatchString(loc) {
			return out, invalid("localized keys must be BCP 47 locales such as bn-BD")
		}
		if v.GetTitle() == "" && v.GetBody() == "" && v.GetImageUrl() == "" {
			return out, invalid("a localized variant needs a title, a body or an image")
		}
		if !validText(v.GetTitle()) || !validText(v.GetBody()) || !validImageURL(v.GetImageUrl()) {
			return out, invalid("localized variants must be text without NUL characters, with https image URLs")
		}
		if out.Localized == nil {
			out.Localized = map[string]pipeline.Variant{}
		}
		out.Localized[loc] = pipeline.Variant{Title: v.GetTitle(), Body: v.GetBody(), ImageURL: v.GetImageUrl()}
		locales = append(locales, loc)
	}
	for _, loc := range locales {
		b, _ := json.Marshal(out.For(loc))
		if len(b) > maxVariantBytes {
			return out, invalid("each variant (title, body, data and image together) must fit in 3.5 KB")
		}
	}
	return out, nil
}

func audience(a *rezifyv1.Audience) (pipeline.Audience, error) {
	switch t := a.GetTarget().(type) {
	case *rezifyv1.Audience_All:
		if !t.All {
			return pipeline.Audience{}, invalid("audience.all must be true when set")
		}
		return pipeline.Audience{All: true}, nil
	case *rezifyv1.Audience_Subscribers:
		ids := t.Subscribers.GetExternalIds()
		if len(ids) == 0 || len(ids) > maxAudienceIDs {
			return pipeline.Audience{}, invalid("audience.subscribers must list 1 to 1000 external ids")
		}
		seen := make(map[string]bool, len(ids))
		out := make([]string, 0, len(ids))
		size := 0
		for _, id := range ids {
			if err := validExternalID(id); err != nil {
				return pipeline.Audience{}, err
			}
			if size += len(id) + 3; size > maxAudienceBytes { // quotes and a comma each
				return pipeline.Audience{}, invalid("audience.subscribers must total at most 60,000 bytes")
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		return pipeline.Audience{Subscribers: out}, nil
	default:
		return pipeline.Audience{}, invalid("audience must name subscribers or all")
	}
}

var laneNames = map[rezifyv1.Lane]string{
	rezifyv1.Lane_LANE_UNSPECIFIED:   "bulk",
	rezifyv1.Lane_LANE_BULK:          "bulk",
	rezifyv1.Lane_LANE_TRANSACTIONAL: "transactional",
}

var statusValues = map[string]rezifyv1.NotificationStatus{
	"accepted":  rezifyv1.NotificationStatus_NOTIFICATION_STATUS_ACCEPTED,
	"planning":  rezifyv1.NotificationStatus_NOTIFICATION_STATUS_PLANNING,
	"planned":   rezifyv1.NotificationStatus_NOTIFICATION_STATUS_PLANNED,
	"failed":    rezifyv1.NotificationStatus_NOTIFICATION_STATUS_FAILED,
	"cancelled": rezifyv1.NotificationStatus_NOTIFICATION_STATUS_CANCELLED,
}

func toNotification(n db.Notification) *rezifyv1.Notification {
	lane := rezifyv1.Lane_LANE_BULK
	if n.Lane == "transactional" {
		lane = rezifyv1.Lane_LANE_TRANSACTIONAL
	}
	return &rezifyv1.Notification{Id: n.ID.String(), Status: statusValues[n.Status], Lane: lane, CreatedAt: timestamppb.New(n.CreatedAt)}
}

// noPartition reports an insert outside every partition, which happens only if the
// scheduler has not run for months: a check violation on notifications that names no
// constraint (the message text is translated, so it is not used).
func noPartition(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23514" && pg.TableName == "notifications" && pg.ConstraintName == ""
}

func (n *notifications) SendNotification(ctx context.Context, req *rezifyv1.SendNotificationRequest) (*rezifyv1.SendNotificationResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	who, _ := ctx.Value(ctxKey{}).(caller)
	lane, ok := laneNames[req.GetLane()]
	if !ok {
		return nil, invalid("lane must be transactional or bulk")
	}
	if who.principal.Lane != "any" && who.principal.Lane != lane {
		return nil, connect.NewError(connect.CodePermissionDenied, "this key may only send "+who.principal.Lane+" notifications")
	}
	aud, err := audience(req.GetAudience())
	if err != nil {
		return nil, err
	}
	// Lanes are shared by every environment and transactional work always goes first:
	// a broadcast there would delay every tenant's one-time codes (spec 5.2).
	if aud.All && lane == "transactional" {
		return nil, invalid("an audience of all subscribers must use the bulk lane")
	}
	body, err := content(req.GetContent())
	if err != nil {
		return nil, err
	}
	key := req.GetIdempotencyKey()
	if len(key) > maxIdempotencyLn || hasNUL(key) {
		return nil, invalid("idempotency_key must be at most 255 characters")
	}
	audJSON, _ := json.Marshal(aud)
	contentJSON, _ := json.Marshal(body)

	id := uuid.Must(uuid.NewV7())
	at, _ := createdAt(id)
	// A list is one batch: the API plans it itself and the worker gets it straight away.
	// Only a broadcast needs the planner, which pages through every subscriber.
	kind, status := "plan", "accepted"
	if !aud.All {
		kind, status = "batch", "planned"
	}
	row := db.Notification{ID: id, EnvID: env, Lane: lane, Status: status, CreatedAt: at}
	duplicate := false
	insert := func() error {
		duplicate = false
		return n.st.InEnv(ctx, env, func(q *db.Queries) error {
			if key != "" {
				claimed, err := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{EnvID: env, ServiceID: who.principal.ServiceID, IdempotencyKey: key, NotificationID: id})
				if err != nil {
					return err
				}
				if claimed == 0 {
					duplicate = true
					earlier, err := q.GetIdempotentNotificationID(ctx, db.GetIdempotentNotificationIDParams{EnvID: env, ServiceID: who.principal.ServiceID, IdempotencyKey: key})
					if err != nil {
						return err
					}
					eAt, _ := createdAt(earlier)
					row, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: env, ID: earlier, CreatedAt: eAt})
					return err
				}
			}
			insert := q.InsertNotification
			if kind == "batch" {
				insert = func(ctx context.Context, p db.InsertNotificationParams) error {
					return q.InsertPlannedNotification(ctx, db.InsertPlannedNotificationParams(p))
				}
			}
			if err := insert(ctx, db.InsertNotificationParams{
				ID: id, EnvID: env, ServiceID: &who.principal.ServiceID, ApiKeyID: &who.principal.KeyID, Lane: lane,
				Audience: audJSON, Content: contentJSON, IdempotencyKey: optional(key), CreatedAt: at,
			}); err != nil {
				return err
			}
			return q.InsertOutbox(ctx, db.InsertOutboxParams{NotificationID: id, EnvID: env, Lane: lane, NotificationCreatedAt: at, Kind: kind})
		})
	}
	err = insert()
	if noPartition(err) {
		if perr := n.st.Admin(ctx, func(q *db.Queries) error {
			_, err := q.EnsureNotificationPartitions(ctx, store.PartitionMonthsAhead)
			return err
		}); perr == nil {
			err = insert()
		}
	}
	if err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("send notification", err)
	}
	if !duplicate {
		n.dispatch(ctx, pipeline.OutboxJob(id, env, at, kind), queue.Lane(lane))
	}
	return &rezifyv1.SendNotificationResponse{Notification: toNotification(row), Duplicate: duplicate}, nil
}

// dispatch queues the outbox row's job (a plan job, or a list's batch) and clears the
// row. Any failure leaves the row for the scheduler's sweeper, so an accepted
// notification is never lost to a queue outage.
func (n *notifications) dispatch(ctx context.Context, j pipeline.Outboxed, lane queue.Lane) {
	if n.q == nil {
		return
	}
	base := context.WithoutCancel(ctx)
	qctx, cancel := context.WithTimeout(base, enqueueTimeout)
	err := j.Enqueue(qctx, n.q, lane)
	cancel()
	if err == nil { // its own time: a slow enqueue must not leave the row to be queued again
		dctx, cancel := context.WithTimeout(base, outboxTimeout)
		err = n.st.Admin(dctx, func(q *db.Queries) error { return q.DeleteOutbox(dctx, j.NotificationID()) })
		cancel()
	}
	if err != nil && n.queued.ok() {
		n.log.Warn("api: job left to the outbox sweeper", "err", err)
	}
}

func (n *notifications) GetNotification(ctx context.Context, req *rezifyv1.GetNotificationRequest) (*rezifyv1.GetNotificationResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetNotificationId())
	if err != nil {
		return nil, invalid("notification_id must be a UUID")
	}
	notFound := connect.NewError(connect.CodeNotFound, "notification not found")
	at, ok := createdAt(id)
	if !ok {
		return nil, notFound
	}
	var row db.Notification
	var counts []db.CountDeliveriesRow
	err = n.st.InEnv(ctx, env, func(q *db.Queries) error {
		if row, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: env, ID: id, CreatedAt: at}); err != nil {
			return err
		}
		counts, err = q.CountDeliveries(ctx, db.CountDeliveriesParams{EnvID: env, NotificationID: id, Since: at})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("get notification", err)
	}
	out := toNotification(row)
	out.Deliveries = &rezifyv1.DeliveryCounts{}
	for _, c := range counts {
		switch c.Status {
		case "sent":
			out.Deliveries.Sent = c.N
		case "invalid":
			out.Deliveries.Invalid = c.N
		case "failed":
			out.Deliveries.Failed = c.N
		}
	}
	return &rezifyv1.GetNotificationResponse{Notification: out}, nil
}
