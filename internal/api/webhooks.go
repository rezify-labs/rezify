package api

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/rezify-labs/rezify/internal/egress"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/webhooks"
)

const (
	maxWebhookDescription = 200
	defaultSecretOverlap  = 24 * time.Hour
)

// webhookAPI serves WebhookService (spec 4.1).
type webhookAPI struct {
	st    *store.Store
	svc   *webhooks.Service // nil without master keys
	guard *egress.Guard
	q     queue.Driver
	log   *slog.Logger
}

func newWebhookAPI(st *store.Store, keys *secrets.KeyRing, guard *egress.Guard, q queue.Driver, log *slog.Logger) *webhookAPI {
	w := &webhookAPI{st: st, guard: guard, q: q, log: log}
	if w.guard == nil {
		w.guard = &egress.Guard{}
	}
	if keys != nil {
		w.svc = webhooks.New(st, keys)
	}
	return w
}

var errWebhookNotFound = connect.NewError(connect.CodeNotFound, "webhook endpoint not found")

func (w *webhookAPI) dbError(op string, err error) error {
	switch {
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, webhooks.ErrNotFound):
		return errWebhookNotFound
	case errors.Is(err, webhooks.ErrTooMany):
		return connect.NewError(connect.CodeResourceExhausted, err.Error())
	}
	w.log.Error("webhooks: "+op+" failed", "err", err)
	return connect.NewError(connect.CodeInternal, "internal error")
}

// checkEndpoint validates what a create or update sets. The URL goes through the egress
// guard, which also resolves it.
func (w *webhookAPI) checkEndpoint(ctx context.Context, url string, events []string, description string) error {
	if len(description) > maxWebhookDescription || hasNUL(description) {
		return invalid("description must be at most 200 characters")
	}
	if err := webhooks.ValidEvents(events); err != nil {
		return invalid("events must list 1 to 5 of notification.accepted, delivery.sent, delivery.failed, device.invalidated and delivery.opened, each once")
	}
	if _, err := w.guard.CheckURL(ctx, url); err != nil {
		if errors.Is(err, egress.ErrBlocked) {
			return invalid("url must not point to a private, loopback, link-local or otherwise internal address")
		}
		return invalid("url: " + strings.TrimPrefix(err.Error(), "egress: "))
	}
	return nil
}

func endpointID(id string) (uuid.UUID, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, errWebhookNotFound // never says whether an id exists, or echoes it
	}
	return u, nil
}

func toEndpoint(e db.WebhookEndpoint, previousExpires *time.Time) *rezifyv1.WebhookEndpoint {
	out := &rezifyv1.WebhookEndpoint{
		Id: e.ID.String(), Url: e.Url, Events: e.Events, Description: e.Description, Enabled: e.Enabled,
		CreatedAt: timestamppb.New(e.CreatedAt), UpdatedAt: timestamppb.New(e.UpdatedAt),
	}
	if e.DisabledReason != nil {
		out.DisabledReason = *e.DisabledReason
	}
	if previousExpires != nil {
		out.PreviousSecretExpiresAt = timestamppb.New(*previousExpires)
	}
	return out
}

func actor(ctx context.Context) string {
	who, _ := ctx.Value(ctxKey{}).(caller)
	return actorRef(who)
}

func (w *webhookAPI) CreateWebhookEndpoint(ctx context.Context, req *rezifyv1.CreateWebhookEndpointRequest) (*rezifyv1.CreateWebhookEndpointResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	if w.svc == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "webhook secrets are sealed with the master keys: set REZIFY_MASTER_KEYS")
	}
	if err := w.checkEndpoint(ctx, req.GetUrl(), req.GetEvents(), req.GetDescription()); err != nil {
		return nil, err
	}
	ep, secret, err := w.svc.Create(ctx, env, req.GetUrl(), req.GetEvents(), req.GetDescription(), actor(ctx))
	if err != nil {
		return nil, w.dbError("create", err)
	}
	return &rezifyv1.CreateWebhookEndpointResponse{Endpoint: toEndpoint(ep, nil), Secret: secret}, nil
}

