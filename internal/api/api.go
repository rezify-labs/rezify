// Package api serves Rezify's public API from the protobuf contract in proto/rezify/v1.
// One set of handlers answers gRPC, gRPC-Web and Connect (connect-go) and REST
// (Vanguard, from the google.api.http annotations). One interceptor authenticates every
// call and checks the procedure's scope, whatever the protocol.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/vanguard"
	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/store"
)

// maxBody bounds every request body, whatever the protocol.
const maxBody = 1 << 20

// callTimeout bounds every call, including waiting for a database connection, so a flood
// of requests cannot hold handlers open for as long as clients like.
const callTimeout = 15 * time.Second

// Prefixes are the URL paths the API handler serves; the HTTP server routes them here.
var Prefixes = []string{"/v1/", "/" + rezifyv1connect.SubscriberServiceName + "/"}

// procedureScopes is the scope each procedure needs. A procedure missing here is denied
// to every key, so new methods are closed until someone decides who may call them.
var procedureScopes = map[string]string{
	rezifyv1connect.SubscriberServiceUpsertSubscriberProcedure: auth.ScopeSubscribersWrite,
	rezifyv1connect.SubscriberServiceGetSubscriberProcedure:    auth.ScopeSubscribersRead,
	rezifyv1connect.SubscriberServiceRegisterDeviceProcedure:   auth.ScopeSubscribersWrite,
	rezifyv1connect.SubscriberServiceDeactivateDeviceProcedure: auth.ScopeSubscribersWrite,
}

// ScopeFor reports the scope a procedure requires.
func ScopeFor(procedure string) (string, bool) {
	s, ok := procedureScopes[procedure]
	return s, ok
}

// New builds the API handler.
func New(st *store.Store, a *auth.Authenticator, log *slog.Logger) (http.Handler, error) {
	server := connect.NewServer(authenticate(a, log))
	rezifyv1connect.RegisterSubscriberServiceHandler(server, &subscribers{st: st, log: log})

	rpc := http.NewServeMux()
	connecthttp.Mount(rpc, server, connecthttp.WithReadMaxBytes(maxBody))
	rest := http.NewServeMux() // Vanguard installs a catch-all, so it gets its own mux
	if err := vanguard.Mount(rest, server, vanguard.WithMaxReadBytes(maxBody)); err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			rest.ServeHTTP(w, r)
			return
		}
		rpc.ServeHTTP(w, r)
	}), nil
}

type ctxKey struct{}

type caller struct {
	principal auth.Principal
	scope     string
}

func authenticate(a *auth.Authenticator, log *slog.Logger) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			scope, ok := procedureScopes[spec.Procedure]
			if !ok {
				return connect.NewError(connect.CodePermissionDenied, "this method is not available")
			}
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeInternal, "internal error")
			}
			p, err := a.Authenticate(ctx, bearerToken(info.RequestHeader().Get("Authorization")))
			if errors.Is(err, auth.ErrUnauthenticated) {
				return connect.NewError(connect.CodeUnauthenticated, "invalid or expired API key")
			}
			if err != nil {
				log.Error("api: key verification failed", "procedure", spec.Procedure, "err", err)
				return connect.NewError(connect.CodeUnavailable, "authentication is temporarily unavailable")
			}
			if !slices.Contains(p.Scopes, scope) {
				return connect.NewError(connect.CodePermissionDenied, "this key lacks the "+scope+" scope")
			}
			return next(context.WithValue(ctx, ctxKey{}, caller{principal: p, scope: scope}), spec, stream)
		}
	}
}

// bearerToken returns the credential from "Bearer <key>". The scheme is matched without
// regard to case (RFC 7235); anything else, including a bare key, yields no credential.
func bearerToken(header string) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// environment parses the request's environment and checks the caller may use it with
// the procedure's scope. Every handler calls it before touching data.
func environment(ctx context.Context, id string) (uuid.UUID, error) {
	c, ok := ctx.Value(ctxKey{}).(caller)
	if !ok { // the interceptor did not run; never serve unauthenticated
		return uuid.Nil, connect.NewError(connect.CodeInternal, "internal error")
	}
	env, err := uuid.Parse(id)
	if err != nil {
		return uuid.Nil, connect.NewError(connect.CodeInvalidArgument, "environment_id must be a UUID")
	}
	if !c.principal.CanUse(env, c.scope) {
		return uuid.Nil, connect.NewError(connect.CodePermissionDenied, "this key cannot use this environment")
	}
	return env, nil
}
