package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/rezify-labs/rezify/internal/clientip"
	rezifyv1 "github.com/rezify-labs/rezify/internal/gen/rezify/v1"
	"github.com/rezify-labs/rezify/internal/gen/rezify/v1/rezifyv1connect"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/realtime"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/internal/webhooks"
)

// Client SDK headers (spec 9.4).
const (
	HeaderAppKey         = "X-Rezify-App-Key"
	HeaderSubscriberID   = "X-Rezify-Subscriber-Id"
	HeaderSubscriberHash = "X-Rezify-Subscriber-Hash"
)

// MaxDevicesPerSubscriber is how many devices a subscriber can have active through the
// client API; registering another deactivates the least recently seen.
const MaxDevicesPerSubscriber = 20

// clientPrefixes are the paths of the client SDK API.
var clientPrefixes = []string{"/v1/client/", "/" + rezifyv1connect.ClientServiceName + "/"}

// clientProcedures are the methods a public app key may call. Like procedureScopes, a
// method missing here is refused.
var clientProcedures = map[string]bool{
	rezifyv1connect.ClientServiceRegisterDeviceProcedure:   true,
	rezifyv1connect.ClientServiceDeactivateDeviceProcedure: true,
	rezifyv1connect.ClientServiceSetPreferencesProcedure:   true,
	rezifyv1connect.ClientServiceGetPreferencesProcedure:   true,
	rezifyv1connect.ClientServiceReportOpenedProcedure:     true,
	rezifyv1connect.ClientServiceListInboxProcedure:        true,
	rezifyv1connect.ClientServiceUpdateInboxProcedure:      true,
	rezifyv1connect.ClientServiceMarkAllInboxReadProcedure: true,
}

// IsClientProcedure reports whether a procedure belongs to the client SDK API.
func IsClientProcedure(procedure string) bool { return clientProcedures[procedure] }

const (
	defaultClientCacheTTL = 30 * time.Second
	maxCachedEnvs         = 10_000
	maxCachedMisses       = 100_000
)

// clientEnv is what a client call needs to know about its environment.
type clientEnv struct {
	id          uuid.UUID
	idvRequired bool
	secrets     [][]byte
}

type cachedEnv struct {
	env     clientEnv
	found   bool
	expires time.Time
}

// envCache maps public keys to environments for ttl, including keys that do not exist,
// so neither a busy app nor a stream of made-up keys costs a database read per call.
// Concurrent misses for one key share a single load.
type envCache struct {
	ttl     time.Duration
	load    func(ctx context.Context, pk string) (clientEnv, bool, error)
	flights singleflight.Group

	mu      sync.Mutex
	entries map[string]cachedEnv
	misses  int // cached unknown keys, bounded separately from known ones
}

func newEnvCache(ttl time.Duration, load func(context.Context, string) (clientEnv, bool, error)) *envCache {
	return &envCache{ttl: ttl, load: load, entries: map[string]cachedEnv{}}
}

func (c *envCache) get(ctx context.Context, pk string) (clientEnv, bool, error) {
	if _, ok := validPublicKey(pk); !ok { // never cached: a header can be 64 KiB
		return clientEnv{}, false, nil
	}
	now := time.Now()
	c.mu.Lock()
	e, ok := c.entries[pk]
	c.mu.Unlock()
	if ok && now.Before(e.expires) {
		return e.env, e.found, nil
	}
	v, err, _ := c.flights.Do(pk, func() (any, error) {
		env, found, err := c.load(ctx, pk)
		if err != nil {
			return nil, err
		}
		c.put(pk, cachedEnv{env: env, found: found, expires: time.Now().Add(c.ttl)})
		return cachedEnv{env: env, found: found}, nil
	})
	if err != nil {
		return clientEnv{}, false, err
	}
	r := v.(cachedEnv) //nolint:forcetypeassert // the flight returns only cachedEnv
	return r.env, r.found, nil
}

func (c *envCache) put(pk string, e cachedEnv) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[pk]; ok {
		c.drop(pk, old) // so a sweep below cannot count it a second time
	}
	if !e.found && c.misses >= maxCachedMisses || e.found && len(c.entries)-c.misses >= maxCachedEnvs {
		c.sweep(e.found)
	}
	if !e.found {
		if c.misses >= maxCachedMisses {
			return // still full of live misses: the failed-login limit bounds the reads instead
		}
		c.misses++
	}
	c.entries[pk] = e
}

