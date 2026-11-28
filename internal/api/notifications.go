package api

import (
	"cmp"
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
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/pipeline"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/webhooks"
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
		if k == "" || len(k) > maxDataKeyLen || reservedDataKeys[k] || strings.HasPrefix(k, "rezify_") || strings.HasPrefix(k, "google.") || strings.HasPrefix(k, "gcm.") || !validText(k) || !validText(v) {
			return out, invalid("data keys must be 1 to 64 characters, not reserved (from, notification, message_type, aps, rezify, rezify_*, google.*, gcm.*), and data must not contain NUL characters")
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
	"accepted":         rezifyv1.NotificationStatus_NOTIFICATION_STATUS_ACCEPTED,
	"planning":         rezifyv1.NotificationStatus_NOTIFICATION_STATUS_PLANNING,
	"planned":          rezifyv1.NotificationStatus_NOTIFICATION_STATUS_PLANNED,
	"pending_approval": rezifyv1.NotificationStatus_NOTIFICATION_STATUS_PENDING_APPROVAL,
	"rejected":         rezifyv1.NotificationStatus_NOTIFICATION_STATUS_REJECTED,
	"expired":          rezifyv1.NotificationStatus_NOTIFICATION_STATUS_EXPIRED,
	"failed":           rezifyv1.NotificationStatus_NOTIFICATION_STATUS_FAILED,
	"cancelled":        rezifyv1.NotificationStatus_NOTIFICATION_STATUS_CANCELLED,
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
	key := req.GetIdempotencyKey()
	if len(key) > maxIdempotencyLn || hasNUL(key) {
		return nil, invalid("idempotency_key must be at most 255 characters")
	}
	if who.member != nil && key != "" {
		return nil, invalid("idempotency_key is for API keys; the dashboard sends each request once")
	}
	aud, err := audience(req.GetAudience())
	if err != nil {
		return nil, err
	}
	// A retry returns the first notification before anything that may have changed
	// since (the workflow, its template, its lane) is looked at. The claim at insert
	// still settles two first requests racing.
	if key != "" {
		if earlier, found, err := n.earlier(ctx, env, who.principal.ServiceID, key); err != nil {
			return nil, err
		} else if found {
			return &rezifyv1.SendNotificationResponse{Notification: toNotification(earlier), Duplicate: true}, nil
		}
	}
	var body pipeline.Content
	var wf db.GetWorkflowForSendRow
	if req.GetWorkflow() != "" {
		if wf, err = n.workflow(ctx, env, req); err != nil {
			return nil, err
		}
		if req.GetLane() != rezifyv1.Lane_LANE_UNSPECIFIED && lane != wf.Lane {
			return nil, invalid("lane must be unset or the workflow's lane")
		}
		lane = wf.Lane
	} else if req.GetPayload() != nil {
		return nil, invalid("payload needs a workflow")
	}
	// Every check that needs no rendering comes first: a refused request costs nothing.
	if who.member == nil && who.principal.Lane != "any" && who.principal.Lane != lane {
		return nil, connect.NewError(connect.CodePermissionDenied, "this key may only send "+who.principal.Lane+" notifications")
	}
	// Lanes are shared by every environment and transactional work always goes first:
	// a broadcast there would delay every tenant's one-time codes (spec 5.2).
	if aud.All && lane == "transactional" {
		return nil, invalid("an audience of all subscribers must use the bulk lane")
	}
	if req.GetWorkflow() != "" {
		if body, err = n.fromWorkflow(wf, req); err != nil {
			return nil, err
		}
	} else if body, err = content(req.GetContent()); err != nil {
		return nil, err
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
	var serviceID, keyID *uuid.UUID // none for a member's send
	held := false
	if who.member == nil {
		serviceID, keyID = &who.principal.ServiceID, &who.principal.KeyID
	} else if held, err = isProduction(ctx, n.st, env); err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("environment", err)
	}
	if held {
		status = "pending_approval"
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
			if held {
				// A member's production send waits for a second member: no outbox row,
				// so nothing plans it until it is approved.
				if err := q.InsertPendingNotification(ctx, db.InsertPendingNotificationParams{
					ID: id, EnvID: env, Lane: lane, Audience: audJSON, Content: contentJSON, CreatedAt: at,
				}); err != nil {
					return err
				}
				if err := q.InsertApproval(ctx, db.InsertApprovalParams{NotificationID: id, EnvID: env, NotificationCreatedAt: at, RequestedBy: who.member.id}); err != nil {
					return err
				}
				return auditAs(ctx, q, env, "notification.approval_requested", "notification:"+id.String(), map[string]any{"lane": lane})
			}
			insert := q.InsertNotification
			if kind == "batch" {
				insert = func(ctx context.Context, p db.InsertNotificationParams) error {
					return q.InsertPlannedNotification(ctx, db.InsertPlannedNotificationParams(p))
				}
			}
			if err := insert(ctx, db.InsertNotificationParams{
				ID: id, EnvID: env, ServiceID: serviceID, ApiKeyID: keyID, Lane: lane,
				Audience: audJSON, Content: contentJSON, IdempotencyKey: optional(key), CreatedAt: at,
			}); err != nil {
				return err
			}
			if err := q.InsertOutbox(ctx, db.InsertOutboxParams{NotificationID: id, EnvID: env, Lane: lane, NotificationCreatedAt: at, Kind: kind}); err != nil {
				return err
			}
			if err := webhooks.EmitNotificationAccepted(ctx, q, env, id, lane, body.Workflow, at); errors.Is(err, webhooks.ErrEventsDropped) {
				n.log.Error("send: notification.accepted could not be written; the notification is accepted", "err", err)
			} else if err != nil {
				return err
			}
			return nil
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
	if !duplicate && !held {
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
	var held, opened int64
	err = n.st.InEnv(ctx, env, func(q *db.Queries) error {
		if row, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: env, ID: id, CreatedAt: at}); err != nil {
			return err
		}
		if counts, err = q.CountDeliveries(ctx, db.CountDeliveriesParams{EnvID: env, NotificationID: id, Since: at}); err != nil {
			return err
		}
		if held, err = q.CountHeld(ctx, db.CountHeldParams{EnvID: env, NotificationID: id}); err != nil {
			return err
		}
		opened, err = q.CountOpens(ctx, db.CountOpensParams{EnvID: env, NotificationID: id})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound
	}
	if err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("get notification", err)
	}
	out := toNotification(row)
	out.Deliveries = &rezifyv1.DeliveryCounts{Held: held, Opened: opened}
	for _, c := range counts {
		addCount(out.Deliveries, c.Status, c.N)
	}
	return &rezifyv1.GetNotificationResponse{Notification: out}, nil
}

const maxPayloadBytes = 16 * 1024

// fromWorkflow builds a notification's content from its workflow and the template's
// latest version, copied in so later edits never change it. A template that does not
// read the subscriber is rendered here, once per locale; one that does is rendered by
// the provider worker for each subscriber.
// earlier returns the notification an idempotency key already names.
func (n *notifications) earlier(ctx context.Context, env, service uuid.UUID, key string) (db.Notification, bool, error) {
	var row db.Notification
	err := n.st.InEnv(ctx, env, func(q *db.Queries) error {
		id, err := q.GetIdempotentNotificationID(ctx, db.GetIdempotentNotificationIDParams{EnvID: env, ServiceID: service, IdempotencyKey: key})
		if err != nil {
			return err
		}
		at, _ := createdAt(id)
		row, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: env, ID: id, CreatedAt: at})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, (&subscribers{st: n.st, log: n.log}).dbError("idempotency lookup", err)
	}
	return row, true, nil
}

