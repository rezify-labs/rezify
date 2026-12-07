// Package api serves Rezify's public API from the protobuf contract in proto/rezify/v1.
// One set of handlers answers gRPC, gRPC-Web and Connect (connect-go) and REST
// (Vanguard, from the google.api.http annotations). One interceptor rate-limits and
// authenticates every call and checks the procedure's scope, whatever the protocol.
package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/vanguard"
	"github.com/google/uuid"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/clientip"
	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/realtime"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
)

// maxBody bounds every request body, whatever the protocol.
const maxBody = 1 << 20

// callTimeout bounds every call, including waiting for a database connection, so a flood
// of requests cannot hold handlers open for as long as clients like.
const callTimeout = 15 * time.Second

// Prefixes are the URL paths the API handler serves; the HTTP server routes them here.
var Prefixes = []string{
	"/v1/", "/" + rezifyv1connect.SubscriberServiceName + "/", "/" + rezifyv1connect.ClientServiceName + "/",
	"/" + rezifyv1connect.NotificationServiceName + "/", "/" + rezifyv1connect.DashboardAuthServiceName + "/",
	"/" + rezifyv1connect.MemberServiceName + "/", "/" + rezifyv1connect.TemplateServiceName + "/",
	"/" + rezifyv1connect.WorkflowServiceName + "/", "/" + rezifyv1connect.WebhookServiceName + "/",
	"/" + rezifyv1connect.WorkspaceServiceName + "/", "/" + rezifyv1connect.CredentialServiceName + "/",
	"/" + rezifyv1connect.KeyServiceName + "/", "/" + rezifyv1connect.OverviewServiceName + "/",
}

// procedureScopes is the scope each procedure needs. A procedure missing here is denied
// to every key, so new methods are closed until someone decides who may call them.
var procedureScopes = map[string]string{
	rezifyv1connect.SubscriberServiceUpsertSubscriberProcedure:    auth.ScopeSubscribersWrite,
	rezifyv1connect.SubscriberServiceGetSubscriberProcedure:       auth.ScopeSubscribersRead,
	rezifyv1connect.SubscriberServiceListSubscribersProcedure:     auth.ScopeSubscribersRead,
	rezifyv1connect.SubscriberServiceListDevicesProcedure:         auth.ScopeSubscribersRead,
	rezifyv1connect.SubscriberServiceRegisterDeviceProcedure:      auth.ScopeSubscribersWrite,
	rezifyv1connect.SubscriberServiceDeactivateDeviceProcedure:    auth.ScopeSubscribersWrite,
	rezifyv1connect.SubscriberServiceSetPreferencesProcedure:      auth.ScopeSubscribersWrite,
	rezifyv1connect.SubscriberServiceGetPreferencesProcedure:      auth.ScopeSubscribersRead,
	rezifyv1connect.NotificationServiceSendNotificationProcedure:  auth.ScopeSend,
	rezifyv1connect.NotificationServiceGetNotificationProcedure:   auth.ScopeSend,
	rezifyv1connect.NotificationServiceListNotificationsProcedure: auth.ScopeSend,
	rezifyv1connect.NotificationServiceEstimateAudienceProcedure:  auth.ScopeSend,
	rezifyv1connect.TemplateServiceSaveTemplateProcedure:          auth.ScopeTemplatesWrite,
	rezifyv1connect.TemplateServiceGetTemplateProcedure:           auth.ScopeTemplatesWrite,
	rezifyv1connect.WorkflowServiceSaveWorkflowProcedure:          auth.ScopeTemplatesWrite,
	rezifyv1connect.WorkflowServiceGetWorkflowProcedure:           auth.ScopeTemplatesWrite,
	rezifyv1connect.TemplateServiceListTemplatesProcedure:         auth.ScopeTemplatesWrite,
	rezifyv1connect.TemplateServiceListTemplateVersionsProcedure:  auth.ScopeTemplatesWrite,
	rezifyv1connect.TemplateServiceRenderPreviewProcedure:         auth.ScopeTemplatesWrite,
	rezifyv1connect.WorkflowServiceListWorkflowsProcedure:         auth.ScopeTemplatesWrite,
	rezifyv1connect.WebhookServiceCreateWebhookEndpointProcedure:  auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceListWebhookEndpointsProcedure:   auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceGetWebhookEndpointProcedure:     auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceUpdateWebhookEndpointProcedure:  auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceDeleteWebhookEndpointProcedure:  auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceRotateWebhookSecretProcedure:    auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceListWebhookDeliveriesProcedure:  auth.ScopeWebhooksWrite,
	rezifyv1connect.WebhookServiceReplayWebhookEventProcedure:     auth.ScopeWebhooksWrite,
}

