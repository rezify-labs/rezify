// Command rezify runs the Rezify notification platform.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/rezify-labs/rezify/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal starts a graceful shutdown, restore default handling so a
	// second Ctrl-C ends the process at once.
	go func() { <-ctx.Done(); stop() }()
	err := cli.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "rezify:", err)
		os.Exit(1)
	}
}