// sweep drops expired entries, then entries of the kind being added until a tenth is free.
func (c *envCache) sweep(found bool) {
	now := time.Now()
	limit := maxCachedEnvs
	if !found {
		limit = maxCachedMisses
	}
	keep := limit - limit/10
	n := 0
	for pk, e := range c.entries {
		if e.found == found {
			n++
		}
		if !now.Before(e.expires) {
			c.drop(pk, e)
			if e.found == found {
				n--
			}
		}
	}
	for pk, e := range c.entries {
		if n <= keep {
			break
		}
		if e.found == found {
			c.drop(pk, e)
			n--
		}
	}
}

func (c *envCache) drop(pk string, e cachedEnv) {
	delete(c.entries, pk)
	if !e.found {
		c.misses--
	}
}

// validPublicKey checks a key's shape before it reaches the database.
func validPublicKey(pk string) (live bool, ok bool) {
	var rest string
	switch {
	case strings.HasPrefix(pk, "pk_live_"):
		live, rest = true, pk[len("pk_live_"):]
	case strings.HasPrefix(pk, "pk_test_"):
		rest = pk[len("pk_test_"):]
	default:
		return false, false
	}
	if rest == "" || len(rest) > 40 {
		return false, false
	}
	for _, r := range rest {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false, false
		}
	}
	return live, true
}

func loadClientEnv(st *store.Store, keys *secrets.KeyRing) func(context.Context, string) (clientEnv, bool, error) {
	return func(ctx context.Context, pk string) (clientEnv, bool, error) {
		live, ok := validPublicKey(pk)
		if !ok {
			return clientEnv{}, false, nil
		}
		var e db.Environment
		err := st.Admin(ctx, func(q *db.Queries) error {
			var err error
			e, err = q.GetEnvironmentByPublicKey(ctx, pk)
			return err
		})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && live != (e.Kind == "production") {
			return clientEnv{}, false, nil
		}
		if err != nil {
			return clientEnv{}, false, err
		}
		env := clientEnv{id: e.ID, idvRequired: e.IdvRequired}
		if keys != nil { // without master keys no secret can be opened: only anonymous calls work
			if env.secrets, err = idv.New(st, keys).Secrets(ctx, e.ID); err != nil {
				return clientEnv{}, false, err
			}
		}
		return env, true, nil
	}
}

type clientKey struct{}

// clientCaller is who a client call acts as: an environment and, when verified, a subscriber.
type clientCaller struct {
	env        uuid.UUID
	subscriber string // "" for an anonymous device
	verified   bool   // with a valid hash; only development may leave it out
}

// clientAuth checks a client call's credentials and limits, whatever carries it.
type clientAuth struct {
	cache      *envCache
	lim        *limits
	log        *slog.Logger
	loadLogged throttle
}

func newClientAuth(st *store.Store, lim *limits, log *slog.Logger) *clientAuth {
	return &clientAuth{cache: newEnvCache(lim.o.ClientCacheTTL, loadClientEnv(st, lim.o.IDVKeys)), lim: lim, log: log}
}

// limited is a call refused by a rate limit.
type limited struct {
	d   ratelimit.Decision
	msg string
}

func (l *limited) Error() string { return l.msg }

// caller identifies the client, or returns a connect error or *limited.
func (a *clientAuth) caller(ctx context.Context, header func(string) string) (clientCaller, error) {
	lim := a.lim
	client := clientip.Key(clientip.From(ctx))
	if d := lim.check(ctx, false, bucketClientIP+client, lim.o.ClientPerIP); !d.Allowed {
		return clientCaller{}, &limited{d, "too many requests from this address"}
	}
	if d := lim.check(ctx, true, bucketClientAuthFail+client, lim.o.ClientAuthFailures); !d.Allowed {
		return clientCaller{}, &limited{d, "too many failed authentications from this address"}
	}
	lctx, lcancel := context.WithTimeout(context.WithoutCancel(ctx), authTimeout)
	env, found, err := a.cache.get(lctx, header(HeaderAppKey))
	lcancel()
	if err != nil {
		if a.loadLogged.ok() {
			a.log.Error("api: client environment lookup failed", "err", err)
		}
		return clientCaller{}, connect.NewError(connect.CodeUnavailable, "authentication is temporarily unavailable")
	}
	if !found {
		lim.charge(ctx, bucketClientAuthFail+client, lim.o.ClientAuthFailures)
		return clientCaller{}, connect.NewError(connect.CodeUnauthenticated, "invalid app key")
	}
	// One app's traffic, from every address: bounds what its public key can write.
	if d := lim.check(ctx, false, bucketClientEnv+env.id.String(), lim.o.ClientPerEnv); !d.Allowed {
		return clientCaller{}, &limited{d, "this app has exceeded its request rate"}
	}
	ext, hash := header(HeaderSubscriberID), header(HeaderSubscriberHash)
	switch {
	case ext == "" && hash != "":
		return clientCaller{}, invalid(HeaderSubscriberHash + " needs " + HeaderSubscriberID)
	case ext != "":
		if err := validExternalID(ext); err != nil {
			return clientCaller{}, invalid(HeaderSubscriberID + " must be 1 to 255 characters")
		}
		// Where verification is relaxed (development only) a hash is still checked
		// when sent, so an SDK's signing is tested before it reaches production.
		if (env.idvRequired || hash != "") && !idv.Verify(env.secrets, ext, hash) {
			lim.charge(ctx, bucketClientAuthFail+client, lim.o.ClientAuthFailures)
			return clientCaller{}, connect.NewError(connect.CodeUnauthenticated, "identity verification failed")
		}
	}
	return clientCaller{env: env.id, subscriber: ext, verified: hash != ""}, nil
}

