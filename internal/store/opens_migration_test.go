package store

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// Rolling back 00027 must work with delivery.opened rows present, although forced RLS
// hides every row from the owner that runs it; then it must apply again.
func TestDeliveryOpensMigrationRollsBack(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, superURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx) //nolint:errcheck // test cleanup
	if _, err := admin.Exec(ctx, `CREATE DATABASE rezify_down OWNER rezify_owner`); err != nil {
		t.Fatal(err)
	}
	url := strings.Replace(ownerURL, "/rezify?", "/rezify_down?", 1)
	m, err := OpenMigrator(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // test cleanup
	const env = "01a2224e-0000-7000-8000-000000000001"
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, q := range []string{
			`INSERT INTO apps (id, name) VALUES ('01a2224e-0000-7000-8000-000000000000', 'a')`,
			`INSERT INTO environments (id, app_id, kind, public_key) VALUES ('` + env + `', '01a2224e-0000-7000-8000-000000000000', 'development', 'pk_test_rollback000')`,
			`SELECT set_config('rezify.env_id', '` + env + `', true)`,
			`INSERT INTO webhook_endpoints (id, env_id, url, events) VALUES ('01a2224e-0000-7000-8000-00000000000a', '` + env + `', 'https://a.example/', '{delivery.opened}'),
			                                                                ('01a2224e-0000-7000-8000-00000000000b', '` + env + `', 'https://b.example/', '{delivery.sent,delivery.opened}')`,
			`INSERT INTO webhook_events (id, env_id, type, body) VALUES ('01a2224e-0000-7000-8000-0000000000e0', '` + env + `', 'delivery.opened', '{}')`,
			`INSERT INTO webhook_deliveries (id, env_id, endpoint_id, event_id, event_type, attempt, outcome, duration_ms)
			 VALUES ('01a2224e-0000-7000-8000-0000000000d0', '` + env + `', '01a2224e-0000-7000-8000-00000000000b', '01a2224e-0000-7000-8000-0000000000e0', 'delivery.opened', 1, 'delivered', 1)`,
		} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sub, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	sqlDB := stdlib.OpenDBFromPool(m.pool)
	defer func() { _ = sqlDB.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 26); err != nil {
		t.Fatalf("down: %v", err)
	}

	var left string
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('rezify.env_id', $1, true)`, env); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM webhook_events WHERE type = 'delivery.opened') || ',' ||
			(SELECT count(*) FROM webhook_deliveries WHERE event_type = 'delivery.opened') || ',' ||
			(SELECT string_agg(array_to_string(events, '+'), ' ') FROM webhook_endpoints)`).Scan(&left)
	}); err != nil {
		t.Fatal(err)
	}
	if left != "0,0,delivery.sent" {
		t.Fatalf("after down (opened events, opened deliveries, endpoint events) = %q, want 0,0,delivery.sent", left)
	}
	var forced int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_class WHERE relname IN ('webhook_events', 'webhook_deliveries', 'webhook_endpoints') AND relforcerowsecurity`).Scan(&forced); err != nil || forced != 3 {
		t.Fatalf("forced RLS after down on %d of 3 tables (%v)", forced, err)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
