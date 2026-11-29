// Package store is Rezify's PostgreSQL access layer.
//
// Tenant data (subscribers, devices, ...) is reachable only through InEnv, which runs
// every statement in a transaction scoped to one environment. Row-level security
// enforces the same rule inside the database, so a missing or wrong env_id in a query
// returns nothing and cannot write across environments.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	neturl "net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/rezify-labs/rezify/internal/store/db"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Errors for roles Rezify refuses to run as.
var (
	ErrUnsafeRole = errors.New("store: the database role is a superuser or has BYPASSRLS, which skips row-level security; connect as the runtime role")
	ErrCreateRole = errors.New("store: the database role can create objects in a schema, which would let it plant functions and tables; revoke CREATE (PostgreSQL 14 and older grant it on public to everyone: REVOKE CREATE ON SCHEMA public FROM PUBLIC)")
	ErrOwnerRole  = errors.New("store: the database role owns Rezify's tables, so it could disable row-level security and the audit trigger; connect as the runtime role and use the owner only for migrations")
)

// Store owns the connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// DefaultMaxConns is the connection pool size when the URL does not set pool_max_conns.
// Each process opens up to this many: keep processes × DefaultMaxConns under
// PostgreSQL's max_connections (100 by default), or put PgBouncer in front.
const DefaultMaxConns = 32

// Open connects as the runtime role. It refuses superusers, BYPASSRLS roles and any
// role that owns (or inherits ownership of) Rezify's tables.
func Open(ctx context.Context, url string) (*Store, error) {
	return open(ctx, url, true)
}

// OpenMigrator connects as the owner role, for Migrate only. Never serve traffic with it.
func OpenMigrator(ctx context.Context, url string) (*Store, error) {
	return open(ctx, url, false)
}

func open(ctx context.Context, url string, runtime bool) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("store: REZIFY_DATABASE_URL is not a valid PostgreSQL URL") // the URL may hold a password
	}
	// pgx's default (the larger of 4 and the CPU count) left the 1.8 load tests waiting
	// for connections: every role's jobs and the API share one pool. pool_max_conns in
	// the URL still wins; behind PgBouncer, size the two together.
	if !setsPoolMax(url) {
		cfg.MaxConns = max(cfg.MaxConns, DefaultMaxConns)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if runtime {
		if err := checkRuntimeRole(ctx, pool); err != nil {
			pool.Close()
			return nil, err
		}
	}
	return &Store{pool: pool}, nil
}

func checkRuntimeRole(ctx context.Context, pool *pgxpool.Pool) error {
	var super, bypass, owns, creates bool
	err := pool.QueryRow(ctx, `
		SELECT r.rolsuper, r.rolbypassrls,
		       EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		               WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
		                 AND pg_has_role(current_user, c.relowner, 'USAGE')),
		       EXISTS (SELECT 1 FROM pg_namespace n
		               WHERE n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
		                 AND has_schema_privilege(current_user, n.oid, 'CREATE'))
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(&super, &bypass, &owns, &creates)
	if err != nil {
		return fmt.Errorf("store: check role: %w", err)
	}
	switch {
	case super || bypass:
		return ErrUnsafeRole
	case owns:
		return ErrOwnerRole
	case creates:
		return ErrCreateRole
	}
	return nil
}

// Close closes the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping checks the database for readiness probes.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate applies pending migrations. A Postgres advisory lock lets every instance call
// it at start-up while only one actually migrates.
func (s *Store) Migrate(ctx context.Context) error {
	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	sqlDB := stdlib.OpenDBFromPool(s.pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sub, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("store: migrations: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	// Partitions run ahead of time; the scheduler keeps them ahead between migrations.
	if _, err := s.pool.Exec(ctx, `SELECT rezify_ensure_notification_partitions($1)`, PartitionMonthsAhead); err != nil {
		return fmt.Errorf("store: notification partitions: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `SELECT rezify_ensure_inbox_partitions($1)`, PartitionMonthsAhead); err != nil {
		return fmt.Errorf("store: inbox partitions: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `SELECT rezify_ensure_delivery_partitions($1)`, PartitionDaysAhead); err != nil {
		return fmt.Errorf("store: delivery partitions: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `SELECT rezify_ensure_webhook_delivery_partitions($1)`, PartitionDaysAhead); err != nil {
		return fmt.Errorf("store: webhook delivery partitions: %w", err)
	}
	return nil
}

// PartitionMonthsAhead is how many months of notification partitions exist beyond the
// current one.
const PartitionMonthsAhead = 3

// PartitionDaysAhead is how many days of delivery partitions exist beyond today.
const PartitionDaysAhead = 7

// InEnv runs fn in one transaction that can see and write only env's rows.
func (s *Store) InEnv(ctx context.Context, env uuid.UUID, fn func(q *db.Queries) error) error {
	if env == uuid.Nil {
		return errors.New("store: InEnv needs an environment")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// set_config(..., true) is transaction-local, so the scope cannot leak to the
		// next user of this pooled connection.
		if _, err := tx.Exec(ctx, `SELECT set_config('rezify.env_id', $1, true)`, env.String()); err != nil {
			return err
		}
		return fn(db.New(tx))
	})
}

// Admin runs fn in one transaction for install-level tables (apps, environments).
// Environment-scoped tables return no rows here.
func (s *Store) Admin(ctx context.Context, fn func(q *db.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(db.New(tx)) })
}

// Lease is leadership held as a row with an expiry (table leader_leases). Unlike an
// advisory lock it works through any connection pooler. The holder renews it; if the
// holder stops (crash, pause, network loss) another instance takes over once it expires.
type Lease struct {
	st     *Store
	name   string
	holder uuid.UUID
	ttl    time.Duration
}

// NewLease returns a lease on name for a new, random holder.
func (s *Store) NewLease(name string, ttl time.Duration) *Lease {
	return &Lease{st: s, name: name, holder: uuid.New(), ttl: ttl}
}

// Acquire takes or renews the lease and reports whether this holder has it.
func (l *Lease) Acquire(ctx context.Context) (bool, error) {
	var n int64
	err := l.st.Admin(ctx, func(q *db.Queries) error {
		var err error
		n, err = q.AcquireLease(ctx, db.AcquireLeaseParams{Name: l.name, Holder: l.holder, TtlSeconds: l.ttl.Seconds()})
		return err
	})
	return n == 1, err
}

// Release ends the lease if this holder has it, so another instance need not wait.
func (l *Lease) Release(ctx context.Context) error {
	return l.st.Admin(ctx, func(q *db.Queries) error {
		return q.ReleaseLease(ctx, db.ReleaseLeaseParams{Name: l.name, Holder: l.holder})
	})
}

// setsPoolMax reports whether a URL (postgres://...?pool_max_conns=N) or a key=value
// connection string sets pool_max_conns itself.
func setsPoolMax(s string) bool {
	if u, err := neturl.Parse(s); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		return u.Query().Has("pool_max_conns")
	}
	for _, f := range strings.Fields(s) {
		if k, _, ok := strings.Cut(f, "="); ok && k == "pool_max_conns" {
			return true
		}
	}
	return false
}