func clientAuthenticate(a *clientAuth) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			if !clientProcedures[spec.Procedure] {
				return connect.NewError(connect.CodePermissionDenied, "this method is not available")
			}
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeInternal, "internal error")
			}
			who, err := a.caller(ctx, info.RequestHeader().Get)
			var l *limited
			if errors.As(err, &l) {
				return tooMany(info, l.d, l.msg)
			}
			if err != nil {
				return err
			}
			return next(context.WithValue(ctx, clientKey{}, who), spec, stream)
		}
	}
}

// clientDevices serves ClientService.
type clientDevices struct {
	subs *subscribers
	lim  *limits
	bus  realtime.Bus // nil: nobody is told of inbox changes
}

func clientFrom(ctx context.Context) (clientCaller, error) {
	c, ok := ctx.Value(clientKey{}).(clientCaller)
	if !ok { // the interceptor did not run; never serve unauthenticated
		return clientCaller{}, connect.NewError(connect.CodeInternal, "internal error")
	}
	return c, nil
}

// deviceLimit applies the per-device limit, keyed by a hash so tokens never reach Redis.
func (c *clientDevices) deviceLimit(ctx context.Context, env uuid.UUID, provider, token string) error {
	sum := sha256.Sum256([]byte(env.String() + "\x00" + provider + "\x00" + token))
	if d := c.lim.checkOn(c.lim.o.DeviceLimiter, ctx, false, bucketDevice+hex.EncodeToString(sum[:16]), c.lim.o.PerDevice); !d.Allowed {
		info, _ := connect.CallInfoForServerContext(ctx)
		return tooMany(info, d, "too many requests for this device")
	}
	return nil
}

func (c *clientDevices) RegisterDevice(ctx context.Context, req *rezifyv1.ClientServiceRegisterDeviceRequest) (*rezifyv1.ClientServiceRegisterDeviceResponse, error) {
	who, err := clientFrom(ctx)
	if err != nil {
		return nil, err
	}
	platform, provider := req.GetPlatform(), req.GetProvider()
	if !providerPlatforms[provider][platform] {
		return nil, invalid("provider cannot deliver to this platform")
	}
	token, err := c.subs.deviceToken(provider, req.GetToken())
	if err != nil {
		return nil, err
	}
	if len(req.GetAppVersion()) > 64 || len(req.GetManufacturer()) > 64 || hasNUL(req.GetAppVersion()) || hasNUL(req.GetManufacturer()) {
		return nil, invalid("app_version and manufacturer must be at most 64 characters")
	}
	inst, err := installationID(req.GetInstallationId())
	if err != nil {
		return nil, err
	}
	if err := c.deviceLimit(ctx, who.env, providerNames[provider], token); err != nil {
		return nil, err
	}
	env := who.env
	err = c.subs.st.InEnv(ctx, env, func(q *db.Queries) error {
		if who.subscriber == "" {
			_, err := q.UpsertAnonymousDevice(ctx, db.UpsertAnonymousDeviceParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: env, Platform: platformNames[platform], Provider: providerNames[provider],
				Token: token, AppVersion: optional(req.GetAppVersion()), Manufacturer: optional(req.GetManufacturer()), InstallationID: inst,
			})
			if errors.Is(err, pgx.ErrNoRows) { // the token is a logged-in user's: left alone
				return nil
			}
			return err
		}
		sub, err := q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: who.subscriber, Attributes: json.RawMessage(`{}`),
		})
		if err != nil {
			return err
		}
		if _, err = q.UpsertDevice(ctx, db.UpsertDeviceParams{
			ID: uuid.Must(uuid.NewV7()), EnvID: env, SubscriberID: &sub.ID,
			Platform: platformNames[platform], Provider: providerNames[provider], Token: token,
			AppVersion: optional(req.GetAppVersion()), Manufacturer: optional(req.GetManufacturer()), InstallationID: inst,
		}); err != nil {
			return err
		}
		// A user registering made-up tokens would turn every notification to them into
		// that many provider sends: only the most recently seen devices stay active.
		return q.DeactivateExcessDevices(ctx, db.DeactivateExcessDevicesParams{EnvID: env, SubscriberID: sub.ID, Keep: MaxDevicesPerSubscriber})
	})
	if err != nil {
		return nil, c.subs.dbError("client register device", err)
	}
	return &rezifyv1.ClientServiceRegisterDeviceResponse{}, nil
}