// ScopeFor reports the scope a procedure requires.
func ScopeFor(procedure string) (string, bool) {
	s, ok := procedureScopes[procedure]
	return s, ok
}

// Options configures the API's protections.
type Options struct {
	Limiter      ratelimit.Limiter  // nil switches every limit off
	PerIP        ratelimit.Limit    // every request, before authentication
	AuthFailures ratelimit.Limit    // failed authentications per client address
	PerKey       ratelimit.Limit    // every request, per API key
	Proxies      *clientip.Resolver // nil: the connection's address is the client's

	// Client SDK limits have their own buckets: phones share addresses behind carrier
	// NAT, so one bad app user must not lock out a backend calling from the same
	// address, and backends' limits must not be sized for crowds of phones.
	ClientPerIP        ratelimit.Limit // client calls per address
	ClientAuthFailures ratelimit.Limit // failed client authentications per address
	ClientPerEnv       ratelimit.Limit // client calls per environment, all addresses together
	PerDevice          ratelimit.Limit // client calls per push token
	InboxPerSubscriber ratelimit.Limit // inbox calls per subscriber
	// DeviceLimiter holds the per-device and inbox buckets. Tokens are chosen by callers, so in
	// memory they must not crowd out the address and failed-login buckets. nil: Limiter.
	DeviceLimiter ratelimit.Limiter

	// IDVKeys opens identity verification secrets. Without it client SDK calls can only
	// be anonymous.
	IDVKeys *secrets.KeyRing
	// Queue receives plan jobs as notifications are accepted. nil leaves them all to the
	// scheduler's outbox sweeper, which queues them within seconds.
	Queue          queue.Driver
	ClientCacheTTL time.Duration // how long environments are cached for client calls; 0 means 30s
	// Dashboard limits. Sign-in attempts take a token per address and per account and
	// address before the password is hashed; the account-wide bucket is checked first but
	// charged only by failures, so one address cannot lock a member out.
	DashboardPerIP           ratelimit.Limit // dashboard calls per address
	DashboardLoginFailures   ratelimit.Limit // sign-ins and TOTP codes per address
	DashboardMemberFailures  ratelimit.Limit // sign-ins and TOTP codes per account and address
	DashboardAccountFailures ratelimit.Limit // failed sign-ins and TOTP codes per account, from every address
	DashboardTestSends       ratelimit.Limit // provider test sends per environment
	// MemberKeys seals members' TOTP secrets. nil refuses TOTP enrolment, and a member
	// who has TOTP cannot sign in.
	MemberKeys *secrets.KeyRing
	// PushServers lists the UnifiedPush push servers an admin has allowed, and false
	// while the list is not known yet. nil allows none: UnifiedPush devices are refused.
	PushServers func() ([]string, bool)
	// WebhookKeys seals webhook endpoints' signing secrets. nil refuses new endpoints.
	WebhookKeys *secrets.KeyRing
	// WebhookGuard checks endpoint URLs (spec 9.7). nil means the default guard.
	WebhookGuard *egress.Guard
	// CredentialKeys seals provider credentials uploaded from the dashboard. nil refuses
	// uploads.
	CredentialKeys *secrets.KeyRing
	// TestSend sends the dashboard's test notifications. nil makes them unavailable.
	TestSend TestSender
	// Bus announces inbox changes to the realtime role.
	Bus realtime.Bus
}

func (o *Options) defaults() {
	if o.Proxies == nil {
		o.Proxies = clientip.New(nil)
	}
	if o.DeviceLimiter == nil {
		o.DeviceLimiter = o.Limiter
	}
	if o.ClientCacheTTL <= 0 {
		o.ClientCacheTTL = defaultClientCacheTTL
	}
}

