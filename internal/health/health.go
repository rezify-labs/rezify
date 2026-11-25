// Package health serves the liveness and readiness probes.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Check is one dependency probe used by readiness (Postgres, Redis, migrations...).
// Run must return when ctx is done.
type Check struct {
	Name string
	Run  func(ctx context.Context) error
}

type report struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

// cacheFor bounds how often an unauthenticated caller can make Rezify probe its dependencies.
const cacheFor = time.Second

var errTimedOut = errors.New("check timed out")

// Liveness answers 200 while the process can serve HTTP. It checks no dependency,
// so an orchestrator never restarts Rezify because Postgres is briefly down.
func Liveness() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, report{Status: "ok"})
	})
}

// Readiness runs all checks in parallel under one timeout, at most once per second.
// Check errors can hold DSNs and passwords, so neither the response nor the log
// contains them: only the check name and a coarse reason.
func Readiness(checks []Check, timeout time.Duration, log *slog.Logger) http.Handler {
	var (
		mu       sync.Mutex
		lastRun  time.Time
		lastCode int
		lastRep  report
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(lastRun) >= cacheFor {
			// Detached from the request so one client hanging up cannot cache a false failure.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
			lastCode, lastRep = run(ctx, checks, log)
			cancel()
			lastRun = time.Now()
		}
		writeJSON(w, lastCode, lastRep)
	})
}

func run(ctx context.Context, checks []Check, log *slog.Logger) (int, report) {
	type result struct {
		i   int
		err error
	}
	ch := make(chan result, len(checks))
	for i, c := range checks {
		go func() { ch <- result{i, c.Run(ctx)} }()
	}
	errs := make([]error, len(checks))
	for i := range errs {
		errs[i] = errTimedOut
	}
collect:
	for range checks {
		select {
		case res := <-ch:
			errs[res.i] = res.err
		case <-ctx.Done():
			break collect
		}
	}

	rep := report{Status: "ok", Checks: make(map[string]string, len(checks))}
	code := http.StatusOK
	for i, c := range checks {
		if errs[i] != nil {
			rep.Status, code = "fail", http.StatusServiceUnavailable
			rep.Checks[c.Name] = "fail"
			log.Warn("readiness check failed", "check", c.Name, "reason", reason(errs[i]))
			continue
		}
		rep.Checks[c.Name] = "ok"
	}
	return code, rep
}

// reason describes an error without its text, which may contain credentials.
func reason(err error) string {
	switch {
	case errors.Is(err, errTimedOut), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return fmt.Sprintf("error (%T)", err)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
