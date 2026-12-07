package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/buildinfo"
	"github.com/rezify-labs/rezify/internal/clientip"
	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/dashboardui"
	"github.com/rezify-labs/rezify/internal/deliver"
	"github.com/rezify-labs/rezify/internal/egress"
	"github.com/rezify-labs/rezify/internal/freqcap"
	"github.com/rezify-labs/rezify/internal/health"
	"github.com/rezify-labs/rezify/internal/httpserver"
	"github.com/rezify-labs/rezify/internal/planner"
	"github.com/rezify-labs/rezify/internal/provider"
	"github.com/rezify-labs/rezify/internal/provider/apns"
	"github.com/rezify-labs/rezify/internal/provider/fcm"
	"github.com/rezify-labs/rezify/internal/provider/hms"
	"github.com/rezify-labs/rezify/internal/provider/honor"
	"github.com/rezify-labs/rezify/internal/provider/oppo"
	"github.com/rezify-labs/rezify/internal/provider/unifiedpush"
	"github.com/rezify-labs/rezify/internal/provider/vivo"
	"github.com/rezify-labs/rezify/internal/provider/webpush"
	"github.com/rezify-labs/rezify/internal/provider/xiaomi"
	"github.com/rezify-labs/rezify/internal/pushservers"
	"github.com/rezify-labs/rezify/internal/queue"
	"github.com/rezify-labs/rezify/internal/queue/memqueue"
	"github.com/rezify-labs/rezify/internal/queue/redisqueue"
	"github.com/rezify-labs/rezify/internal/ratelimit"
	"github.com/rezify-labs/rezify/internal/realtime"
	"github.com/rezify-labs/rezify/internal/scheduler"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/tlsserve"
	"github.com/rezify-labs/rezify/internal/webhooks"
	"github.com/rezify-labs/rezify/internal/worker"
)

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rolesFlag := fs.String("roles", "all", "comma-separated roles: api, planner, worker, scheduler, realtime, or all")
	if err := fs.Parse(args); err != nil {
		return err
	}
	roles, err := ParseRoles(*rolesFlag)
	if err != nil {
		return err
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	runAPI, runScheduler, runPlanner, runWorker, runRealtime := slices.Contains(roles, RoleAPI), slices.Contains(roles, RoleScheduler),
		slices.Contains(roles, RolePlanner), slices.Contains(roles, RoleWorker), slices.Contains(roles, RoleRealtime)
	if (runScheduler || runPlanner || runWorker || runRealtime) && cfg.DatabaseURL == "" {
		return errors.New("the planner, worker, scheduler and realtime roles need REZIFY_DATABASE_URL")
	}
	if runWorker && cfg.MasterKeys == nil {
		return errors.New("the worker role opens provider credentials: it needs REZIFY_MASTER_KEYS (or REZIFY_MASTER_KEYS_FILE)")
	}
	// The memory queue lives in one process. With roles split across processes the API
	// would queue plan jobs no planner can see, and delete their outbox rows.
	if cfg.QueueDriver == config.QueueMemory && cfg.DatabaseURL != "" && len(roles) != len(allRoles) {
		return errors.New("REZIFY_QUEUE_DRIVER=memory keeps jobs inside one process, so it needs every role in it (--roles all); use redis to split roles across processes")
	}

	opts := httpserver.Options{Addr: cfg.HTTPAddr, Logger: log}
	var st *store.Store
	if cfg.DatabaseURL == "" {
		log.Warn("REZIFY_DATABASE_URL is not set; serving health probes only")
	} else {
		var err error
		if st, err = store.Open(ctx, cfg.DatabaseURL); err != nil {
			return err
		}
		defer st.Close()
		opts.Checks = append(opts.Checks, health.Check{Name: "database", Run: st.Ping})
		if cfg.MasterKeys == nil {
			log.Warn("REZIFY_MASTER_KEYS is not set; client SDK calls can only register anonymous devices")
		}
	}
	var q queue.Driver
	if st != nil {
		var closeQueue func()
		if q, closeQueue, err = newQueue(cfg, log); err != nil {
			return err
		}
		defer closeQueue()
	}
	var pushServers *pushservers.Cache
	if st != nil {
		pushServers = pushservers.NewCache(st, 30*time.Second)
	}
	var bus realtime.Bus
	if st != nil && (runAPI || runWorker || runRealtime) {
		var closeBus func()
		if bus, closeBus, err = newBus(cfg); err != nil {
			return err
		}
		defer closeBus()
	}
	var limiter, devLimiter ratelimit.Limiter
	if st != nil && (runAPI || runRealtime) {
		var closeLimiter func()
		if limiter, closeLimiter, err = rateLimiter(cfg, log); err != nil {
			return err
		}
		defer closeLimiter()
		devLimiter = deviceLimiter(limiter)
	}
	if st != nil && runAPI {
		h, err := api.New(st, auth.New(st), log, api.Options{
			Queue:        q,
			Bus:          bus,
			Limiter:      limiter,
			PerIP:        cfg.RateLimits.PerIP,
			AuthFailures: cfg.RateLimits.AuthFailures,
			PerKey:       cfg.RateLimits.PerKey,
			Proxies:      clientip.New(cfg.TrustedProxies),
			IDVKeys:      cfg.MasterKeys,

			ClientPerIP:        cfg.RateLimits.ClientPerIP,
			ClientAuthFailures: cfg.RateLimits.ClientAuthFailures,
			ClientPerEnv:       cfg.RateLimits.ClientPerEnv,
			PerDevice:          cfg.RateLimits.PerDevice,
			InboxPerSubscriber: cfg.RateLimits.Inbox,
			DeviceLimiter:      devLimiter,
			PushServers:        pushServers.Hosts,

			DashboardPerIP:           cfg.RateLimits.DashboardPerIP,
			DashboardLoginFailures:   cfg.RateLimits.DashboardLoginFailures,
			DashboardMemberFailures:  cfg.RateLimits.DashboardMemberFailures,
			DashboardAccountFailures: cfg.RateLimits.DashboardAccountFailures,
			DashboardTestSends:       cfg.RateLimits.DashboardTestSends,
			MemberKeys:               cfg.MasterKeys,

			WebhookKeys:    cfg.MasterKeys,
			WebhookGuard:   &egress.Guard{AllowPrivate: cfg.WebhookAllowPrivate},
			CredentialKeys: cfg.MasterKeys,
			TestSend:       testSender(cfg, st, pushServers.Hosts),
		})
		if err != nil {
			return err
		}
		opts.API, opts.APIPrefixes = h, api.Prefixes
		opts.Dashboard = dashboardui.Handler()
	}

	var hub *realtime.Hub
	if runRealtime {
		hub = realtime.NewHub(realtime.HubOptions{
			Count: api.CountUnread(st), Log: log, MaxStreams: cfg.RealtimeMaxStreams, MaxPerIP: cfg.RealtimeMaxStreamsPerIP,
		})
		opts.StreamPath = api.InboxStreamPath
		opts.Stream = api.NewInboxStream(st, log, api.StreamOptions{Hub: hub, Options: api.Options{
			Limiter:            limiter,
			Proxies:            clientip.New(cfg.TrustedProxies),
			IDVKeys:            cfg.MasterKeys,
			ClientPerIP:        cfg.RateLimits.ClientPerIP,
			ClientAuthFailures: cfg.RateLimits.ClientAuthFailures,
			ClientPerEnv:       cfg.RateLimits.ClientPerEnv,
			InboxPerSubscriber: cfg.RateLimits.Inbox,
			DeviceLimiter:      devLimiter,
		}})
	}

	tlsCfg, err := tlsConfig(cfg, st, log)
	if err != nil {
		return err
	}
	opts.HSTS = tlsCfg != nil

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on REZIFY_HTTP_ADDR: %w", err)
	}
	// "localhost" is resolved by the system; check what was actually bound.
	if cfg.TLS.Mode == config.TLSOff && !cfg.TLS.BehindProxy {
		if a, ok := ln.Addr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
			_ = ln.Close()
			return errors.New("REZIFY_HTTP_ADDR resolved to a non-loopback address without TLS")
		}
	}
	srv := httpserver.New(opts)
	srv.TLSConfig = tlsCfg
	if hub != nil {
		srv.RegisterOnShutdown(hub.Close) // streams never end by themselves
	}
	log.Info("tls", "mode", cfg.TLS.Mode, "behind_proxy", cfg.TLS.BehindProxy)
	// Every role serves health probes; a role that fails stops the others.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return runServer(gctx, srv, ln, cfg.ShutdownTimeout, log) })
	if runRealtime {
		g.Go(func() error { return hub.Run(gctx, bus) })
	}
	if runWorker {
		if cfg.WebhookAllowPrivate {
			log.Warn("REZIFY_WEBHOOK_ALLOW_PRIVATE is set: webhook endpoints may use plain http and private addresses; never use it in production")
		}
		if cfg.TestProviderURL != "" {
			log.Warn("REZIFY_TEST_PROVIDER_URL is set: FCM, HMS, Xiaomi, OPPO, vivo and Honor send to fake providers; never use it in production", "url", cfg.TestProviderURL)
		}
		factories := providerFactories(cfg, pushServers.Hosts)
		dedupe, closeDedupe, err := newDeduper(cfg)
		if err != nil {
			return err
		}
		defer closeDedupe()
		caps, closeCaps, err := newCapper(cfg)
		if err != nil {
			return err
		}
		defer closeCaps()
		g.Go(func() error {
			if err := worker.Run(gctx, worker.Options{Store: st, Queue: q, Log: log, Providers: providerNames(factories), Caps: caps, Bus: bus}); err != nil {
				return fmt.Errorf("worker: %w", err)
			}
			return nil
		})
		if cfg.MasterKeys != nil {
			g.Go(func() error {
				err := webhooks.RunSender(gctx, webhooks.SenderOptions{
					Store: st, Queue: q, Keys: cfg.MasterKeys, Log: log,
					Guard: &egress.Guard{AllowPrivate: cfg.WebhookAllowPrivate},
				})
				if err != nil {
					return fmt.Errorf("webhook sender: %w", err)
				}
				return nil
			})
		}
		g.Go(func() error {
			err := deliver.Run(gctx, deliver.Options{
				Store: st, Queue: q, Log: log, Keys: cfg.MasterKeys, Dedupe: dedupe,
				Factories: factories,
			})
			if err != nil {
				return fmt.Errorf("provider workers: %w", err)
			}
			return nil
		})
	}
	if runPlanner {
		g.Go(func() error {
			if err := planner.Run(gctx, planner.Options{Store: st, Queue: q, Log: log}); err != nil {
				return fmt.Errorf("planner: %w", err)
			}
			return nil
		})
	}
	if runScheduler {
		g.Go(func() error {
			if err := scheduler.Run(gctx, scheduler.Options{Store: st, Queue: q, Log: log}); err != nil {
				return fmt.Errorf("scheduler: %w", err)
			}
			return nil
		})
	}
	return g.Wait()
}