// workflow reads a workflow and its template's latest version.
func (n *notifications) workflow(ctx context.Context, env uuid.UUID, req *rezifyv1.SendNotificationRequest) (db.GetWorkflowForSendRow, error) {
	var w db.GetWorkflowForSendRow
	if req.GetContent() != nil {
		return w, invalid("send either content or a workflow, not both")
	}
	if !keyRE.MatchString(req.GetWorkflow()) {
		return w, invalid("workflow must be a key: 1 to 64 lowercase letters, digits, _ and -")
	}
	err := n.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		w, err = q.GetWorkflowForSend(ctx, db.GetWorkflowForSendParams{EnvID: env, Key: req.GetWorkflow()})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) { // also a workflow whose template was never saved
		return w, connect.NewError(connect.CodeNotFound, "workflow not found, or its template has no version")
	}
	if err != nil {
		return w, (&subscribers{st: n.st, log: n.log}).dbError("workflow", err)
	}
	return w, nil
}

// fromWorkflow builds a notification's content from its workflow and the template's
// latest version, copied in so later edits never change it. A template that does not
// read the subscriber is rendered here, once per locale; one that does is rendered by
// the provider worker for each subscriber.
func (n *notifications) fromWorkflow(w db.GetWorkflowForSendRow, req *rezifyv1.SendNotificationRequest) (pipeline.Content, error) {
	payload := []byte("{}")
	if p := req.GetPayload(); p != nil {
		var err error
		if payload, err = json.Marshal(p.AsMap()); err != nil || len(payload) > maxPayloadBytes || hasNUL(string(payload)) {
			return pipeline.Content{}, invalid("payload must be a JSON object of at most 16 KB without NUL characters")
		}
	}
	var c pipeline.Content
	if err := json.Unmarshal(w.Content, &c); err != nil {
		return pipeline.Content{}, (&subscribers{st: n.st, log: n.log}).dbError("template content", err)
	}
	c.Workflow, c.Category, c.Critical, c.TemplateVersion = w.Key, w.Category, w.Critical, int(w.TemplateVersion)
	if w.CapCount != nil && w.CapWindowSeconds != nil {
		c.Cap = &pipeline.FrequencyCap{Count: int(*w.CapCount), WindowSeconds: int(*w.CapWindowSeconds)}
	}
	c.Templated, c.Payload = true, payload
	if w.UsesSubscriber {
		if _, err := pipeline.NewRenderer(c); err != nil {
			return pipeline.Content{}, invalid(err.Error())
		}
		return c, nil
	}
	out, err := pipeline.RenderContent(c)
	if err != nil {
		return pipeline.Content{}, invalid(err.Error())
	}
	return out, nil
}

