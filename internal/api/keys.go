package api

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/rezify-labs/rezify/internal/auth"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// keyAPI serves KeyService to the dashboard (admins of the app).
type keyAPI struct {
	st  *store.Store
	log *slog.Logger
}

var errNoKey = connect.NewError(connect.CodeNotFound, "key not found")

func ts(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

func (k *keyAPI) ListKeys(ctx context.Context, req *rezifyv1.ListKeysRequest) (*rezifyv1.ListKeysResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	var rows []db.ListKeysForEnvironmentRow
	if err := k.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		rows, err = q.ListKeysForEnvironment(ctx, env)
		return err
	}); err != nil {
		return nil, (&subscribers{st: k.st, log: k.log}).dbError("list keys", err)
	}
	out := &rezifyv1.ListKeysResponse{}
	for _, r := range rows {
		out.Keys = append(out.Keys, &rezifyv1.ApiKey{
			Id: r.ID.String(), Service: r.ServiceName, Prefix: r.DisplayPrefix, Live: r.Live, Scopes: r.Scopes, Lane: r.Lane,
			ExpiresAt: ts(r.ExpiresAt), RevokedAt: ts(r.RevokedAt), LastUsedAt: ts(r.LastUsedAt), CreatedAt: timestamppb.New(r.CreatedAt),
			Environments: int32(len(r.EnvIds)), //nolint:gosec // at most 100
		})
	}
	return out, nil
}

func (k *keyAPI) CreateKey(ctx context.Context, req *rezifyv1.CreateKeyRequest) (*rezifyv1.CreateKeyResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.GetService())
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(name, 0) {
		return nil, invalid("service must be 1 to 100 characters")
	}
	days := req.GetExpiresInDays()
	if days < 0 || days > 3650 {
		return nil, invalid("expires_in_days must be 0 (never) to 3650")
	}
	var expires *time.Time
	if days > 0 {
		t := time.Now().Add(time.Duration(days) * 24 * time.Hour)
		expires = &t
	}
	var svc db.Service
	if err := k.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		svc, err = q.GetServiceByName(ctx, name)
		if errors.Is(err, pgx.ErrNoRows) {
			svc, err = q.CreateService(ctx, db.CreateServiceParams{ID: uuid.Must(uuid.NewV7()), Name: name})
		}
		return err
	}); err != nil {
		return nil, (&subscribers{st: k.st, log: k.log}).dbError("service", err)
	}
	who, _ := ctx.Value(ctxKey{}).(caller)
	secret, row, err := auth.New(k.st).CreateKey(ctx, auth.CreateKeyRequest{
		ServiceID: svc.ID, EnvIDs: []uuid.UUID{env}, Scopes: req.GetScopes(), Lane: req.GetLane(), ExpiresAt: expires, Actor: memberID(who),
	})
	if errors.Is(err, auth.ErrBadKeyRequest) {
		// auth's rule messages name only the rule that failed (scope, lane).
		return nil, invalid(strings.TrimPrefix(err.Error(), "auth: "))
	} else if err != nil {
		return nil, (&subscribers{st: k.st, log: k.log}).dbError("create key", err)
	}
	return &rezifyv1.CreateKeyResponse{Secret: secret, Key: &rezifyv1.ApiKey{
		Id: row.ID.String(), Service: name, Prefix: row.DisplayPrefix, Live: row.Live, Scopes: row.Scopes, Lane: row.Lane,
		ExpiresAt: ts(row.ExpiresAt), CreatedAt: timestamppb.New(row.CreatedAt), Environments: 1,
	}}, nil
}

func (k *keyAPI) RevokeKey(ctx context.Context, req *rezifyv1.RevokeKeyRequest) (*rezifyv1.RevokeKeyResponse, error) {
	env, err := environment(ctx, req.GetEnvironmentId())
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetKeyId())
	if err != nil {
		return nil, errNoKey
	}
	var envs []uuid.UUID
	if err := k.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		envs, err = q.GetAPIKeyEnvironments(ctx, id)
		return err
	}); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoKey
	} else if err != nil {
		return nil, (&subscribers{st: k.st, log: k.log}).dbError("key", err)
	}
	reaches := false
	for _, e := range envs {
		reaches = reaches || e == env
	}
	if !reaches {
		return nil, errNoKey // a key of another environment is not this one's to see
	}
	who, _ := ctx.Value(ctxKey{}).(caller)
	if len(envs) > 1 && (who.member == nil || !who.member.owner) {
		return nil, connect.NewError(connect.CodePermissionDenied, "this key also reaches other environments: only an owner can revoke it")
	}
	if err := auth.New(k.st).RevokeKey(ctx, id, memberID(who)); errors.Is(err, auth.ErrKeyNotFound) {
		return nil, errNoKey
	} else if err != nil {
		return nil, (&subscribers{st: k.st, log: k.log}).dbError("revoke key", err)
	}
	return &rezifyv1.RevokeKeyResponse{}, nil
}

// memberID is the caller's id for auth's audit records, which name the actor type
// themselves.
func memberID(c caller) string {
	_, id := c.actor()
	return id
}