// providerFactories builds a sender factory for every provider. With
// cfg.TestProviderURL set (loopback only), the HTTP providers send to the fakes there.
func providerFactories(cfg config.Config, pushServers func() ([]string, bool)) map[string]provider.Factory {
	u := cfg.TestProviderURL
	return map[string]provider.Factory{
		"fcm":     fcm.New(fcm.Options{Endpoint: u, TokenURL: testURL(u, "/token")}),
		"apns":    apns.New(apns.Options{}),
		"webpush": webpush.New(webpush.Options{}),
		"hms":     hms.New(hms.Options{Endpoint: u, TokenURL: testURL(u, "/oauth2/v3/token")}),
		"xiaomi":  xiaomi.New(xiaomi.Options{Endpoint: u}),
		"oppo":    oppo.New(oppo.Options{Endpoint: u}),
		"vivo":    vivo.New(vivo.Options{Endpoint: u}),
		"honor":   honor.New(honor.Options{Endpoint: u, TokenURL: testURL(u, "/auth/token")}),
		// UnifiedPush sends only to push servers an admin allowed (none by default).
		"unifiedpush": unifiedpush.New(unifiedpush.Options{Hosts: pushServers}),
	}
}

// testURL is base+path, or "" (the provider's default) without a test provider URL.
func testURL(base, path string) string {
	if base == "" {
		return ""
	}
	return strings.TrimSuffix(base, "/") + path
}