// isProduction reports whether env is a production environment.
func isProduction(ctx context.Context, st *store.Store, env uuid.UUID) (bool, error) {
	var kind string
	err := st.Admin(ctx, func(q *db.Queries) error {
		e, err := q.GetEnvironment(ctx, env)
		kind = e.Kind
		return err
	})
	return kind == "production", err
}

var (
	errNotPending  = invalid("this send is not waiting for approval: it was already decided, or has expired")
	errOwnSend     = connect.NewError(connect.CodePermissionDenied, "another member must decide on your send")
	errNoSuchSend  = connect.NewError(connect.CodeNotFound, "notification not found")
	errMembersOnly = connect.NewError(connect.CodePermissionDenied, "only dashboard members decide on held sends")
)

// decide approves or rejects a held send, in one transaction with its row locked: the
// requester never decides, and a send already decided is refused.
func (n *notifications) decide(ctx context.Context, envID, id string, approve bool) (*rezifyv1.Notification, error) {
	env, err := environment(ctx, envID)
	if err != nil {
		return nil, err
	}
	who, _ := ctx.Value(ctxKey{}).(caller)
	if who.member == nil {
		return nil, errMembersOnly
	}
	nid, err := uuid.Parse(id)
	if err != nil {
		return nil, errNoSuchSend
	}
	var row db.Notification
	var kind string
	err = n.st.InEnv(ctx, env, func(q *db.Queries) error {
		a, err := q.LockPendingApproval(ctx, db.LockPendingApprovalParams{EnvID: env, NotificationID: nid})
		if errors.Is(err, pgx.ErrNoRows) {
			if _, gerr := q.GetApproval(ctx, db.GetApprovalParams{EnvID: env, NotificationID: nid}); gerr == nil {
				return errNotPending
			}
			return errNoSuchSend
		}
		if err != nil {
			return err
		}
		if a.RequestedBy == who.member.id {
			return errOwnSend
		}
		if row, err = q.GetNotification(ctx, db.GetNotificationParams{EnvID: env, ID: nid, CreatedAt: a.NotificationCreatedAt}); err != nil {
			return err
		}
		decision, to := "rejected", "rejected"
		if approve {
			var aud pipeline.Audience
			if err := json.Unmarshal(row.Audience, &aud); err != nil {
				return err
			}
			decision, to, kind = "approved", "accepted", "plan"
			if !aud.All {
				to, kind = "planned", "batch"
			}
		}
		if moved, err := q.SetNotificationStatusFrom(ctx, db.SetNotificationStatusFromParams{
			EnvID: env, ID: nid, CreatedAt: row.CreatedAt, FromStatus: "pending_approval", ToStatus: to,
		}); err != nil || moved == 0 {
			return errors.Join(err, errNotPending)
		}
		row.Status = to
		if err := q.DecideApproval(ctx, db.DecideApprovalParams{EnvID: env, NotificationID: nid, Decision: decision, DecidedBy: &who.member.id}); err != nil {
			return err
		}
		if approve {
			if err := q.InsertOutbox(ctx, db.InsertOutboxParams{NotificationID: nid, EnvID: env, Lane: row.Lane, NotificationCreatedAt: row.CreatedAt, Kind: kind}); err != nil {
				return err
			}
			var c pipeline.Content
			_ = json.Unmarshal(row.Content, &c)
			if err := webhooks.EmitNotificationAccepted(ctx, q, env, nid, row.Lane, c.Workflow, row.CreatedAt); err != nil && !errors.Is(err, webhooks.ErrEventsDropped) {
				return err
			}
		}
		return auditAs(ctx, q, env, "notification."+decision, "notification:"+nid.String(), map[string]any{})
	})
	switch {
	case errors.Is(err, errNotPending):
		return nil, errNotPending
	case errors.Is(err, errOwnSend), errors.Is(err, errNoSuchSend):
		return nil, err
	case err != nil:
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("decide", err)
	}
	if approve {
		n.dispatch(ctx, pipeline.OutboxJob(nid, env, row.CreatedAt, kind), queue.Lane(row.Lane))
	}
	return toNotification(row), nil
}

