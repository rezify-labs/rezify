// Package httpserver builds Rezify's HTTP router and server.
package httpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/rezify-labs/rezify/internal/health"
	"github.com/rezify-labs/rezify/internal/tlsserve"
)

// Options configures the HTTP server.
type Options struct {
	Addr        string
	Logger      *slog.Logger
	Checks      []health.Check
	API         http.Handler // optional; serves every path under APIPrefixes
	APIPrefixes []string
	Stream      http.Handler // optional; serves GET StreamPath (the realtime role)
	StreamPath  string
	HSTS        bool         // set when Rezify terminates TLS itself
	Dashboard   http.Handler // optional; serves every other path (the embedded app)
}

// NewRouter builds the routes. Later phases mount the public API under /v1.
// middleware.RealIP is deliberately not used: it trusts X-Forwarded-For from anyone,
// and client IPs feed rate limits. A trusted-proxy setting comes with the API in Phase 1.
func NewRouter(o Options) chi.Router {
	r := chi.NewRouter()
	r.Use(requestID)
	if o.HSTS {
		r.Use(tlsserve.HSTS)
	}
	r.Use(accessLog(o.Logger))
	r.Use(recoverer(o.Logger)) // inside accessLog, so a panicking request is still logged as a 500
	r.Method(http.MethodGet, "/healthz", health.Liveness())
	r.Method(http.MethodGet, "/readyz", health.Readiness(o.Checks, 2*time.Second, o.Logger))
	if o.Stream != nil {
		r.Method(http.MethodGet, o.StreamPath, o.Stream)
		r.Method(http.MethodOptions, o.StreamPath, o.Stream) // CORS preflight
	}
	if o.API != nil {
		for _, p := range o.APIPrefixes {
			r.Handle(p+"*", o.API)
		}
	}
	if o.Dashboard != nil {
		r.NotFound(o.Dashboard.ServeHTTP)
	}
	return r
}

// New wraps the router in a server with timeouts that protect against slow clients.
// Streams set their own deadlines for each write.
func New(o Options) *http.Server {
	// gRPC needs HTTP/2: over TLS when Rezify terminates TLS itself, unencrypted behind a
	// TLS-terminating proxy. Both must be on; setting Protocols disables anything unlisted.
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Server{
		Addr:              o.Addr,
		Handler:           NewRouter(o),
		Protocols:         p,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		// The server's own errors (mostly failed TLS handshakes from scanners) carry the
		// client address and attacker-chosen text: keep them in slog, at debug level.
		ErrorLog: slog.NewLogLogger(o.Logger.Handler(), slog.LevelDebug),
	}
}

// accessLog logs where a request went without personal data: query strings can carry
// tokens, and REST paths carry customers' user ids, so REST calls are logged by route only.
func accessLog(l *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()
			next.ServeHTTP(ww, r)
			path := r.URL.Path
			if strings.HasPrefix(path, "/v1/") {
				path = "/v1/…"
			}
			l.Info("http",
				"method", r.Method,
				"path", path,
				"status", ww.Status(),
				"dur_ms", time.Since(start).Milliseconds(),
				"req_id", RequestID(r.Context()),
			)
		})
	}
}

// recoverer turns a handler panic into a 500. It logs the panic's type and the request id
// only: the panic value and stack can contain request data, so they are not printed.
func recoverer(l *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler { //nolint:errorlint // sentinel panic value, compared as net/http does
					panic(v) // net/http's documented way to abort a response
				}
				l.Error("handler panicked", "panic_type", fmt.Sprintf("%T", v), "req_id", RequestID(r.Context()))
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}()
			next.ServeHTTP(w, r)
		})
	}
}

type ctxKey struct{}

// requestID tags every request with a random id. Client-sent X-Request-Id is ignored
// so callers cannot forge log lines, and chi's default id is not used because it
// embeds the server's hostname.
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b [16]byte
		_, _ = rand.Read(b[:])
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, hex.EncodeToString(b[:]))))
	})
}

// RequestID returns the id the server assigned to the request in ctx, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}
