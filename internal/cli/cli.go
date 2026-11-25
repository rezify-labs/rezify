// Package cli implements the rezify command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/rezify-labs/rezify/internal/buildinfo"
)

const usage = `Usage: rezify <command> [flags]

Commands:
  serve     Run Rezify roles (flag: --roles, default all)
  migrate   Apply database migrations (needs REZIFY_MIGRATION_DATABASE_URL, the owner role)
  admin     Bootstrap without the dashboard: "admin create-app NAME",
            "admin create-service NAME", "admin create-key SERVICE_ID ENV_ID SCOPE[,SCOPE...]"
  keys      Master keys: "keys generate" prints a new key, "keys rotate" re-wraps
            stored credentials under the current key
  version   Print the build version
  help      Show this help
`

// Run executes one rezify command and returns when it finishes or ctx is cancelled.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return errors.New("no command given")
	}
	switch args[0] {
	case "version":
		_, err := fmt.Fprintln(stdout, "rezify", buildinfo.String())
		return err
	case "serve":
		return serve(ctx, args[1:], stderr)
	case "migrate":
		return migrate(ctx, stdout)
	case "keys":
		return keys(ctx, args[1:], stdout)
	case "admin":
		return admin(ctx, args[1:], stdout)
	case "help", "-h", "--help":
		_, err := fmt.Fprint(stdout, usage)
		return err
	default:
		_, _ = fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}
