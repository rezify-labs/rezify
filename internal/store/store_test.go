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

func ownerConn(t *testing.T) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(context.Background(), ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

// A runtime role that can create objects could plant functions that a SECURITY DEFINER
// function or a careless query might call: refuse to start with one.
func TestRefusesRoleThatCanCreateObjects(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	owner := ownerConn(t)
	if _, err := owner.Exec(ctx, `GRANT CREATE ON SCHEMA public TO rezify_runtime`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = owner.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM rezify_runtime`) }()
	if _, err := Open(ctx, appURL); !errors.Is(err, ErrCreateRole) {
		t.Fatalf("Open with CREATE on public: err = %v, want ErrCreateRole", err)
	}
}

// Even a caller that can plant functions in public and chooses its own TimeZone and
// DateStyle cannot steer the partition function: it must not call the planted function,
// and it must cut every partition at midnight UTC.
func TestPartitionFunctionCannotBeSteeredByItsCaller(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	owner := ownerConn(t)
	if _, err := owner.Exec(ctx, `GRANT CREATE ON SCHEMA public TO rezify_runtime`); err != nil {
		t.Fatal(err)
	}
	app, err := pgx.Connect(ctx, appURL) // a raw connection: Open would refuse this role now
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = app.Exec(ctx, `DROP FUNCTION IF EXISTS public.format(text, text, text, text)`)
		_ = app.Close(ctx)
		_, _ = owner.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM rezify_runtime`)
	}()
	for _, q := range []string{
		`CREATE FUNCTION public.format(text, text, text, text) RETURNS text LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'hijacked'; END $$`,
		`SET DateStyle = 'Postgres'`,
		`SET TimeZone = 'EST+3'`,
	} {
		if _, err := app.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// Drop the furthest months so the call below must create partitions.
	for i := 4; i <= 12; i++ {
		name := "notifications_" + time.Now().UTC().AddDate(0, i, 0).Format("2006_01")
		_, _ = owner.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{name}.Sanitize())
	}
	if _, err := app.Exec(ctx, `SELECT rezify_ensure_notification_partitions(12)`); err != nil {
		t.Fatalf("ensure partitions with a planted format(): %v", err)
	}
	rows, err := owner.Query(ctx, `
		SELECT c.relname, pg_get_expr(c.relpartbound, c.oid) FROM pg_class c
		WHERE c.relispartition AND c.relkind = 'r' AND c.relname LIKE 'notifications\_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name, bound string
		if err := rows.Scan(&name, &bound); err != nil {
			t.Fatal(err)
		}
		n++
		month := strings.Replace(strings.TrimPrefix(name, "notifications_"), "_", "-", 1)
		if !strings.Contains(bound, "FROM ('"+month+"-01 00:00:00+00')") {
			t.Errorf("partition %s is cut at %s, not midnight UTC on the first", name, bound)
		}
	}
	if n < 13 {
		t.Fatalf("%d partitions, want 13", n)
	}
}

// Creating a partition needs an ACCESS EXCLUSIVE lock on notifications. Behind a long
// transaction it must give up quickly instead of making every send wait behind it.
func TestPartitionFunctionGivesUpOnALockedTable(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	owner := ownerConn(t)
	far := "notifications_" + time.Now().UTC().AddDate(0, 12, 0).Format("2006_01")
	if _, err := owner.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{far}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close(ctx) }()
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM notifications`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = st.pool.Exec(ctx, `SELECT rezify_ensure_notification_partitions(12)`)
	_ = tx.Rollback(ctx)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("ensure partitions behind a long transaction: err=%v after %v; want a lock timeout within seconds", err, time.Since(start))
	}
	if _, err := st.pool.Exec(ctx, `SELECT rezify_ensure_notification_partitions(12)`); err != nil {
		t.Fatalf("retry after the transaction ended: %v", err)
	}
}

func TestLeaseIsExclusiveAndExpires(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	name := "test-" + uuid.NewString()
	a, b := st.NewLease(name, 300*time.Millisecond), st.NewLease(name, 300*time.Millisecond)
	if ok, err := a.Acquire(ctx); err != nil || !ok {
		t.Fatalf("a: %v %v", ok, err)
	}
	if ok, _ := b.Acquire(ctx); ok {
		t.Fatal("b took a lease a holds")
	}
	if ok, _ := a.Acquire(ctx); !ok {
		t.Fatal("a could not renew its own lease")
	}
	time.Sleep(400 * time.Millisecond) // a stops renewing: crashed, paused or cut off
	if ok, _ := b.Acquire(ctx); !ok {
		t.Fatal("b could not take over an expired lease")
	}
	if ok, _ := a.Acquire(ctx); ok {
		t.Fatal("a renewed a lease b now holds")
	}
	if err := b.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.Acquire(ctx); !ok {
		t.Fatal("a could not take a released lease")
	}
}