// providerNames lists the providers there are workers for: the batch worker queues only
// these, and routes phones through them.
func providerNames(f map[string]provider.Factory) []string {
	out := make([]string, 0, len(f))
	for name := range f {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// newDeduper remembers sent devices in Redis, shared by every worker, or in memory when
// the queue is in memory too (one process).
func newDeduper(cfg config.Config) (deliver.Deduper, func(), error) {
	if cfg.QueueDriver == config.QueueMemory {
		return deliver.NewMemoryDeduper(1_000_000), func() {}, nil
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, nil, errors.New("REZIFY_REDIS_URL cannot be parsed") // the URL can hold a password: not echoed
	}
	rdb := redis.NewClient(opts)
	return deliver.NewRedisDeduper(rdb, "rezify:dedupe:"), func() { _ = rdb.Close() }, nil
}

// newCapper keeps frequency-cap counters in Redis, shared by every worker, or in memory
// when the queue is in memory too (one process).
func newCapper(cfg config.Config) (freqcap.Capper, func(), error) {
	if cfg.QueueDriver == config.QueueMemory {
		return freqcap.NewMemory(1_000_000), func() {}, nil
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, nil, errors.New("REZIFY_REDIS_URL cannot be parsed") // the URL can hold a password: not echoed
	}
	rdb := redis.NewClient(opts)
	return freqcap.NewRedis(rdb, "rezify:cap:"), func() { _ = rdb.Close() }, nil
}

// newBus carries inbox changes to the realtime role through Redis, or in memory when the
// queue is in memory too (one process).
func newBus(cfg config.Config) (realtime.Bus, func(), error) {
	if cfg.QueueDriver == config.QueueMemory {
		return realtime.NewMemory(), func() {}, nil
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, nil, errors.New("REZIFY_REDIS_URL cannot be parsed") // the URL can hold a password: not echoed
	}
	// A change is only a hint: a slow Redis must not hold back a batch or a call.
	opts.ContextTimeoutEnabled = true
	opts.MaxRetries = -1
	rdb := redis.NewClient(opts)
	return realtime.NewRedis(rdb, "rezify:rt:"), func() { _ = rdb.Close() }, nil
}

// newQueue opens the job queue named by REZIFY_QUEUE_DRIVER.
func newQueue(cfg config.Config, log *slog.Logger) (queue.Driver, func(), error) {
	if cfg.QueueDriver == config.QueueMemory {
		log.Warn("REZIFY_QUEUE_DRIVER=memory: jobs live in this process only and are lost on restart; use it for tests and single-process trials")
		q := memqueue.New()
		return q, func() { _ = q.Close() }, nil
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, nil, errors.New("REZIFY_REDIS_URL cannot be parsed") // the URL can hold a password: not echoed
	}
	rdb := redis.NewClient(opts)
	q := redisqueue.New(rdb, redisqueue.Options{})
	return q, func() { _ = q.Close(); _ = rdb.Close() }, nil
}

// runServer serves until ctx is cancelled, then gives in-flight requests up to grace to finish.
func runServer(ctx context.Context, srv *http.Server, ln net.Listener, grace time.Duration, log *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			errCh <- srv.ServeTLS(ln, "", "") // certificates come from TLSConfig.GetCertificate
			return
		}
		errCh <- srv.Serve(ln)
	}()
	log.Info("http listening", "addr", ln.Addr().String(), "version", buildinfo.Version)

	select {
	case err := <-errCh:
		return fmt.Errorf("http server stopped: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down", "grace", grace.String())
	sctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return nil
}

// limiterKeys bounds the memory limiter: about 15 MB at most.
const limiterKeys = 100_000

// limiterRedisTimeout bounds every Redis call the limiter makes.
const limiterRedisTimeout = 250 * time.Millisecond

// rateLimiter shares limits between instances through Redis when REZIFY_REDIS_URL is set.
// If Redis fails or is slow, each instance limits on its own until it recovers. Without
// Redis the limits are per instance, which is exact for a single instance.
func rateLimiter(cfg config.Config, log *slog.Logger) (ratelimit.Limiter, func(), error) {
	if cfg.RedisURL == "" {
		log.Info("rate limits", "store", "memory", "note", "limits are per instance")
		return ratelimit.NewMemory(limiterKeys), func() {}, nil
	}
	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, nil, errors.New("REZIFY_REDIS_URL cannot be parsed") // the URL can hold a password: not echoed
	}
	// This client serves only the limiter: every wait is short, and a hung Redis must be
	// cut off by the caller's deadline. go-redis ignores context deadlines on reads and
	// writes unless ContextTimeoutEnabled is set, and retries three times unless -1.
	opts.ContextTimeoutEnabled = true
	opts.MaxRetries = -1
	opts.DialTimeout = limiterRedisTimeout
	opts.ReadTimeout = limiterRedisTimeout
	opts.WriteTimeout = limiterRedisTimeout
	opts.PoolTimeout = limiterRedisTimeout
	rdb := redis.NewClient(opts)
	var last atomic.Int64
	log.Info("rate limits", "store", "redis")
	return &ratelimit.Fallback{
		Primary:   ratelimit.NewRedis(rdb, "rezify:rl:"),
		Secondary: ratelimit.NewMemory(limiterKeys),
		Timeout:   limiterRedisTimeout,
		OnErr: func(err error) {
			if now := time.Now().Unix(); last.Load()+10 <= now && last.Swap(now)+10 <= now {
				log.Warn("rate limits: Redis failed, limiting per instance", "err", err)
			}
		},
	}, func() { _ = rdb.Close() }, nil
}