func (w *webhookAPI) ListWebhookEndpoints(ctx context.Context, req *rezifyv1.ListWebhookEndpointsRequest) (*rezifyv1.ListWebhookEndpointsResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	var rows []db.WebhookEndpoint
	if err := w.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		rows, err = q.ListWebhookEndpoints(ctx, db.ListWebhookEndpointsParams{EnvID: env, After: uuid.Nil, MaxRows: webhooks.MaxEndpoints})
		return err
	}); err != nil {
		return nil, w.dbError("list", err)
	}
	out := &rezifyv1.ListWebhookEndpointsResponse{Endpoints: make([]*rezifyv1.WebhookEndpoint, 0, len(rows))}
	full, err := seesFullWebhookURLs(ctx, env)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out.Endpoints = append(out.Endpoints, redactFor(full, toEndpoint(r, nil)))
	}
	return out, nil
}

// seesFullWebhookURLs reports whether the caller may see endpoint URLs with their query,
// which may hold a receiver's token: service keys (they need webhooks:write) and members
// who may change endpoints. Viewers see the URL without it.
func seesFullWebhookURLs(ctx context.Context, env uuid.UUID) (bool, error) {
	c, _ := ctx.Value(ctxKey{}).(caller)
	if c.member == nil {
		return true, nil
	}
	r, err := c.member.rank(ctx, env)
	if err != nil {
		return false, connect.NewError(connect.CodeUnavailable, "authorization is temporarily unavailable")
	}
	return r >= envPermNeeds[permEnvAdmin], nil
}

func redactFor(full bool, e *rezifyv1.WebhookEndpoint) *rezifyv1.WebhookEndpoint {
	if !full {
		e.Url = webhooks.RedactURL(e.Url)
	}
	return e
}

func (w *webhookAPI) GetWebhookEndpoint(ctx context.Context, req *rezifyv1.GetWebhookEndpointRequest) (*rezifyv1.GetWebhookEndpointResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := endpointID(req.GetId())
	if err != nil {
		return nil, err
	}
	var ep db.WebhookEndpoint
	var previous *time.Time
	if err := w.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		if ep, err = q.GetWebhookEndpoint(ctx, db.GetWebhookEndpointParams{EnvID: env, ID: id}); err != nil {
			return err
		}
		secrets, err := q.ListValidWebhookSecrets(ctx, db.ListValidWebhookSecretsParams{EnvID: env, EndpointID: id})
		if len(secrets) == 2 {
			previous = secrets[1].ExpiresAt
		}
		return err
	}); err != nil {
		return nil, w.dbError("get", err)
	}
	full, err := seesFullWebhookURLs(ctx, env)
	if err != nil {
		return nil, err
	}
	return &rezifyv1.GetWebhookEndpointResponse{Endpoint: redactFor(full, toEndpoint(ep, previous))}, nil
}

func (w *webhookAPI) UpdateWebhookEndpoint(ctx context.Context, req *rezifyv1.UpdateWebhookEndpointRequest) (*rezifyv1.UpdateWebhookEndpointResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := endpointID(req.GetId())
	if err != nil {
		return nil, err
	}
	if err := w.checkEndpoint(ctx, req.GetUrl(), req.GetEvents(), req.GetDescription()); err != nil {
		return nil, err
	}
	var ep db.WebhookEndpoint
	if err := w.st.InEnv(ctx, env, func(q *db.Queries) error {
		var err error
		if ep, err = q.UpdateWebhookEndpoint(ctx, db.UpdateWebhookEndpointParams{
			EnvID: env, ID: id, Url: req.GetUrl(), Events: req.GetEvents(), Description: req.GetDescription(), Enabled: req.Enabled,
		}); err != nil {
			return err
		}
		return auditAs(ctx, q, env, "webhook_endpoint.updated", "webhook_endpoint:"+id.String(), map[string]any{
			"url": webhooks.RedactURL(req.GetUrl()), "events": req.GetEvents(), "enabled": ep.Enabled,
		})
	}); err != nil {
		return nil, w.dbError("update", err)
	}
	return &rezifyv1.UpdateWebhookEndpointResponse{Endpoint: toEndpoint(ep, nil)}, nil
}