func (n *notifications) ApproveNotification(ctx context.Context, req *rezifyv1.ApproveNotificationRequest) (*rezifyv1.ApproveNotificationResponse, error) {
	out, err := n.decide(ctx, req.GetEnvironmentId(), req.GetId(), true)
	if err != nil {
		return nil, err
	}
	return &rezifyv1.ApproveNotificationResponse{Notification: out}, nil
}

func (n *notifications) RejectNotification(ctx context.Context, req *rezifyv1.RejectNotificationRequest) (*rezifyv1.RejectNotificationResponse, error) {
	out, err := n.decide(ctx, req.GetEnvironmentId(), req.GetId(), false)
	if err != nil {
		return nil, err
	}
	return &rezifyv1.RejectNotificationResponse{Notification: out}, nil
}

func (n *notifications) ListPendingApprovals(ctx context.Context, req *rezifyv1.ListPendingApprovalsRequest) (*rezifyv1.ListPendingApprovalsResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	var rows []db.ListPendingApprovalsRow
	if err := n.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListPendingApprovals(ctx, env)
		return err
	}); err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("pending approvals", err)
	}
	out := &rezifyv1.ListPendingApprovalsResponse{}
	for _, r := range rows {
		p := &rezifyv1.PendingApproval{
			Notification: toNotification(db.Notification{ID: r.NotificationID, EnvID: env, Lane: r.Lane, Status: "pending_approval", CreatedAt: r.CreatedAt}),
			RequestedBy:  r.RequestedBy.String(),
		}
		var c, a map[string]any
		if json.Unmarshal(r.Content, &c) == nil {
			p.Content, _ = structpb.NewStruct(c)
		}
		if json.Unmarshal(r.Audience, &a) == nil {
			p.Audience, _ = structpb.NewStruct(a)
		}
		out.Approvals = append(out.Approvals, p)
	}
	return out, nil
}