// New builds the API handler.
func New(st *store.Store, a *auth.Authenticator, log *slog.Logger, o Options) (http.Handler, error) {
	o.defaults()
	lim := newLimits(o, log)
	subs := &subscribers{st: st, log: log, pushServers: o.PushServers}

	// Backends and apps get separate servers, each with its own interceptor: a service key
	// can never reach a client method, and a public app key never a server method.
	server := connect.NewServer(authenticate(a, log, lim))
	rezifyv1connect.RegisterSubscriberServiceHandler(server, subs)
	notifs := &notifications{st: st, q: o.Queue, log: log}
	rezifyv1connect.RegisterNotificationServiceHandler(server, notifs)
	tpl := &templates{st: st, log: log}
	rezifyv1connect.RegisterTemplateServiceHandler(server, tpl)
	rezifyv1connect.RegisterWorkflowServiceHandler(server, tpl)
	hooks := newWebhookAPI(st, o.WebhookKeys, o.WebhookGuard, o.Queue, log)
	rezifyv1connect.RegisterWebhookServiceHandler(server, hooks)
	serverAPI, err := protocols(server)
	if err != nil {
		return nil, err
	}
	clientServer := connect.NewServer(clientAuthenticate(newClientAuth(st, lim, log)))
	rezifyv1connect.RegisterClientServiceHandler(clientServer, &clientDevices{subs: subs, lim: lim, bus: o.Bus})
	clientAPI, err := protocols(clientServer)
	if err != nil {
		return nil, err
	}
	clientAPI = cors(clientAPI)
	// Members get a third server: a session cookie never reaches a server or client
	// method, and no key reaches a dashboard method.
	dashServer := connect.NewServer(dashboardAuthenticate(st, lim, log))
	dash := newDashboard(st, o.MemberKeys, lim, log)
	rezifyv1connect.RegisterDashboardAuthServiceHandler(dashServer, dash)
	rezifyv1connect.RegisterMemberServiceHandler(dashServer, dash)
	rezifyv1connect.RegisterWorkspaceServiceHandler(dashServer, dash)
	rezifyv1connect.RegisterKeyServiceHandler(dashServer, &keyAPI{st: st, log: log})
	rezifyv1connect.RegisterOverviewServiceHandler(dashServer, &overviewAPI{st: st, log: log})
	rezifyv1connect.RegisterCredentialServiceHandler(dashServer, &credentialAPI{st: st, keys: o.CredentialKeys, test: o.TestSend, lim: lim, log: log})
	// The same handlers serve members; the dashboard interceptor decides who may call.
	rezifyv1connect.RegisterSubscriberServiceHandler(dashServer, subs)
	rezifyv1connect.RegisterNotificationServiceHandler(dashServer, notifs)
	rezifyv1connect.RegisterTemplateServiceHandler(dashServer, tpl)
	rezifyv1connect.RegisterWorkflowServiceHandler(dashServer, tpl)
	rezifyv1connect.RegisterWebhookServiceHandler(dashServer, hooks)
	dashAPI, err := protocols(dashServer)
	if err != nil {
		return nil, err
	}
	dashAPI = preflighted(dashAPI)

	return o.Proxies.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range dashboardPrefixes {
			if strings.HasPrefix(r.URL.Path, p) {
				dashAPI.ServeHTTP(w, r)
				return
			}
		}
		for _, p := range clientPrefixes {
			if strings.HasPrefix(r.URL.Path, p) {
				clientAPI.ServeHTTP(w, r)
				return
			}
		}
		// A call with a session cookie and no key is a member's, on the same paths keys
		// use. Its CSRF header forces a CORS preflight, so other sites cannot make it.
		if r.Header.Get("Authorization") == "" && sessionToken(r.Header) != "" {
			dashAPI.ServeHTTP(w, r)
			return
		}
		serverAPI.ServeHTTP(w, r)
	})), nil
}

// protocols serves a connect server over gRPC, gRPC-Web and Connect, and over REST
// (Vanguard) for paths under /v1/.
func protocols(server *connect.Server) (http.Handler, error) {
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
	member    *memberAccess // set instead of principal for a dashboard session
}

// actor is who to record in the audit log: a service, or a dashboard member.
func (c caller) actor() (kind, id string) {
	if c.member != nil {
		return "member", c.member.id.String()
	}
	return "service", c.principal.ServiceID.String()
}

// mayCritical reports whether the caller may manage critical workflows: a key with
// workflows:critical, or a member who is an admin of the app (or an owner).
func mayCritical(ctx context.Context, env uuid.UUID) bool {
	c, _ := ctx.Value(ctxKey{}).(caller)
	if c.member != nil {
		r, err := c.member.rank(ctx, env)
		return err == nil && r >= envRoleRank["admin"]
	}
	return slices.Contains(c.principal.Scopes, auth.ScopeWorkflowsCritical)
}

// Work the client must not be able to cut short runs on its own clock. A client that
// sets a 1ms deadline (Connect-Timeout-Ms, grpc-timeout) or resets the stream would
// otherwise abort the key lookup, escaping the failed-login charge and making the
// database drop a connection per request.
const (
	authTimeout    = 5 * time.Second
	limiterTimeout = time.Second // the Fallback limiter cuts Redis off sooner
)

// throttle lets an event through at most once every 10 seconds, so errors an attacker
// can provoke cannot flood the logs.
type throttle struct{ last atomic.Int64 }

func (t *throttle) ok() bool {
	now := time.Now().Unix()
	return t.last.Load()+10 <= now && t.last.Swap(now)+10 <= now
}

// limits applies Options' rate limits. Every check fails open on a limiter error (only an
// invalid limit, since the Fallback limiter absorbs Redis failures).
type limits struct {
	o      Options
	log    *slog.Logger
	logged throttle
}