func (w *webhookAPI) DeleteWebhookEndpoint(ctx context.Context, req *rezifyv1.DeleteWebhookEndpointRequest) (*rezifyv1.DeleteWebhookEndpointResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := endpointID(req.GetId())
	if err != nil {
		return nil, err
	}
	if err := w.st.InEnv(ctx, env, func(q *db.Queries) error {
		n, err := q.DeleteWebhookEndpoint(ctx, db.DeleteWebhookEndpointParams{EnvID: env, ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return pgx.ErrNoRows
		}
		return auditAs(ctx, q, env, "webhook_endpoint.deleted", "webhook_endpoint:"+id.String(), map[string]any{})
	}); err != nil {
		return nil, w.dbError("delete", err)
	}
	return &rezifyv1.DeleteWebhookEndpointResponse{}, nil
}

func (w *webhookAPI) RotateWebhookSecret(ctx context.Context, req *rezifyv1.RotateWebhookSecretRequest) (*rezifyv1.RotateWebhookSecretResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := endpointID(req.GetId())
	if err != nil {
		return nil, err
	}
	if w.svc == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "webhook secrets are sealed with the master keys: set REZIFY_MASTER_KEYS")
	}
	overlap := defaultSecretOverlap
	if req.OverlapSeconds != nil {
		s := req.GetOverlapSeconds()
		if s < 0 || s > int64(webhooks.MaxOverlap.Seconds()) {
			return nil, invalid("overlap_seconds must be 0 to 604800")
		}
		overlap = time.Duration(s) * time.Second
	}
	secret, err := w.svc.Rotate(ctx, env, id, overlap, actor(ctx))
	if err != nil {
		return nil, w.dbError("rotate", err)
	}
	return &rezifyv1.RotateWebhookSecretResponse{Secret: secret}, nil
}

const (
	defaultLogPage = 50
	maxLogPage     = 100
	logRetention   = 30 * 24 * time.Hour
)

var errBadPageToken = invalid("page_token is not one this API returned")

// logCursor is a page token: the last row's time and id, opaque to callers.
func logCursor(ts time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(ts.UnixNano(), 10) + ":" + id.String()))
}

func parseLogCursor(tok string) (time.Time, uuid.UUID, error) {
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return time.Time{}, uuid.Nil, errBadPageToken
	}
	ns, id, ok := strings.Cut(string(b), ":")
	n, nerr := strconv.ParseInt(ns, 10, 64)
	u, uerr := uuid.Parse(id)
	if !ok || nerr != nil || uerr != nil {
		return time.Time{}, uuid.Nil, errBadPageToken
	}
	return time.Unix(0, n), u, nil
}

