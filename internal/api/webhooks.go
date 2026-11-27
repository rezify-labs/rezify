package api

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/rezify-labs/rezify/internal/egress"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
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
	log   *slog.Logger
}

func newWebhookAPI(st *store.Store, keys *secrets.KeyRing, guard *egress.Guard, log *slog.Logger) *webhookAPI {
	w := &webhookAPI{st: st, guard: guard, log: log}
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
		return invalid("events must list 1 to 4 of notification.accepted, delivery.sent, delivery.failed and device.invalidated, each once")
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
	return who.principal.ServiceID.String()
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
	for _, r := range rows {
		out.Endpoints = append(out.Endpoints, toEndpoint(r, nil))
	}
	return out, nil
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
	return &rezifyv1.GetWebhookEndpointResponse{Endpoint: toEndpoint(ep, previous)}, nil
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
