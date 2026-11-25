package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"github.com/rezify-labs/rezify/internal/api"
	"github.com/rezify-labs/rezify/internal/auth"
	"github.com/rezify-labs/rezify/internal/buildinfo"
	"github.com/rezify-labs/rezify/internal/config"
	"github.com/rezify-labs/rezify/internal/health"
	"github.com/rezify-labs/rezify/internal/httpserver"
	"github.com/rezify-labs/rezify/internal/store"
)

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rolesFlag := fs.String("roles", "all", "comma-separated roles: api, planner, worker, scheduler, realtime, or all")
	if err := fs.Parse(args); err != nil {
		return err
	}
	roles, err := ParseRoles(*rolesFlag)
	if err != nil {
		return err
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	// Phase 0 builds only the api role; the others arrive in Phase 1.
	for _, r := range roles {
		if r != RoleAPI {
			log.Warn("role is not built yet, skipping", "role", string(r))
		}
	}
	if !slices.Contains(roles, RoleAPI) {
		return errors.New("this build can only run the api role")
	}

	opts := httpserver.Options{Addr: cfg.HTTPAddr, Logger: log}
	if cfg.DatabaseURL == "" {
		log.Warn("REZIFY_DATABASE_URL is not set; serving health probes only")
	} else {
		st, err := store.Open(ctx, cfg.DatabaseURL)
		if err != nil {
			return err
		}
		defer st.Close()
		opts.Checks = append(opts.Checks, health.Check{Name: "database", Run: st.Ping})
		h, err := api.New(st, auth.New(st), log)
		if err != nil {
			return err
		}
		opts.API, opts.APIPrefixes = h, api.Prefixes
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on REZIFY_HTTP_ADDR: %w", err)
	}
	srv := httpserver.New(opts)
	return runServer(ctx, srv, ln, cfg.ShutdownTimeout, log)
}

// runServer serves until ctx is cancelled, then gives in-flight requests up to grace to finish.
func runServer(ctx context.Context, srv *http.Server, ln net.Listener, grace time.Duration, log *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	log.Info("http listening", "addr", ln.Addr().String(), "version", buildinfo.Version)

	select {
	case err := <-errCh:
		return fmt.Errorf("http server stopped: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down", "grace", grace.String())
	sctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return nil
}
