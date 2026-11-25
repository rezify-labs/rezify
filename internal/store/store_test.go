package store

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/rezify-labs/rezify/internal/store/db"
)

// postgresImage is pinned by digest; 17 is the oldest PostgreSQL line Rezify is tested on.
const postgresImage = "postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"

var (
	appURL   string // the runtime role, as production must use
	ownerURL string // the role that owns the tables and runs migrations
	superURL string // the container's superuser
	st       *Store
)

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, postgresImage,
		tcpostgres.WithDatabase("postgres"), tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies())
	if err != nil {
		panic("start postgres: " + err.Error())
	}
	superURL, err = ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		panic(err)
	}
	admin, err := pgx.Connect(ctx, superURL)
	if err != nil {
		panic(err)
	}
	for _, q := range []string{
		`CREATE ROLE rezify_owner LOGIN PASSWORD 'owner' NOSUPERUSER NOBYPASSRLS`,
		`CREATE ROLE rezify_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS`,
		`CREATE ROLE rezify LOGIN PASSWORD 'rezify' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime`,
		`CREATE DATABASE rezify OWNER rezify_owner`,
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			panic(err)
		}
	}
	_ = admin.Close(ctx)
	dbURL := func(cred string) string {
		return strings.Replace(strings.Replace(superURL, "postgres:postgres@", cred+"@", 1), "/postgres?", "/rezify?", 1)
	}
	appURL, ownerURL = dbURL("rezify:rezify"), dbURL("rezify_owner:owner")
	owner, err := OpenMigrator(ctx, ownerURL)
	if err != nil {
		panic(err)
	}
	if err := owner.Migrate(ctx); err != nil {
		panic(err)
	}
	owner.Close()
	st, err = Open(ctx, appURL)
	if err != nil {
		panic(err)
	}
	code := m.Run()
	st.Close()
	_ = ctr.Terminate(ctx)
	os.Exit(code)
}

func needDB(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
}

