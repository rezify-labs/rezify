// Package storetest gives tests in other packages a migrated PostgreSQL store. One
// container is started per test binary and shared; tests isolate themselves by creating
// their own apps and environments. Testcontainers' reaper removes the container.
package storetest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/store/db"
)

// Image is pinned by digest; 17 is the oldest PostgreSQL line Rezify is tested on.
const Image = "postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73"

var (
	once       sync.Once
	shared     *store.Store
	runtimeURL string
	ownerURL   string
	startErr   error
)

// Get returns the shared store, starting PostgreSQL on first use. It skips the test
// under -short, where Docker may be unavailable.
func Get(t testing.TB) *store.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
	once.Do(func() { shared, startErr = start(context.Background()) })
	if startErr != nil {
		t.Fatalf("start postgres: %v", startErr)
	}
	return shared
}

func start(ctx context.Context) (*store.Store, error) {
	ctr, err := tcpostgres.Run(ctx, Image,
		tcpostgres.WithDatabase("postgres"), tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies())
	if err != nil {
		return nil, err
	}
	superURL, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, err
	}
	admin, err := pgx.Connect(ctx, superURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = admin.Close(ctx) }()
	// The same role split as production: an owner that migrates, a runtime role that owns nothing.
	for _, q := range []string{
		`CREATE ROLE rezify_owner LOGIN PASSWORD 'owner' NOSUPERUSER NOBYPASSRLS`,
		`CREATE ROLE rezify_runtime NOLOGIN NOSUPERUSER NOBYPASSRLS`,
		`CREATE ROLE rezify LOGIN PASSWORD 'rezify' NOSUPERUSER NOBYPASSRLS IN ROLE rezify_runtime`,
		`CREATE DATABASE rezify OWNER rezify_owner`,
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			return nil, err
		}
	}
	dbURL := func(cred string) string {
		return strings.Replace(strings.Replace(superURL, "postgres:postgres@", cred+"@", 1), "/postgres?", "/rezify?", 1)
	}
	ownerURL = dbURL("rezify_owner:owner")
	owner, err := store.OpenMigrator(ctx, ownerURL)
	if err != nil {
		return nil, err
	}
	defer owner.Close()
	if err := owner.Migrate(ctx); err != nil {
		return nil, err
	}
	runtimeURL = dbURL("rezify:rezify")
	return store.Open(ctx, runtimeURL)
}

// URL returns the runtime role's connection URL, for tests that run the CLI.
func URL(t testing.TB) string {
	t.Helper()
	Get(t)
	return runtimeURL
}

// OwnerURL returns the owner role's connection URL, for tests that need DDL the runtime
// role cannot run (an old partition, for instance).
func OwnerURL(t testing.TB) string {
	t.Helper()
	Get(t)
	return ownerURL
}

// PublicKey returns an environment's public key.
func PublicKey(t testing.TB, st *store.Store, env uuid.UUID) string {
	t.Helper()
	var pk string
	err := st.Admin(context.Background(), func(q *db.Queries) error {
		e, err := q.GetEnvironment(context.Background(), env)
		pk = e.PublicKey
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

// NewEnvs creates one app with a development and a production environment.
func NewEnvs(t testing.TB, st *store.Store) (dev, prod uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	err := st.Admin(ctx, func(q *db.Queries) error {
		app, err := q.CreateApp(ctx, db.CreateAppParams{ID: uuid.Must(uuid.NewV7()), Name: "test app"})
		if err != nil {
			return err
		}
		for _, kind := range []string{"development", "production"} {
			env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
				ID: uuid.Must(uuid.NewV7()), AppID: app.ID, Kind: kind, PublicKey: publicKey(kind),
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

// publicKey makes a key with the real shape: pk_live_ for production, pk_test_ otherwise.
func publicKey(kind string) string {
	prefix := "pk_test_"
	if kind == "production" {
		prefix = "pk_live_"
	}
	return prefix + strings.ReplaceAll(uuid.NewString(), "-", "")
}

// NewService creates a service with a unique name.
func NewService(t testing.TB, st *store.Store) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	var id uuid.UUID
	err := st.Admin(ctx, func(q *db.Queries) error {
		s, err := q.CreateService(ctx, db.CreateServiceParams{ID: uuid.Must(uuid.NewV7()), Name: "svc-" + uuid.NewString()})
		id = s.ID
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