func newLimits(o Options, log *slog.Logger) *limits { return &limits{o: o, log: log} }

func (l *limits) check(ctx context.Context, peek bool, key string, lim ratelimit.Limit) ratelimit.Decision {
	return l.checkOn(l.o.Limiter, ctx, peek, key, lim)
}

func (l *limits) checkOn(limiter ratelimit.Limiter, ctx context.Context, peek bool, key string, lim ratelimit.Limit) ratelimit.Decision { //nolint:revive // the limiter is what varies
	if limiter == nil || !lim.Valid() {
		return ratelimit.Decision{Allowed: true}
	}
	op := limiter.Allow
	if peek {
		op = limiter.Peek
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limiterTimeout)
	defer cancel()
	d, err := op(ctx, key, lim)
	if err != nil {
		l.failed(err)
		return ratelimit.Decision{Allowed: true}
	}
	return d
}

// charge records an outcome known only after the fact, such as a failed login.
func (l *limits) charge(ctx context.Context, key string, lim ratelimit.Limit) {
	if l.o.Limiter == nil || !lim.Valid() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limiterTimeout)
	defer cancel()
	if err := l.o.Limiter.Charge(ctx, key, lim); err != nil {
		l.failed(err)
	}
}

func (l *limits) failed(err error) {
	if l.logged.ok() {
		l.log.Error("api: rate limiter failed; allowing the request", "err", err)
	}
}

// tooMany refuses a call with ResourceExhausted (HTTP 429) and a Retry-After header in
// whole seconds, rounded up so a client that waits that long is let in.
func tooMany(info *connect.CallInfo, d ratelimit.Decision, msg string) error {
	info.ResponseHeader().Set("Retry-After", retryAfter(d))
	return connect.NewError(connect.CodeResourceExhausted, msg)
}

func retryAfter(d ratelimit.Decision) string {
	return strconv.FormatInt(max(1, int64(math.Ceil(d.RetryAfter.Seconds()))), 10)
}

// Rate-limit bucket names. Client addresses and key ids never collide: they are
// prefixed, and key ids are UUIDs.
const (
	bucketIP       = "ip:"
	bucketAuthFail = "authfail:"
	bucketKey      = "key:"
	bucketDevice   = "device:"
	bucketInbox    = "inbox:"
	// Client SDK buckets, apart from the server API's.
	bucketClientIP       = "cip:"
	bucketClientAuthFail = "cauthfail:"
	bucketClientEnv      = "cenv:"
)

func authenticate(a *auth.Authenticator, log *slog.Logger, lim *limits) connect.ServerInterceptor {
	var authLogged throttle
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
			client := clientip.Key(clientip.From(ctx))
			if d := lim.check(ctx, false, bucketIP+client, lim.o.PerIP); !d.Allowed {
				return tooMany(info, d, "too many requests from this address")
			}
			// Failed logins are charged after the fact, so a busy, correctly configured
			// service is never slowed by this limit; an address guessing keys is
			// refused before it costs a database lookup. Every failure is charged, even
			// when concurrent requests all passed the check together.
			if d := lim.check(ctx, true, bucketAuthFail+client, lim.o.AuthFailures); !d.Allowed {
				return tooMany(info, d, "too many failed authentications from this address")
			}
			actx, acancel := context.WithTimeout(context.WithoutCancel(ctx), authTimeout)
			p, err := a.Authenticate(actx, bearerToken(info.RequestHeader().Get("Authorization")))
			acancel()
			if errors.Is(err, auth.ErrUnauthenticated) {
				lim.charge(ctx, bucketAuthFail+client, lim.o.AuthFailures)
				return connect.NewError(connect.CodeUnauthenticated, "invalid or expired API key")
			}
			if err != nil {
				if authLogged.ok() {
					log.Error("api: key verification failed", "procedure", spec.Procedure, "err", err)
				}
				return connect.NewError(connect.CodeUnavailable, "authentication is temporarily unavailable")
			}
			if d := lim.check(ctx, false, bucketKey+p.KeyID.String(), lim.o.PerKey); !d.Allowed {
				return tooMany(info, d, "this key has exceeded its request rate")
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
	if c.member != nil {
		r, err := c.member.rank(ctx, env)
		if err != nil {
			return uuid.Nil, connect.NewError(connect.CodeUnavailable, "authorization is temporarily unavailable")
		}
		if r < c.member.need {
			// The same answer whether the environment exists or not.
			return uuid.Nil, connect.NewError(connect.CodePermissionDenied, "your role on this app does not allow this")
		}
		return env, nil
	}
	if !c.principal.CanUse(env, c.scope) {
		return uuid.Nil, connect.NewError(connect.CodePermissionDenied, "this key cannot use this environment")
	}
	return env, nil
}