// deviceLimiter gives per-device buckets their own memory, sharing Redis with limiter:
// callers choose tokens, so in memory device buckets must not push out the address and
// failed-login buckets. Redis expires keys itself and evicts nothing early.
func deviceLimiter(limiter ratelimit.Limiter) ratelimit.Limiter {
	if f, ok := limiter.(*ratelimit.Fallback); ok {
		return &ratelimit.Fallback{Primary: f.Primary, Secondary: ratelimit.NewMemory(limiterKeys), Timeout: f.Timeout, OnErr: f.OnErr}
	}
	return ratelimit.NewMemory(limiterKeys)
}

// tlsConfig builds the TLS settings for the configured mode, or nil for plain HTTP.
func tlsConfig(cfg config.Config, st *store.Store, log *slog.Logger) (*tls.Config, error) {
	switch cfg.TLS.Mode {
	case config.TLSFile:
		fc, err := tlsserve.NewFileCertificate(cfg.TLS.CertFile, cfg.TLS.KeyFile, log)
		if err != nil {
			return nil, err
		}
		c := tlsserve.BaseConfig()
		c.GetCertificate = fc.GetCertificate
		return c, nil
	case config.TLSACME:
		if st == nil || cfg.MasterKeys == nil {
			return nil, errors.New("acme mode needs the database and master keys") // config already checks this
		}
		return tlsserve.ACMEConfig(tlsserve.ACMEOptions{
			Domains: cfg.TLS.Domains, Email: cfg.TLS.ACMEEmail, DirectoryURL: cfg.TLS.ACMEDirectory,
			Cache: tlsserve.NewDBCache(st, cfg.MasterKeys, log),
		})
	default:
		return nil, nil
	}
}

// testSender sends the dashboard's test notifications with the same providers the
// workers use. Without master keys no credential can be opened, so there is none.
func testSender(cfg config.Config, st *store.Store, hosts func() ([]string, bool)) api.TestSender {
	if cfg.MasterKeys == nil {
		return nil
	}
	factories := providerFactories(cfg, hosts)
	return func(ctx context.Context, env uuid.UUID, name, token string) (provider.Result, error) {
		return deliver.TestSend(ctx, st, cfg.MasterKeys, factories, env, name, token)
	}
}
