package cli

import (
	"context"
	"crypto/tls"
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
	"github.com/rezify-labs/rezify/internal/tlsserve"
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
	var st *store.Store
	if cfg.DatabaseURL == "" {
		log.Warn("REZIFY_DATABASE_URL is not set; serving health probes only")
	} else {
		var err error
		if st, err = store.Open(ctx, cfg.DatabaseURL); err != nil {
			return err
		}
		defer st.Close()
		opts.Checks = append(opts.Checks, health.Check{Name: "database", Run: st.Ping})
		h, err := api.New(st, auth.New(st), log, api.Options{})
		if err != nil {
			return err
		}
		opts.API, opts.APIPrefixes = h, api.Prefixes
	}

	tlsCfg, err := tlsConfig(cfg, st, log)
	if err != nil {
		return err
	}
	opts.HSTS = tlsCfg != nil

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on REZIFY_HTTP_ADDR: %w", err)
	}
	// "localhost" is resolved by the system; check what was actually bound.
	if cfg.TLS.Mode == config.TLSOff && !cfg.TLS.BehindProxy {
		if a, ok := ln.Addr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
			_ = ln.Close()
			return errors.New("REZIFY_HTTP_ADDR resolved to a non-loopback address without TLS")
		}
	}
	srv := httpserver.New(opts)
	srv.TLSConfig = tlsCfg
	log.Info("tls", "mode", cfg.TLS.Mode, "behind_proxy", cfg.TLS.BehindProxy)
	return runServer(ctx, srv, ln, cfg.ShutdownTimeout, log)
}

// runServer serves until ctx is cancelled, then gives in-flight requests up to grace to finish.
func runServer(ctx context.Context, srv *http.Server, ln net.Listener, grace time.Duration, log *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			errCh <- srv.ServeTLS(ln, "", "") // certificates come from TLSConfig.GetCertificate
			return
		}
		errCh <- srv.Serve(ln)
	}()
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

// tlsConfig builds the TLS settings for the configured mode, or nil for plain HTTP.
func tlsConfig(cfg config.Config, st *store.Store, log *slog.Logger) (*tls.Config, error) {
	switch cfg.TLS.Mode {
	case config.TLSFile:
		fc, err := tlsserve.NewFileCertificate(cfg.TLS.CertFile, cfg.TLS.KeyFile, log)
		if err != nil {
			return nil, err
		}
		c := tlsserve.BaseConfig()
		c.GetCertificate = fc.GetCertificate
		return c, nil
	case config.TLSACME:
		if st == nil || cfg.MasterKeys == nil {
			return nil, errors.New("acme mode needs the database and master keys") // config already checks this
		}
		return tlsserve.ACMEConfig(tlsserve.ACMEOptions{
			Domains: cfg.TLS.Domains, Email: cfg.TLS.ACMEEmail, DirectoryURL: cfg.TLS.ACMEDirectory,
			Cache: tlsserve.NewDBCache(st, cfg.MasterKeys, log),
		})
	default:
		return nil, nil
	}
}