func (w *webhookAPI) ListWebhookDeliveries(ctx context.Context, req *rezifyv1.ListWebhookDeliveriesRequest) (*rezifyv1.ListWebhookDeliveriesResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := endpointID(req.GetId())
	if err != nil {
		return nil, err
	}
	size := int(req.GetPageSize())
	switch {
	case size == 0:
		size = defaultLogPage
	case size < 0 || size > maxLogPage:
		return nil, invalid("page_size must be 1 to 100")
	}
	beforeTS, beforeID := time.Now().Add(time.Hour), uuid.Max
	if tok := req.GetPageToken(); tok != "" {
		if beforeTS, beforeID, err = parseLogCursor(tok); err != nil {
			return nil, err
		}
	}
	var rows []db.ListWebhookDeliveriesRow
	if err := w.st.InEnv(ctx, env, func(q *db.Queries) error {
		if _, err := q.GetWebhookEndpoint(ctx, db.GetWebhookEndpointParams{EnvID: env, ID: id}); err != nil {
			return err
		}
		p := db.ListWebhookDeliveriesParams{
			EnvID: env, EndpointID: id, Since: time.Now().Add(-logRetention), BeforeTs: beforeTS, BeforeID: beforeID,
			MaxRows: int32(size + 1), //nolint:gosec // at most 101
		}
		var err error
		if req.GetFailedOnly() {
			var fr []db.ListFailedWebhookDeliveriesRow
			fr, err = q.ListFailedWebhookDeliveries(ctx, db.ListFailedWebhookDeliveriesParams(p))
			for _, r := range fr {
				rows = append(rows, db.ListWebhookDeliveriesRow(r))
			}
			return err
		}
		rows, err = q.ListWebhookDeliveries(ctx, p)
		return err
	}); err != nil {
		return nil, w.dbError("list deliveries", err)
	}
	out := &rezifyv1.ListWebhookDeliveriesResponse{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		out.NextPageToken = logCursor(last.Ts, last.ID)
	}
	for _, r := range rows {
		d := &rezifyv1.WebhookDelivery{
			Id: r.ID.String(), EventId: "evt_" + r.EventID.String(), EventType: r.EventType, Attempt: r.Attempt,
			Outcome: r.Outcome, Reason: r.Reason, DurationMs: r.DurationMs, At: timestamppb.New(r.Ts), Replay: r.Replay,
		}
		if r.StatusCode != nil {
			d.StatusCode = *r.StatusCode
		}
		out.Deliveries = append(out.Deliveries, d)
	}
	return out, nil
}

var (
	errEventNotFound = connect.NewError(connect.CodeNotFound, "event not found")
	errNotSubscribed = invalid("the endpoint does not subscribe to this event's type")
)

func (w *webhookAPI) ReplayWebhookEvent(ctx context.Context, req *rezifyv1.ReplayWebhookEventRequest) (*rezifyv1.ReplayWebhookEventResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := endpointID(req.GetId())
	if err != nil {
		return nil, err
	}
	ev, err := uuid.Parse(strings.TrimPrefix(req.GetEventId(), "evt_"))
	if err != nil {
		return nil, errEventNotFound
	}
	if w.q == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "replay needs the job queue")
	}
	errDisabled := connect.NewError(connect.CodeFailedPrecondition, "the endpoint is disabled: enable it first")
	err = w.st.InEnv(ctx, env, func(q *db.Queries) error {
		ep, err := q.GetWebhookEndpoint(ctx, db.GetWebhookEndpointParams{EnvID: env, ID: id})
		if err != nil {
			return err
		}
		if !ep.Enabled {
			return errDisabled
		}
		e, err := q.GetWebhookEvent(ctx, db.GetWebhookEventParams{EnvID: env, ID: ev})
		if errors.Is(err, pgx.ErrNoRows) {
			return errEventNotFound
		} else if err != nil {
			return err
		}
		if !slices.Contains(ep.Events, e.Type) {
			return errNotSubscribed
		}
		return nil
	})
	if errors.Is(err, errEventNotFound) || errors.Is(err, errDisabled) || errors.Is(err, errNotSubscribed) {
		return nil, err
	}
	if err != nil {
		return nil, w.dbError("replay", err)
	}
	if err := webhooks.EnqueueReplay(ctx, w.q, env, id, ev); err != nil {
		w.log.Error("webhooks: queueing a replay failed", "err", err)
		return nil, connect.NewError(connect.CodeUnavailable, "the job queue is unavailable; try again")
	}
	// Audited once queued, so the log never records a replay that was not.
	if err := w.st.InEnv(ctx, env, func(q *db.Queries) error {
		return auditAs(ctx, q, env, "webhook_event.replayed", "webhook_endpoint:"+id.String(), map[string]any{"event": "evt_" + ev.String()})
	}); err != nil {
		w.log.Error("webhooks: auditing a replay failed", "err", err)
	}
	return &rezifyv1.ReplayWebhookEventResponse{}, nil
}