func (c *clientDevices) DeactivateDevice(ctx context.Context, req *rezifyv1.ClientServiceDeactivateDeviceRequest) (*rezifyv1.ClientServiceDeactivateDeviceResponse, error) {
	who, err := clientFrom(ctx)
	if err != nil {
		return nil, err
	}
	name, ok := providerNames[req.GetProvider()]
	if !ok {
		return nil, invalid("provider is required")
	}
	token, err := c.subs.storedToken(req.GetProvider(), req.GetToken())
	if err != nil {
		return nil, err
	}
	if err := c.deviceLimit(ctx, who.env, name, token); err != nil {
		return nil, err
	}
	err = c.subs.st.InEnv(ctx, who.env, func(q *db.Queries) error {
		if who.subscriber == "" {
			_, err := q.DeactivateAnonymousDevice(ctx, db.DeactivateAnonymousDeviceParams{EnvID: who.env, Provider: name, Token: token})
			return err
		}
		_, err := q.DeactivateSubscriberDevice(ctx, db.DeactivateSubscriberDeviceParams{
			EnvID: who.env, Provider: name, Token: token, ExternalID: who.subscriber,
		})
		return err
	})
	if err != nil {
		return nil, c.subs.dbError("client deactivate device", err)
	}
	return &rezifyv1.ClientServiceDeactivateDeviceResponse{}, nil
}

// cors lets browsers (web push SDKs) call the client API from any origin. That is safe
// because client calls authenticate with headers, never cookies: a foreign page can do
// nothing it could not do by sending the same headers itself.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "Retry-After, Grpc-Status, Grpc-Message, Grpc-Status-Details-Bin")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			h.Set("Access-Control-Allow-Methods", "POST")
			h.Set("Access-Control-Allow-Headers", strings.Join([]string{
				"Content-Type", "Connect-Protocol-Version", "Connect-Timeout-Ms", "Grpc-Timeout", "X-Grpc-Web", "X-User-Agent",
				HeaderAppKey, HeaderSubscriberID, HeaderSubscriberHash,
			}, ", "))
			h.Set("Access-Control-Max-Age", "7200")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ReportOpened records an open from the device holding the token. Whatever was or was
// not recorded, the answer is the same, so it reveals neither tokens nor notifications.
func (c *clientDevices) ReportOpened(ctx context.Context, req *rezifyv1.ClientServiceReportOpenedRequest) (*rezifyv1.ClientServiceReportOpenedResponse, error) {
	who, err := clientFrom(ctx)
	if err != nil {
		return nil, err
	}
	name, ok := providerNames[req.GetProvider()]
	if !ok {
		return nil, invalid("provider is required")
	}
	token, err := c.subs.storedToken(req.GetProvider(), req.GetToken())
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetNotificationId())
	if err != nil {
		return nil, invalid("notification_id must be a UUID")
	}
	if err := c.deviceLimit(ctx, who.env, name, token); err != nil {
		return nil, err
	}
	done := &rezifyv1.ClientServiceReportOpenedResponse{}
	at, ok := createdAt(id)
	if !ok {
		return done, nil
	}
	err = c.subs.st.InEnv(ctx, who.env, func(q *db.Queries) error {
		row, err := q.RecordOpen(ctx, db.RecordOpenParams{EnvID: who.env, NotificationID: id, CreatedAt: at, Provider: name, Token: token})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ext := ""
		if row.SubscriberID != nil {
			// A subscriber deleted since the insert read the device: report it as anonymous.
			if ext, err = q.SubscriberExternalID(ctx, db.SubscriberExternalIDParams{EnvID: who.env, ID: *row.SubscriberID}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if err := webhooks.EmitDeliveryOpened(ctx, q, who.env, id, row.DeviceID, ext, row.OpenedAt); err != nil && !errors.Is(err, webhooks.ErrEventsDropped) {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, c.subs.dbError("client report opened", err)
	}
	return done, nil
}
