package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/credentials"
	"github.com/rezify-labs/rezify/internal/idv"
	"github.com/rezify-labs/rezify/internal/members"
	"github.com/rezify-labs/rezify/internal/secrets"
	"github.com/rezify-labs/rezify/internal/store"
	"github.com/rezify-labs/rezify/internal/tlsserve"
	"github.com/rezify-labs/rezify/internal/webhooks"
)

const keysUsage = `usage:
  rezify keys generate   Print a new random master key
  rezify keys rotate     Re-wrap stored credentials, TLS cache, identity verification, TOTP and webhook secrets under the current master key

Rotation: put the new key first, e.g. REZIFY_MASTER_KEYS="2:<new>,1:<old>", restart,
run "rezify keys rotate", then remove the old key once it reports nothing left`

func keys(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New(keysUsage)
	}
	switch args[0] {
	case "generate":
		_, err := fmt.Fprintln(stdout, secrets.GenerateKey())
		return err
	case "rotate":
		return rotateKeys(ctx, stdout)
	default:
		return errors.New(keysUsage)
	}
}

func rotateKeys(ctx context.Context, stdout io.Writer) error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	if cfg.DatabaseURL == "" || cfg.MasterKeys == nil {
		return errors.New("keys rotate needs REZIFY_DATABASE_URL and REZIFY_MASTER_KEYS (or REZIFY_MASTER_KEYS_FILE)")
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := credentials.New(st, cfg.MasterKeys).Rotate(ctx, "cli")
	if _, werr := fmt.Fprintf(stdout, "re-wrapped %d credential(s) to master key version %d\n", n, cfg.MasterKeys.Current()); werr != nil {
		return werr
	}
	m, terr := tlsserve.NewDBCache(st, cfg.MasterKeys, slog.New(slog.DiscardHandler)).Rotate(ctx, "cli")
	if _, werr := fmt.Fprintf(stdout, "re-wrapped %d TLS cache entr(ies)\n", m); werr != nil {
		return werr
	}
	k, ierr := idv.New(st, cfg.MasterKeys).Rewrap(ctx, "cli")
	if _, werr := fmt.Fprintf(stdout, "re-wrapped %d identity verification secret(s)\n", k); werr != nil {
		return werr
	}
	j, merr := members.RewrapTOTP(ctx, st, cfg.MasterKeys, "cli")
	if _, werr := fmt.Fprintf(stdout, "re-wrapped %d member TOTP secret(s)\n", j); werr != nil {
		return werr
	}
	w, werr2 := webhooks.New(st, cfg.MasterKeys).Rewrap(ctx, "cli")
	if _, werr := fmt.Fprintf(stdout, "re-wrapped %d webhook secret(s)\n", w); werr != nil {
		return werr
	}
	return errors.Join(err, terr, ierr, merr, werr2)
}