// newEnvs creates one app with a development and a production environment.
func newEnvs(t *testing.T) (dev, prod uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	err := st.Admin(ctx, func(q *db.Queries) error {
		app, err := q.CreateApp(ctx, db.CreateAppParams{ID: uuid.Must(uuid.NewV7()), Name: "test app"})
		if err != nil {
			return err
		}
		for _, kind := range []string{"development", "production"} {
			env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
				ID: uuid.Must(uuid.NewV7()), AppID: app.ID, Kind: kind, PublicKey: "pk_" + uuid.NewString(),
			})
			if err != nil {
				return err
			}
			if kind == "development" {
				dev = env.ID
			} else {
				prod = env.ID
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dev, prod
}

func upsertSub(ctx context.Context, q *db.Queries, env uuid.UUID, ext string, attrs string) (db.Subscriber, error) {
	return q.UpsertSubscriber(ctx, db.UpsertSubscriberParams{
		ID: uuid.Must(uuid.NewV7()), EnvID: env, ExternalID: ext, Attributes: json.RawMessage(attrs),
	})
}

func TestRefusesRolesThatBypassRLS(t *testing.T) {
	needDB(t)
	if _, err := Open(context.Background(), superURL); !errors.Is(err, ErrUnsafeRole) {
		t.Fatalf("Open as superuser: err = %v, want ErrUnsafeRole", err)
	}
}

func TestOpenErrorDoesNotEchoURL(t *testing.T) {
	_, err := Open(context.Background(), "postgres://admin:s3cret@%zz")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	needDB(t)
	owner, err := OpenMigrator(context.Background(), ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err := owner.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRefusesTableOwner(t *testing.T) {
	needDB(t)
	if _, err := Open(context.Background(), ownerURL); !errors.Is(err, ErrOwnerRole) {
		t.Fatalf("Open as the table owner: err = %v, want ErrOwnerRole", err)
	}
}

// Everything the security review showed an owner-role app could do must fail for the
// runtime role (as it would for an attacker with SQL injection).
func TestRuntimeRoleCannotWeakenProtections(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	for _, stmt := range []string{
		`ALTER TABLE audit_log DISABLE TRIGGER audit_log_no_update_delete`,
		`ALTER TABLE subscribers NO FORCE ROW LEVEL SECURITY`,
		`ALTER TABLE provider_credentials DISABLE ROW LEVEL SECURITY`,
		`DROP POLICY env_isolation ON devices`,
		`CREATE OR REPLACE FUNCTION audit_log_append_only() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN OLD; END $$`,
		`UPDATE audit_log SET action = 'tampered'`,
		`DELETE FROM audit_log`,
		`TRUNCATE audit_log`,
	} {
		if _, err := st.pool.Exec(ctx, stmt); err == nil {
			t.Errorf("runtime role ran %q", stmt)
		}
	}
}

// Every table must be usable by the runtime role, so a migration that forgets its
// GRANT fails here rather than in production.
func TestRuntimeRoleIsGrantedEveryTable(t *testing.T) {
	needDB(t)
	rows, err := st.pool.Query(context.Background(), `
		SELECT c.relname, has_table_privilege('rezify_runtime', c.oid, 'SELECT'),
		       has_table_privilege('rezify_runtime', c.oid, 'UPDATE')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND c.relname <> 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name string
		var sel, upd bool
		if err := rows.Scan(&name, &sel, &upd); err != nil {
			t.Fatal(err)
		}
		n++
		if !sel {
			t.Errorf("rezify_runtime cannot read %s; grant it in the migration that creates it", name)
		}
		if name == "audit_log" && upd {
			t.Error("rezify_runtime may UPDATE audit_log")
		}
	}
	if n < 8 {
		t.Fatalf("only %d tables found", n)
	}
}

func TestEnvironmentsCannotSeeEachOther(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, prod := newEnvs(t)
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := upsertSub(ctx, q, dev, "user-1", `{}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err := st.InEnv(ctx, prod, func(q *db.Queries) error {
		// Even a query that names the other environment explicitly finds nothing.
		_, err := q.GetSubscriberByExternalID(ctx, db.GetSubscriberByExternalIDParams{EnvID: dev, ExternalID: "user-1"})
		return err
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("prod scope read dev's subscriber: err = %v, want ErrNoRows", err)
	}
}

func TestRLSBlocksWritesIntoAnotherEnvironment(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, prod := newEnvs(t)
	err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := upsertSub(ctx, q, prod, "intruder", `{}`) // a bug passing the wrong env
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("cross-environment insert: err = %v, want an RLS violation (42501)", err)
	}
}

func TestUnscopedAccessSeesNothing(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, _ := newEnvs(t)
	if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		_, err := upsertSub(ctx, q, dev, "user-unscoped", `{}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM subscribers`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("a query outside InEnv saw %d subscribers, want 0", n)
	}
	if err := st.InEnv(ctx, uuid.Nil, func(*db.Queries) error { return nil }); err == nil {
		t.Fatal("InEnv accepted the nil environment")
	}
}

func TestScopeDoesNotLeakToNextPoolUser(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, _ := newEnvs(t)
	for i := range 20 { // reuse pooled connections many times
		if err := st.InEnv(ctx, dev, func(q *db.Queries) error {
			_, err := upsertSub(ctx, q, dev, fmt.Sprint("leak-", i), `{}`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var setting *string
		if err := st.pool.QueryRow(ctx, `SELECT NULLIF(current_setting('rezify.env_id', true), '')`).Scan(&setting); err != nil {
			t.Fatal(err)
		}
		if setting != nil {
			t.Fatalf("environment scope %q survived the transaction", *setting)
		}
	}
}

func TestSubscriberUpsertMergesAttributes(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, _ := newEnvs(t)
	var got db.Subscriber
	err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		if _, err := upsertSub(ctx, q, dev, "u", `{"plan":"free","city":"Dhaka"}`); err != nil {
			return err
		}
		var err error
		got, err = upsertSub(ctx, q, dev, "u", `{"plan":"premium"}`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]string
	_ = json.Unmarshal(got.Attributes, &attrs)
	if attrs["plan"] != "premium" || attrs["city"] != "Dhaka" {
		t.Fatalf("attributes = %v, want plan updated and city kept", attrs)
	}
}

func TestDeviceTokenFollowsSubscriberAndDeactivates(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, _ := newEnvs(t)
	err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		a, err := upsertSub(ctx, q, dev, "alice", `{}`)
		if err != nil {
			return err
		}
		b, err := upsertSub(ctx, q, dev, "bob", `{}`)
		if err != nil {
			return err
		}
		reg := func(sub uuid.UUID) (db.Device, error) {
			return q.UpsertDevice(ctx, db.UpsertDeviceParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: dev, SubscriberID: &sub,
				Platform: "android", Provider: "fcm", Token: "tok-shared",
			})
		}
		first, err := reg(a.ID)
		if err != nil {
			return err
		}
		second, err := reg(b.ID) // same phone, bob logs in
		if err != nil {
			return err
		}
		if first.ID != second.ID || *second.SubscriberID != b.ID {
			return fmt.Errorf("token did not move: first %v, second %v", first, second)
		}
		list, err := q.ListActiveDevicesForSubscribers(ctx, db.ListActiveDevicesForSubscribersParams{EnvID: dev, SubscriberIds: []uuid.UUID{a.ID, b.ID}})
		if err != nil || len(list) != 1 || *list[0].SubscriberID != b.ID {
			return fmt.Errorf("active devices = %v: %w", list, err)
		}
		n, err := q.DeactivateDevice(ctx, db.DeactivateDeviceParams{EnvID: dev, Provider: "fcm", Token: "tok-shared"})
		if err != nil || n != 1 {
			return fmt.Errorf("deactivate %d rows: %w", n, err)
		}
		list, err = q.ListActiveDevicesForSubscribers(ctx, db.ListActiveDevicesForSubscribersParams{EnvID: dev, SubscriberIds: []uuid.UUID{b.ID}})
		if err != nil || len(list) != 0 {
			return fmt.Errorf("inactive device still listed %v: %w", list, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Every table with an env_id column must be protected by forced row-level security,
// so a table added later without a policy fails here instead of leaking tenants' data.
// Install-wide by design: audit_log records actions across environments, and outbox
// holds only ids for the sweeper, which works across environments. Partitions are
// checked by TestPartitionsAreReachableOnlyThroughTheirParent.
func TestEveryEnvScopedTableHasForcedRLS(t *testing.T) {
	needDB(t)
	rows, err := st.pool.Query(context.Background(), `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
		       EXISTS (SELECT 1 FROM pg_policies p
		               WHERE p.schemaname = 'public' AND p.tablename = c.relname
		                 AND p.qual LIKE '%rezify.env_id%' AND p.with_check LIKE '%rezify.env_id%')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'env_id' AND NOT a.attisdropped
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND NOT c.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var name string
		var enabled, forced, hasPolicy bool
		if err := rows.Scan(&name, &enabled, &forced, &hasPolicy); err != nil {
			t.Fatal(err)
		}
		if name == "audit_log" || name == "outbox" {
			continue
		}
		checked++
		if !enabled || !forced || !hasPolicy {
			t.Errorf("table %s has env_id but RLS enabled=%v forced=%v env policy=%v", name, enabled, forced, hasPolicy)
		}
	}
	if checked < 3 {
		t.Fatalf("only %d env-scoped tables found; the catalog query is wrong", checked)
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	if err := st.Admin(ctx, func(q *db.Queries) error {
		return q.AppendAudit(ctx, db.AppendAuditParams{
			ID: id, ActorType: "system", ActorID: "test", Action: "test.write", Target: "t", Meta: json.RawMessage(`{}`),
		})
	}); err != nil {
		t.Fatal(err)
	}
	// The trigger is a backstop for the owner role too (the runtime role has no UPDATE,
	// DELETE or TRUNCATE rights at all; see TestRuntimeRoleCannotWeakenProtections).
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	for _, stmt := range []string{
		`UPDATE audit_log SET action = 'tampered' WHERE id = '` + id.String() + `'`,
		`DELETE FROM audit_log WHERE id = '` + id.String() + `'`,
		`TRUNCATE audit_log`,
	} {
		if _, err := owner.Exec(ctx, stmt); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%q as owner: err = %v, want the append-only guard", stmt, err)
		}
	}
}

// Partitions are created by a SECURITY DEFINER function, owned by the migrating role.
// The runtime role must have no privileges on them (everything goes through the parent,
// which enforces row-level security) and they must refuse direct access anyway.
func TestPartitionsAreReachableOnlyThroughTheirParent(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	if _, err := st.pool.Exec(ctx, `SELECT rezify_ensure_notification_partitions(2)`); err != nil {
		t.Fatalf("runtime role cannot ensure partitions: %v", err)
	}
	rows, err := st.pool.Query(ctx, `
		SELECT c.relname, has_table_privilege('rezify_runtime', c.oid, 'SELECT'),
		       has_table_privilege('rezify_runtime', c.oid, 'INSERT'),
		       c.relrowsecurity, c.relforcerowsecurity, c.relowner = p.relowner
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_inherits i ON i.inhrelid = c.oid JOIN pg_class p ON p.oid = i.inhparent
		WHERE n.nspname = 'public' AND c.relispartition AND c.relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name string
		var sel, ins, rls, forced, sameOwner bool
		if err := rows.Scan(&name, &sel, &ins, &rls, &forced, &sameOwner); err != nil {
			t.Fatal(err)
		}
		n++
		if sel || ins || !rls || !forced || !sameOwner {
			t.Errorf("partition %s: runtime select=%v insert=%v rls=%v forced=%v owned like its parent=%v", name, sel, ins, rls, forced, sameOwner)
		}
	}
	if n < 3 {
		t.Fatalf("only %d partitions; want this month and the next two", n)
	}
	for _, months := range []int{-1, 13} {
		if _, err := st.pool.Exec(ctx, `SELECT rezify_ensure_notification_partitions($1)`, months); err == nil {
			t.Errorf("months_ahead %d accepted", months)
		}
	}
}

// When the leader's connection dies (crash, network loss), Postgres releases the lock:
// Alive must notice, and another instance can lead.
func TestLeadershipLostWithItsConnection(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	const key = 0x72657a6966790099
	l, ok, err := st.TryLead(ctx, key)
	if err != nil || !ok {
		t.Fatalf("TryLead = %v, %v", ok, err)
	}
	if !l.Alive(ctx) {
		t.Fatal("a fresh leader is not alive")
	}
	_ = l.conn.Conn().Close(ctx)
	if l.Alive(ctx) {
		t.Fatal("Alive after the connection closed")
	}
	l.Release(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for {
		other, ok, err := st.TryLead(ctx, key)
		if ok {
			other.Release(ctx)
			return
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("another instance could not lead after the leader's connection died: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
