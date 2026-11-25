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

// ErrUnsafeRole means the database role would bypass row-level security.
var ErrUnsafeRole = errors.New("store: the database role is a superuser or has BYPASSRLS, which skips row-level security; connect as a regular role")

// Store owns the connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects and refuses roles that would bypass row-level security.
func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("store: REZIFY_DATABASE_URL is not a valid PostgreSQL URL") // the URL may hold a password
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := checkRole(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func checkRole(ctx context.Context, pool *pgxpool.Pool) error {
	var super, bypass bool
	err := pool.QueryRow(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass)
	if err != nil {
		return fmt.Errorf("store: check role: %w", err)
	}
	if super || bypass {
		return ErrUnsafeRole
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
	return nil
}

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