func (n *notifications) ListNotifications(ctx context.Context, req *rezifyv1.ListNotificationsRequest) (*rezifyv1.ListNotificationsResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	size, err := pageSize(req.GetPageSize())
	if err != nil {
		return nil, err
	}
	p := db.ListNotificationsPageParams{EnvID: env, N: size + 1}
	if tok := req.GetPageToken(); tok != "" {
		at, id, err := parseLogCursor(tok)
		if err != nil {
			return nil, err
		}
		p.BeforeAt, p.BeforeID = &at, id
	}
	var rows []db.ListNotificationsPageRow
	var stats []db.NotificationStatsForRow
	more := false
	if err := n.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		if rows, err = q.ListNotificationsPage(ctx, p); err != nil {
			return err
		}
		if more = len(rows) > int(size); more {
			rows = rows[:size]
		}
		ids := make([]uuid.UUID, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		stats, err = q.NotificationStatsFor(ctx, db.NotificationStatsForParams{EnvID: env, Ids: ids})
		return err
	}); err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("list notifications", err)
	}
	out := &rezifyv1.ListNotificationsResponse{}
	if more {
		last := rows[len(rows)-1]
		out.NextPageToken = logCursor(last.CreatedAt, last.ID)
	}
	counts := make(map[uuid.UUID]*rezifyv1.DeliveryCounts, len(rows))
	for _, s := range stats {
		c := counts[s.NotificationID]
		if c == nil {
			c = &rezifyv1.DeliveryCounts{}
			counts[s.NotificationID] = c
		}
		addCount(c, s.Status, s.N)
	}
	for _, r := range rows {
		lane := rezifyv1.Lane_LANE_BULK
		if r.Lane == "transactional" {
			lane = rezifyv1.Lane_LANE_TRANSACTIONAL
		}
		out.Notifications = append(out.Notifications, &rezifyv1.NotificationSummary{
			Id: r.ID.String(), Status: statusValues[r.Status], Lane: lane, CreatedAt: timestamppb.New(r.CreatedAt),
			Title: r.Title, AudienceAll: r.AudienceAll, AudienceCount: r.AudienceCount,
			Deliveries: cmp.Or(counts[r.ID], &rezifyv1.DeliveryCounts{}),
		})
	}
	return out, nil
}

// addCount adds n outcomes of a status to c. "replaced" (the token moved on) is not shown.
func addCount(c *rezifyv1.DeliveryCounts, status string, n int64) {
	switch status {
	case "sent":
		c.Sent += n
	case "invalid":
		c.Invalid += n
	case "failed":
		c.Failed += n
	case "skipped":
		c.Skipped += n
	case "opened":
		c.Opened += n
	}
}

// estimateCap bounds the count of an audience of everyone, so an estimate stays cheap.
const estimateCap = 1_000_000

func (n *notifications) EstimateAudience(ctx context.Context, req *rezifyv1.EstimateAudienceRequest) (*rezifyv1.EstimateAudienceResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	aud, err := audience(req.GetAudience())
	if err != nil {
		return nil, err
	}
	out := &rezifyv1.EstimateAudienceResponse{}
	if err := n.st.InEnv(ctx, env, func(q *db.Queries) error {
		if aud.All {
			c, err := q.CountSubscribersUpTo(ctx, db.CountSubscribersUpToParams{EnvID: env, Cap: estimateCap + 1})
			out.Subscribers, out.More = min(c, estimateCap), c > estimateCap
			return err
		}
		r, err := q.EstimateListAudience(ctx, db.EstimateListAudienceParams{EnvID: env, ExternalIds: aud.Subscribers})
		out.Subscribers, out.Devices = r.Subscribers, r.Devices
		return err
	}); err != nil {
		return nil, (&subscribers{st: n.st, log: n.log}).dbError("estimate audience", err)
	}
	return out, nil
}