// The delivery partition functions are hardened like the notification one: a caller
// with planted functions and odd TimeZone/DateStyle settings cannot steer them, and
// retention can never drop the last week.
func TestDeliveryPartitionFunctionsCannotBeSteered(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	owner := ownerConn(t)
	if _, err := owner.Exec(ctx, `GRANT CREATE ON SCHEMA public TO rezify_runtime`); err != nil {
		t.Fatal(err)
	}
	app, err := pgx.Connect(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = app.Exec(ctx, `DROP FUNCTION IF EXISTS public.format(text, text, text, text)`)
		_ = app.Close(ctx)
		_, _ = owner.Exec(ctx, `REVOKE CREATE ON SCHEMA public FROM rezify_runtime`)
	}()
	for _, q := range []string{
		`CREATE FUNCTION public.format(text, text, text, text) RETURNS text LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'hijacked'; END $$`,
		`SET DateStyle = 'Postgres'`,
		`SET TimeZone = 'EST+3'`,
	} {
		if _, err := app.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for i := 8; i <= 31; i++ {
		name := "deliveries_" + time.Now().UTC().AddDate(0, 0, i).Format("2006_01_02")
		_, _ = owner.Exec(ctx, `DROP TABLE IF EXISTS `+pgx.Identifier{name}.Sanitize())
	}
	if _, err := app.Exec(ctx, `SELECT rezify_ensure_delivery_partitions(31)`); err != nil {
		t.Fatalf("ensure delivery partitions with a planted format(): %v", err)
	}
	rows, err := owner.Query(ctx, `SELECT c.relname, pg_get_expr(c.relpartbound, c.oid) FROM pg_class c
		WHERE c.relispartition AND c.relkind = 'r' AND c.relname LIKE 'deliveries\_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name, bound string
		if err := rows.Scan(&name, &bound); err != nil {
			t.Fatal(err)
		}
		n++
		day := strings.ReplaceAll(strings.TrimPrefix(name, "deliveries_"), "_", "-")
		if !strings.Contains(bound, "FROM ('"+day+" 00:00:00+00')") {
			t.Errorf("partition %s is cut at %s, not midnight UTC", name, bound)
		}
	}
	if n < 32 {
		t.Fatalf("%d delivery partitions, want 32", n)
	}
	for _, keep := range []int{0, 6, 3651} {
		if _, err := st.pool.Exec(ctx, `SELECT rezify_drop_old_delivery_partitions($1)`, keep); err == nil {
			t.Errorf("keep_days %d accepted", keep)
		}
	}
	// Old days go; recent ones stay.
	old := "deliveries_" + time.Now().UTC().AddDate(0, 0, -40).Format("2006_01_02")
	from := time.Now().UTC().AddDate(0, 0, -40).Format("2006-01-02")
	to := time.Now().UTC().AddDate(0, 0, -39).Format("2006-01-02")
	if _, err := owner.Exec(ctx, `CREATE TABLE `+pgx.Identifier{old}.Sanitize()+` PARTITION OF deliveries FOR VALUES FROM ('`+from+` 00:00:00+00') TO ('`+to+` 00:00:00+00')`); err != nil {
		t.Fatal(err)
	}
	var dropped int
	if err := st.pool.QueryRow(ctx, `SELECT rezify_drop_old_delivery_partitions(30)`).Scan(&dropped); err != nil || dropped < 1 {
		t.Fatalf("retention dropped %d, %v", dropped, err)
	}
	var exists bool
	_ = owner.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+old).Scan(&exists)
	if exists {
		t.Fatal("a 40-day-old partition survived 30-day retention")
	}
	today := "deliveries_" + time.Now().UTC().Format("2006_01_02")
	_ = owner.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+today).Scan(&exists)
	if !exists {
		t.Fatal("retention dropped today's partition")
	}
}

func TestPoolSize(t *testing.T) {
	ctx := context.Background()
	for url, want := range map[string]int32{
		appURL:                       DefaultMaxConns,
		appURL + "&pool_max_conns=5": 5,
	} {
		st, err := Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.pool.Config().MaxConns; got != want {
			t.Errorf("max conns %d, want %d", got, want)
		}
		st.Close()
	}
}

func TestSetsPoolMax(t *testing.T) {
	for in, want := range map[string]bool{
		"postgres://u:p@h/db?sslmode=disable&pool_max_conns=5":            true,
		"postgres://u:pool_max_conns@h/db?application_name=x":             false,
		"postgres://u:p@h/pool_max_conns?application_name=pool_max_conns": false,
		"host=h user=u pool_max_conns=5":                                  true,
		"host=h user=u application_name=pool_max_conns":                   false,
	} {
		if got := setsPoolMax(in); got != want {
			t.Errorf("setsPoolMax(%q) = %v, want %v", in, got, want)
		}
	}
}

// The batch worker's device page is the hottest read of a broadcast (Phase 1.8 load
// tests): it must be answered from the index alone, never by fetching heap pages.
func TestDevicePageIsIndexOnly(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	dev, _ := newEnvs(t)
	err := st.InEnv(ctx, dev, func(q *db.Queries) error {
		for i := range 50 {
			s, err := upsertSub(ctx, q, dev, fmt.Sprintf("page-%d", i), `{}`)
			if err != nil {
				return err
			}
			if _, err := q.UpsertDevice(ctx, db.UpsertDeviceParams{
				ID: uuid.Must(uuid.NewV7()), EnvID: dev, SubscriberID: &s.ID,
				Platform: "android", Provider: "fcm", Token: fmt.Sprintf("page-tok-%d", i),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c := ownerConn(t)
	if _, err := c.Exec(ctx, `VACUUM ANALYZE devices`); err != nil {
		t.Fatal(err)
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, s := range []string{
		`SELECT set_config('rezify.env_id', '` + dev.String() + `', true)`,
		`SET LOCAL enable_seqscan = off`, // a 50-row table would otherwise be scanned
		`SET LOCAL enable_bitmapscan = off`,
	} {
		if _, err := tx.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(ctx, `EXPLAIN (FORMAT TEXT)
		SELECT id, subscriber_id, provider, installation_id, last_seen_at FROM devices
		WHERE env_id = $1::uuid AND subscriber_id = ANY($2::uuid[]) AND active
		  AND (subscriber_id, id) > ($3::uuid, $4::uuid)
		ORDER BY subscriber_id, id LIMIT 2000`,
		dev, []uuid.UUID{uuid.Must(uuid.NewV7())}, uuid.Nil, uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "Index Only Scan using devices_page") || strings.Contains(plan, "Sort") {
		t.Errorf("device page plan is not an ordered index-only scan:\n%s", plan)
	}
}

// Notifications are kept 13 months by default and dropped by whole month. The runtime
// role may call the function, so it can never drop the last two months.
func TestNotificationRetention(t *testing.T) {
	needDB(t)
	ctx := context.Background()
	owner := ownerConn(t)
	for _, keep := range []int{-1, 0, 1, 121} {
		if _, err := st.pool.Exec(ctx, `SELECT rezify_drop_old_notification_partitions($1)`, keep); err == nil {
			t.Errorf("keep_months %d accepted", keep)
		}
	}
	month := func(back int) (name, from, to string) {
		first := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
		m := first.AddDate(0, -back, 0)
		return "notifications_" + m.Format("2006_01"), m.Format("2006-01-02"), m.AddDate(0, 1, 0).Format("2006-01-02")
	}
	for _, back := range []int{14, 13, 12} {
		name, from, to := month(back)
		if _, err := owner.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+pgx.Identifier{name}.Sanitize()+
			` PARTITION OF notifications FOR VALUES FROM ('`+from+` 00:00:00+00') TO ('`+to+` 00:00:00+00')`); err != nil {
			t.Fatal(err)
		}
	}
	// A table named like a partition but not one is never touched.
	if _, err := owner.Exec(ctx, `CREATE TABLE IF NOT EXISTS notifications_1999_01 (x int)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP TABLE IF EXISTS notifications_1999_01`) })
	// A partition whose name is not a real month is skipped, not a reason to stop.
	if _, err := owner.Exec(ctx, `CREATE TABLE IF NOT EXISTS notifications_1999_13 PARTITION OF notifications FOR VALUES FROM ('1999-01-01 00:00:00+00') TO ('1999-02-01 00:00:00+00')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP TABLE IF EXISTS notifications_1999_13`) })
	var dropped int
	if err := st.pool.QueryRow(ctx, `SELECT rezify_drop_old_notification_partitions(13)`).Scan(&dropped); err != nil || dropped != 1 {
		t.Fatalf("retention dropped %d, %v; want the 14-month-old partition only", dropped, err)
	}
	exists := func(name string) bool {
		var ok bool
		_ = owner.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+name).Scan(&ok)
		return ok
	}
	if n, _, _ := month(14); exists(n) {
		t.Errorf("%s survived 13-month retention", n)
	}
	for _, back := range []int{13, 12, 0} {
		if n, _, _ := month(back); !exists(n) {
			t.Errorf("retention dropped %s", n)
		}
	}
	if !exists("notifications_1999_01") {
		t.Error("retention dropped a table that is not a partition")
	}
}
