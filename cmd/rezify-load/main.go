// Command rezify-load runs one load scenario end to end on this machine: PostgreSQL and
// Redis in containers, every HTTP push provider faked in this process, Rezify as real
// processes (one for the API, planner and scheduler, and -workers for sending), then
// checks every count and reports (docs/plans/2026-11-26-phase-1.8-load-tests.md).
//
// It never reaches a real provider: Rezify runs with REZIFY_TEST_PROVIDER_URL pointed at
// the fakes, which Rezify accepts only on a loopback address.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
	"github.com/rezify-labs/rezify/test/fakeproviders"
)

// The images the tests use.
const (
	postgresImage = "postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"
	redisImage    = "redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe"
)

type options struct {
	scenario string
	phones   int
	workers  int
	rate     int
	duration time.Duration
	timeout  time.Duration
	rezify   string
	pool     int
	latency  time.Duration
	out      string
	sample   float64
	template string
	optedOut float64
	capped   bool
	inbox    bool
	streams  int
	quiet    float64
	webhooks bool
}

func main() {
	var o options
	flag.StringVar(&o.scenario, "scenario", "broadcast", "broadcast, transactional, register or explain")
	flag.IntVar(&o.phones, "phones", 2000, "phones to seed (broadcast and explain: the audience)")
	flag.IntVar(&o.workers, "workers", 1, "worker processes")
	flag.IntVar(&o.rate, "rate", 200, "requests per second (transactional, register)")
	flag.DurationVar(&o.duration, "duration", 30*time.Second, "how long to send (transactional, register, explain)")
	flag.DurationVar(&o.timeout, "timeout", 30*time.Minute, "how long to wait for every delivery")
	flag.StringVar(&o.rezify, "rezify", "bin/rezify", "the rezify binary (make build)")
	flag.IntVar(&o.pool, "pool", 0, "database connections per process (pool_max_conns); 0: Rezify's default (32)")
	flag.DurationVar(&o.latency, "latency", 0, "latency the fake providers add to every send")
	flag.StringVar(&o.out, "out", "", "directory for logs and the report (default bin/load-SCENARIO-TIME)")
	flag.Float64Var(&o.sample, "explain-sample", 0.02, "share of Rezify's queries whose plans are logged (explain)")
	flag.Float64Var(&o.optedOut, "opted-out", 0, "with -template: share of subscribers (0..1) who opted out of the workflow's category; they must be recorded as skipped")
	flag.BoolVar(&o.webhooks, "webhooks", false, "register an endpoint for every event; a receiver here verifies each signature and must see every phone in delivery.sent")
	flag.Float64Var(&o.quiet, "quiet", 0, "share of subscribers (0..1) in quiet hours that end about 3 minutes after the send: they must be held, then sent once")
	flag.BoolVar(&o.capped, "capped", false, "with -template: the workflow has a frequency cap of 1 a day; a second broadcast must skip every phone")
	flag.BoolVar(&o.inbox, "inbox", false, "send to the in-app inbox too: every subscriber must have exactly one item")
	flag.IntVar(&o.streams, "streams", 0, "with -inbox: open this many live inbox streams (at most -phones); each must hear of its item and read it")
	flag.StringVar(&o.template, "template", "", "broadcast through a workflow: payload (rendered once per locale) or subscriber (per subscriber); empty sends inline content")
	flag.Parse()
	if o.out == "" {
		o.out = filepath.Join("bin", "load-"+o.scenario+"-"+time.Now().Format("20060102-150405"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o); err != nil {
		fmt.Fprintln(os.Stderr, "rezify-load:", err)
		os.Exit(1)
	}
}

// env is a running load environment.
type env struct {
	o        options
	super    *pgxpool.Pool // superuser: seeding and checks, past row-level security
	st       *store.Store  // runtime role
	envID    uuid.UUID
	key      string
	apiURL   string
	fakes    *fakeproviders.All
	pg       *tcpostgres.PostgresContainer
	procs    []*exec.Cmd
	report   *strings.Builder
	started  time.Time
	runtime  string
	redisURL string
	quietEnd time.Time // when the -quiet window ends
	keys     string
	// for -streams
	publicKey   string
	idvSecret   []byte
	realtimeURL string
	realtime    *exec.Cmd
	fakeURL     string
}

func run(ctx context.Context, o options) error {
	if err := os.MkdirAll(o.out, 0o750); err != nil {
		return err
	}
	if _, err := os.Stat(o.rezify); err != nil {
		return fmt.Errorf("%s not found: run make build first", o.rezify)
	}
	e := &env{o: o, report: &strings.Builder{}, started: time.Now()}
	defer e.close()
	if err := e.start(ctx); err != nil {
		return err
	}
	fmt.Fprintf(e.report, "# Load run: %s\n\n- started %s\n- phones %d, workers %d, rate %d/s, duration %s, pool %d, fake latency %s\n\n",
		o.scenario, e.started.Format(time.RFC3339), o.phones, o.workers, o.rate, o.duration, o.pool, o.latency)
	var err error
	switch o.scenario {
	case "broadcast":
		err = e.broadcast(ctx)
	case "transactional":
		err = e.transactional(ctx)
	case "register":
		err = e.register(ctx)
	case "explain":
		err = e.explain(ctx)
	default:
		err = errors.New("unknown scenario")
	}
	e.topQueries(ctx)
	path := filepath.Join(o.out, "report.md")
	_ = os.WriteFile(path, []byte(e.report.String()), 0o600)
	fmt.Print(e.report.String())
	fmt.Println("\nreport:", path)
	return err
}

func (e *env) start(ctx context.Context) error {
	step := func(s string) { fmt.Fprintf(os.Stderr, "[%s] %s\n", time.Since(e.started).Round(time.Second), s) }
	step("starting PostgreSQL and Redis")
	args := []string{"postgres", "-c", "shared_buffers=1GB", "-c", "max_connections=400", "-c", "work_mem=16MB",
		"-c", "maintenance_work_mem=512MB", "-c", "max_wal_size=8GB", "-c", "checkpoint_timeout=15min"}
	if e.o.scenario == "explain" {
		args = append(args, "-c", "shared_preload_libraries=pg_stat_statements,auto_explain")
	} else {
		args = append(args, "-c", "shared_preload_libraries=pg_stat_statements")
	}
	pg, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase("postgres"), tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies(), testcontainers.WithCmd(args...))
	if err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	e.pg = pg
	// Connect to the containers' own addresses: the mapped ports go through docker-proxy,
	// a userland copy of every packet that cost more CPU than PostgreSQL in the first runs.
	pgIP, err := pg.ContainerIP(ctx)
	if err != nil {
		return err
	}
	superURL := "postgres://postgres:postgres@" + net.JoinHostPort(pgIP, "5432") + "/postgres?sslmode=disable"
	rd, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		return fmt.Errorf("redis: %w", err)
	}
	rdIP, err := rd.ContainerIP(ctx)
	if err != nil {
		return err
	}
	e.redisURL = "redis://" + net.JoinHostPort(rdIP, "6379")
	admin, err := pgxpool.New(ctx, superURL)
	if err != nil {
		return err
	}
	for _, q := range []string{
		`CREATE ROLE rezify_owner LOGIN PASSWORD 'owner' NOSUPERUSER NOBYPASSRLS`,
		`CREATE ROLE rezify_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS`,
		`CREATE ROLE rezify LOGIN PASSWORD 'rezify' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime`,
		`CREATE DATABASE rezify OWNER rezify_owner`,
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			return err
		}
	}
	admin.Close()
	dbURL := func(cred string) string {
		return strings.Replace(strings.Replace(superURL, "postgres:postgres@", cred+"@", 1), "/postgres?", "/rezify?", 1)
	}
	step("migrating")
	owner, err := store.OpenMigrator(ctx, dbURL("rezify_owner:owner"))
	if err != nil {
		return err
	}
	err = owner.Migrate(ctx)
	owner.Close()
	if err != nil {
		return err
	}
	if e.super, err = pgxpool.New(ctx, dbURL("postgres:postgres")); err != nil {
		return err
	}
	if _, err := e.super.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements`); err != nil {
		return err
	}
	e.runtime = dbURL("rezify:rezify")
	if e.o.pool > 0 {
		e.runtime += "&pool_max_conns=" + strconv.Itoa(e.o.pool)
	}
	if e.st, err = store.Open(ctx, dbURL("rezify:rezify")); err != nil {
		return err
	}
	if err := e.tenant(ctx); err != nil {
		return err
	}
	step(fmt.Sprintf("seeding %d phones", e.o.phones))
	if err := e.seed(ctx, e.o.phones); err != nil {
		return err
	}
	step("starting the fakes and Rezify")
	e.fakes = fakeproviders.NewAll(fakeproviders.Behavior{Latency: e.o.latency})
	fake := httptest.NewServer(e.fakes.Handler())
	e.fakeURL = fake.URL
	if err := e.spawn(ctx); err != nil {
		return err
	}
	step("ready")
	return nil
}

// tenant creates an app, a key for its development environment, and a credential for
// every HTTP provider, matching the fakes.
func (e *env) tenant(ctx context.Context) error {
	key := secrets.GenerateKey()
	e.keys = "1:" + key
	ring, err := secrets.ParseKeyRing(e.keys)
	if err != nil {
		return err
	}
	var svc uuid.UUID
	err = e.st.Admin(ctx, func(q *db.Queries) error {
		app, err := q.CreateApp(ctx, db.CreateAppParams{ID: uuid.Must(uuid.NewV7()), Name: "load"})
		if err != nil {
			return err
		}
		env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{ID: uuid.Must(uuid.NewV7()), AppID: app.ID, Kind: "development", PublicKey: auth.NewPublicKey(false)})
		if err != nil {
			return err
		}
		e.envID, e.publicKey = env.ID, env.PublicKey
		s, err := q.CreateService(ctx, db.CreateServiceParams{ID: uuid.Must(uuid.NewV7()), Name: "load"})
		svc = s.ID
		return err
	})
	if err != nil {
		return err
	}
	if e.key, _, err = auth.New(e.st).CreateKey(ctx, auth.CreateKeyRequest{
		ServiceID: svc, EnvIDs: []uuid.UUID{e.envID}, Scopes: []string{auth.ScopeSend, auth.ScopeSubscribersWrite, auth.ScopeSubscribersRead, auth.ScopeTemplatesWrite, auth.ScopeWebhooksWrite}, Actor: "load",
	}); err != nil {
		return err
	}
	secret, err := idv.New(e.st, ring).Rotate(ctx, e.envID, 0, "load")
	if err != nil {
		return err
	}
	e.idvSecret = []byte(secret)
	creds, err := fakeproviders.LoadCredentials()
	if err != nil {
		return err
	}
	for name, c := range creds {
		if err := credentials.New(e.st, ring).Save(ctx, e.envID, name, c, "load", "load"); err != nil {
			return err
		}
	}
	return nil
}

// seed adds phones subscribers with one phone each, in chunks of a million: 80% on FCM,
// 10% on HMS and 10% on Xiaomi, and every HMS and Xiaomi phone also holds an FCM token
// under the same installation id (its fallback). Ids are UUIDv7 and rows go in id order,
// as Rezify writes them, so a batch's id range sits on few pages (random ids spread it
// over the whole table, Phase 1.8).
func (e *env) seed(ctx context.Context, phones int) error {
	for from := 1; from <= phones; from += 1_000_000 {
		to := min(from+1_000_000-1, phones)
		if _, err := e.super.Exec(ctx, `
			INSERT INTO subscribers (id, env_id, external_id)
			SELECT `+uuidv7+`, $1, 'load-' || i FROM generate_series($2::bigint, $3::bigint) i ORDER BY i`, e.envID, from, to); err != nil {
			return fmt.Errorf("seed subscribers: %w", err)
		}
		if _, err := e.super.Exec(ctx, `
			INSERT INTO devices (id, env_id, subscriber_id, platform, provider, token, installation_id)
			SELECT `+uuidv7+`, s.env_id, s.id, 'android',
			       CASE WHEN s.n % 10 = 0 THEN 'hms' WHEN s.n % 10 = 1 THEN 'xiaomi' ELSE 'fcm' END,
			       'tok-' || s.n, 'inst-' || s.n
			FROM (SELECT id, env_id, substr(external_id, 6)::bigint AS n FROM subscribers
			      WHERE env_id = $1 AND external_id LIKE 'load-%') s
			WHERE s.n BETWEEN $2 AND $3 ORDER BY s.n`, e.envID, from, to); err != nil {
			return fmt.Errorf("seed devices: %w", err)
		}
		if _, err := e.super.Exec(ctx, `
			INSERT INTO devices (id, env_id, subscriber_id, platform, provider, token, installation_id)
			SELECT `+uuidv7+`, d.env_id, d.subscriber_id, 'android', 'fcm', 'fcm-' || d.token, d.installation_id
			FROM devices d WHERE d.env_id = $1 AND d.provider IN ('hms', 'xiaomi')
			  AND substr(d.installation_id, 6)::bigint BETWEEN $2 AND $3 ORDER BY d.subscriber_id`, e.envID, from, to); err != nil {
			return fmt.Errorf("seed fallback identities: %w", err)
		}
	}
	if e.o.optedOut > 0 {
		if _, err := e.super.Exec(ctx, `
			INSERT INTO preferences (env_id, subscriber_id, category, channel, enabled)
			SELECT env_id, id, 'load', 'push', false FROM subscribers
			WHERE env_id = $1 AND substr(external_id, 6)::bigint % 1000 < $2`, e.envID, int(e.o.optedOut*1000)); err != nil {
			return fmt.Errorf("seed preferences: %w", err)
		}
	}
	for _, t := range []string{"subscribers", "devices", "preferences"} {
		if _, err := e.super.Exec(ctx, "VACUUM ANALYZE "+t); err != nil {
			return err
		}
	}
	return nil
}

// uuidv7 is a SQL expression for a UUIDv7 (PostgreSQL 17 has no uuidv7()): the current
// Unix time in milliseconds over the first 48 bits of a random UUID, version set to 7.
const uuidv7 = `encode(set_bit(set_bit(overlay(uuid_send(gen_random_uuid()) placing
	substring(int8send(floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint) FROM 3)
	FROM 1 FOR 6), 52, 1), 53, 1), 'hex')::uuid`

func freeAddr(ctx context.Context) (string, error) {
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String(), nil
}

// spawn starts one process with the api, planner and scheduler roles, and -workers
// worker processes, each with its own health address and log file.
func (e *env) spawn(ctx context.Context) error {
	start := func(name, roles string) (string, error) {
		addr, err := freeAddr(ctx)
		if err != nil {
			return "", err
		}
		logf, err := os.Create(filepath.Join(e.o.out, name+".log")) //nolint:gosec // our own output directory
		if err != nil {
			return "", err
		}
		cmd := exec.CommandContext(ctx, e.o.rezify, "serve", "--roles", roles) //nolint:gosec // the binary the operator named
		cmd.Stdout, cmd.Stderr = logf, logf
		cmd.Env = append(os.Environ(),
			"REZIFY_HTTP_ADDR="+addr, "REZIFY_DATABASE_URL="+e.runtime, "REZIFY_QUEUE_DRIVER=redis",
			"REZIFY_REDIS_URL="+e.redisURL, "REZIFY_MASTER_KEYS="+e.keys, "REZIFY_TEST_PROVIDER_URL="+e.fakeURL,
			"REZIFY_LOG_LEVEL=warn", "REZIFY_WEBHOOK_ALLOW_PRIVATE=true",
			"REZIFY_RATE_LIMIT_PER_IP=off", "REZIFY_RATE_LIMIT_PER_KEY=off", "REZIFY_RATE_LIMIT_AUTH_FAILURES=off",
			"REZIFY_RATE_LIMIT_PER_DEVICE=off", "REZIFY_RATE_LIMIT_CLIENT_PER_IP=off", "REZIFY_RATE_LIMIT_CLIENT_PER_ENV=off",
			"REZIFY_RATE_LIMIT_CLIENT_AUTH_FAILURES=off", "REZIFY_REALTIME_MAX_STREAMS=1000000", "REZIFY_REALTIME_MAX_STREAMS_PER_IP=1000000")
		if err := cmd.Start(); err != nil {
			return "", err
		}
		e.procs = append(e.procs, cmd)
		return "http://" + addr, nil
	}
	api, err := start("api", "api,planner,scheduler")
	if err != nil {
		return err
	}
	e.apiURL = api
	urls := []string{api}
	for i := range e.o.workers {
		u, err := start("worker-"+strconv.Itoa(i+1), "worker")
		if err != nil {
			return err
		}
		urls = append(urls, u)
	}
	if e.o.streams > 0 {
		if e.realtimeURL, err = start("realtime", "realtime"); err != nil {
			return err
		}
		e.realtime = e.procs[len(e.procs)-1]
		urls = append(urls, e.realtimeURL)
	}
	for _, u := range urls {
		if err := waitReady(ctx, u); err != nil {
			return fmt.Errorf("%s did not become ready (see the logs in %s): %w", u, e.o.out, err)
		}
	}
	return nil
}

func waitReady(ctx context.Context, base string) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/readyz", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("timed out")
}

func (e *env) close() {
	e.stopProcs()
	if e.st != nil {
		e.st.Close()
	}
	if e.super != nil {
		e.super.Close()
	}
	// The containers are removed by testcontainers' reaper when this process exits.
}

// stopProcs stops Rezify's processes, gracefully first.
func (e *env) stopProcs() {
	for _, p := range e.procs {
		if p.Process != nil {
			_ = p.Process.Signal(syscall.SIGTERM)
		}
	}
	for _, p := range e.procs {
		done := make(chan struct{})
		go func() { _ = p.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = p.Process.Kill()
		}
	}
	e.procs = nil
}
