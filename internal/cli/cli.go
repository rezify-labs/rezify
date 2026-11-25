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
  version   Print the build version
  help      Show this help
`

// Run executes one rezify command and returns when it finishes or ctx is cancelled.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errors.New("no command given")
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "rezify", buildinfo.String())
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}
