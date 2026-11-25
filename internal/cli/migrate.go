package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/store"
)

// migrate applies pending database migrations. Several instances may run it at once:
// the store takes a Postgres advisory lock.
func migrate(ctx context.Context, stdout io.Writer) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	if cfg.MigrationURL == "" {
		return errors.New("REZIFY_MIGRATION_DATABASE_URL (the owner role) is required for migrate")
	}
	st, err := store.OpenMigrator(ctx, cfg.MigrationURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "migrations applied")
	return err
}
