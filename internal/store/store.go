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
	ErrOwnerRole  = errors.New("store: the database role owns Rezify's tables, so it could disable row-level security and the audit trigger; connect as the runtime role and use the owner only for migrations")
)

// Store owns the connection pool.
type Store struct {
	pool *pgxpool.Pool
}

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
	var super, bypass, owns bool
	err := pool.QueryRow(ctx, `
		SELECT r.rolsuper, r.rolbypassrls,
		       EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		               WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
		                 AND pg_has_role(current_user, c.relowner, 'USAGE'))
		FROM pg_roles r WHERE r.rolname = current_user`).Scan(&super, &bypass, &owns)
	if err != nil {
		return fmt.Errorf("store: check role: %w", err)
	}
	switch {
	case super || bypass:
		return ErrUnsafeRole
	case owns:
		return ErrOwnerRole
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
	return nil
}

// PartitionMonthsAhead is how many months of notification partitions exist beyond the
// current one.
const PartitionMonthsAhead = 3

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

// Leadership is a session-level advisory lock held on a dedicated connection. Postgres
// releases it when the connection ends, so a crashed leader frees it by itself.
type Leadership struct {
	conn *pgxpool.Conn
	key  int64
}

// TryLead takes the advisory lock key if no other session holds it.
func (s *Store) TryLead(ctx context.Context, key int64) (*Leadership, bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}
	return &Leadership{conn: conn, key: key}, true, nil
}

// Alive reports whether the lock's connection still works; if it does not, Postgres
// has released the lock and another instance may hold it.
func (l *Leadership) Alive(ctx context.Context) bool {
	var held bool
	err := l.conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()
		AND objid = ($1::bigint & 4294967295)::oid AND classid = ($1::bigint >> 32)::oid AND granted)`, l.key).Scan(&held)
	return err == nil && held
}

// Release gives up the lock and returns the connection.
func (l *Leadership) Release(ctx context.Context) {
	if _, err := l.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, l.key); err != nil {
		_ = l.conn.Conn().Close(ctx) // a closed connection is dropped by the pool, and with it the lock
	}
	l.conn.Release()
}
